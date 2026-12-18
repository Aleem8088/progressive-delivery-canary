// Package loadgen drives steady traffic at the demo service and summarises
// what came back: status codes and which version answered.
//
// It runs inside the cluster during a rollout so the canary pods receive real
// requests (and therefore real metrics) for the analysis to judge. The probe
// mode is used by the end-to-end test to check which version is serving.
package loadgen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// maxBody bounds how much of a response is read, so a misbehaving target
// cannot make the generator allocate without limit.
const maxBody = 64 << 10

// Result is the outcome of a single request.
type Result struct {
	Code    int
	Version string
	Latency time.Duration
	Err     error
}

// Summary aggregates results. Map keys are strings so it marshals cleanly.
type Summary struct {
	Total           int            `json:"total"`
	TransportErrors int            `json:"transport_errors"`
	Dropped         int            `json:"dropped"`
	Codes           map[string]int `json:"codes"`
	Versions        map[string]int `json:"versions"`
}

// SuccessRatio is the share of completed requests that were not 5xx.
// It returns 0 when nothing completed.
func (s Summary) SuccessRatio() float64 {
	completed := s.Total - s.TransportErrors
	if completed <= 0 {
		return 0
	}
	bad := 0
	for code, n := range s.Codes {
		if strings.HasPrefix(code, "5") {
			bad += n
		}
	}
	return float64(completed-bad) / float64(completed)
}

// Stats is a concurrency-safe accumulator of Results.
type Stats struct {
	mu sync.Mutex
	s  Summary
}

// NewStats returns an empty accumulator.
func NewStats() *Stats {
	return &Stats{s: emptySummary()}
}

func emptySummary() Summary {
	return Summary{Codes: map[string]int{}, Versions: map[string]int{}}
}

// Record adds one result.
func (st *Stats) Record(r Result) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.s.Total++
	if r.Err != nil {
		st.s.TransportErrors++
		return
	}
	st.s.Codes[strconv.Itoa(r.Code)]++
	v := r.Version
	if v == "" {
		v = "unknown"
	}
	st.s.Versions[v]++
}

// RecordDropped counts a tick that was skipped because every worker was busy.
func (st *Stats) RecordDropped() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.s.Dropped++
}

// Snapshot returns a copy of the current totals.
func (st *Stats) Snapshot() Summary {
	st.mu.Lock()
	defer st.mu.Unlock()
	return clone(st.s)
}

// Reset returns the current totals and starts a new window.
func (st *Stats) Reset() Summary {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := st.s
	st.s = emptySummary()
	return out
}

func clone(s Summary) Summary {
	s.Codes = maps.Clone(s.Codes)
	s.Versions = maps.Clone(s.Versions)
	return s
}

func merge(dst *Summary, src Summary) {
	dst.Total += src.Total
	dst.TransportErrors += src.TransportErrors
	dst.Dropped += src.Dropped
	for k, v := range src.Codes {
		dst.Codes[k] += v
	}
	for k, v := range src.Versions {
		dst.Versions[k] += v
	}
}

// Client sends requests to one URL.
type Client struct {
	HTTP *http.Client
	URL  string
}

// Do sends a single GET and extracts the "version" field from the JSON body.
func (c *Client) Do(ctx context.Context) Result {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL, nil)
	if err != nil {
		return Result{Err: err}
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return Result{Err: err, Latency: time.Since(start)}
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	res := Result{Code: resp.StatusCode, Latency: time.Since(start)}
	if err != nil {
		res.Err = err
		return res
	}
	var payload struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(body, &payload) == nil {
		res.Version = payload.Version
	}
	return res
}

// Probe sends n sequential requests and returns what it saw.
func Probe(ctx context.Context, c *Client, n int) Summary {
	st := NewStats()
	for range n {
		if ctx.Err() != nil {
			break
		}
		st.Record(c.Do(ctx))
	}
	return st.Snapshot()
}

// ExpectOnlyVersion returns an error unless every request completed and was
// answered by version want.
func ExpectOnlyVersion(s Summary, want string) error {
	if s.Total == 0 {
		return errors.New("no requests were sent")
	}
	if s.TransportErrors > 0 {
		return fmt.Errorf("%d of %d requests failed at the transport level", s.TransportErrors, s.Total)
	}
	var others []string
	for _, v := range slices.Sorted(maps.Keys(s.Versions)) {
		if v != want {
			others = append(others, fmt.Sprintf("%s=%d", v, s.Versions[v]))
		}
	}
	if len(others) > 0 {
		return fmt.Errorf("expected only version %s, also saw %s", want, strings.Join(others, ", "))
	}
	return nil
}

// RunConfig controls a sustained load run.
type RunConfig struct {
	// RPS is the target request rate.
	RPS float64
	// Concurrency is the number of in-flight requests allowed. When all
	// workers are busy a tick is dropped rather than queued, so a slow
	// target does not cause an unbounded backlog (open-loop with a cap).
	Concurrency int
	// ReportEvery is how often the window summary is passed to Report.
	ReportEvery time.Duration
	// Report receives each window summary. It may be nil.
	Report func(Summary)
}

// Validate checks the run settings.
func (rc RunConfig) Validate() error {
	var errs []error
	if rc.RPS <= 0 {
		errs = append(errs, errors.New("rps must be positive"))
	}
	if rc.Concurrency <= 0 {
		errs = append(errs, errors.New("concurrency must be positive"))
	}
	if rc.ReportEvery <= 0 {
		errs = append(errs, errors.New("report interval must be positive"))
	}
	return errors.Join(errs...)
}

// Run generates load until ctx is cancelled and returns the cumulative totals.
func Run(ctx context.Context, c *Client, rc RunConfig) (Summary, error) {
	if err := rc.Validate(); err != nil {
		return Summary{}, err
	}

	window := NewStats()
	// Unbuffered on purpose: a send only succeeds when a worker is idle.
	jobs := make(chan struct{})
	var wg sync.WaitGroup
	for range rc.Concurrency {
		wg.Go(func() {
			for range jobs {
				window.Record(c.Do(ctx))
			}
		})
	}

	interval := time.Duration(float64(time.Second) / rc.RPS)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	report := time.NewTicker(rc.ReportEvery)
	defer report.Stop()

	total := emptySummary()
	flush := func() {
		w := window.Reset()
		merge(&total, w)
		if rc.Report != nil {
			rc.Report(w)
		}
	}

loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-tick.C:
			select {
			case jobs <- struct{}{}:
			default:
				window.RecordDropped()
			}
		case <-report.C:
			flush()
		}
	}

	close(jobs)
	wg.Wait()
	merge(&total, window.Reset())
	return total, nil
}
