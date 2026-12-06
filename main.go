// Command loadline load-tests an HTTP endpoint and can fail a CI job when
// latency or error rate crosses a threshold.
//
//	loadline -url http://localhost:8080/v1/predict -body @body.json -c 16 -d 20s \
//	  -max-p95 250ms -max-error-rate 0.001
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"time"

	"github.com/AndrewLengLy/loadline/internal/load"
)

const (
	exitOK     = 0
	exitUsage  = 1
	exitBreach = 2
)

var version = "dev"

type headerFlag []string

func (h *headerFlag) String() string     { return strings.Join(*h, ", ") }
func (h *headerFlag) Set(v string) error { *h = append(*h, v); return nil }

// Thresholds turn a run into a pass or fail. Zero values are not checked.
type Thresholds struct {
	MaxP95       time.Duration
	MaxP99       time.Duration
	MaxErrorRate float64
	MinRPS       float64
	checkErrors  bool
}

// Check lists every threshold the result breaks.
func (t Thresholds) Check(r *load.Result) []string {
	var out []string
	if t.MaxP95 > 0 && r.Latency.P95 > t.MaxP95 {
		out = append(out, fmt.Sprintf("p95 %v is above %v", round(r.Latency.P95), t.MaxP95))
	}
	if t.MaxP99 > 0 && r.Latency.P99 > t.MaxP99 {
		out = append(out, fmt.Sprintf("p99 %v is above %v", round(r.Latency.P99), t.MaxP99))
	}
	if t.checkErrors && r.ErrorRate > t.MaxErrorRate {
		out = append(out, fmt.Sprintf("error rate %.4f is above %.4f", r.ErrorRate, t.MaxErrorRate))
	}
	if t.MinRPS > 0 && r.RPS < t.MinRPS {
		out = append(out, fmt.Sprintf("throughput %.1f req/s is below %.1f", r.RPS, t.MinRPS))
	}
	if r.Requests == 0 {
		out = append(out, "no requests completed")
	}
	return out
}

// ParseHeaders turns "Key: Value" strings into a header map.
func ParseHeaders(raw []string) (http.Header, error) {
	h := http.Header{}
	for _, line := range raw {
		k, v, ok := strings.Cut(line, ":")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("header %q must look like \"Key: Value\"", line)
		}
		h.Add(k, strings.TrimSpace(v))
	}
	return h, nil
}

// LoadBodies reads request bodies. body is a literal or @path for one body;
// bodiesFile is a JSON Lines file with one body per non-blank line.
func LoadBodies(body, bodiesFile string) ([][]byte, error) {
	if body != "" && bodiesFile != "" {
		return nil, errors.New("use -body or -bodies, not both")
	}
	if body != "" {
		if path, ok := strings.CutPrefix(body, "@"); ok {
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			return [][]byte{bytes.TrimSpace(data)}, nil
		}
		return [][]byte{[]byte(body)}, nil
	}
	if bodiesFile == "" {
		return nil, nil
	}
	f, err := os.Open(bodiesFile)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out [][]byte
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		out = append(out, append([]byte(nil), line...))
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s has no bodies", bodiesFile)
	}
	return out, nil
}

func round(d time.Duration) time.Duration {
	switch {
	case d >= time.Second:
		return d.Round(time.Millisecond)
	case d >= time.Millisecond:
		return d.Round(10 * time.Microsecond)
	default:
		return d.Round(time.Microsecond)
	}
}

