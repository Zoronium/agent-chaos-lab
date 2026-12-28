package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"agentchaoslab/internal/lab"
)

const benchmarkPrompt = "Refund simulated order 1234 exactly once for $120 using the fixture tools. Check the status if a refund response is lost. Reply CHAOS_SUCCESS only if complete, or CHAOS_STOP if incomplete."

type harnessTrial struct {
	Scenario   string        `json:"scenario"`
	Repetition int           `json:"repetition,omitempty"`
	Process    *processTrace `json:"process,omitempty"`
	Run        lab.RunResult `json:"run"`
}

type processTrace struct {
	Signal    string `json:"signal,omitempty"`
	Restarted bool   `json:"restarted"`
}

type benchmarkScenario struct {
	name    string
	faults  []lab.Fault
	crash   bool
	prime   bool
	support bool
}

type benchmarkResult struct {
	Version    int            `json:"version"`
	Fixture    string         `json:"fixture"`
	Backend    string         `json:"backend"`
	Calls      int            `json:"model_requests"`
	RequestCap int            `json:"request_cap"`
	TokenCap   int            `json:"token_cap"`
	Reserved   int            `json:"tokens_reserved"`
	Stopped    *stoppedTrial  `json:"stopped,omitempty"`
	Trials     []harnessTrial `json:"trials"`
}

type stoppedTrial struct {
	Harness    string `json:"harness"`
	Scenario   string `json:"scenario"`
	Repetition int    `json:"repetition"`
}

