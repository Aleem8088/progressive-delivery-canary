package loadgen

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// versionServer answers like the demo service: JSON with a version field,
// failing every failEvery-th request with a 500 when failEvery > 0.
func versionServer(t *testing.T, version string, failEvery int64) *httptest.Server {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if failEvery > 0 && n.Add(1)%failEvery == 0 {
			w.WriteHeader(http.StatusInternalServerError)
		}
		_, _ = fmt.Fprintf(w, `{"version":%q}`, version)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func client(url string) *Client {
	// Generous timeout: on a starved CI host a loopback request can take
	// seconds, and a timeout would show up as a spurious transport error.
	return &Client{HTTP: &http.Client{Timeout: 15 * time.Second}, URL: url}
}

func TestProbeCountsCodesAndVersions(t *testing.T) {
	srv := versionServer(t, "2.0.0", 4)
	got := Probe(context.Background(), client(srv.URL), 8)

	if got.Total != 8 || got.TransportErrors != 0 {
		t.Fatalf("unexpected totals %+v", got)
	}
	if got.Codes["200"] != 6 || got.Codes["500"] != 2 {
		t.Errorf("codes = %v, want 6x200 and 2x500", got.Codes)
	}
	if got.Versions["2.0.0"] != 8 {
		t.Errorf("versions = %v", got.Versions)
	}
	if r := got.SuccessRatio(); r != 0.75 {
		t.Errorf("success ratio = %v, want 0.75", r)
	}
}

func TestProbeRecordsTransportErrors(t *testing.T) {
	srv := versionServer(t, "1.0.0", 0)
	url := srv.URL
	srv.Close()

	got := Probe(context.Background(), client(url), 3)
	if got.Total != 3 || got.TransportErrors != 3 {
		t.Fatalf("unexpected totals %+v", got)
	}
	if got.SuccessRatio() != 0 {
		t.Errorf("success ratio should be 0 when nothing completed")
	}
}

func TestNonJSONBodyIsUnknownVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("plain text"))
	}))
	defer srv.Close()

	got := Probe(context.Background(), client(srv.URL), 2)
	if got.Versions["unknown"] != 2 {
		t.Fatalf("versions = %v", got.Versions)
	}
}

func TestExpectOnlyVersion(t *testing.T) {
	cases := map[string]struct {
		summary Summary
		wantErr string
	}{
		"all match": {
			Summary{Total: 3, Versions: map[string]int{"2.0.0": 3}}, "",
		},
		"mixed versions": {
			Summary{Total: 3, Versions: map[string]int{"2.0.0": 2, "3.0.0": 1}}, "also saw 3.0.0=1",
		},
		"no requests": {
			Summary{}, "no requests",
		},
		"transport errors": {
			Summary{Total: 2, TransportErrors: 1, Versions: map[string]int{"2.0.0": 1}}, "transport level",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := ExpectOnlyVersion(tc.summary, "2.0.0")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestRunGeneratesLoadAndReports(t *testing.T) {
	srv := versionServer(t, "1.0.0", 0)

	var reports atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()

	total, err := Run(ctx, client(srv.URL), RunConfig{
		RPS:         100,
		Concurrency: 4,
		ReportEvery: 200 * time.Millisecond,
		Report:      func(Summary) { reports.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	// 600ms at 100 rps is about 60 ticks. Leave wide slack for slow CI hosts.
	if total.Codes["200"] < 20 {
		t.Errorf("only %d successful requests: %+v", total.Codes["200"], total)
	}
	if reports.Load() < 1 {
		t.Errorf("Report was never called")
	}
}

func TestRunDropsTicksWhenWorkersAreBusy(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		_, _ = w.Write([]byte(`{"version":"slow"}`))
	}))
	defer srv.Close()
	defer close(release)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	total, err := Run(ctx, client(srv.URL), RunConfig{RPS: 200, Concurrency: 1, ReportEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if total.Dropped == 0 {
		t.Fatalf("expected dropped ticks with a single blocked worker, got %+v", total)
	}
}

func TestRunConfigValidate(t *testing.T) {
	if err := (RunConfig{RPS: 1, Concurrency: 1, ReportEvery: time.Second}).Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	err := (RunConfig{}).Validate()
	if err == nil {
		t.Fatal("empty config accepted")
	}
	for _, want := range []string{"rps", "concurrency", "report"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %s", err, want)
		}
	}
}
