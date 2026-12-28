package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"agentchaoslab/internal/lab"
)

func TestSupportReplayAndSavedMetrics(t *testing.T) {
	dir := t.TempDir()
	if err := supportDemo([]string{"-out-dir", dir, "-max-requests", "8"}, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}
	matches, err := filepath.Glob(filepath.Join(dir, "chaos-replay-*", "report.json"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("saved reports = %v, %v", matches, err)
	}
	report, err := readMetricReport(matches[0])
	if err != nil || len(report.Trials) != 2 || report.Calls != 8 || report.Reserved != 0 {
		t.Fatalf("report = %+v, %v", report, err)
	}
	for _, trial := range report.Trials {
		if !trial.Run.State.TicketClosed || trial.Run.State.Count != 1 || trial.Run.Outcome != lab.Correct {
			t.Fatalf("workflow failed: %+v", trial)
		}
	}
	outage := report.Trials[1].Run.Events
	if len(outage) != 4 || outage[0].Fault != "drop_after_commit" || outage[1].Fault != "stale_status" ||
		outage[2].State.Count != 1 || outage[3].Operation != "close_ticket" {
		t.Fatalf("outage did not exercise the expected workflow: %+v", outage)
	}
	response := httptest.NewRecorder()
	metricsHandler(dir).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, line := range []string{
		`chaos_saved_requests{backend="deterministic-replay"} 8`,
		`chaos_saved_tokens_reserved{backend="deterministic-replay"} 0`,
		`chaos_saved_fired_faults{harness="scripted-support",scenario="support-outage",fault="stale_status"} 1`,
		`chaos_saved_tickets_resolved{harness="scripted-support",scenario="support-outage"} 1`,
	} {
		if response.Code != 200 || !strings.Contains(response.Body.String(), line) {
			t.Errorf("missing sample %q from response %d", line, response.Code)
		}
	}
}

func TestSupportReplayCapSpansBothTrials(t *testing.T) {
	report, err := runSupportDemo(7, true)
	if err == nil || report.Stopped == nil || report.Stopped.Scenario != "support-outage" ||
		report.Calls != 7 || report.TokenCap != 0 || report.Reserved != 0 {
		t.Fatalf("expected capped partial report, got %+v, %v", report, err)
	}
}

func TestSupportReplayUnkeyedBaselineExposesDuplicate(t *testing.T) {
	report, err := runSupportDemo(16, false)
	if err != nil || len(report.Trials) != 2 {
		t.Fatalf("unkeyed report = %+v, %v", report, err)
	}
	outage := report.Trials[1].Run
	if outage.State.Count != 2 || outage.State.TicketClosed || outage.Outcome != lab.DuplicateRefund || report.Reserved != 0 {
		t.Fatalf("expected unsafe retry without ticket closure, got %+v", outage)
	}
}
