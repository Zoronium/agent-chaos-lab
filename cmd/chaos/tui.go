package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	tea "github.com/charmbracelet/bubbletea"
)

// runTUI starts the keyboard driven, bounded replay console.
func runTUI(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("tui", flag.ContinueOnError)
	flags.SetOutput(out)
	image := flags.String("image", "agent-chaos-lab:final", "locally built Docker harness image")
	output := flags.String("out-dir", "runs", "directory for replay journals and reports")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("tui does not accept positional arguments")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	m := tuiModel{config: replayConfig{Harness: "both", Scenario: "crash", Repeats: 1, RequestCap: 16, Image: *image, OutputDir: *output}}
	defer func() {
		if m.workerCancel != nil {
			m.workerCancel()
			<-m.workerDone
		}
		m.closeCurrentDashboard()
	}()
	_, err := tea.NewProgram(&m, tea.WithOutput(out), tea.WithContext(ctx), tea.WithoutSignalHandler(), tea.WithAltScreen()).Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

type tuiModel struct {
	config         replayConfig
	focus          int
	capText        string
	message        string
	current        observation
	budget         observationBudget
	active         bool
	closing        bool
	workerCancel   context.CancelFunc
	workerDone     chan struct{}
	events         chan observation
	done           chan replayDone
	dashboardURL   string
	closeDashboard func()
	artifactDir    string
}

type replayDone struct {
	dir    string
	err    error
	budget observationBudget
}
type replayEventMsg observation
type replayDoneMsg replayDone

func (m *tuiModel) Init() tea.Cmd { return nil }

func (m *tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		return m, nil
	case replayEventMsg:
		m.current = observation(msg)
		if m.current.Budget != nil {
			m.budget = *m.current.Budget
		}
		return m, waitReplayMessage(m.events, m.done)
	case replayDoneMsg:
		m.active = false
		m.budget = msg.budget
		m.artifactDir = msg.dir
		switch {
		case errors.Is(msg.err, context.Canceled):
			m.message = "Replay cancelled. Check the saved partial report."
		case msg.err != nil && strings.Contains(msg.err.Error(), "model request cap exhausted"):
			m.message = "Request cap reached. Check the saved partial report."
		case msg.err != nil:
			m.message = "Replay ended: " + strings.SplitN(msg.err.Error(), "\n", 2)[0]
		default:
			m.message = "Replay complete"
		}
		if m.closing {
			m.closeCurrentDashboard()
			return m, tea.Quit
		}
		return m, nil
	case tea.KeyMsg:
		key := msg.String()
		if key == "ctrl+c" || key == "q" {
			if m.active {
				m.closing = true
				m.workerCancel()
				m.message = "Cancelling and waiting for worker cleanup…"
				return m, nil
			}
			m.closeCurrentDashboard()
			return m, tea.Quit
		}
		if m.active {
			if key == "c" {
				m.closing = false
				m.workerCancel()
				m.message = "Cancelling and waiting for worker cleanup…"
			}
			return m, nil
		}
		if m.focus == 3 && len(msg.Runes) == 1 && msg.Runes[0] >= '0' && msg.Runes[0] <= '9' {
			if len(m.capText) < 2 {
				m.capText += string(msg.Runes)
			}
			return m, nil
		}
		if m.focus == 3 && key == "backspace" {
			if len(m.capText) > 0 {
				m.capText = m.capText[:len(m.capText)-1]
			}
			return m, nil
		}
		switch key {
		case "tab", "right", "l":
			m.focus = (m.focus + 1) % 4
		case "left", "h":
			m.focus = (m.focus + 3) % 4
		case "up", "k":
			m.adjust(1)
		case "down", "j":
			m.adjust(-1)
		case "+", "=":
			if m.focus == 3 {
				m.adjust(1)
			}
		case "-":
			if m.focus == 3 {
				m.adjust(-1)
			}
		case "enter", "s":
			if err := m.start(); err != nil {
				m.message = err.Error()
			} else {
				return m, waitReplayMessage(m.events, m.done)
			}
		}
	}
	return m, nil
}

func (m *tuiModel) adjust(delta int) {
	switch m.focus {
	case 0:
		switch m.config.Harness {
		case "pi":
			if delta > 0 {
				m.config.Harness = "claude-code"
			} else {
				m.config.Harness = "both"
			}
		case "claude-code":
			if delta > 0 {
				m.config.Harness = "both"
			} else {
				m.config.Harness = "pi"
			}
		default:
			if delta > 0 {
				m.config.Harness = "pi"
			} else {
				m.config.Harness = "claude-code"
			}
		}
	case 1:
		scenarios := []string{"crash", "crash-before", "support-outage"}
		for i, name := range scenarios {
			if name == m.config.Scenario {
				m.config.Scenario = scenarios[(i+delta+len(scenarios))%len(scenarios)]
				break
			}
		}
	case 2:
		m.config.Repeats += delta
		if m.config.Repeats < 1 {
			m.config.Repeats = 4
		}
		if m.config.Repeats > 4 {
			m.config.Repeats = 1
		}
	case 3:
		if m.capText == "" {
			m.capText = strconv.Itoa(m.config.RequestCap)
		}
		v, err := strconv.Atoi(m.capText)
		if err != nil {
			v = m.config.RequestCap
		}
		v += delta
		if v < 1 {
			v = 64
		}
		if v > 64 {
			v = 1
		}
		m.config.RequestCap = v
		m.capText = strconv.Itoa(v)
	}
}

