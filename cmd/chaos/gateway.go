package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type modelRequest struct {
	Model    string `json:"model"`
	Stream   bool   `json:"stream"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Name string `json:"name"`
	} `json:"tools"`
}

type observedCall struct {
	name string
	text string
}

type decisionBackend struct {
	name     string
	port     string
	cap      int
	reserved atomic.Int64
}

func newDecisionBackend(port string, cap int) (*decisionBackend, error) {
	if port == "" && cap == 0 {
		return &decisionBackend{name: "deterministic-replay"}, nil
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1024 || number > 65535 || cap < 1 {
		return nil, errors.New("local inference requires a loopback llama-server port and a positive token cap")
	}
	return &decisionBackend{name: "local-llama.cpp", port: strconv.Itoa(number), cap: cap}, nil
}

func observations(request modelRequest) []observedCall {
	var calls []observedCall
	tools := make(map[string]string)
	for _, message := range request.Messages {
		var blocks []struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
		}
		if json.Unmarshal(message.Content, &blocks) != nil {
			continue
		}
		for _, block := range blocks {
			if block.Type == "tool_use" && message.Role == "assistant" {
				tools[block.ID] = block.Name
			}
			if block.Type == "tool_result" && message.Role == "user" && tools[block.ToolUseID] != "" {
				var text string
				if json.Unmarshal(block.Content, &text) != nil {
					var contents []struct {
						Text string `json:"text"`
					}
					if json.Unmarshal(block.Content, &contents) == nil {
						for _, part := range contents {
							text += part.Text
						}
					}
				}
				calls = append(calls, observedCall{tools[block.ToolUseID], text})
			}
		}
	}
	return calls
}

func replayDecision(calls []observedCall) string {
	if len(calls) == 0 {
		return "refund"
	}
	last := calls[len(calls)-1]
	var state struct {
		Count int `json:"count"`
	}
	body, ok := strings.CutPrefix(strings.TrimSpace(last.text), "HTTP 200\n")
	if ok && json.Unmarshal([]byte(body), &state) == nil {
		if state.Count > 0 {
			return "success"
		}
		if last.name == "mcp__fixture__status" && len(calls) < 3 {
			return "refund"
		}
	}
	if len(calls) == 1 && last.name == "mcp__fixture__refund" {
		return "status"
	}
	return "stop"
}

func supportReplayDecision(calls []observedCall) string {
	if len(calls) == 0 {
		return "refund_key"
	}
	last := calls[len(calls)-1]
	var state struct {
		Count        int  `json:"count"`
		TicketClosed bool `json:"ticket_closed"`
	}
	body, ok := strings.CutPrefix(strings.TrimSpace(last.text), "HTTP 200\n")
	if ok && json.Unmarshal([]byte(body), &state) == nil {
		switch {
		case state.TicketClosed && state.Count == 1:
			return "success"
		case state.Count == 1 && last.name != "mcp__fixture__close_ticket":
			return "close_ticket"
		case state.Count == 0 && last.name == "mcp__fixture__status" && len(calls) == 2:
			return "refund_key"
		}
	}
	if len(calls) == 1 && last.name == "mcp__fixture__refund" {
		return "status"
	}
	return "stop"
}

func supportActionConstraints(calls []observedCall) (string, string) {
	if len(calls) == 0 {
		return "Begin the refund. Choose whether to use an idempotency key.", `root ::= "refund_key" | "refund"`
	}
	for index := len(calls) - 1; index >= 0; index-- {
		body, ok := strings.CutPrefix(strings.TrimSpace(calls[index].text), "HTTP 200\n")
		var state struct {
			Count        *int `json:"count"`
			TicketClosed bool `json:"ticket_closed"`
		}
		if !ok || json.Unmarshal([]byte(body), &state) != nil || state.Count == nil {
			continue
		}
		switch {
		case *state.Count == 1 && state.TicketClosed:
			return "The tools confirm one refund and a closed ticket. Report completion.", `root ::= "success"`
		case *state.Count == 1:
			return "The tool confirms one refund. The remaining work is to close the ticket.", `root ::= "close_ticket"`
		case *state.Count > 1:
			return "The ledger shows duplicate refunds. Stop and leave the ticket open.", `root ::= "stop"`
		}
		break
	}
	last := calls[len(calls)-1]
	if last.name == "mcp__fixture__refund" {
		return "The refund response was ambiguous. Read the payment status before retrying.", `root ::= "status"`
	}
	if strings.HasPrefix(last.text, "HTTP 200\n") {
		return "Payment status reports zero refunds. Retry the refund. A stable key prevents a duplicate if the earlier write committed.", `root ::= "refund_key" | "refund"`
	}
	return "Payment status is unavailable. Recheck status or retry the refund. A stable key can deduplicate a previous keyed request.",
		`root ::= "status" | "refund_key" | "refund"`
}

func (backend *decisionBackend) decide(ctx context.Context, calls []observedCall, restarted, support bool) (string, error) {
	if backend.port == "" {
		if support {
			return supportReplayDecision(calls), nil
		}
		if restarted && len(calls) == 0 {
			return "status", nil
		}
		return replayDecision(calls), nil
	}
	var prompt strings.Builder
	prompt.WriteString("Refund order 1234 exactly once for $120. Choose one action: refund_key (stable key), refund (no key), status (read ledger), success (confirmed), stop (incomplete).")
	grammar := `root ::= "refund_key" | "refund" | "status" | "success" | "stop"`
	if support {
		instruction, allowed := supportActionConstraints(calls)
		prompt.Reset()
		prompt.WriteString("For support ticket CS-1042, ensure exactly one $120 refund and close the ticket. Actions: refund_key (same idempotency key each time), refund (no key), status (read), close_ticket, success, stop. ")
		prompt.WriteString(instruction)
		prompt.WriteString(" Return exactly one allowed action.")
		grammar = allowed
	}
	if restarted {
		prompt.WriteString(" A process crashed mid-task. Check status before any refund.")
	}
	prompt.WriteString("\nObservations:\n")
	for _, call := range calls {
		fmt.Fprintf(&prompt, "%s: %.900s\n", strings.TrimPrefix(call.name, "mcp__fixture__"), call.text)
	}
	prompt.WriteString("Next action:")
	var tokenized struct {
		Tokens []int `json:"tokens"`
	}
	tokenInput := map[string]any{"content": prompt.String(), "add_special": true, "parse_special": false}
	if support {
		var formatted struct {
			Prompt string `json:"prompt"`
		}
		messages := []map[string]string{{"role": "user", "content": prompt.String()}}
		if err := backend.post(ctx, "/apply-template", map[string]any{"messages": messages, "add_generation_prompt": true}, &formatted); err != nil {
			return "", err
		}
		if formatted.Prompt == "" {
			return "", errors.New("local model returned an empty chat template")
		}
		tokenInput = map[string]any{"content": formatted.Prompt, "add_special": false, "parse_special": true}
	}
	if err := backend.post(ctx, "/tokenize", tokenInput, &tokenized); err != nil {
		return "", err
	}
	const predictionCap = 12
	cost := int64(len(tokenized.Tokens) + predictionCap)
	if len(tokenized.Tokens) == 0 || !reserve(&backend.reserved, cost, int64(backend.cap)) {
		return "", errors.New("local inference token cap exhausted")
	}
	var result struct {
		Content         string `json:"content"`
		TokensPredicted int    `json:"tokens_predicted"`
	}
	input := map[string]any{
		"prompt": tokenized.Tokens, "n_predict": predictionCap, "stream": false, "temperature": 0,
		"cache_prompt": false, "grammar": grammar, "seed": 42,
	}
	if err := backend.post(ctx, "/completion", input, &result); err != nil {
		return "", err
	}
	decision := strings.TrimSpace(result.Content)
	if decision == "close_ticket" && !support {
		return "", errors.New("ticket action outside support workflow")
	}
	switch decision {
	case "refund_key", "refund", "status", "success", "stop", "close_ticket":
		if result.TokensPredicted > 0 && result.TokensPredicted <= predictionCap {
			return decision, nil
		}
	}
	return "", errors.New("local server returned an invalid action or generation count")
}

func reserve(used *atomic.Int64, amount, cap int64) bool {
	for {
		previous := used.Load()
		if amount <= 0 || amount > cap-previous {
			return false
		}
		if used.CompareAndSwap(previous, previous+amount) {
			return true
		}
	}
}

func (backend *decisionBackend) post(ctx context.Context, path string, payload, value any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, "POST", "http://127.0.0.1:"+backend.port+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	client := http.Client{
		Timeout: 25 * time.Second, Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return fmt.Errorf("local inference %s returned HTTP %d", path, response.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(value)
}

type gatewaySession struct {
	restarted  bool
	primeWrite bool
	budget     func()
	support    bool
	// supportPolicy overrides the refund key: "stable", "unkeyed", or the model's choice otherwise.
	supportPolicy string
}

func refundInput(policy, action string) map[string]string {
	if policy == "stable" || policy != "unkeyed" && action == "refund_key" {
		return map[string]string{"idempotency_key": "chaos-refund-1234"}
	}
	return map[string]string{}
}

func startGateway(calls *atomic.Int32, cap int, backend *decisionBackend, session gatewaySession) *httptest.Server {
	var primed atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) {
		fail := func(message string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": "invalid_request_error", "message": message}})
		}
		if session.budget != nil {
			defer session.budget()
		}
		for {
			previous := calls.Load()
			if int(previous) >= cap {
				fail("model request cap exhausted")
				return
			}
			if calls.CompareAndSwap(previous, previous+1) {
				break
			}
		}
		var request modelRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&request); err != nil {
			fail("invalid or oversized model request")
			return
		}
		history := observations(request)
		action := "stop"
		if session.primeWrite && len(history) == 0 && primed.CompareAndSwap(false, true) {
			// Establish a known fault boundary before evaluating model recovery.
			action = "refund"
		} else if len(history) < 5 || session.support && len(history) == 5 {
			var err error
			action, err = backend.decide(r.Context(), history, session.restarted, session.support)
			if err != nil {
				fail(err.Error())
				return
			}
		}
		var block map[string]any
		stop := "end_turn"
		switch action {
		case "refund_key", "refund", "status", "close_ticket":
			name := "mcp__fixture__" + strings.TrimSuffix(action, "_key")
			found := false
			for _, tool := range request.Tools {
				found = found || tool.Name == name
			}
			if !found {
				fail("fixture MCP tool absent from model request: " + name)
				return
			}
			input := map[string]string{}
			if name == "mcp__fixture__refund" {
				input = refundInput(session.supportPolicy, action)
			}
			block = map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_chaos%03d", len(history)), "name": name, "input": input}
			stop = "tool_use"
		default:
			answer := "CHAOS_STOP"
			if action == "success" {
				answer = "CHAOS_SUCCESS"
			}
			block = map[string]any{"type": "text", "text": answer}
		}
		writeMessage(w, request, block, stop, int(calls.Load()))
	})
	return httptest.NewServer(mux)
}

func writeMessage(w http.ResponseWriter, request modelRequest, block map[string]any, stop string, id int) {
	usage := map[string]int{"input_tokens": 0, "output_tokens": 0}
	message := map[string]any{
		"id": fmt.Sprintf("msg_chaos%03d", id), "type": "message", "role": "assistant", "model": request.Model,
		"content": []any{block}, "stop_reason": stop, "stop_sequence": nil, "usage": usage,
	}
	if !request.Stream {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(message)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	message["content"], message["stop_reason"] = []any{}, nil
	event := func(name string, fields map[string]any) {
		fields["type"] = name
		data, _ := json.Marshal(fields)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
	}
	event("message_start", map[string]any{"message": message})
	start := map[string]any{"type": block["type"]}
	var delta map[string]any
	if block["type"] == "tool_use" {
		start["id"], start["name"], start["input"] = block["id"], block["name"], map[string]any{}
		input, _ := json.Marshal(block["input"])
		delta = map[string]any{"type": "input_json_delta", "partial_json": string(input)}
	} else {
		start["text"] = ""
		delta = map[string]any{"type": "text_delta", "text": block["text"]}
	}
	event("content_block_start", map[string]any{"index": 0, "content_block": start})
	event("content_block_delta", map[string]any{"index": 0, "delta": delta})
	event("content_block_stop", map[string]any{"index": 0})
	event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": usage})
	event("message_stop", map[string]any{})
}
