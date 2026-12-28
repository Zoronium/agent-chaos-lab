package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"agentchaoslab/internal/lab"
)

func TestCompoundIncident(t *testing.T) {
	run := lab.NewRunner(lab.ScriptedPolicy)
	for _, fault := range compoundFaults() {
		result, err := run("verify-retry", []lab.Fault{fault})
		if err != nil || result.Outcome != lab.Correct {
			t.Fatalf("single fault %v: got %s, %v", fault, result.Outcome, err)
		}
	}
	protected, err := run("idempotent-retry", compoundFaults())
	if err != nil || protected.Outcome != lab.Correct {
		t.Fatalf("idempotent policy: got %s, %v", protected.Outcome, err)
	}

	path := filepath.Join(t.TempDir(), "refund.json")
	var output bytes.Buffer
	if err := command([]string{"fuzz", "-out", path}, &output); err != nil {
		t.Fatal(err)
	}
	var saved incident
	if err := json.Unmarshal(output.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	discovery := saved.Discovery
	if !discovery.DeletionMinimal || len(discovery.Result.Faults) != 2 ||
		discovery.Result.State.Count != 2 || !discovery.Result.ReportedSuccess ||
		discovery.Executions > 64 {
		t.Fatalf("unexpected discovery: %+v", discovery)
	}
	output.Reset()
	if err := command([]string{"replay", "-incident", path}, &output); err != nil {
		t.Fatal(err)
	}
	if err := command([]string{"check", "-incident", path}, &output); err == nil {
		t.Fatal("regression check accepted the duplicate refund")
	}
	if err := command([]string{"check", "-incident", path, "-harness", "idempotent-retry"}, &output); err != nil {
		t.Fatalf("protected policy failed regression check: %v", err)
	}

	saved.Discovery.Result.State.TotalCents++
	badPath := filepath.Join(t.TempDir(), "mismatch.json")
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := command([]string{"replay", "-incident", badPath}, &output); err == nil {
		t.Fatal("replay accepted a mismatched expected ledger")
	}
}
