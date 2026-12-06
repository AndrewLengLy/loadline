// Package load sends HTTP requests with a fixed number of workers and records
// how each one went.
package load

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"syscall"
	"time"
)

// Config describes one run. Requests and Duration can both be set; the run
// stops at whichever limit comes first. At least one of them must be set.
type Config struct {
	URL         string
	Method      string
	Header      http.Header
	Bodies      [][]byte // sent round-robin; empty means no body
	Concurrency int
	Requests    int           // 0 means no request limit
	Duration    time.Duration // 0 means no time limit
	Rate        float64       // total requests per second; 0 means as fast as possible
	Timeout     time.Duration
	Warmup      int // requests sent first and left out of the results
}

// Validate reports the first problem with a config.
func (c Config) Validate() error {
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("url must be an absolute http or https URL, got %q", c.URL)
	}
	switch {
	case c.Concurrency < 1:
		return errors.New("concurrency must be at least 1")
	case c.Requests < 0:
		return errors.New("requests cannot be negative")
	case c.Duration < 0:
		return errors.New("duration cannot be negative")
	case c.Requests == 0 && c.Duration == 0:
		return errors.New("set a request count, a duration, or both")
	case c.Rate < 0:
		return errors.New("rate cannot be negative")
	case c.Timeout <= 0:
		return errors.New("timeout must be positive")
	case c.Warmup < 0:
		return errors.New("warmup cannot be negative")
	}
	return nil
}

// Run executes the config and returns a summary. Cancelling ctx stops the run
// early and still returns the samples collected so far.
func Run(ctx context.Context, cfg Config) (*Result, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	client := &http.Client{
		Timeout: cfg.Timeout,
		Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			MaxIdleConns:        cfg.Concurrency,
			MaxIdleConnsPerHost: cfg.Concurrency,
			IdleConnTimeout:     30 * time.Second,
		},
	}
	defer client.CloseIdleConnections()

	if cfg.Warmup > 0 {
		warm := cfg
		warm.Requests, warm.Duration, warm.Rate = cfg.Warmup, 0, 0
		run(ctx, client, warm)
	}

	start := time.Now()
	samples := run(ctx, client, cfg)
	result := Summarize(samples, time.Since(start))
	result.TargetURL = cfg.URL
	result.Concurrent = cfg.Concurrency
	return result, nil
}

func run(parent context.Context, client *http.Client, cfg Config) []Sample {
	ctx := parent
	if cfg.Duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(parent, cfg.Duration)
		defer cancel()
	}

	tickets := make(chan int)
	go produce(ctx, cfg, tickets)

	var (
		mu      sync.Mutex
		samples = make([]Sample, 0, max(cfg.Requests, 1024))
		wg      sync.WaitGroup
	)
	for range cfg.Concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := make([]Sample, 0, 256)
			for n := range tickets {
				if s, keep := send(ctx, client, cfg, n); keep {
					local = append(local, s)
				}
			}
			mu.Lock()
			samples = append(samples, local...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return samples
}

// produce hands out ticket numbers until the request limit, the deadline, or
// cancellation. With a rate set it paces tickets on a ticker; without one,
// the unbuffered channel makes it go exactly as fast as workers free up.
func produce(ctx context.Context, cfg Config, tickets chan<- int) {
	defer close(tickets)
	var tick <-chan time.Time
	if cfg.Rate > 0 {
		interval := time.Duration(float64(time.Second) / cfg.Rate)
		if interval <= 0 {
			interval = time.Nanosecond
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		tick = ticker.C
	}
	for n := 0; cfg.Requests == 0 || n < cfg.Requests; n++ {
		if tick != nil {
			select {
			case <-ctx.Done():
				return
			case <-tick:
			}
		}
		select {
		case <-ctx.Done():
			return
		case tickets <- n:
		}
	}
}

// send makes one request. keep is false when the run's own deadline cut the
// request off, since that is not the server's fault and should not count.
func send(ctx context.Context, client *http.Client, cfg Config, n int) (s Sample, keep bool) {
	var body io.Reader
	if len(cfg.Bodies) > 0 {
		body = bytes.NewReader(cfg.Bodies[n%len(cfg.Bodies)])
	}
	req, err := http.NewRequestWithContext(ctx, cfg.Method, cfg.URL, body)
	if err != nil {
		return Sample{ErrKind: "other"}, true
	}
	for k, vs := range cfg.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Sample{}, false
		}
		return Sample{Latency: time.Since(start), ErrKind: classify(err)}, true
	}
	read, _ := io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return Sample{Latency: time.Since(start), Status: resp.StatusCode, Bytes: read}, true
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func classify(err error) string {
	switch {
	case isTimeout(err):
		return "timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	default:
		return "other"
	}
}
