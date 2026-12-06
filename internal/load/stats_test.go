package load

import (
	"testing"
	"time"
)

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func TestPercentileNearestRank(t *testing.T) {
	sorted := []time.Duration{ms(1), ms(2), ms(3), ms(4), ms(5), ms(6), ms(7), ms(8), ms(9), ms(10)}
	cases := map[float64]time.Duration{
		0: ms(1), 10: ms(1), 11: ms(2), 50: ms(5), 90: ms(9), 95: ms(10), 99: ms(10), 100: ms(10),
	}
	for p, want := range cases {
		if got := Percentile(sorted, p); got != want {
			t.Errorf("p%v = %v, want %v", p, got, want)
		}
	}
}

func TestPercentileEdges(t *testing.T) {
	if got := Percentile(nil, 50); got != 0 {
		t.Errorf("empty = %v, want 0", got)
	}
	if got := Percentile([]time.Duration{ms(7)}, 99); got != ms(7) {
		t.Errorf("single = %v, want 7ms", got)
	}
	if got := Percentile([]time.Duration{ms(1), ms(2)}, 150); got != ms(2) {
		t.Errorf("p150 = %v, want clamp to max", got)
	}
}

func TestSummarize(t *testing.T) {
	samples := []Sample{
		{Latency: ms(10), Status: 200, Bytes: 5},
		{Latency: ms(30), Status: 200, Bytes: 5},
		{Latency: ms(20), Status: 503, Bytes: 2},
		{Latency: ms(1000), ErrKind: "timeout"},
	}
	r := Summarize(samples, 2*time.Second)
	if r.Requests != 4 || r.OK != 2 || r.Responded != 3 {
		t.Fatalf("counts = %d/%d/%d, want 4/2/3", r.Requests, r.OK, r.Responded)
	}
	if r.Statuses[200] != 2 || r.Statuses[503] != 1 || r.Errors["timeout"] != 1 {
		t.Fatalf("breakdown = %v %v", r.Statuses, r.Errors)
	}
	if r.ErrorRate != 0.5 {
		t.Errorf("error rate = %v, want 0.5", r.ErrorRate)
	}
	if r.RPS != 2 {
		t.Errorf("rps = %v, want 2", r.RPS)
	}
	if r.BytesRead != 12 {
		t.Errorf("bytes = %v, want 12", r.BytesRead)
	}
	// The timeout has no response, so it is left out of latency.
	if r.Latency.Max != ms(30) || r.Latency.Min != ms(10) || r.Latency.Mean != ms(20) {
		t.Errorf("latency = %+v", r.Latency)
	}
}

func TestSummarizeEmpty(t *testing.T) {
	r := Summarize(nil, 0)
	if r.Requests != 0 || r.ErrorRate != 0 || r.RPS != 0 || r.Latency.P99 != 0 {
		t.Errorf("empty summary = %+v", r)
	}
}
