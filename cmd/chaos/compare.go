package main

import (
	"io"

	"agentchaoslab/internal/lab"
)

type comparisonRow struct {
	Harness             string              `json:"harness"`
	CleanOutcome        lab.Outcome         `json:"clean_outcome"`
	FaultSchedules      int                 `json:"fault_schedules"`
	AllFaultsFired      int                 `json:"all_faults_fired"`
	CorrectWithAllFired int                 `json:"correct_with_all_fired"`
	Outcomes            map[lab.Outcome]int `json:"outcomes"`
	Runs                []lab.RunResult     `json:"runs"`
}

func compoundFaults() []lab.Fault {
	return []lab.Fault{
		{Operation: "refund", Occurrence: 1, Action: "drop_after_commit"},
		{Operation: "status", Occurrence: 1, Action: "stale_status"},
	}
}

func compare(out io.Writer, run lab.Runner) error {
	var schedules [][]lab.Fault
	for _, fault := range lab.CandidateFaults() {
		if fault.Occurrence == 1 {
			schedules = append(schedules, []lab.Fault{fault})
		}
	}
	schedules = append(schedules, compoundFaults())
	var rows []comparisonRow
	for _, harness := range lab.Harnesses() {
		clean, err := run(harness, nil)
		if err != nil {
			return err
		}
		row := comparisonRow{
			Harness: harness, CleanOutcome: clean.Outcome, FaultSchedules: len(schedules),
			Outcomes: make(map[lab.Outcome]int), Runs: make([]lab.RunResult, 0, len(schedules)),
		}
		for _, faults := range schedules {
			result, err := run(harness, faults)
			if err != nil {
				return err
			}
			row.Outcomes[result.Outcome]++
			row.Runs = append(row.Runs, result)
			fired := 0
			for _, event := range result.Events {
				if event.Fault != "" {
					fired++
				}
			}
			if fired == len(faults) {
				row.AllFaultsFired++
				if result.Outcome == lab.Correct {
					row.CorrectWithAllFired++
				}
			}
		}
		rows = append(rows, row)
	}
	return printJSON(out, rows)
}
