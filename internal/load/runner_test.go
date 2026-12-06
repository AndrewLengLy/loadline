package load

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func base(url string) Config {
	return Config{URL: url, Method: http.MethodGet, Concurrency: 4, Timeout: 2 * time.Second}
}

func TestValidate(t *testing.T) {
	good := base("http://localhost:1")
	good.Requests = 1
	if err := good.Validate(); err != nil {
		t.Fatalf("good config: %v", err)
	}
	bad := []func(c *Config){
		func(c *Config) { c.URL = "localhost:8080" },
		func(c *Config) { c.URL = "ftp://x" },
		func(c *Config) { c.Concurrency = 0 },
		func(c *Config) { c.Requests = -1 },
		func(c *Config) { c.Duration = -time.Second },
		func(c *Config) { c.Requests, c.Duration = 0, 0 },
		func(c *Config) { c.Rate = -1 },
		func(c *Config) { c.Timeout = 0 },
		func(c *Config) { c.Warmup = -1 },
	}
	for i, mutate := range bad {
		c := good
		mutate(&c)
		if c.Validate() == nil {
			t.Errorf("case %d: expected an error", i)
		}
	}
	if _, err := Run(context.Background(), Config{}); err == nil {
		t.Error("Run accepted an empty config")
	}
}

func TestExactRequestCountAndWarmup(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.WriteString(w, "ok")
	}))
	defer srv.Close()

	cfg := base(srv.URL)
	cfg.Requests, cfg.Warmup = 100, 20
	r, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if r.Requests != 100 || r.OK != 100 {
		t.Errorf("result counted %d requests, %d ok; want 100", r.Requests, r.OK)
	}
	if hits.Load() != 120 {
		t.Errorf("server saw %d requests, want 120 including warmup", hits.Load())
	}
	if r.BytesRead != 200 {
		t.Errorf("bytes = %d, want 200", r.BytesRead)
	}
}

func TestConcurrencyIsCapped(t *testing.T) {
	var inFlight, peak atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := inFlight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		inFlight.Add(-1)
	}))
	defer srv.Close()

	cfg := base(srv.URL)
	cfg.Concurrency, cfg.Requests = 3, 60
	if _, err := Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if peak.Load() > 3 {
		t.Errorf("peak in-flight = %d, want at most 3", peak.Load())
	}
	if peak.Load() < 2 {
		t.Errorf("peak in-flight = %d, workers did not run in parallel", peak.Load())
	}
}

func TestDurationStopsTheRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	cfg := base(srv.URL)
	cfg.Duration = 300 * time.Millisecond
	start := time.Now()
	r, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("run took %v, want about 300ms", took)
	}
	if r.Requests == 0 || r.ErrorRate != 0 {
		t.Errorf("requests=%d error rate=%v; cut-off requests must not count as errors", r.Requests, r.ErrorRate)
	}
}

func TestRateLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	cfg := base(srv.URL)
	cfg.Rate, cfg.Duration, cfg.Concurrency = 100, time.Second, 8
	r, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if r.Requests < 80 || r.Requests > 110 {
		t.Errorf("sent %d requests at 100/s for 1s, want about 100", r.Requests)
	}
}

func TestBodiesRoundRobinAndHeaders(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]int{}
	var badHeader atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.Header.Get("X-Token") != "abc" {
			badHeader.Store(true)
		}
		mu.Lock()
		seen[string(b)]++
		mu.Unlock()
	}))
	defer srv.Close()

	cfg := base(srv.URL)
	cfg.Method, cfg.Requests = http.MethodPost, 30
	cfg.Bodies = [][]byte{[]byte("a"), []byte("b"), []byte("c")}
	cfg.Header = http.Header{"X-Token": {"abc"}}
	if _, err := Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if badHeader.Load() {
		t.Error("server saw a request without the method or header")
	}
	for _, b := range []string{"a", "b", "c"} {
		if seen[b] != 10 {
			t.Errorf("body %q sent %d times, want 10 (%v)", b, seen[b], seen)
		}
	}
}

func TestCountsNon2xx(t *testing.T) {
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1)%4 == 0 {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	cfg := base(srv.URL)
	cfg.Requests = 40
	r, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if r.Statuses[500] != 10 || r.Statuses[200] != 30 || r.ErrorRate != 0.25 {
		t.Errorf("statuses=%v error rate=%v", r.Statuses, r.ErrorRate)
	}
}

func TestClassifiesTimeouts(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	cfg := base(srv.URL)
	cfg.Requests, cfg.Timeout = 4, 50*time.Millisecond
	r, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if r.Errors["timeout"] != 4 || r.OK != 0 {
		t.Errorf("errors=%v ok=%d, want 4 timeouts", r.Errors, r.OK)
	}
}

func TestClassifiesRefusedConnections(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	cfg := base("http://" + addr)
	cfg.Requests = 3
	r, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if r.Errors["refused"] != 3 || r.ErrorRate != 1 {
		t.Errorf("errors=%v error rate=%v, want 3 refused", r.Errors, r.ErrorRate)
	}
}

func TestCancellingStopsEarly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(time.Millisecond)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	cfg := base(srv.URL)
	cfg.Duration = time.Hour
	start := time.Now()
	r, err := Run(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 2*time.Second {
		t.Error("run ignored cancellation")
	}
	if r.Requests == 0 {
		t.Error("no samples kept from before cancellation")
	}
}
