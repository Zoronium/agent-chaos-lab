package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"agentchaoslab/internal/explorer"
	"agentchaoslab/internal/lab"
)

const help = "usage: chaos <run|compare|fuzz|replay|check|explore|benchmark|tui|support-demo|metrics> [options]"
const fixtureID = "refund-v1"

type incident struct {
	Version   int           `json:"version"`
	Fixture   string        `json:"fixture"`
	Discovery lab.Discovery `json:"discovery"`
}

func main() {
	if err := command(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func command(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		_, err := fmt.Fprintln(out, help)
		return err
	}
	if args[0] == "worker" && len(args) == 1 {
		return work(out)
	}
	if args[0] == "mcp-fixture" && (len(args) == 2 || len(args) == 3 && args[2] == "support") {
		return serveFixtureTools(os.Stdin, out, args[1], len(args) == 3)
	}
	if args[0] == "benchmark" {
		return benchmark(args[1:], out)
	}
	if args[0] == "explore" {
		return exportExplorer(args[1:], out)
	}
	if args[0] == "tui" {
		return runTUI(args[1:], out)
	}
	if args[0] == "metrics" {
		return serveMetrics(args[1:], out)
	}
	if args[0] == "support-demo" {
		return supportDemo(args[1:], out)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	subprocess := flags.Bool("subprocess", false, "run the bundled policy in a separate process")
	var harness, scenario, file *string
	var budget *int
	switch args[0] {
	case "run":
		harness = flags.String("harness", "verify-retry", "scripted harness")
		scenario = flags.String("scenario", "compound", "clean or compound")
	case "compare":
	case "fuzz":
		harness = flags.String("harness", "verify-retry", "scripted harness")
		budget = flags.Int("budget", 64, "maximum fixture executions, including control and reduction")
		file = flags.String("out", "", "save incident to a new JSON file")
	case "replay":
		file = flags.String("incident", "", "path to a saved incident")
	case "check":
		file = flags.String("incident", "", "path to a saved incident")
		harness = flags.String("harness", "", "scripted harness (defaults to the recorded harness)")
	default:
		return errors.New(help)
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	policy := lab.ScriptedPolicy
	if *subprocess {
		policy = subprocessPolicy
	}
	run := lab.NewRunner(policy)

	switch args[0] {
	case "run":
		var faults []lab.Fault
		switch *scenario {
		case "compound":
			faults = compoundFaults()
		case "clean":
		default:
			return fmt.Errorf("unknown scenario %q", *scenario)
		}
		result, err := run(*harness, faults)
		if err != nil {
			return err
		}
		return printJSON(out, result)
	case "compare":
		return compare(out, run)
	case "fuzz":
		if *budget < 1 || *budget > 256 {
			return errors.New("budget must be between 1 and 256 executions")
		}
		found, err := lab.Discover(run, *harness, *budget)
		if err != nil {
			return fmt.Errorf("after %d fixture executions: %w", found.Executions, err)
		}
		result := incident{Version: 1, Fixture: fixtureID, Discovery: found}
		if *file != "" {
			if err := save(*file, result); err != nil {
				return err
			}
		}
		return printJSON(out, result)
	case "replay":
		return evaluateIncident(out, run, *file, "", true)
	case "check":
		return evaluateIncident(out, run, *file, *harness, false)
	}
	return errors.New(help)
}

func exportExplorer(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("explore", flag.ContinueOnError)
	path := flags.String("incident", "", "incident or benchmark JSON to open by default")
	destination := flags.String("out", "", "write HTML to a new file instead of stdout")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	payload := json.RawMessage("{}")
	if *path != "" {
		file, err := os.Open(*path)
		if err != nil {
			return err
		}
		defer file.Close()
		if err := decodeJSON(file, 1<<20, &payload); err != nil {
			return err
		}
		var header struct {
			Version   int             `json:"version"`
			Fixture   string          `json:"fixture"`
			Discovery json.RawMessage `json:"discovery"`
			Trials    []harnessTrial  `json:"trials"`
			Lanes     []struct {
				Trials []harnessTrial `json:"trials"`
			} `json:"lanes"`
		}
		if err := json.Unmarshal(payload, &header); err != nil {
			return err
		}
		hasTrials := len(header.Trials) > 0
		for _, lane := range header.Lanes {
			hasTrials = hasTrials || len(lane.Trials) > 0
		}
		if header.Version != 1 || header.Fixture != fixtureID || (len(header.Discovery) == 0 && !hasTrials) {
			return errors.New("unsupported incident or benchmark format")
		}
	}
	if *destination == "" {
		return explorer.Render(out, payload)
	}
	return writeNewFile(*destination, func(file io.Writer) error { return explorer.Render(file, payload) })
}

func printJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func save(path string, value incident) error {
	return writeNewFile(path, func(file io.Writer) error { return printJSON(file, value) })
}

func writeNewFile(path string, write func(io.Writer) error) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	writeErr := write(file)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

func decodeJSON(reader io.Reader, limit int64, value any) error {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > limit {
		return fmt.Errorf("JSON exceeds %d bytes", limit)
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("expected exactly one JSON value")
	}
	return nil
}

func evaluateIncident(out io.Writer, run lab.Runner, path, harness string, reproduce bool) error {
	if path == "" {
		return errors.New("an incident path is required (-incident)")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	var saved incident
	if err := decodeJSON(file, 1<<20, &saved); err != nil {
		return fmt.Errorf("read incident: %w", err)
	}
	if saved.Version != 1 || saved.Fixture != fixtureID || saved.Discovery.Result.Outcome != lab.DuplicateRefund {
		return errors.New("unsupported incident format or outcome")
	}
	want := saved.Discovery.Result
	if harness == "" {
		harness = want.Harness
	}
	got, err := run(harness, want.Faults)
	if err != nil {
		return err
	}
	if err := printJSON(out, got); err != nil {
		return err
	}
	if !reproduce {
		if got.Outcome != lab.Correct {
			return fmt.Errorf("regression check failed: %s reported success=%t, ledger=%+v", got.Outcome, got.ReportedSuccess, got.State)
		}
		return nil
	}
	if got.State != want.State || got.Outcome != want.Outcome || got.ReportedSuccess != want.ReportedSuccess {
		return fmt.Errorf("incident did not reproduce: expected %s %+v, got %s %+v", want.Outcome, want.State, got.Outcome, got.State)
	}
	return nil
}

type workerRequest struct {
	Version  int    `json:"version"`
	Endpoint string `json:"endpoint"`
	Harness  string `json:"harness"`
}

type workerResult struct {
	Version         int  `json:"version"`
	ReportedSuccess bool `json:"reported_success"`
}

func subprocessPolicy(ctx context.Context, endpoint, harness string) (bool, error) {
	binary, err := os.Executable()
	if err != nil {
		return false, err
	}
	data, err := json.Marshal(workerRequest{Version: 1, Endpoint: endpoint, Harness: harness})
	if err != nil {
		return false, err
	}
	child := exec.CommandContext(ctx, binary, "worker")
	child.Env = []string{}
	child.Stdin = strings.NewReader(string(data))
	stdout, err := child.Output()
	if err != nil {
		return false, fmt.Errorf("bundled worker: %w", err)
	}
	var result workerResult
	if err := decodeJSON(strings.NewReader(string(stdout)), 4096, &result); err != nil {
		return false, err
	}
	if result.Version != 1 {
		return false, errors.New("unsupported worker result version")
	}
	return result.ReportedSuccess, nil
}

func work(out io.Writer) error {
	var request workerRequest
	if err := decodeJSON(os.Stdin, 4096, &request); err != nil {
		return err
	}
	if request.Version != 1 {
		return errors.New("unsupported worker request version")
	}
	success, err := lab.ScriptedPolicy(context.Background(), request.Endpoint, request.Harness)
	if err != nil {
		return err
	}
	return printJSON(out, workerResult{Version: 1, ReportedSuccess: success})
}
