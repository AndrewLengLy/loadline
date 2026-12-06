package load

import (
	"math"
	"sort"
	"time"
)

// Sample is the outcome of one request.
type Sample struct {
	Latency time.Duration
	Status  int    // 0 when no response came back
	ErrKind string // "", "timeout", "refused", "other"
	Bytes   int64
}

// Latency summarizes response times for requests that got a response.
type Latency struct {
	Min  time.Duration `json:"min"`
	Mean time.Duration `json:"mean"`
	P50  time.Duration `json:"p50"`
	P90  time.Duration `json:"p90"`
	P95  time.Duration `json:"p95"`
	P99  time.Duration `json:"p99"`
	Max  time.Duration `json:"max"`
}

// Result is what a run produced.
type Result struct {
	Requests   int            `json:"requests"`
	OK         int            `json:"ok"`
	Statuses   map[int]int    `json:"statuses"`
	Errors     map[string]int `json:"errors"`
	Elapsed    time.Duration  `json:"elapsed"`
	RPS        float64        `json:"rps"`
	ErrorRate  float64        `json:"error_rate"`
	BytesRead  int64          `json:"bytes_read"`
	Latency    Latency        `json:"latency"`
	Responded  int            `json:"responded"`
	TargetURL  string         `json:"url"`
	Concurrent int            `json:"concurrency"`
}

// Percentile returns the nearest-rank percentile of sorted durations.
// p is in (0, 100]. An empty slice returns 0.
func Percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}

// Summarize turns raw samples into a Result.
func Summarize(samples []Sample, elapsed time.Duration) *Result {
	r := &Result{
		Requests: len(samples),
		Statuses: map[int]int{},
		Errors:   map[string]int{},
		Elapsed:  elapsed,
	}
	latencies := make([]time.Duration, 0, len(samples))
	var total time.Duration
	for _, s := range samples {
		r.BytesRead += s.Bytes
		if s.ErrKind != "" {
			r.Errors[s.ErrKind]++
			continue
		}
		r.Statuses[s.Status]++
		if s.Status >= 200 && s.Status < 300 {
			r.OK++
		}
		latencies = append(latencies, s.Latency)
		total += s.Latency
	}
	r.Responded = len(latencies)
	if r.Requests > 0 {
		r.ErrorRate = float64(r.Requests-r.OK) / float64(r.Requests)
	}
	if elapsed > 0 {
		r.RPS = float64(r.Requests) / elapsed.Seconds()
	}
	if len(latencies) > 0 {
		sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
		r.Latency = Latency{
			Min:  latencies[0],
			Mean: total / time.Duration(len(latencies)),
			P50:  Percentile(latencies, 50),
			P90:  Percentile(latencies, 90),
			P95:  Percentile(latencies, 95),
			P99:  Percentile(latencies, 99),
			Max:  latencies[len(latencies)-1],
		}
	}
	return r
}