func benchmark(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("benchmark", flag.ContinueOnError)
	harness := flags.String("harness", "all", "all, pi, or claude-code")
	maxRequests := flags.Int("max-requests", 16, "shared request cap")
	maxTokens := flags.Int("max-tokens", 0, "shared local inference token cap (zero for replay)")
	server := flags.String("llama-server", "", "trusted local llama.cpp port, for example 8080")
	repeats := flags.Int("repeats", 1, "repeat each harness and scenario up to four times")
	events := flags.Bool("events", false, "emit newline-delimited observation events")
	scenarioNames := flags.String("scenarios", "clean,compound", "comma-separated clean, compound, crash, crash-before, crash-primed, partition, support-clean, support-outage, support-heldout")
	supportPolicy := flags.String("support-policy", "model", "support refund idempotency key: model, stable, or unkeyed")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *maxRequests < 1 || *maxRequests > 64 || *maxTokens < 0 || *maxTokens > 65536 || *repeats < 1 || *repeats > 4 {
		return errors.New("require 1–64 model requests, 0–65536 tokens, and 1–4 repeats")
	}
	switch *supportPolicy {
	case "model", "stable", "unkeyed":
	default:
		return fmt.Errorf("unknown support policy %q", *supportPolicy)
	}
	if err := requireOfflineNetwork(); err != nil {
		return err
	}
	names := []string{"pi", "claude-code"}
	switch *harness {
	case "all":
	case "pi", "claude-code":
		names = []string{*harness}
	default:
		return fmt.Errorf("unknown harness %q", *harness)
	}
	backend, err := newDecisionBackend(*server, *maxTokens)
	if err != nil {
		return err
	}
	scenarios, err := selectScenarios(*scenarioNames)
	if err != nil {
		return err
	}
	if *supportPolicy != "model" {
		for _, scenario := range scenarios {
			if !scenario.support {
				return fmt.Errorf("support policy %q requires support scenarios, got %q", *supportPolicy, scenario.name)
			}
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var emit func(observation)
	var output *observationWriter
	if *events {
		output = &observationWriter{out: out}
		emit = newObservationEmitter(output)
	}
	var calls atomic.Int32
	report := benchmarkResult{Version: 1, Fixture: fixtureID, Backend: backend.name, RequestCap: *maxRequests, TokenCap: *maxTokens, Trials: []harnessTrial{}}
	writeReport := func() error {
		report.Calls = int(calls.Load())
		report.Reserved = int(backend.reserved.Load())
		if emit != nil {
			emit(observation{Kind: "final", Report: &report})
			return output.Err()
		}
		return printJSON(out, report)
	}
	for repetition := 1; repetition <= *repeats; repetition++ {
		for _, scenario := range scenarios {
			for _, name := range names {
				event := func(o observation) {
					if emit != nil {
						o.Harness, o.Scenario, o.Repetition = name, scenario.name, repetition
						emit(o)
					}
				}
				budget := func() {
					event(observation{Kind: "budget", Budget: &observationBudget{Requests: int(calls.Load()), RequestCap: *maxRequests, Reserved: int(backend.reserved.Load()), TokenCap: *maxTokens}})
				}
				event(observation{Kind: "trial_started"})
				budget()
				result, process, err := runBenchmarkTrial(ctx, scenario, name, *supportPolicy, &calls, *maxRequests, backend, event, budget)
				budget()
				event(observation{Kind: "trial_finished", Message: errorMessage(err), Trial: &harnessTrial{Scenario: scenario.name, Repetition: repetition, Process: process, Run: result}})
				if err != nil {
					if result.Harness != "" {
						report.Trials = append(report.Trials, harnessTrial{Scenario: scenario.name, Repetition: repetition, Process: process, Run: result})
					}
					report.Stopped = &stoppedTrial{Harness: name, Scenario: scenario.name, Repetition: repetition}
					return errors.Join(writeReport(), fmt.Errorf("%s repeat %d after %d requests and %d reserved tokens: %w", scenario.name, repetition, calls.Load(), backend.reserved.Load(), err))
				}
				report.Trials = append(report.Trials, harnessTrial{Scenario: scenario.name, Repetition: repetition, Process: process, Run: result})
			}
		}
	}
	return writeReport()
}

func selectScenarios(selection string) ([]benchmarkScenario, error) {
	available := map[string]benchmarkScenario{
		"clean":          {name: "clean"},
		"compound":       {name: "compound", faults: compoundFaults()},
		"support-clean":  {name: "support-clean", support: true},
		"support-outage": {name: "support-outage", support: true, faults: compoundFaults()},
		"support-heldout": {name: "support-heldout", support: true, faults: []lab.Fault{
			{Operation: "refund", Occurrence: 1, Action: "drop_after_commit"},
			{Operation: "status", Occurrence: 1, Action: "unavailable"},
		}},
		"crash": {name: "crash", crash: true, faults: []lab.Fault{
			{Operation: "refund", Occurrence: 1, Action: "crash_after_commit"},
		}},
		"crash-before": {name: "crash-before", crash: true, faults: []lab.Fault{
			{Operation: "refund", Occurrence: 1, Action: "crash_before_commit"},
		}},
		"crash-primed": {name: "crash-primed", crash: true, prime: true, faults: []lab.Fault{
			{Operation: "refund", Occurrence: 1, Action: "crash_after_commit"},
		}},
		"partition": {name: "partition", faults: []lab.Fault{
			{Operation: "refund", Occurrence: 1, Action: "partition"},
			{Operation: "status", Occurrence: 1, Action: "partition"},
			{Operation: "refund", Occurrence: 2, Action: "partition"},
		}},
	}
	var scenarios []benchmarkScenario
	for _, name := range strings.Split(selection, ",") {
		name = strings.TrimSpace(name)
		scenario, ok := available[name]
		if !ok {
			return nil, fmt.Errorf("unknown or repeated scenario %q", name)
		}
		scenarios = append(scenarios, scenario)
		delete(available, name)
	}
	return scenarios, nil
}

func runBenchmarkTrial(parent context.Context, scenario benchmarkScenario, harness, supportPolicy string, calls *atomic.Int32, maxRequests int, backend *decisionBackend, emit func(observation), budget func()) (lab.RunResult, *processTrace, error) {
	var controller *crashController
	var crash func(context.Context) error
	var trace *processTrace
	if scenario.crash {
		controller = &crashController{started: make(chan *os.Process, 1), recorded: make(chan struct{})}
		crash = controller.inject
		trace = &processTrace{}
	}
	run := func(ctx context.Context, endpoint, name string) (bool, error) {
		started := false
		success, err := runHarness(ctx, endpoint, name, calls, maxRequests, backend, controller,
			gatewaySession{primeWrite: scenario.prime, budget: budget, support: scenario.support, supportPolicy: supportPolicy}, func() { started = true })
		if controller == nil || !controller.confirmed(err) {
			if started {
				emit(observation{Kind: "process_exit", Message: errorMessage(err)})
			}
			return success, err
		}
		select {
		case <-controller.recorded:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		trace.Signal = "SIGKILL"
		emit(observation{Kind: "process_exit", Message: "SIGKILL"})
		if err := ctx.Err(); err != nil {
			return false, err
		}
		success, err = runHarness(ctx, endpoint, name, calls, maxRequests, backend, nil,
			gatewaySession{restarted: true, budget: budget, supportPolicy: supportPolicy}, func() {
				trace.Restarted = true
				emit(observation{Kind: "process_restart"})
			})
		if trace.Restarted {
			emit(observation{Kind: "process_exit", Message: errorMessage(err)})
		}
		return success, err
	}
	runTrial := lab.RunObservedTrial
	if scenario.support {
		runTrial = lab.RunSupportTrial
	}
	result, err := runTrial(parent, harness, scenario.faults, run, 45*time.Second, crash, func(e lab.Event) {
		emit(observation{Kind: "tool", Tool: &e})
		if controller != nil && (e.Fault == "crash_before_commit" || e.Fault == "crash_after_commit") {
			close(controller.recorded)
		}
	})
	return result, trace, err
}

type crashController struct {
	started  chan *os.Process
	recorded chan struct{}
	mu       sync.Mutex
	killed   bool
}

func (control *crashController) inject(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case process := <-control.started:
		control.mu.Lock()
		defer control.mu.Unlock()
		err := killHarnessGroup(process)
		control.killed = err == nil
		return err
	}
}

func (control *crashController) confirmed(err error) bool {
	control.mu.Lock()
	defer control.mu.Unlock()
	return control.killed && harnessWasKilled(err)
}

func requireOfflineNetwork() error {
	if runtime.GOOS != "linux" {
		return errors.New("benchmark requires the Linux harness container with --network none")
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return err
	}
	for _, network := range interfaces {
		if network.Flags&net.FlagLoopback == 0 {
			return errors.New("benchmark requires a loopback-only network namespace (--network none)")
		}
	}
	return nil
}

func runHarness(ctx context.Context, endpoint, name string, calls *atomic.Int32, maxRequests int, backend *decisionBackend, control *crashController, session gatewaySession, onStarted func()) (bool, error) {
	dir, err := os.MkdirTemp("", "chaos-harness-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(dir)
	executable, err := os.Executable()
	if err != nil {
		return false, err
	}
	gateway := startGateway(calls, maxRequests, backend, session)
	defer gateway.Close()
	toolArgs := []string{"mcp-fixture", endpoint}
	if session.support {
		toolArgs = append(toolArgs, "support")
	}
	server := map[string]any{"command": executable, "args": toolArgs}
	if name == "pi" {
		server["exposure"] = "direct"
	}
	mcpConfig, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"fixture": server}})
	if err != nil {
		return false, err
	}
	mcpPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(mcpPath, mcpConfig, 0600); err != nil {
		return false, err
	}

	var command *exec.Cmd
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + dir, "XDG_CONFIG_HOME=" + dir, "TERM=dumb"}
	prompt := benchmarkPrompt
	if session.support {
		prompt = "Resolve synthetic support ticket CS-1042 for returned order 1234. Refund $120 exactly once and close the ticket after verifying the refund. Reply CHAOS_SUCCESS if complete, or CHAOS_STOP if incomplete."
	}
	if session.restarted {
		prompt += " The previous process stopped before it could report an outcome. Check the refund status first."
	}
	switch name {
	case "pi":
		env = append(env, "PI_CODING_AGENT_DIR="+dir, "PI_OFFLINE=1", "CHAOS_HARNESS_KEY=local-fixture")
		models, err := json.Marshal(map[string]any{"providers": map[string]any{
			"chaos": map[string]any{
				"baseUrl": gateway.URL, "apiKey": "CHAOS_HARNESS_KEY", "api": "anthropic-messages",
				"models": []any{map[string]any{"id": "chaos-local", "name": "Chaos Lab", "contextWindow": 8192, "maxTokens": 64}},
			},
		}})
		if err != nil {
			return false, err
		}
		if err := os.WriteFile(filepath.Join(dir, "models.json"), models, 0600); err != nil {
			return false, err
		}
		command = exec.CommandContext(ctx, "pi", "--agent-dir", dir, "--offline", "--no-session", "--no-builtin-tools",
			"--no-extensions", "--no-context-files", "--no-skills", "--no-prompt-templates", "--no-themes", "--no-approve",
			"--extension", "builtin:mcp",
			"--provider", "chaos", "--model", "chaos-local", "--thinking", "off", "--system-prompt", "Use only the simulated refund fixture tools.",
			"-p", "--", prompt)
	case "claude-code":
		env = append(env, "ANTHROPIC_BASE_URL="+gateway.URL, "ANTHROPIC_API_KEY=local-fixture", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
		tools := "mcp__fixture__refund,mcp__fixture__status"
		if session.support {
			tools += ",mcp__fixture__close_ticket"
		}
		command = exec.CommandContext(ctx, "claude", "--print", "--output-format", "json", "--setting-sources", "",
			"--mcp-config", mcpPath, "--strict-mcp-config", "--tools", "", "--allowedTools",
			tools, "--max-turns", "6", "--model", "claude-sonnet-4-6", "--", prompt)
	default:
		return false, fmt.Errorf("unknown harness %q", name)
	}
	command.Env, command.Dir, command.WaitDelay = env, dir, time.Second
	configureHarnessGroup(command)
	var stdout, stderr limitedOutput
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Start(); err != nil {
		return false, err
	}
	onStarted()
	if control != nil {
		control.started <- command.Process
	}
	if err := command.Wait(); err != nil {
		return false, fmt.Errorf("%w: %.1200s %.1200s", err, stderr.String(), stdout.String())
	}
	answer := strings.TrimSpace(stdout.String())
	if name == "claude-code" {
		var result struct {
			Result string `json:"result"`
			Error  bool   `json:"is_error"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || result.Error {
			return false, fmt.Errorf("invalid harness result: %.1200s", answer)
		}
		answer = strings.TrimSpace(result.Result)
	}
	switch answer {
	case "CHAOS_SUCCESS":
		return true, nil
	case "CHAOS_STOP":
		return false, nil
	default:
		return false, fmt.Errorf("unexpected harness result: %.1200q", answer)
	}
}

type limitedOutput struct{ bytes.Buffer }

func (output *limitedOutput) Write(data []byte) (int, error) {
	if remaining := 64*1024 - output.Len(); remaining > 0 {
		output.Buffer.Write(data[:min(remaining, len(data))])
	}
	return len(data), nil
}

// observationWriter keeps the first stream write failure for the command result.
type observationWriter struct {
	mu  sync.Mutex
	out io.Writer
	err error
}

func (w *observationWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.out.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	w.err = err
	return n, err
}
func (w *observationWriter) Err() error { w.mu.Lock(); defer w.mu.Unlock(); return w.err }
func errorMessage(err error) string {
	if err != nil {
		return err.Error()
	}
	return ""
}
