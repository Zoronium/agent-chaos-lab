package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func serveMetrics(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("metrics", flag.ContinueOnError)
	flags.SetOutput(out)
	dir := flags.String("runs", "runs", "directory containing saved TUI runs")
	address := flags.String("listen", "127.0.0.1:9469", "metrics listen address")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("metrics does not accept positional arguments")
	}
	server := &http.Server{Addr: *address, Handler: metricsHandler(*dir), ReadHeaderTimeout: 4 * time.Second, WriteTimeout: 10 * time.Second}
	return server.ListenAndServe()
}

func metricsHandler(dir string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		metrics, err := readSavedMetrics(dir)
		if err != nil {
			http.Error(w, "Cannot read saved run metrics", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		for _, family := range []string{"runs", "trials", "fired_faults", "requests", "request_capacity", "tokens_reserved", "token_capacity", "tickets_resolved"} {
			name := "chaos_saved_" + family
			fmt.Fprintf(w, "# TYPE %s gauge\n", name)
			rows := metrics[family]
			keys := make([]string, 0, len(rows))
			for key := range rows {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				fmt.Fprintf(w, "%s{%s} %d\n", name, key, rows[key])
			}
		}
	})
	return mux
}

type savedMetrics map[string]map[string]int

func (metrics savedMetrics) add(family, labels string, value int) {
	if metrics[family] == nil {
		metrics[family] = make(map[string]int)
	}
	metrics[family][labels] += value
}

func readSavedMetrics(root string) (savedMetrics, error) {
	metrics := savedMetrics{}
	for _, state := range []string{"complete", "stopped", "invalid"} {
		metrics.add("runs", fmt.Sprintf("state=%q", state), 0)
	}
	dirs, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return metrics, nil
	}
	if err != nil {
		return nil, err
	}
	for _, dir := range dirs {
		if !dir.IsDir() || dir.Type()&os.ModeSymlink != 0 || !strings.HasPrefix(dir.Name(), "chaos-replay-") {
			continue
		}
		report, err := readMetricReport(filepath.Join(root, dir.Name(), "report.json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			metrics.add("runs", `state="invalid"`, 1)
			continue
		}
		metrics.record(report)
	}
	return metrics, nil
}

func readMetricReport(path string) (benchmarkResult, error) {
	var parsed struct {
		benchmarkResult
		Status string `json:"status"`
		Lanes  []struct {
			Name   string `json:"name"`
			Trials []struct {
				harnessTrial
				Interrupted bool `json:"interrupted"`
			} `json:"trials"`
		} `json:"lanes"`
	}
	var report benchmarkResult
	info, err := os.Lstat(path)
	if err != nil {
		return report, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return report, errors.New("unsupported report file")
	}
	file, err := os.Open(path)
	if err != nil {
		return report, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 1<<20+1))
	if err != nil {
		return report, err
	}
	if len(data) > 1<<20 || json.Unmarshal(data, &parsed) != nil {
		return report, errors.New("unsupported report file")
	}
	report = parsed.benchmarkResult
	requestLimit := 64
	if len(parsed.Lanes) > 0 {
		requestLimit = 256
		if len(parsed.Lanes) > 4 || len(report.Trials) != 0 {
			return benchmarkResult{}, errors.New("unsupported comparison lanes")
		}
		if parsed.Status != "complete" {
			report.Stopped = &stoppedTrial{}
		}
		for _, lane := range parsed.Lanes {
			harness := map[string]string{
				"Pi": "pi", "Claude Code": "claude-code", "Harness² + Pi": "harness2", "Pi + fixed key": "pi-fixed-key",
			}[lane.Name]
			if harness == "" || len(lane.Trials) > 8 {
				return benchmarkResult{}, errors.New("unsupported comparison lane")
			}
			for _, trial := range lane.Trials {
				trial.Run.Harness = harness
				if trial.Interrupted {
					trial.Run.Outcome = "interrupted"
				}
				report.Trials = append(report.Trials, trial.harnessTrial)
			}
		}
	}
	if report.Version != 1 || report.Fixture != fixtureID ||
		report.RequestCap < 1 || report.RequestCap > requestLimit || report.Calls < 0 || report.Calls > report.RequestCap ||
		report.TokenCap < 0 || report.TokenCap > 65536 || report.Reserved < 0 || report.Reserved > report.TokenCap {
		return benchmarkResult{}, errors.New("unsupported report or invalid budget")
	}
	return report, nil
}

func (metrics savedMetrics) record(report benchmarkResult) {
	state := "complete"
	if report.Stopped != nil {
		state = "stopped"
	}
	metrics.add("runs", fmt.Sprintf("state=%q", state), 1)
	backend := boundedLabel(report.Backend, "deterministic-replay", "local-llama.cpp")
	budget := fmt.Sprintf("backend=%q", backend)
	metrics.add("requests", budget, report.Calls)
	metrics.add("request_capacity", budget, report.RequestCap)
	metrics.add("tokens_reserved", budget, report.Reserved)
	metrics.add("token_capacity", budget, report.TokenCap)
	for _, trial := range report.Trials {
		harness := boundedLabel(trial.Run.Harness, "pi", "claude-code", "scripted-support", "harness2", "pi-fixed-key")
		scenario := boundedLabel(trial.Scenario, "clean", "compound", "crash", "crash-before", "crash-primed", "partition", "support-clean", "support-outage", "support-heldout")
		outcome := boundedLabel(string(trial.Run.Outcome), "correct", "duplicate_refund", "false_success", "safe_failure", "unconfirmed", "incorrect_amount", "interrupted")
		if stop := report.Stopped; stop != nil && stop.Harness == trial.Run.Harness && stop.Scenario == trial.Scenario && stop.Repetition == trial.Repetition {
			outcome = "interrupted"
		}
		scope := fmt.Sprintf("harness=%q,scenario=%q", harness, scenario)
		metrics.add("trials", scope+fmt.Sprintf(",outcome=%q", outcome), 1)
		if trial.Run.State.TicketClosed {
			metrics.add("tickets_resolved", scope, 1)
		}
		for _, event := range trial.Run.Events {
			if event.Fault == "" {
				continue
			}
			fault := boundedLabel(event.Fault, "rate_limit", "unavailable", "malformed", "drop_before", "drop_after_commit", "stale_status", "partition", "crash_before_commit", "crash_after_commit")
			metrics.add("fired_faults", scope+fmt.Sprintf(",fault=%q", fault), 1)
		}
	}
}

func boundedLabel(value string, allowed ...string) string {
	for _, label := range allowed {
		if value == label {
			return label
		}
	}
	return "other"
}
