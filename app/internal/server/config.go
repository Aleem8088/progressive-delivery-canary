// Package server implements the demo HTTP service that the canary rollout ships.
//
// The service is deliberately small. What matters is that it exposes honest
// RED metrics (rate, errors, duration) and that a "bad build" can be simulated
// through environment variables, so the rollout analysis has something real to
// judge.
package server

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Environment variable names read by ConfigFromEnv.
const (
	EnvListenAddr     = "LISTEN_ADDR"
	EnvVersion        = "APP_VERSION"
	EnvErrorRate      = "ERROR_RATE"
	EnvExtraLatencyMS = "EXTRA_LATENCY_MS"
	EnvDrainDelay     = "DRAIN_DELAY"
)

const (
	defaultListenAddr = ":8080"
	defaultDrainDelay = 5 * time.Second
	// maxExtraLatency caps injected latency so a typo cannot hang requests
	// for longer than the server write timeout.
	maxExtraLatency = 10 * time.Second
)

// Config holds runtime settings for the service.
type Config struct {
	// Addr is the TCP address the HTTP server listens on, e.g. ":8080".
	Addr string
	// Version is reported in responses and in the app_build_info metric.
	Version string
	// ErrorRate is the probability (0..1) that a request to / returns 500.
	ErrorRate float64
	// ExtraLatency is added to every request to / before responding.
	ExtraLatency time.Duration
	// DrainDelay is how long the server keeps serving after SIGTERM while
	// reporting not-ready, so endpoints can be updated before it stops.
	DrainDelay time.Duration
}

// ConfigFromEnv builds a Config from environment variables. getenv is usually
// os.Getenv; it is a parameter so tests do not have to mutate the process
// environment. defaultVersion is used when APP_VERSION is unset.
func ConfigFromEnv(getenv func(string) string, defaultVersion string) (Config, error) {
	cfg := Config{
		Addr:       defaultListenAddr,
		Version:    defaultVersion,
		DrainDelay: defaultDrainDelay,
	}
	var errs []error

	if v := strings.TrimSpace(getenv(EnvListenAddr)); v != "" {
		cfg.Addr = v
	}
	if v := strings.TrimSpace(getenv(EnvVersion)); v != "" {
		cfg.Version = v
	}
	if cfg.Version == "" {
		errs = append(errs, fmt.Errorf("%s must not be empty", EnvVersion))
	}

	if v := strings.TrimSpace(getenv(EnvErrorRate)); v != "" {
		rate, err := strconv.ParseFloat(v, 64)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %q is not a number", EnvErrorRate, v))
		case math.IsNaN(rate) || rate < 0 || rate > 1:
			errs = append(errs, fmt.Errorf("%s: %v is outside [0, 1]", EnvErrorRate, rate))
		default:
			cfg.ErrorRate = rate
		}
	}

	if v := strings.TrimSpace(getenv(EnvExtraLatencyMS)); v != "" {
		ms, err := strconv.Atoi(v)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %q is not an integer", EnvExtraLatencyMS, v))
		case ms < 0:
			errs = append(errs, fmt.Errorf("%s: %d must not be negative", EnvExtraLatencyMS, ms))
		case time.Duration(ms)*time.Millisecond > maxExtraLatency:
			errs = append(errs, fmt.Errorf("%s: %d exceeds the %s cap", EnvExtraLatencyMS, ms, maxExtraLatency))
		default:
			cfg.ExtraLatency = time.Duration(ms) * time.Millisecond
		}
	}

	if v := strings.TrimSpace(getenv(EnvDrainDelay)); v != "" {
		d, err := time.ParseDuration(v)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %q is not a duration", EnvDrainDelay, v))
		case d < 0:
			errs = append(errs, fmt.Errorf("%s: %s must not be negative", EnvDrainDelay, d))
		default:
			cfg.DrainDelay = d
		}
	}

	if err := errors.Join(errs...); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// HealthcheckURL turns a listen address such as ":8080" or "0.0.0.0:8080"
// into a URL that reaches the local liveness endpoint.
func HealthcheckURL(addr string) string {
	host, port := "127.0.0.1", addr
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		port = addr[i+1:]
		if h := addr[:i]; h != "" && h != "0.0.0.0" && h != "[::]" {
			host = h
		}
	}
	return "http://" + host + ":" + port + "/healthz"
}
