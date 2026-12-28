package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type replayConfig struct {
	Harness, Scenario, Image, OutputDir string
	Repeats, RequestCap                 int
}

func superviseReplay(ctx context.Context, cfg replayConfig, publish func(observation)) (runDir string, err error) {
	switch cfg.Harness {
	case "all", "pi", "claude-code":
	default:
		return "", fmt.Errorf("unknown harness %q", cfg.Harness)
	}
	control := "clean"
	if cfg.Scenario == "support-outage" {
		control = "support-clean"
	}
	scenarios, err := selectScenarios(control + "," + cfg.Scenario)
	if err != nil || len(scenarios) != 2 {
		return "", fmt.Errorf("expected a single fault scenario, got %q", cfg.Scenario)
	}
	if cfg.Repeats < 1 || cfg.Repeats > 4 || cfg.RequestCap < 1 || cfg.RequestCap > 64 {
		return "", errors.New("require 1–64 model requests and 1–4 repeats")
	}
	if cfg.Image == "" || strings.HasPrefix(cfg.Image, "-") || strings.TrimSpace(cfg.Image) != cfg.Image {
		return "", fmt.Errorf("invalid replay image %q", cfg.Image)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if cfg.OutputDir != "" {
		if err := os.MkdirAll(cfg.OutputDir, 0700); err != nil {
			return "", err
		}
	}
	runDir, err = os.MkdirTemp(cfg.OutputDir, "chaos-replay-")
	if err != nil {
		return "", err
	}

	stream := replayJournal{
		partial: benchmarkResult{Version: 1, Fixture: fixtureID, Backend: "deterministic-replay", RequestCap: cfg.RequestCap, Trials: []harnessTrial{}},
	}
	var journal *os.File
	defer func() {
		report := stream.final
		if report == nil {
			report = &stream.partial
			report.Stopped = &stream.active
			err = errors.Join(err, errors.New("replay ended without a final report"))
			if journal != nil {
				event := observation{Sequence: stream.sequence + 1, ElapsedMS: stream.elapsed, Kind: "final", Message: err.Error(), Report: report}
				if writeErr := json.NewEncoder(journal).Encode(event); writeErr != nil {
					err = errors.Join(err, writeErr)
				} else if publish != nil {
					publish(event)
				}
			}
		}
		if journal != nil {
			err = errors.Join(err, journal.Close())
		}
		path := filepath.Join(runDir, "report.json")
		file, openErr := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if openErr != nil {
			err = errors.Join(err, openErr)
			return
		}
		err = errors.Join(err, printJSON(file, report), file.Close())
	}()
	journal, err = os.OpenFile(filepath.Join(runDir, "events.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return runDir, err
	}

	// Bound creation independently so cancellation can still recover the ID
	// from a create that is already in flight.
	output, err := replayDocker(30*time.Second, "create", "--pull", "never", "--network", "none", "--init",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--label", "agent-chaos-lab.run="+filepath.Base(runDir), "--", cfg.Image, "benchmark", "--events",
		"--harness", cfg.Harness, "--scenarios", scenarios[0].name+","+scenarios[1].name,
		"--repeats", strconv.Itoa(cfg.Repeats), "--max-requests", strconv.Itoa(cfg.RequestCap), "--max-tokens", "0")
	if err != nil {
		return runDir, errors.Join(ctx.Err(), err)
	}
	id := strings.TrimSpace(output)
	if decoded, err := hex.DecodeString(id); err != nil || len(decoded) != 32 {
		return runDir, errors.New("docker create did not return a full container ID")
	}
	defer func() {
		_, removeErr := replayDocker(5*time.Second, "rm", id)
		if removeErr != nil {
			// Removing without force first preserves exit diagnostics and avoids
			// killing a container unless the owned worker is still stuck.
			_, forceErr := replayDocker(5*time.Second, "rm", "--force", id)
			err = errors.Join(err, removeErr, forceErr)
		}
	}()
	if err := ctx.Err(); err != nil {
		return runDir, err
	}

	ctx, cancelRun := context.WithTimeout(ctx, 20*time.Minute)
	defer cancelRun()
	reader, writer, err := os.Pipe()
	if err != nil {
		return runDir, err
	}
	defer reader.Close()
	attachCtx, cancelAttach := context.WithCancel(context.Background())
	defer cancelAttach()
	attach := exec.CommandContext(attachCtx, "docker", "start", "--attach", id)
	var stderr limitedOutput
	attach.Stdout, attach.Stderr, attach.WaitDelay = writer, &stderr, time.Second
	if err := attach.Start(); err != nil {
		writer.Close()
		return runDir, err
	}
	writer.Close()

	processDone := make(chan error, 1)
	go func() {
		if err := attach.Wait(); err != nil {
			processDone <- fmt.Errorf("docker start --attach: %w: %.1200s", err, stderr.String())
			return
		}
		processDone <- nil
	}()
	streamDone := make(chan error, 1)
	go func() { streamDone <- stream.drain(reader, journal, publish) }()

	canceled := ctx.Done()
	stopping := false
	var drainDeadline *time.Timer
	for processDone != nil || streamDone != nil {
		select {
		case <-canceled:
			err = errors.Join(err, ctx.Err())
			canceled = nil
			stopping = true
			err = errors.Join(err, stopReplayContainer(id))
			drainDeadline = time.AfterFunc(2*time.Second, func() {
				cancelAttach()
				reader.Close()
			})
		case processErr := <-processDone:
			processDone = nil
			err = errors.Join(err, processErr)
		case streamErr := <-streamDone:
			streamDone = nil
			err = errors.Join(err, streamErr)
			if streamErr != nil && !stopping {
				canceled = nil
				stopping = true
				err = errors.Join(err, stopReplayContainer(id))
				cancelAttach()
			}
		}
	}
	if drainDeadline != nil {
		drainDeadline.Stop()
	}
	if !errors.Is(err, ctx.Err()) {
		err = errors.Join(err, ctx.Err())
	}
	if stream.final != nil && stream.final.Stopped != nil && err == nil {
		err = errors.New("replay worker stopped before completing all trials")
	}
	return runDir, err
}

func replayDocker(timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, "docker", args...)
	var stdout, stderr limitedOutput
	command.Stdout, command.Stderr, command.WaitDelay = &stdout, &stderr, time.Second
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w: %.1200s", args[0], errors.Join(err, ctx.Err()), stderr.String())
	}
	return stdout.String(), nil
}

