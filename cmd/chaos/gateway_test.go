package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLocalBudgetStopsBeforeCompletion(t *testing.T) {
	var completions atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /tokenize", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"tokens":[1,2,3]}`)
	})
	mux.HandleFunc("POST /completion", func(w http.ResponseWriter, r *http.Request) {
		completions.Add(1)
		var input struct {
			Prompt    []int `json:"prompt"`
			MaxOutput int   `json:"n_predict"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.Prompt) != 3 || input.MaxOutput != 12 {
			t.Errorf("wrong bounded completion request: %+v, %v", input, err)
		}
		fmt.Fprint(w, `{"content":"status","tokens_predicted":2}`)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	endpoint, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := newDecisionBackend(endpoint.Port(), 29)
	if err != nil {
		t.Fatal(err)
	}
	if action, err := backend.decide(context.Background(), nil, false, false); action != "status" || err != nil {
		t.Fatalf("first action = %q, %v", action, err)
	}
	if _, err := backend.decide(context.Background(), nil, false, false); err == nil {
		t.Fatal("second action exceeded the token budget")
	}
	if completions.Load() != 1 || backend.reserved.Load() != 15 {
		t.Fatalf("got %d completions and %d reserved tokens", completions.Load(), backend.reserved.Load())
	}
}

func TestSupportTemplateTokensCountBeforeInference(t *testing.T) {
	var completions atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /apply-template", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"prompt":"formatted support task"}`)
	})
	mux.HandleFunc("POST /tokenize", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Content      string `json:"content"`
			ParseSpecial bool   `json:"parse_special"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Content != "formatted support task" || !input.ParseSpecial {
			t.Errorf("unexpected tokenization request: %+v, %v", input, err)
		}
		fmt.Fprint(w, `{"tokens":[1,2,3,4]}`)
	})
	mux.HandleFunc("POST /completion", func(http.ResponseWriter, *http.Request) {
		completions.Add(1)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	endpoint, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := newDecisionBackend(endpoint.Port(), 15)
	if err != nil {
		t.Fatal(err)
	}
	_, err = backend.decide(context.Background(), nil, false, true)
	if err == nil || !strings.Contains(err.Error(), "token cap exhausted") || completions.Load() != 0 || backend.reserved.Load() != 0 {
		t.Fatalf("template tokens did not stop inference: %v", err)
	}
}

func TestGatewayRequestCap(t *testing.T) {
	backend, err := newDecisionBackend("", 0)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	gateway := startGateway(&calls, 1, backend, gatewaySession{})
	defer gateway.Close()
	for _, want := range []int{200, 400} {
		response, err := gateway.Client().Post(gateway.URL+"/v1/messages", "application/json",
			strings.NewReader(`{"model":"test","tools":[{"name":"mcp__fixture__refund"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, response.Body)
		response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("got HTTP %d, want %d", response.StatusCode, want)
		}
	}
	if calls.Load() != 1 || backend.reserved.Load() != 0 {
		t.Fatalf("got %d requests and %d reserved tokens", calls.Load(), backend.reserved.Load())
	}
}

func TestRefundInput(t *testing.T) {
	for _, c := range []struct {
		policy, action string
		keyed          bool
	}{
		{"", "refund", false}, {"", "refund_key", true},
		{"model", "refund", false}, {"model", "refund_key", true},
		{"stable", "refund", true}, {"stable", "refund_key", true},
		{"unkeyed", "refund", false}, {"unkeyed", "refund_key", false},
	} {
		if got := refundInput(c.policy, c.action)["idempotency_key"] != ""; got != c.keyed {
			t.Errorf("refundInput(%q, %q) keyed = %v, want %v", c.policy, c.action, got, c.keyed)
		}
	}
}

func TestSupportGuardRequiresToolEvidence(t *testing.T) {
	_, first := supportActionConstraints(nil)
	if strings.Contains(first, `"success"`) || strings.Contains(first, `"close_ticket"`) {
		t.Fatalf("permitted premature action: %s", first)
	}
	calls := []observedCall{{name: "mcp__fixture__refund", text: "HTTP 200\n{\"count\":1}"}}
	_, afterRefund := supportActionConstraints(calls)
	if !strings.Contains(afterRefund, `"close_ticket"`) || strings.Contains(afterRefund, `"success"`) {
		t.Fatalf("wrong actions after refund: %s", afterRefund)
	}
	calls = append(calls, observedCall{name: "mcp__fixture__close_ticket", text: "HTTP 200\n{\"count\":1,\"ticket_closed\":true}"})
	_, afterClose := supportActionConstraints(calls)
	if !strings.Contains(afterClose, `"success"`) {
		t.Fatalf("completion is missing after ticket closes: %s", afterClose)
	}
}
