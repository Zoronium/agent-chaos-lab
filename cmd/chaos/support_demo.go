package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"agentchaoslab/internal/lab"
)

func supportDemo(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("support-demo", flag.ContinueOnError)
	flags.SetOutput(out)
	root := flags.String("out-dir", "runs", "save the report under this directory")
	cap := flags.Int("max-requests", 16, "shared replay decision cap")
	policy := flags.String("policy", "stable", "stable idempotency key or unkeyed baseline")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *cap < 1 || *cap > 64 || (*policy != "stable" && *policy != "unkeyed") {
		return errors.New("require 1–64 replay requests, a stable or unkeyed policy, and no positional arguments")
	}
	if err := os.MkdirAll(*root, 0700); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(*root, "chaos-replay-")
	if err != nil {
		return err
	}
	report, runErr := runSupportDemo(*cap, *policy == "stable")
	reportErr := writeNewFile(filepath.Join(dir, "report.json"), func(file io.Writer) error {
		return printJSON(file, report)
	})
	return errors.Join(runErr, reportErr, printJSON(out, report))
}

func runSupportDemo(cap int, stableKey bool) (benchmarkResult, error) {
	const harness = "scripted-support"
	report := benchmarkResult{Version: 1, Fixture: fixtureID, Backend: "deterministic-replay", RequestCap: cap, Trials: []harnessTrial{}}
	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	policy := func(ctx context.Context, endpoint, _ string) (bool, error) {
		var history []observedCall
		for {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if report.Calls >= cap {
				return false, errors.New("replay request cap exhausted")
			}
			report.Calls++
			action := supportReplayDecision(history)
			switch action {
			case "success":
				return true, nil
			case "stop":
				return false, nil
			}
			key := ""
			if action == "refund_key" {
				action = "refund"
				if stableKey {
					key = "chaos-refund-1234"
				}
			}
			result, _ := invokeFixture(client, endpoint, action, key)
			history = append(history, observedCall{name: "mcp__fixture__" + action, text: result})
		}
	}
	scenarios, err := selectScenarios("support-clean,support-outage")
	if err != nil {
		return report, err
	}
	for _, scenario := range scenarios {
		result, err := lab.RunSupportTrial(context.Background(), harness, scenario.faults, policy, 4*time.Second, nil, nil)
		if result.Harness != "" {
			report.Trials = append(report.Trials, harnessTrial{Scenario: scenario.name, Repetition: 1, Run: result})
		}
		if err != nil {
			report.Stopped = &stoppedTrial{Harness: harness, Scenario: scenario.name, Repetition: 1}
			return report, fmt.Errorf("%s: %w", scenario.name, err)
		}
	}
	return report, nil
}
