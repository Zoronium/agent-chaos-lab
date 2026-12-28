package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestReplayJournalKeepsCompletedTrialsAndLastBudget(t *testing.T) {
	input := strings.Join([]string{
		`{"sequence":1,"kind":"trial_started","scenario":"clean","harness":"pi","repetition":1}`,
		`{"sequence":2,"kind":"trial_finished","scenario":"clean","harness":"pi","repetition":1,"trial":{"scenario":"clean","repetition":1}}`,
		`{"sequence":3,"kind":"trial_started","scenario":"crash","harness":"pi","repetition":1}`,
		`{"sequence":4,"kind":"budget","budget":{"requests":7,"reserved":0}}`,
		`{"sequence":5,"kind":"trial_finished","scenario":"crash","harness":"pi","repetition":1,"message":"interrupted","trial":{"scenario":"crash","repetition":1}}`,
	}, "\n") + "\n"
	var stream replayJournal
	var journal bytes.Buffer
	var published uint64
	err := stream.drain(strings.NewReader(input), &journal, func(event observation) {
		published++
		if event.Sequence != published || uint64(strings.Count(journal.String(), "\n")) != published {
			t.Fatalf("published sequence %d before journaling it", event.Sequence)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if published != 5 || journal.String() != input {
		t.Fatalf("published %d events, journal = %q", published, journal.String())
	}
	if stream.final != nil || stream.partial.Calls != 7 || len(stream.partial.Trials) != 1 || stream.partial.Trials[0].Scenario != "clean" {
		t.Fatalf("unexpected partial report: %+v", stream.partial)
	}
	if stream.active != (stoppedTrial{Harness: "pi", Scenario: "crash", Repetition: 1}) {
		t.Fatalf("unexpected interrupted trial: %+v", stream.active)
	}
}
