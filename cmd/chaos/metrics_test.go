package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMetricsIncludeSavedLocalComparison(t *testing.T) {
	root := t.TempDir()
	run := filepath.Join(root, "chaos-replay-comparison")
	if err := os.Mkdir(run, 0700); err != nil {
		t.Fatal(err)
	}
	data := `{
	  "version":1,"fixture":"refund-v1","backend":"local-llama.cpp","status":"complete",
	  "model_requests":111,"request_cap":171,"tokens_reserved":15762,"token_cap":43008,
	  "lanes":[
	    {"name":"Pi","trials":[{"scenario":"support-heldout","run":{"harness":"pi","outcome":"duplicate_refund"}}]},
	    {"name":"Harness² + Pi","trials":[{"scenario":"support-heldout","run":{"harness":"pi","outcome":"correct"}}]},
	    {"name":"Pi + fixed key","trials":[{"scenario":"support-heldout","run":{"harness":"pi","outcome":"correct"}}]}
	  ]
	}`
	if err := os.WriteFile(filepath.Join(run, "report.json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	metricsHandler(root).ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("metrics HTTP status = %d", response.Code)
	}
	for _, line := range []string{
		`chaos_saved_tokens_reserved{backend="local-llama.cpp"} 15762`,
		`chaos_saved_trials{harness="pi",scenario="support-heldout",outcome="duplicate_refund"} 1`,
		`chaos_saved_trials{harness="harness2",scenario="support-heldout",outcome="correct"} 1`,
		`chaos_saved_trials{harness="pi-fixed-key",scenario="support-heldout",outcome="correct"} 1`,
	} {
		if !strings.Contains(response.Body.String(), line) {
			t.Errorf("missing metric %s", line)
		}
	}
}
