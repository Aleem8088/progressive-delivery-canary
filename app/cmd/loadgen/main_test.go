package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Aleem8088/progressive-delivery-canary/app/internal/loadgen"
)

func TestUsageErrors(t *testing.T) {
	cases := map[string][]string{
		"no command":      nil,
		"unknown command": {"stress"},
		"run without url": {"run"},
		"probe bad n":     {"probe", "-url", "http://x", "-n", "0"},
		"bad flag":        {"probe", "-bogus"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if code := run(args, &out, &errOut); code != 2 {
				t.Fatalf("exit code = %d, want 2 (stderr: %s)", code, errOut.String())
			}
		})
	}
}

func TestProbeExpectVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"version":"2.0.0"}`))
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	if code := run([]string{"probe", "-url", srv.URL, "-n", "5", "-expect-version", "2.0.0"}, &out, &errOut); code != 0 {
		t.Fatalf("exit code = %d, stderr: %s", code, errOut.String())
	}
	var s loadgen.Summary
	if err := json.Unmarshal(out.Bytes(), &s); err != nil {
		t.Fatalf("stdout is not a JSON summary: %v (%q)", err, out.String())
	}
	if s.Versions["2.0.0"] != 5 {
		t.Fatalf("summary = %+v", s)
	}

	out.Reset()
	errOut.Reset()
	if code := run([]string{"probe", "-url", srv.URL, "-n", "2", "-expect-version", "3.0.0"}, &out, &errOut); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "expected only version 3.0.0") {
		t.Fatalf("stderr = %q", errOut.String())
	}
}
