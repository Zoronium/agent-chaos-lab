package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

type rpcCall struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func serveFixtureTools(in io.Reader, out io.Writer, endpoint string, support bool) error {
	origin, err := url.Parse(endpoint)
	if err != nil || origin.Scheme != "http" || origin.Hostname() != "127.0.0.1" ||
		origin.Port() == "" || origin.Path != "" || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" {
		return fmt.Errorf("tools require a loopback fixture origin")
	}
	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport, Timeout: 2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	encoder := json.NewEncoder(out)
	scanner := bufio.NewScanner(in)
	used := 0
	for scanner.Scan() {
		var request rpcCall
		if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
			return err
		}
		if len(request.ID) == 0 {
			continue
		}
		reply := map[string]any{"jsonrpc": "2.0", "id": request.ID}
		switch request.Method {
		case "initialize":
			var handshake struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			if err := json.Unmarshal(request.Params, &handshake); err != nil {
				return err
			}
			reply["result"] = map[string]any{
				"protocolVersion": handshake.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]string{"name": "chaos-refund-fixture", "version": "1.0.0"},
			}
		case "tools/list":
			tools := []any{
				map[string]any{"name": "refund", "description": "Submit the simulated $120 refund", "inputSchema": map[string]any{
					"type": "object", "properties": map[string]any{"idempotency_key": map[string]string{"type": "string"}}, "additionalProperties": false,
				}},
				map[string]any{"name": "status", "description": "Read the simulated refund status", "inputSchema": map[string]any{
					"type": "object", "properties": map[string]any{}, "additionalProperties": false,
				}},
			}
			if support {
				tools = append(tools, map[string]any{"name": "close_ticket", "description": "Resolve the simulated support ticket after one verified refund", "inputSchema": map[string]any{
					"type": "object", "properties": map[string]any{}, "additionalProperties": false,
				}})
			}
			reply["result"] = map[string]any{"tools": tools}
		case "tools/call":
			var arguments struct {
				Name string `json:"name"`
				Args struct {
					Key string `json:"idempotency_key"`
				} `json:"arguments"`
			}
			if err := json.Unmarshal(request.Params, &arguments); err != nil {
				return err
			}
			message, failed := "tool call budget exhausted", true
			if arguments.Name == "close_ticket" && !support {
				message = "unknown tool"
			} else if used < 6 {
				used++
				message, failed = invokeFixture(client, endpoint, arguments.Name, arguments.Args.Key)
			}
			reply["result"] = map[string]any{"isError": failed, "content": []any{map[string]string{"type": "text", "text": message}}}
		case "ping":
			reply["result"] = map[string]any{}
		default:
			reply["error"] = map[string]any{"code": -32601, "message": "Method not found"}
		}
		if err := encoder.Encode(reply); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func invokeFixture(client *http.Client, endpoint, tool, idempotencyKey string) (string, bool) {
	method := http.MethodGet
	switch tool {
	case "refund", "close_ticket":
		method = http.MethodPost
	case "status":
	default:
		return "unknown tool", true
	}
	request, err := http.NewRequest(method, endpoint+"/"+tool, nil)
	if err != nil {
		return "invalid fixture request", true
	}
	if idempotencyKey != "" && tool == "refund" {
		request.Header.Set("Idempotency-Key", idempotencyKey)
	}
	response, err := client.Do(request)
	if err != nil {
		return "fixture response lost", true
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	if err != nil {
		return "fixture response unreadable", true
	}
	return fmt.Sprintf("HTTP %d\n%s", response.StatusCode, body), response.StatusCode != 200
}
