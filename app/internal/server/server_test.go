package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func newTestServer(t *testing.T, cfg Config, opts ...Option) *Server {
	t.Helper()
	if cfg.Version == "" {
		cfg.Version = "test"
	}
	return New(cfg, opts...)
}

func do(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) Response {
	t.Helper()
	var body Response
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %q: %v", rec.Body.String(), err)
	}
	return body
}

func TestRootReturnsVersion(t *testing.T) {
	s := newTestServer(t, Config{Version: "2.0.0"})
	rec := do(t, s.Handler(), http.MethodGet, "/")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("content-type = %q", ct)
	}
	body := decode(t, rec)
	if body.Version != "2.0.0" || body.Error != "" || body.Hostname == "" {
		t.Errorf("unexpected body %+v", body)
	}
}

func TestErrorInjection(t *testing.T) {
	// The fake random source returns these values in order. With an error
	// rate of 0.3, draws below 0.3 fail and the rest succeed.
	draws := []float64{0.1, 0.5, 0.29, 0.3, 0.99}
	i := 0
	random := func() float64 { v := draws[i]; i++; return v }

	s := newTestServer(t, Config{Version: "3.0.0", ErrorRate: 0.3}, WithRandom(random))
	h := s.Handler()

	var got []int
	for range draws {
		got = append(got, do(t, h, http.MethodGet, "/").Code)
	}
	want := []int{500, 200, 500, 200, 200}
	for k := range want {
		if got[k] != want[k] {
			t.Fatalf("codes = %v, want %v", got, want)
		}
	}

	if v := testutil.ToFloat64(s.requests.WithLabelValues("root", "get", "500")); v != 2 {
		t.Errorf("500 counter = %v, want 2", v)
	}
	if v := testutil.ToFloat64(s.requests.WithLabelValues("root", "get", "200")); v != 3 {
		t.Errorf("200 counter = %v, want 3", v)
	}
}

func TestErrorBodyCarriesVersion(t *testing.T) {
	s := newTestServer(t, Config{Version: "3.0.0", ErrorRate: 1}, WithRandom(func() float64 { return 0 }))
	rec := do(t, s.Handler(), http.MethodGet, "/")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	body := decode(t, rec)
	if body.Version != "3.0.0" || body.Error != "injected failure" {
		t.Errorf("unexpected body %+v", body)
	}
}

func TestZeroErrorRateNeverConsultsRandom(t *testing.T) {
	s := newTestServer(t, Config{}, WithRandom(func() float64 {
		t.Fatal("random source should not be used when ERROR_RATE is 0")
		return 0
	}))
	if code := do(t, s.Handler(), http.MethodGet, "/").Code; code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
}

func TestLatencyInjectionUsesConfiguredDelay(t *testing.T) {
	var slept time.Duration
	s := newTestServer(t, Config{ExtraLatency: 400 * time.Millisecond},
		WithSleep(func(_ context.Context, d time.Duration) error { slept = d; return nil }))

	if code := do(t, s.Handler(), http.MethodGet, "/").Code; code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if slept != 400*time.Millisecond {
		t.Fatalf("slept %s, want 400ms", slept)
	}
}

func TestLatencyIsObservedInHistogram(t *testing.T) {
	s := newTestServer(t, Config{ExtraLatency: 30 * time.Millisecond})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	families, err := s.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != "http_request_duration_seconds" {
			continue
		}
		h := f.GetMetric()[0].GetHistogram()
		if h.GetSampleCount() != 1 {
			t.Fatalf("sample count = %d, want 1", h.GetSampleCount())
		}
		if h.GetSampleSum() < 0.030 {
			t.Fatalf("observed %.4fs, want at least 0.030s", h.GetSampleSum())
		}
		return
	}
	t.Fatal("http_request_duration_seconds not found")
}

func TestClientCancelDuringLatencyIsNotCountedAsSuccess(t *testing.T) {
	s := newTestServer(t, Config{ExtraLatency: time.Second},
		WithSleep(func(context.Context, time.Duration) error { return context.Canceled }))
	rec := do(t, s.Handler(), http.MethodGet, "/")
	if rec.Code != statusClientClosedRequest {
		t.Fatalf("status = %d, want %d", rec.Code, statusClientClosedRequest)
	}
	if v := testutil.ToFloat64(s.requests.WithLabelValues("root", "get", "499")); v != 1 {
		t.Errorf("499 counter = %v, want 1", v)
	}
}

func TestProbesAreNotInstrumented(t *testing.T) {
	s := newTestServer(t, Config{})
	s.SetReady(true)
	h := s.Handler()
	do(t, h, http.MethodGet, "/healthz")
	do(t, h, http.MethodGet, "/readyz")
	do(t, h, http.MethodGet, "/metrics")

	if n := testutil.CollectAndCount(s.requests); n != 0 {
		t.Fatalf("expected no request series, got %d", n)
	}
}

func TestReadiness(t *testing.T) {
	s := newTestServer(t, Config{})
	h := s.Handler()

	if code := do(t, h, http.MethodGet, "/readyz").Code; code != http.StatusServiceUnavailable {
		t.Fatalf("before SetReady: status = %d, want 503", code)
	}
	s.SetReady(true)
	if code := do(t, h, http.MethodGet, "/readyz").Code; code != http.StatusOK {
		t.Fatalf("after SetReady(true): status = %d, want 200", code)
	}
	s.SetReady(false)
	if code := do(t, h, http.MethodGet, "/readyz").Code; code != http.StatusServiceUnavailable {
		t.Fatalf("after SetReady(false): status = %d, want 503", code)
	}
	// Liveness must stay green while draining.
	if code := do(t, h, http.MethodGet, "/healthz").Code; code != http.StatusOK {
		t.Fatalf("healthz status = %d, want 200", code)
	}
}

func TestRouting(t *testing.T) {
	s := newTestServer(t, Config{})
	h := s.Handler()
	if code := do(t, h, http.MethodGet, "/nope").Code; code != http.StatusNotFound {
		t.Errorf("GET /nope = %d, want 404", code)
	}
	if code := do(t, h, http.MethodPost, "/").Code; code != http.StatusMethodNotAllowed {
		t.Errorf("POST / = %d, want 405", code)
	}
}

func TestMetricsEndpointExposesBuildInfo(t *testing.T) {
	s := newTestServer(t, Config{Version: "9.9.9"})
	h := s.Handler()
	do(t, h, http.MethodGet, "/")
	rec := do(t, h, http.MethodGet, "/metrics")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`app_build_info{goversion=`,
		`version="9.9.9"`,
		`http_requests_total{code="200",handler="root",method="get"} 1`,
		`http_request_duration_seconds_bucket{handler="root",method="get",le="0.25"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output missing %q", want)
		}
	}
}

func TestSleepContext(t *testing.T) {
	if err := sleepContext(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepContext(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
