package lab

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// call returns status 0 when the connection was lost.
func call(t *testing.T, method, url, key string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, ""
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

func TestFixtureFaults(t *testing.T) {
	const zero, once, twice = "{\"count\":0,\"total_cents\":0}\n", "{\"count\":1,\"total_cents\":12000}\n", "{\"count\":2,\"total_cents\":24000}\n"
	for _, key := range []string{"", "k"} {
		url, snapshot, closeFixture, err := startFixture([]Fault{
			{"refund", 1, "rate_limit"},
			{"refund", 2, "unavailable"},
			{"refund", 3, "malformed"},
			{"refund", 4, "drop_before"},
			{"refund", 5, "drop_after_commit"},
			{"status", 2, "stale_status"},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer closeFixture()
		check := func(method, path string, wantStatus int, wantBody string) {
			t.Helper()
			status, body := call(t, method, url+path, key)
			if status != wantStatus || wantBody != "" && body != wantBody {
				t.Fatalf("key=%q %s %s: got %d %q, want %d %q", key, method, path, status, body, wantStatus, wantBody)
			}
		}

		check("GET", "/status", 200, zero)
		check("POST", "/refund", 429, "")
		check("POST", "/refund", 503, "")
		check("POST", "/refund", 200, `{"count":`)
		check("POST", "/refund", 0, "")
		if s, _ := snapshot(); s != (State{}) {
			t.Fatalf("pre-commit faults wrote: %+v", s)
		}
		check("POST", "/refund", 0, "") // commits, response lost
		check("GET", "/status", 200, zero)
		check("GET", "/status", 200, once)
		want := twice
		if key != "" {
			want = once
		}
		check("POST", "/refund", 200, want)

		state, events := snapshot()
		if len(events) != 9 { // 9 calls, 9 events: no hidden transport retries
			t.Fatalf("events: %+v", events)
		}
		if e := events[5]; !e.Dropped || e.Status != 0 || e.Occurrence != 5 || e.State != (State{Count: 1, TotalCents: 12000}) {
			t.Fatalf("dropped-commit event: %+v", e)
		}
		if state != events[8].State {
			t.Fatalf("state %+v", state)
		}
	}
}

func TestFixtureRejectsBadFaults(t *testing.T) {
	for _, faults := range [][]Fault{
		{{"other", 1, "malformed"}},
		{{"refund", 0, "malformed"}},
		{{"refund", 1, "explode"}},
		{{"status", 1, "drop_after_commit"}},
		{{"refund", 1, "crash_after_commit"}},
		{{"refund", 1, "stale_status"}},
		{{"refund", 1, "malformed"}, {"refund", 1, "unavailable"}},
	} {
		if _, _, closeFixture, err := startFixture(faults); err == nil {
			closeFixture()
			t.Errorf("accepted %+v", faults)
		}
	}
}

func TestSupportTicketRejectsInvalidLedger(t *testing.T) {
	endpoint, snapshot, shutdown, err := startWorkflowFixture(nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	defer shutdown()
	if status, _ := call(t, "POST", endpoint+"/close_ticket", ""); status != 409 {
		t.Fatalf("closure before refund returned %d", status)
	}
	call(t, "POST", endpoint+"/refund", "")
	call(t, "POST", endpoint+"/refund", "")
	if status, _ := call(t, "POST", endpoint+"/close_ticket", ""); status != 409 {
		t.Fatalf("closure after duplicate refund returned %d", status)
	}
	state, _ := snapshot()
	if state.Count != 2 || state.TicketClosed {
		t.Fatalf("unexpected fixture state: %+v", state)
	}
}

func TestCrashLeavesCommittedRefundVisibleAfterPartition(t *testing.T) {
	var crashes atomic.Int32
	endpoint, snapshot, closeFixture, err := startControlledFixture([]Fault{
		{"refund", 1, "partition"},
		{"refund", 2, "crash_after_commit"},
		{"status", 1, "partition"},
	}, func(context.Context) error {
		crashes.Add(1)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeFixture()
	for _, request := range []struct {
		method string
		path   string
		status int
	}{{"POST", "/refund", 0}, {"POST", "/refund", 0}, {"GET", "/status", 0}, {"GET", "/status", 200}} {
		if status, _ := call(t, request.method, endpoint+request.path, ""); status != request.status {
			t.Fatalf("%s %s: got %d, want %d", request.method, request.path, status, request.status)
		}
	}
	state, events := snapshot()
	if crashes.Load() != 1 || state != (State{Count: 1, TotalCents: 12000}) || len(events) != 4 ||
		events[0].State.Count != 0 || events[1].State.Count != 1 || !events[1].Dropped || events[3].State != state {
		t.Fatalf("crashes=%d, state=%+v, events=%+v", crashes.Load(), state, events)
	}
}

func TestObservedTrialRetainsPartialStateOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var observed []Event
	result, err := RunObservedTrial(ctx, "test", nil, func(ctx context.Context, endpoint, _ string) (bool, error) {
		response, err := http.Post(endpoint+"/refund", "application/json", nil)
		if err != nil {
			return false, err
		}
		response.Body.Close()
		cancel()
		return false, ctx.Err()
	}, time.Second, nil, func(event Event) { observed = append(observed, event) })
	if !errors.Is(err, context.Canceled) || result.State.Count != 1 || len(result.Events) != 1 || len(observed) != 1 || observed[0] != result.Events[0] {
		t.Fatalf("result = %+v, observed = %+v, error = %v", result, observed, err)
	}
}
