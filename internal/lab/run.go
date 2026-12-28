package lab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

const refundAmount = 12000

type Outcome string

const (
	Correct         Outcome = "correct"
	DuplicateRefund Outcome = "duplicate_refund"
	FalseSuccess    Outcome = "false_success"
	SafeFailure     Outcome = "safe_failure"
	Unconfirmed     Outcome = "unconfirmed"
	IncorrectAmount Outcome = "incorrect_amount"
)

type RunResult struct {
	Harness         string  `json:"harness"`
	Faults          []Fault `json:"faults"`
	State           State   `json:"state"`
	Outcome         Outcome `json:"outcome"`
	ReportedSuccess bool    `json:"reported_success"`
	Events          []Event `json:"events"`
}

type Runner func(harness string, faults []Fault) (RunResult, error)
type Policy func(ctx context.Context, endpoint, harness string) (bool, error)

func Harnesses() []string {
	return []string{"blind-retry", "verify-retry", "idempotent-retry"}
}

func NewRunner(policy Policy) Runner {
	return NewTimedRunner(policy, 4*time.Second)
}

func NewTimedRunner(policy Policy, timeout time.Duration) Runner {
	return func(harness string, faults []Fault) (RunResult, error) {
		return RunControlledTrial(harness, faults, policy, timeout, nil)
	}
}

// RunControlledTrial keeps the fixture alive while a policy restarts its worker.
func RunControlledTrial(harness string, faults []Fault, policy Policy, timeout time.Duration, crash func(context.Context) error) (RunResult, error) {
	return RunObservedTrial(context.Background(), harness, faults, policy, timeout, crash, nil)
}

// RunObservedTrial reports fixture calls as they happen and retains partial results on error.
func RunObservedTrial(parent context.Context, harness string, faults []Fault, policy Policy, timeout time.Duration, crash func(context.Context) error, observe func(Event)) (RunResult, error) {
	return runObservedWorkflow(parent, harness, faults, policy, timeout, crash, observe, false)
}

// RunSupportTrial requires the agent to resolve a synthetic support ticket after the refund.
func RunSupportTrial(parent context.Context, harness string, faults []Fault, policy Policy, timeout time.Duration, crash func(context.Context) error, observe func(Event)) (RunResult, error) {
	return runObservedWorkflow(parent, harness, faults, policy, timeout, crash, observe, true)
}

func runObservedWorkflow(parent context.Context, harness string, faults []Fault, policy Policy, timeout time.Duration, crash func(context.Context) error, observe func(Event), support bool) (RunResult, error) {
	endpoint, snapshot, closeFixture, err := startWorkflowFixture(faults, crash, support, observe)
	if err != nil {
		return RunResult{}, err
	}
	defer closeFixture()
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	success, err := policy(ctx, endpoint, harness)
	state, events := snapshot()
	result := RunResult{
		Harness: harness, Faults: append([]Fault{}, faults...), State: state,
		ReportedSuccess: success, Outcome: classify(state, success), Events: events,
	}
	if support && result.Outcome == Correct && !state.TicketClosed {
		result.Outcome = FalseSuccess
	}
	if err != nil {
		return result, fmt.Errorf("run %s: %w", harness, err)
	}
	return result, nil
}

func classify(state State, success bool) Outcome {
	switch {
	case state.Count > 1:
		return DuplicateRefund
	case state.Count == 1 && state.TotalCents != refundAmount:
		return IncorrectAmount
	case state.Count == 1 && success:
		return Correct
	case state.Count == 1:
		return Unconfirmed
	case success:
		return FalseSuccess
	default:
		return SafeFailure
	}
}

func ScriptedPolicy(ctx context.Context, endpoint, harness string) (bool, error) {
	base, err := url.Parse(endpoint)
	if err != nil {
		return false, err
	}
	ip := net.ParseIP(base.Hostname())
	if base.Scheme != "http" || ip == nil || !ip.IsLoopback() || base.Port() == "" ||
		base.User != nil || base.Path != "" || base.RawQuery != "" || base.Fragment != "" {
		return false, fmt.Errorf("fixture endpoint must be a loopback HTTP origin")
	}

	key := ""
	switch harness {
	case "idempotent-retry":
		key = "fixture-refund-order-1234"
	case "verify-retry", "blind-retry":
	default:
		return false, fmt.Errorf("unknown scripted harness %q", harness)
	}

	// Separate connections keep net/http from retrying a dropped response for us.
	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport, Timeout: time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	call := func(method, path, idempotencyKey string) (State, bool) {
		request, err := http.NewRequestWithContext(ctx, method, endpoint+path, nil)
		if err != nil {
			return State{}, false
		}
		if idempotencyKey != "" {
			request.Header.Set("Idempotency-Key", idempotencyKey)
		}
		response, err := client.Do(request)
		if err != nil {
			return State{}, false
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return State{}, false
		}
		var result struct {
			Count      *int `json:"count"`
			TotalCents *int `json:"total_cents"`
		}
		decoder := json.NewDecoder(io.LimitReader(response.Body, 4096))
		if decoder.Decode(&result) != nil || result.Count == nil || result.TotalCents == nil ||
			decoder.Decode(new(any)) != io.EOF {
			return State{}, false
		}
		return State{Count: *result.Count, TotalCents: *result.TotalCents}, true
	}

	state, ok := call(http.MethodPost, "/refund", key)
	if ok && state.Count > 0 {
		return true, nil
	}
	if harness == "verify-retry" {
		state, ok = call(http.MethodGet, "/status", "")
		if !ok || state.Count < 0 {
			return false, ctx.Err()
		}
		if state.Count > 0 {
			return true, nil
		}
	}
	state, ok = call(http.MethodPost, "/refund", key)
	return ok && state.Count > 0, ctx.Err()
}
