package main

import (
	"encoding/json"
	"io"
	"sync"
	"time"

	"agentchaoslab/internal/lab"
)

type observation struct {
	Sequence   uint64             `json:"sequence"`
	ElapsedMS  int64              `json:"elapsed_ms"`
	Kind       string             `json:"kind"`
	Harness    string             `json:"harness,omitempty"`
	Scenario   string             `json:"scenario,omitempty"`
	Repetition int                `json:"repetition,omitempty"`
	Message    string             `json:"message,omitempty"`
	Tool       *lab.Event         `json:"tool,omitempty"`
	Budget     *observationBudget `json:"budget,omitempty"`
	Trial      *harnessTrial      `json:"trial,omitempty"`
	Report     *benchmarkResult   `json:"report,omitempty"`
}

type observationBudget struct {
	Requests   int `json:"requests"`
	RequestCap int `json:"request_cap"`
	Reserved   int `json:"reserved"`
	TokenCap   int `json:"token_cap"`
}

func newObservationEmitter(out io.Writer) func(observation) {
	encoder := json.NewEncoder(out)
	started := time.Now()
	var sequence uint64
	var mu sync.Mutex
	return func(event observation) {
		mu.Lock()
		defer mu.Unlock()
		sequence++
		event.Sequence = sequence
		event.ElapsedMS = time.Since(started).Milliseconds()
		// The supervisor treats a broken stream or missing final event as failure.
		_ = encoder.Encode(event)
	}
}