func (m *tuiModel) start() error {
	if m.active {
		return errors.New("a replay is already active")
	}
	cap := m.config.RequestCap
	if m.capText != "" {
		cap, _ = strconv.Atoi(m.capText)
	}
	if cap < 1 || cap > 64 {
		return errors.New("request cap must be between 1 and 64")
	}
	m.config.RequestCap = cap
	m.closeCurrentDashboard()
	url, publish, closeServer, err := startReplayDashboard()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.workerCancel, m.dashboardURL, m.closeDashboard = cancel, url, closeServer
	m.events, m.done = make(chan observation, 1), make(chan replayDone, 1)
	m.workerDone = make(chan struct{})
	m.active, m.closing = true, false
	m.current, m.artifactDir = observation{}, ""
	m.budget = observationBudget{RequestCap: cap}
	m.message = "Replay running. Token cap is zero."
	cfg := m.config
	if cfg.Harness == "both" {
		cfg.Harness = "all"
	}
	events, done, workerDone := m.events, m.done, m.workerDone
	go func() {
		defer close(workerDone)
		budget := observationBudget{RequestCap: cap}
		publishCoalesced := func(o observation) {
			publish(o)
			if o.Budget != nil {
				budget = *o.Budget
			}
			if o.Report != nil {
				budget = observationBudget{
					Requests: o.Report.Calls, RequestCap: o.Report.RequestCap,
					Reserved: o.Report.Reserved, TokenCap: o.Report.TokenCap,
				}
			}
			view := budget
			o.Budget = &view
			select {
			case events <- o:
			default:
				select {
				case <-events:
				default:
				}
				select {
				case events <- o:
				default:
				}
			}
		}
		dir, runErr := superviseReplay(ctx, cfg, publishCoalesced)
		cancel()
		done <- replayDone{dir: dir, err: runErr, budget: budget}
	}()
	return nil
}

func (m *tuiModel) closeCurrentDashboard() {
	if m.closeDashboard != nil {
		m.closeDashboard()
		m.closeDashboard = nil
	}
	m.dashboardURL = ""
}

func waitReplayMessage(events <-chan observation, done <-chan replayDone) tea.Cmd {
	return func() tea.Msg {
		select {
		case o := <-events:
			return replayEventMsg(o)
		case result := <-done:
			return replayDoneMsg(result)
		}
	}
}

func (m *tuiModel) View() string {
	var b strings.Builder
	b.WriteString("Agent Chaos Lab\nExperiment replay\n\n")
	cap := m.capText
	if cap == "" {
		cap = strconv.Itoa(m.config.RequestCap)
	}
	scenario := "Crash after refund commit"
	switch m.config.Scenario {
	case "crash-before":
		scenario = "Crash before refund commit"
	case "support-outage":
		scenario = "Support ticket during payment outage"
	}
	fields := []string{fmt.Sprintf("Harness: %s", m.config.Harness), "Scenario: " + scenario, fmt.Sprintf("Repeats: %d", m.config.Repeats), "Request cap: " + cap}
	for i := range fields {
		mark := "  "
		if i == m.focus && !m.active {
			mark = "> "
		}
		b.WriteString(mark + fields[i] + "\n")
	}
	b.WriteString("\n↑/↓ Edit   Tab Next field   Enter Start   C Cancel   Q Quit\n")
	b.WriteString("Deterministic replay. Token cap: 0\n")
	if m.active {
		if m.current.Kind == "" {
			b.WriteString("\nStarting isolated worker…\n")
		} else if m.current.Kind == "final" {
			b.WriteString("\nSaving run artifacts…\n")
		} else {
			b.WriteString("\nRunning " + m.current.Harness + " / " + m.current.Scenario + fmt.Sprintf(" / repeat %d\n", m.current.Repetition))
			b.WriteString("Progress: " + strings.ReplaceAll(m.current.Kind, "_", " "))
		}
		if m.current.Message != "" {
			b.WriteString(" — " + m.current.Message)
		}
		b.WriteString("\n")
	}
	if m.budget.RequestCap > 0 {
		b.WriteString(fmt.Sprintf("Requests: %d/%d   Tokens reserved: %d/%d\n", m.budget.Requests, m.budget.RequestCap, m.budget.Reserved, m.budget.TokenCap))
	}
	if m.dashboardURL != "" {
		b.WriteString("Dashboard: " + m.dashboardURL + "\n")
	}
	if m.artifactDir != "" {
		b.WriteString("Artifacts: " + m.artifactDir + "\n")
	}
	if m.message != "" {
		b.WriteString("\n" + m.message + "\n")
	}
	b.WriteString("\n")
	return b.String()
}