func stopReplayContainer(id string) error {
	_, stopErr := replayDocker(6*time.Second, "stop", "--timeout", "2", id)
	exited := func() (bool, error) {
		state, err := replayDocker(3*time.Second, "inspect", "--format", "{{.State.Status}}", id)
		switch strings.TrimSpace(state) {
		case "created", "exited", "dead":
			return true, nil
		default:
			return false, err
		}
	}
	if stopped, _ := exited(); stopped {
		return nil
	}
	_, killErr := replayDocker(4*time.Second, "kill", id)
	if stopped, inspectErr := exited(); !stopped {
		return errors.Join(errors.New("could not confirm replay worker exit"), stopErr, killErr, inspectErr)
	}
	return nil
}

type replayJournal struct {
	partial  benchmarkResult
	active   stoppedTrial
	final    *benchmarkResult
	sequence uint64
	elapsed  int64
}

func (stream *replayJournal) drain(input io.Reader, journal io.Writer, publish func(observation)) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	for scanner.Scan() {
		var event observation
		line := scanner.Bytes()
		if err := json.Unmarshal(line, &event); err != nil {
			return fmt.Errorf("decode replay event after sequence %d: %w", stream.sequence, err)
		}
		if event.Kind == "" || event.Sequence <= stream.sequence || event.ElapsedMS < stream.elapsed || stream.final != nil {
			return fmt.Errorf("invalid replay event at sequence %d", event.Sequence)
		}
		if event.Kind == "final" && event.Report == nil {
			return errors.New("final replay event has no report")
		}
		if _, err := journal.Write(append(line, '\n')); err != nil {
			return fmt.Errorf("journal replay event %d: %w", event.Sequence, err)
		}
		stream.sequence, stream.elapsed = event.Sequence, event.ElapsedMS
		if event.Scenario != "" && event.Repetition > 0 {
			stream.active = stoppedTrial{Harness: event.Harness, Scenario: event.Scenario, Repetition: event.Repetition}
		}
		if event.Budget != nil {
			stream.partial.Calls = event.Budget.Requests
			stream.partial.Reserved = event.Budget.Reserved
		}
		if event.Kind == "trial_finished" && event.Trial != nil && event.Message == "" {
			stream.partial.Trials = append(stream.partial.Trials, *event.Trial)
			stream.active = stoppedTrial{}
		}
		if event.Report != nil {
			stream.partial.Trials = event.Report.Trials
			if event.Kind == "final" {
				stream.final = event.Report
			}
		}
		if publish != nil {
			publish(event)
		}
	}
	return scanner.Err()
}
