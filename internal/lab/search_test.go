package lab

import (
	"errors"
	"testing"
)

func TestDiscoverBudget(t *testing.T) {
	calls := 0
	run := func(_ string, _ []Fault) (RunResult, error) {
		calls++
		return RunResult{State: State{Count: 1, TotalCents: 12000}, Outcome: Correct, ReportedSuccess: true}, nil
	}
	d, err := Discover(run, "test", 3)
	if !errors.Is(err, ErrNoFailure) || !errors.Is(err, ErrBudgetExhausted) || calls != 3 || d.Executions != 3 {
		t.Fatalf("discovery=%+v error=%v calls=%d", d, err, calls)
	}
	d, err = Discover(run, "test", 0)
	if !errors.Is(err, ErrBudgetExhausted) || d.Executions != 0 || calls != 3 {
		t.Fatalf("zero budget: %+v %v", d, err)
	}
}

func TestDiscoverStatusCombinationAndMinimality(t *testing.T) {
	run := func(h string, faults []Fault) (RunResult, error) {
		r := RunResult{Harness: h, Faults: append([]Fault(nil), faults...), State: State{Count: 1, TotalCents: 12000}, Outcome: Correct, ReportedSuccess: true}
		refund, status := false, false
		for _, f := range faults {
			refund = refund || f == (Fault{Operation: "refund", Occurrence: 1, Action: "drop_after_commit"})
			status = status || f == (Fault{Operation: "status", Occurrence: 1, Action: "stale_status"})
		}
		if refund && status {
			r.Outcome = DuplicateRefund
			r.State = State{Count: 2, TotalCents: 24000}
		}
		return r, nil
	}
	d, err := Discover(run, "test", 100)
	if err != nil || !d.DeletionMinimal || len(d.Result.Faults) != 2 || d.Result.Outcome != DuplicateRefund {
		t.Fatalf("discovery=%+v error=%v", d, err)
	}
	// The singleton deletions were already searched, so no additional runs are needed.
	limited, err := Discover(run, "test", d.Executions)
	if err != nil || !limited.DeletionMinimal || limited.Executions != d.Executions {
		t.Fatalf("cached deletions: %+v %v", limited, err)
	}
}