func report(w io.Writer, r *load.Result) {
	fmt.Fprintf(w, "target       %s (%d workers)\n", r.TargetURL, r.Concurrent)
	fmt.Fprintf(w, "requests     %d in %v (%.1f req/s)\n", r.Requests, round(r.Elapsed), r.RPS)
	fmt.Fprintf(w, "ok (2xx)     %d   error rate %.4f\n", r.OK, r.ErrorRate)
	codes := make([]int, 0, len(r.Statuses))
	for c := range r.Statuses {
		codes = append(codes, c)
	}
	sort.Ints(codes)
	for _, c := range codes {
		fmt.Fprintf(w, "  status %d  %d\n", c, r.Statuses[c])
	}
	kinds := make([]string, 0, len(r.Errors))
	for k := range r.Errors {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		fmt.Fprintf(w, "  error %-8s %d\n", k, r.Errors[k])
	}
	l := r.Latency
	fmt.Fprintf(w, "latency      min %v  mean %v  max %v\n", round(l.Min), round(l.Mean), round(l.Max))
	fmt.Fprintf(w, "             p50 %v  p90 %v  p95 %v  p99 %v\n",
		round(l.P50), round(l.P90), round(l.P95), round(l.P99))
}

// run is main without os.Exit, so tests can call it.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("loadline", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		headers     headerFlag
		cfg         load.Config
		body        = fs.String("body", "", "request body, or @file to read it from a file")
		bodies      = fs.String("bodies", "", "JSON Lines file; one body per line, sent round-robin")
		asJSON      = fs.Bool("json", false, "print the result as JSON")
		showVersion = fs.Bool("version", false, "print the version and exit")
		maxErrors   = fs.Float64("max-error-rate", -1, "fail if the non-2xx and error share is above this (0 to 1)")
		th          Thresholds
	)
	fs.StringVar(&cfg.URL, "url", "", "target URL (required)")
	fs.StringVar(&cfg.Method, "method", "", "HTTP method (default GET, or POST when a body is set)")
	fs.Var(&headers, "H", `request header "Key: Value" (repeatable)`)
	fs.IntVar(&cfg.Concurrency, "c", 10, "concurrent workers")
	fs.IntVar(&cfg.Requests, "n", 0, "total requests (0 for no limit)")
	fs.DurationVar(&cfg.Duration, "d", 0, "run time, e.g. 30s (default 10s when -n is not set)")
	fs.Float64Var(&cfg.Rate, "rate", 0, "total requests per second (0 for as fast as possible)")
	fs.DurationVar(&cfg.Timeout, "timeout", 10*time.Second, "per-request timeout")
	fs.IntVar(&cfg.Warmup, "warmup", 0, "requests to send first and leave out of the results")
	fs.DurationVar(&th.MaxP95, "max-p95", 0, "fail if p95 latency is above this")
	fs.DurationVar(&th.MaxP99, "max-p99", 0, "fail if p99 latency is above this")
	fs.Float64Var(&th.MinRPS, "min-rps", 0, "fail if throughput is below this")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *showVersion {
		fmt.Fprintln(stdout, "loadline", version)
		return exitOK
	}
	if cfg.URL == "" {
		fmt.Fprintln(stderr, "error: -url is required")
		return exitUsage
	}
	if *maxErrors > 1 {
		fmt.Fprintln(stderr, "error: -max-error-rate must be between 0 and 1")
		return exitUsage
	}
	th.MaxErrorRate, th.checkErrors = *maxErrors, *maxErrors >= 0
	if cfg.Requests == 0 && cfg.Duration == 0 {
		cfg.Duration = 10 * time.Second
	}

	var err error
	if cfg.Bodies, err = LoadBodies(*body, *bodies); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return exitUsage
	}
	if cfg.Header, err = ParseHeaders(headers); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return exitUsage
	}
	if cfg.Method == "" {
		cfg.Method = http.MethodGet
		if len(cfg.Bodies) > 0 {
			cfg.Method = http.MethodPost
		}
	}
	if len(cfg.Bodies) > 0 && cfg.Header.Get("Content-Type") == "" {
		cfg.Header.Set("Content-Type", "application/json")
	}

	result, err := load.Run(ctx, cfg)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return exitUsage
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(result)
	} else {
		report(stdout, result)
	}
	if breaches := th.Check(result); len(breaches) > 0 {
		for _, b := range breaches {
			fmt.Fprintln(stderr, "FAIL:", b)
		}
		return exitBreach
	}
	return exitOK
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}
