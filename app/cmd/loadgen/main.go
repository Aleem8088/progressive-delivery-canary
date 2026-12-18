// Command loadgen sends traffic to the demo service.
//
//	loadgen run   -url http://canary-demo.demo.svc/ -rps 20 -concurrency 10
//	loadgen probe -url http://canary-demo.demo.svc/ -n 100 -expect-version 2.0.0
//
// "run" keeps going until SIGTERM and logs a JSON summary per window.
// "probe" sends n requests, prints a JSON summary and, with -expect-version,
// exits 1 if any other version answered.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Aleem8088/progressive-delivery-canary/app/internal/loadgen"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: loadgen run|probe [flags]")
		return 2
	}
	switch args[0] {
	case "run":
		return runLoad(args[1:], stdout, stderr)
	case "probe":
		return runProbe(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q; want run or probe\n", args[0])
		return 2
	}
}

func runLoad(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	url := fs.String("url", "", "target URL (required)")
	rps := fs.Float64("rps", 20, "target requests per second")
	concurrency := fs.Int("concurrency", 10, "maximum in-flight requests")
	timeout := fs.Duration("timeout", 2*time.Second, "per-request timeout")
	reportEvery := fs.Duration("report-every", 10*time.Second, "summary log interval")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *url == "" {
		fmt.Fprintln(stderr, "-url is required")
		return 2
	}

	logger := slog.New(slog.NewJSONHandler(stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	c := &loadgen.Client{HTTP: newHTTPClient(*timeout, *concurrency), URL: *url}
	logger.Info("starting load", "url", *url, "rps", *rps, "concurrency", *concurrency)
	total, err := loadgen.Run(ctx, c, loadgen.RunConfig{
		RPS:         *rps,
		Concurrency: *concurrency,
		ReportEvery: *reportEvery,
		Report: func(s loadgen.Summary) {
			logger.Info("window",
				"total", s.Total,
				"success_ratio", s.SuccessRatio(),
				"transport_errors", s.TransportErrors,
				"dropped", s.Dropped,
				"codes", s.Codes,
				"versions", s.Versions,
			)
		},
	})
	if err != nil {
		logger.Error("invalid settings", "err", err)
		return 2
	}
	logger.Info("stopped", "total", total.Total, "codes", total.Codes, "versions", total.Versions)
	return 0
}

func runProbe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	fs.SetOutput(stderr)
	url := fs.String("url", "", "target URL (required)")
	n := fs.Int("n", 50, "number of requests")
	timeout := fs.Duration("timeout", 2*time.Second, "per-request timeout")
	expect := fs.String("expect-version", "", "fail unless every response came from this version")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *url == "" || *n <= 0 {
		fmt.Fprintln(stderr, "-url is required and -n must be positive")
		return 2
	}

	c := &loadgen.Client{HTTP: newHTTPClient(*timeout, 1), URL: *url}
	summary := loadgen.Probe(context.Background(), c, *n)

	enc := json.NewEncoder(stdout)
	if err := enc.Encode(summary); err != nil {
		fmt.Fprintln(stderr, "encode summary:", err)
		return 1
	}
	if *expect != "" {
		if err := loadgen.ExpectOnlyVersion(summary, *expect); err != nil {
			fmt.Fprintln(stderr, "probe failed:", err)
			return 1
		}
	}
	return 0
}

// newHTTPClient disables keep-alives so every request opens a new connection.
// kube-proxy balances per connection, so reusing connections would pin the
// generator to a few pods and skew the replica-based traffic split.
func newHTTPClient(timeout time.Duration, maxConns int) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	tr.MaxConnsPerHost = maxConns
	return &http.Client{Timeout: timeout, Transport: tr}
}
