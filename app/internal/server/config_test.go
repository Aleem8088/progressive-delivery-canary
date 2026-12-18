package server

import (
	"strings"
	"testing"
	"time"
)

func envFrom(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestConfigFromEnvDefaults(t *testing.T) {
	cfg, err := ConfigFromEnv(envFrom(nil), "1.2.3")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := Config{Addr: ":8080", Version: "1.2.3", DrainDelay: 5 * time.Second}
	if cfg != want {
		t.Fatalf("got %+v, want %+v", cfg, want)
	}
}

func TestConfigFromEnvOverrides(t *testing.T) {
	cfg, err := ConfigFromEnv(envFrom(map[string]string{
		EnvListenAddr:     "127.0.0.1:9000",
		EnvVersion:        "3.0.0",
		EnvErrorRate:      "0.25",
		EnvExtraLatencyMS: "400",
		EnvDrainDelay:     "0s",
	}), "dev")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := Config{
		Addr:         "127.0.0.1:9000",
		Version:      "3.0.0",
		ErrorRate:    0.25,
		ExtraLatency: 400 * time.Millisecond,
		DrainDelay:   0,
	}
	if cfg != want {
		t.Fatalf("got %+v, want %+v", cfg, want)
	}
}

func TestConfigFromEnvRejectsBadValues(t *testing.T) {
	cases := map[string]struct {
		env     map[string]string
		version string
		wantErr string
	}{
		"error rate not a number": {map[string]string{EnvErrorRate: "lots"}, "1", "is not a number"},
		"error rate above one":    {map[string]string{EnvErrorRate: "1.5"}, "1", "outside [0, 1]"},
		"error rate negative":     {map[string]string{EnvErrorRate: "-0.1"}, "1", "outside [0, 1]"},
		"error rate NaN":          {map[string]string{EnvErrorRate: "NaN"}, "1", "outside [0, 1]"},
		"latency not an integer":  {map[string]string{EnvExtraLatencyMS: "1s"}, "1", "is not an integer"},
		"latency negative":        {map[string]string{EnvExtraLatencyMS: "-5"}, "1", "must not be negative"},
		"latency above cap":       {map[string]string{EnvExtraLatencyMS: "60000"}, "1", "exceeds"},
		"drain delay invalid":     {map[string]string{EnvDrainDelay: "soon"}, "1", "is not a duration"},
		"drain delay negative":    {map[string]string{EnvDrainDelay: "-1s"}, "1", "must not be negative"},
		"empty version":           {nil, "", "must not be empty"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ConfigFromEnv(envFrom(tc.env), tc.version)
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not mention %q", err, tc.wantErr)
			}
		})
	}
}

func TestConfigFromEnvReportsAllErrors(t *testing.T) {
	_, err := ConfigFromEnv(envFrom(map[string]string{
		EnvErrorRate:      "2",
		EnvExtraLatencyMS: "x",
	}), "1")
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{EnvErrorRate, EnvExtraLatencyMS} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %s", err, want)
		}
	}
}

func TestHealthcheckURL(t *testing.T) {
	cases := map[string]string{
		":8080":          "http://127.0.0.1:8080/healthz",
		"0.0.0.0:9090":   "http://127.0.0.1:9090/healthz",
		"[::]:8080":      "http://127.0.0.1:8080/healthz",
		"10.0.0.5:8080":  "http://10.0.0.5:8080/healthz",
		"localhost:8081": "http://localhost:8081/healthz",
	}
	for in, want := range cases {
		if got := HealthcheckURL(in); got != want {
			t.Errorf("HealthcheckURL(%q) = %q, want %q", in, got, want)
		}
	}
}
