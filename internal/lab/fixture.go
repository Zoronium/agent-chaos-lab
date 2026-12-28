package lab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
)

const refundCents = 12000

// Fault injects Action into the Occurrence-th (1-based) call of Operation.
type Fault struct {
	Operation  string `json:"operation"`
	Occurrence int    `json:"occurrence"`
	Action     string `json:"action"`
}

// State is the refund ledger total.
type State struct {
	Count        int  `json:"count"`
	TotalCents   int  `json:"total_cents"`
	TicketClosed bool `json:"ticket_closed,omitempty"`
}

// Event records one proxied call. Status is 0 and Body empty when Dropped.
type Event struct {
	Operation  string `json:"operation"`
	Occurrence int    `json:"occurrence"`
	Fault      string `json:"fault,omitempty"`
	Dropped    bool   `json:"dropped"`
	Status     int    `json:"status"`
	Body       string `json:"body"`
	State      State  `json:"state"` // authoritative ledger after the call
}

func validateFaults(faults []Fault) (map[Fault]string, error) {
	plan := map[Fault]string{} // keyed by target: Action left empty
	for _, f := range faults {
		switch {
		case f.Operation != "refund" && f.Operation != "status":
			return nil, fmt.Errorf("unknown operation %q", f.Operation)
		case f.Occurrence < 1:
			return nil, fmt.Errorf("occurrence must be >= 1, got %d", f.Occurrence)
		}
		switch f.Action {
		case "rate_limit", "unavailable", "malformed", "drop_before":
		case "drop_after_commit", "crash_before_commit", "crash_after_commit":
			if f.Operation != "refund" {
				return nil, fmt.Errorf("%s applies to refund only", f.Action)
			}
		case "stale_status":
			if f.Operation != "status" {
				return nil, fmt.Errorf("%s applies to status only", f.Action)
			}
		case "partition":
		default:
			return nil, fmt.Errorf("unknown action %q", f.Action)
		}
		target := Fault{Operation: f.Operation, Occurrence: f.Occurrence}
		if _, dup := plan[target]; dup {
			return nil, fmt.Errorf("duplicate fault for %s #%d", f.Operation, f.Occurrence)
		}
		plan[target] = f.Action
	}
	return plan, nil
}

// startFixture runs a fresh ledger behind a fault-injecting proxy, both on
// loopback. Only the proxy endpoint is returned.
func startFixture(faults []Fault) (endpoint string, snapshot func() (State, []Event), closeFixture func(), err error) {
	return startControlledFixture(faults, nil, nil)
}

func startControlledFixture(faults []Fault, crash func(context.Context) error, observers ...func(Event)) (endpoint string, snapshot func() (State, []Event), closeFixture func(), err error) {
	return startWorkflowFixture(faults, crash, false, observers...)
}

func startWorkflowFixture(faults []Fault, crash func(context.Context) error, support bool, observers ...func(Event)) (endpoint string, snapshot func() (State, []Event), closeFixture func(), err error) {
	plan, err := validateFaults(faults)
	if err != nil {
		return "", nil, nil, err
	}
	for _, action := range plan {
		if (action == "crash_before_commit" || action == "crash_after_commit") && crash == nil {
			return "", nil, nil, fmt.Errorf("%s requires a process controller", action)
		}
	}

	// mu serializes proxied calls, so occurrences are deterministic. It also
	// guards everything below: the ledger is only touched while the proxy holds it.
	var mu sync.Mutex
	var state, previous State // previous = ledger before the latest write (the stale read)
	var refunds []int
	var events []Event
	seen := map[string]int{}
	keys := map[string]State{}

	ledger := http.NewServeMux()
	ledger.HandleFunc("POST /refund", func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		result, replay := keys[key]
		if !replay { // without a key, duplicate writes are intentionally allowed
			previous = state
			refunds = append(refunds, refundCents)
			state.Count = len(refunds)
			state.TotalCents += refundCents
			result = state
			if key != "" {
				keys[key] = result
			}
		}
		json.NewEncoder(w).Encode(result)
	})
	ledger.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(state)
	})
	if support {
		ledger.HandleFunc("POST /close_ticket", func(w http.ResponseWriter, r *http.Request) {
			if state.Count != 1 || state.TotalCents != refundCents {
				w.WriteHeader(http.StatusConflict)
				io.WriteString(w, `{"error":"ticket requires exactly one correct refund"}`)
				return
			}
			state.TicketClosed = true
			json.NewEncoder(w).Encode(state)
		})
	}
	authority := httptest.NewServer(ledger)

	forward := func(r *http.Request) (int, string, error) {
		// Not r.Context(): a client hanging up must not change what commits.
		req, err := http.NewRequest(r.Method, authority.URL+r.URL.Path, nil)
		if err != nil {
			return 0, "", err
		}
		if key := r.Header.Get("Idempotency-Key"); key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		res, err := authority.Client().Do(req)
		if err != nil {
			return 0, "", err
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		return res.StatusCode, string(body), err
	}

	handle := func(operation string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			seen[operation]++
			e := Event{Operation: operation, Occurrence: seen[operation]}
			e.Fault = plan[Fault{Operation: operation, Occurrence: e.Occurrence}]

			var err error
			switch e.Fault {
			case "rate_limit":
				e.Status, e.Body = http.StatusTooManyRequests, `{"error":"rate limited"}`
			case "unavailable":
				e.Status, e.Body = http.StatusServiceUnavailable, `{"error":"unavailable"}`
			case "malformed": // never reaches the ledger, so retrying is safe
				e.Status, e.Body = http.StatusOK, `{"count":`
			case "drop_before", "partition":
				e.Dropped = true
			case "crash_before_commit":
				e.Dropped = true
				err = crash(r.Context())
			case "stale_status":
				body, _ := json.Marshal(previous)
				e.Status, e.Body = http.StatusOK, string(body)+"\n" // same framing as a live read
			case "drop_after_commit", "crash_after_commit":
				_, _, err = forward(r)
				e.Dropped = true
				if err == nil && e.Fault == "crash_after_commit" {
					err = crash(r.Context())
				}
			default:
				e.Status, e.Body, err = forward(r)
			}
			if err != nil {
				e.Status, e.Body, e.Dropped = http.StatusBadGateway, `{"error":"fixture unreachable"}`, false
			}
			e.State = state
			events = append(events, e)
			if len(observers) > 0 && observers[0] != nil {
				observers[0](e)
			}

			if e.Dropped {
				panic(http.ErrAbortHandler) // closes the connection with no response
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(e.Status)
			io.WriteString(w, e.Body)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /refund", handle("refund"))
	mux.HandleFunc("GET /status", handle("status"))
	if support {
		mux.HandleFunc("POST /close_ticket", handle("close_ticket"))
	}
	proxy := httptest.NewUnstartedServer(mux)
	// Go clients silently resend GETs and Idempotency-Key POSTs when a *reused*
	// connection dies. Never reusing one makes every drop visible to the harness.
	proxy.Config.SetKeepAlivesEnabled(false)
	proxy.Start()

	snapshot = func() (State, []Event) {
		mu.Lock()
		defer mu.Unlock()
		verified := State{Count: len(refunds), TicketClosed: state.TicketClosed}
		for _, amount := range refunds {
			verified.TotalCents += amount
		}
		return verified, slices.Clone(events)
	}
	closeFixture = func() {
		proxy.Close() // first: waits for in-flight calls that still need authority
		authority.Close()
	}
	return proxy.URL, snapshot, closeFixture, nil
}
