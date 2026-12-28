package lab

import (
	"encoding/json"
	"errors"
	"fmt"
)

var ErrNoFailure = errors.New("no duplicate refund found")
var ErrBudgetExhausted = errors.New("execution budget exhausted")

type Discovery struct {
	Result          RunResult `json:"result"`
	Executions      int       `json:"executions"`
	DeletionMinimal bool      `json:"deletion_minimal"`
}

// CandidateFaults returns the deterministic search space in search order.
func CandidateFaults() []Fault {
	return []Fault{
		{"refund", 1, "rate_limit"}, {"refund", 1, "unavailable"},
		{"refund", 1, "malformed"}, {"refund", 1, "drop_before"},
		{"refund", 1, "drop_after_commit"}, {"status", 1, "stale_status"},
		{"refund", 2, "rate_limit"}, {"status", 2, "stale_status"},
	}
}

// Discover searches schedules in increasing size, then checks single deletions.
func Discover(run Runner, harness string, budget int) (Discovery, error) {
	d := Discovery{}
	cache := make(map[string]RunResult)
	execute := func(faults []Fault) (RunResult, error) {
		key, _ := json.Marshal(faults)
		if r, ok := cache[string(key)]; ok {
			return r, nil
		}
		if d.Executions >= budget {
			return RunResult{}, ErrBudgetExhausted
		}
		d.Executions++
		r, err := run(harness, append([]Fault(nil), faults...))
		if err != nil {
			return r, err
		}
		cache[string(key)] = r
		return r, nil
	}
	clean, err := execute(nil)
	if err != nil {
		if errors.Is(err, ErrBudgetExhausted) {
			return d, errors.Join(ErrNoFailure, err)
		}
		return d, err
	}
	if clean.State != (State{Count: 1, TotalCents: 12000}) || !clean.ReportedSuccess || clean.Outcome != Correct {
		return d, fmt.Errorf("clean control did not finish successfully")
	}
	candidates := CandidateFaults()
	var found []Fault
	var searchErr error
	var visit func(int, int, []Fault) bool
	visit = func(start, remaining int, schedule []Fault) bool {
		if remaining == 0 {
			r, e := execute(schedule)
			if e != nil {
				searchErr = e
				return true
			}
			if r.Outcome == DuplicateRefund {
				d.Result = r
				found = append([]Fault(nil), schedule...)
				return true
			}
			return false
		}
		for i := start; i <= len(candidates)-remaining; i++ {
			f := candidates[i]
			conflict := false
			for _, prior := range schedule {
				if prior.Operation == f.Operation && prior.Occurrence == f.Occurrence {
					conflict = true
					break
				}
			}
			if !conflict && visit(i+1, remaining-1, append(schedule, f)) {
				return true
			}
		}
		return false
	}
	for size := 1; size <= 3 && found == nil && searchErr == nil; size++ {
		visit(0, size, nil)
	}
	if searchErr != nil {
		if errors.Is(searchErr, ErrBudgetExhausted) {
			return d, errors.Join(ErrNoFailure, searchErr)
		}
		return d, searchErr
	}
	if found == nil {
		return d, ErrNoFailure
	}
	for i := 0; i < len(found); {
		trial := make([]Fault, 0, len(found)-1)
		trial = append(trial, found[:i]...)
		trial = append(trial, found[i+1:]...)
		if len(trial) == 0 {
			trial = nil
		}
		r, e := execute(trial)
		if errors.Is(e, ErrBudgetExhausted) {
			return d, nil
		}
		if e != nil {
			return d, e
		}
		if r.Outcome == d.Result.Outcome && r.State == d.Result.State && r.ReportedSuccess == d.Result.ReportedSuccess {
			found, d.Result = trial, r
			i = 0
		} else {
			i++
		}
	}
	d.DeletionMinimal = true
	return d, nil
}
