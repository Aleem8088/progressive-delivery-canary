package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// statusClientClosedRequest is the non-standard code nginx uses when the
// client goes away before a response is written. Recording it keeps those
// requests out of both the success and the 5xx buckets.
const statusClientClosedRequest = 499

// LatencyBuckets are the histogram buckets for request duration, in seconds.
// They are dense between 100ms and 500ms because that is where the p95 gate
// in the AnalysisTemplate sits; histogram_quantile interpolates linearly inside
// a bucket, so coarse buckets there would make the gate imprecise.
var LatencyBuckets = []float64{
	0.005, 0.01, 0.025, 0.05, 0.1, 0.15, 0.2, 0.25, 0.3, 0.4, 0.5, 0.75, 1, 2.5, 5,
}

// Response is the JSON body returned by GET /.
type Response struct {
	Message  string `json:"message,omitempty"`
	Error    string `json:"error,omitempty"`
	Version  string `json:"version"`
	Hostname string `json:"hostname"`
}

// Server is the demo service. Create it with New.
type Server struct {
	cfg      Config
	hostname string
	logger   *slog.Logger
	random   func() float64
	sleep    func(context.Context, time.Duration) error
	ready    atomic.Bool

	registry *prometheus.Registry
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

// Option customises a Server. Options exist mainly so tests can make the
// failure injection deterministic.
type Option func(*Server)

// WithLogger sets the structured logger.
func WithLogger(l *slog.Logger) Option { return func(s *Server) { s.logger = l } }

// WithRandom replaces the [0,1) random source used for failure injection.
func WithRandom(f func() float64) Option { return func(s *Server) { s.random = f } }

// WithSleep replaces the function used to inject latency.
func WithSleep(f func(context.Context, time.Duration) error) Option {
	return func(s *Server) { s.sleep = f }
}

// New builds a Server with its own Prometheus registry. The server starts
// not-ready; call SetReady(true) once the listener is up.
func New(cfg Config, opts ...Option) *Server {
	hostname, err := os.Hostname()
	if err != nil {
		hostname = "unknown"
	}
	s := &Server{
		cfg:      cfg,
		hostname: hostname,
		logger:   slog.New(slog.DiscardHandler),
		random:   rand.Float64,
		sleep:    sleepContext,
		registry: prometheus.NewRegistry(),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "http_requests_total",
			Help: "HTTP requests served, by handler, method and status code.",
		}, []string{"handler", "method", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "http_request_duration_seconds",
			Help:    "HTTP request latency, by handler and method.",
			Buckets: LatencyBuckets,
		}, []string{"handler", "method"}),
	}
	for _, o := range opts {
		o(s)
	}

	buildInfo := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "app_build_info",
		Help: "Always 1; labels carry the running version.",
	}, []string{"version", "goversion"})
	buildInfo.WithLabelValues(cfg.Version, runtime.Version()).Set(1)

	s.registry.MustRegister(
		s.requests,
		s.duration,
		buildInfo,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	return s
}

// Registry exposes the Prometheus registry, mainly for tests.
func (s *Server) Registry() *prometheus.Registry { return s.registry }

// SetReady flips the readiness endpoint.
func (s *Server) SetReady(ready bool) { s.ready.Store(ready) }

// Handler returns the HTTP routes. Only GET / is instrumented: probe and
// scrape traffic would otherwise dilute the success rate and latency that the
// rollout analysis reads.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /{$}", s.instrument("root", http.HandlerFunc(s.handleRoot)))
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /readyz", s.handleReadyz)
	mux.Handle("GET /metrics", promhttp.HandlerFor(s.registry, promhttp.HandlerOpts{
		Registry:          s.registry,
		EnableOpenMetrics: true,
	}))
	return mux
}

func (s *Server) instrument(handler string, next http.Handler) http.Handler {
	labels := prometheus.Labels{"handler": handler}
	return promhttp.InstrumentHandlerDuration(
		s.duration.MustCurryWith(labels),
		promhttp.InstrumentHandlerCounter(s.requests.MustCurryWith(labels), next),
	)
}

func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	if s.cfg.ExtraLatency > 0 {
		if err := s.sleep(r.Context(), s.cfg.ExtraLatency); err != nil {
			w.WriteHeader(statusClientClosedRequest)
			return
		}
	}

	if s.cfg.ErrorRate > 0 && s.random() < s.cfg.ErrorRate {
		s.logger.Warn("injected failure", "path", r.URL.Path, "version", s.cfg.Version)
		s.writeJSON(w, http.StatusInternalServerError, Response{
			Error:    "injected failure",
			Version:  s.cfg.Version,
			Hostname: s.hostname,
		})
		return
	}

	s.writeJSON(w, http.StatusOK, Response{
		Message:  "hello from canary-demo",
		Version:  s.cfg.Version,
		Hostname: s.hostname,
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

func (s *Server) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if !s.ready.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("not ready\n"))
		return
	}
	_, _ = w.Write([]byte("ready\n"))
}

func (s *Server) writeJSON(w http.ResponseWriter, code int, body Response) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		s.logger.Debug("write response", "err", err)
	}
}

// sleepContext waits for d or until ctx is cancelled, whichever is first.
func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
