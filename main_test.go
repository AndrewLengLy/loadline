package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AndrewLengLy/loadline/internal/load"
)

func TestParseHeaders(t *testing.T) {
	h, err := ParseHeaders([]string{"Authorization: Bearer x:y", "X-A:1", "X-A: 2"})
	if err != nil {
		t.Fatal(err)
	}
	if h.Get("Authorization") != "Bearer x:y" || len(h.Values("X-A")) != 2 {
		t.Errorf("headers = %v", h)
	}
	for _, bad := range []string{"NoColon", ": value"} {
		if _, err := ParseHeaders([]string{bad}); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
}

func TestLoadBodies(t *testing.T) {
	dir := t.TempDir()
	one := filepath.Join(dir, "one.json")
	os.WriteFile(one, []byte("  {\"a\":1}\n"), 0o600)
	lines := filepath.Join(dir, "many.jsonl")
	os.WriteFile(lines, []byte("{\"a\":1}\n\n{\"a\":2}\n"), 0o600)
	empty := filepath.Join(dir, "empty.jsonl")
	os.WriteFile(empty, []byte("\n\n"), 0o600)

	if b, _ := LoadBodies("", ""); b != nil {
		t.Errorf("no body = %q, want nil", b)
	}
	if b, _ := LoadBodies("raw", ""); string(b[0]) != "raw" {
		t.Errorf("literal = %q", b)
	}
	if b, _ := LoadBodies("@"+one, ""); string(b[0]) != `{"a":1}` {
		t.Errorf("file = %q", b)
	}
	if b, _ := LoadBodies("", lines); len(b) != 2 || string(b[1]) != `{"a":2}` {
		t.Errorf("jsonl = %q", b)
	}
	if _, err := LoadBodies("x", lines); err == nil {
		t.Error("both flags: expected an error")
	}
	if _, err := LoadBodies("@"+filepath.Join(dir, "missing"), ""); err == nil {
		t.Error("missing file: expected an error")
	}
	if _, err := LoadBodies("", empty); err == nil {
		t.Error("empty jsonl: expected an error")
	}
}

func TestThresholds(t *testing.T) {
	r := &load.Result{Requests: 10, RPS: 50, ErrorRate: 0.1, Latency: load.Latency{P95: 300 * time.Millisecond, P99: time.Second}}
	none := Thresholds{}
	if got := none.Check(r); len(got) != 0 {
		t.Errorf("no thresholds failed: %v", got)
	}
	all := Thresholds{MaxP95: 250 * time.Millisecond, MaxP99: 500 * time.Millisecond, MaxErrorRate: 0.01, checkErrors: true, MinRPS: 100}
	if got := all.Check(r); len(got) != 4 {
		t.Errorf("breaches = %v, want 4", got)
	}
	zeroErrors := Thresholds{MaxErrorRate: 0, checkErrors: true}
	if got := zeroErrors.Check(&load.Result{Requests: 5}); len(got) != 0 {
		t.Errorf("-max-error-rate 0 with no errors failed: %v", got)
	}
	if got := none.Check(&load.Result{}); len(got) != 1 {
		t.Errorf("empty run should fail: %v", got)
	}
}

func server(status int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		w.WriteHeader(status)
	}))
}

func TestRunPassesAndPrintsReport(t *testing.T) {
	srv := server(200)
	defer srv.Close()
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"-url", srv.URL, "-n", "20", "-c", "2", "-body", `{"x":1}`, "-max-error-rate", "0"}, &out, &errOut)
	if code != exitOK {
		t.Fatalf("exit %d, stderr %s", code, errOut.String())
	}
	for _, want := range []string{"requests     20", "status 200  20", "p95"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report missing %q:\n%s", want, out.String())
		}
	}
}

func TestRunFailsOnBreach(t *testing.T) {
	srv := server(500)
	defer srv.Close()
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"-url", srv.URL, "-n", "5", "-max-error-rate", "0.1"}, &out, &errOut)
	if code != exitBreach {
		t.Fatalf("exit %d, want %d", code, exitBreach)
	}
	if !strings.Contains(errOut.String(), "FAIL: error rate 1.0000") {
		t.Errorf("stderr = %s", errOut.String())
	}
}

func TestRunJSON(t *testing.T) {
	srv := server(204)
	defer srv.Close()
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"-url", srv.URL, "-n", "3", "-json"}, &out, &errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var r load.Result
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out.String())
	}
	if r.Requests != 3 || r.Statuses[204] != 3 {
		t.Errorf("result = %+v", r)
	}
}

func TestRunUsageErrors(t *testing.T) {
	cases := [][]string{
		{},
		{"-url", "http://x", "-max-error-rate", "2"},
		{"-url", "http://x", "-H", "bad"},
		{"-url", "http://x", "-body", "a", "-bodies", "b"},
		{"-url", "not a url", "-n", "1"},
		{"-unknown-flag"},
	}
	for _, args := range cases {
		var out, errOut bytes.Buffer
		if code := run(context.Background(), args, &out, &errOut); code != exitUsage {
			t.Errorf("%v: exit %d, want %d", args, code, exitUsage)
		}
	}
}

func TestVersion(t *testing.T) {
	var out bytes.Buffer
	if code := run(context.Background(), []string{"-version"}, &out, &out); code != exitOK || !strings.HasPrefix(out.String(), "loadline ") {
		t.Errorf("exit %d, output %q", code, out.String())
	}
}
