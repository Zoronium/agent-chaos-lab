# Agent Chaos Lab observability plan

Software app for engineers running and debugging agent fault experiments. The main action is to start a bounded run in the terminal and follow it in the browser.

## Direction

Build a local console with two views over the same run. The terminal UI handles launch, cancellation, and quick triage. The browser handles time-based inspection and comparison. Keep the existing incident explorer as a portable export for sharing a completed run.

Use the product's existing graphite and green, with amber for an injected disruption and red for a failed invariant. Use flat panels, quiet gridlines, and tabular numbers. The main visual is a shared timeline cursor that selects the same moment in the tool response, process lifecycle, budget, and verified ledger. Use the measured benchmark traces as design material. The assumed audience is engineers investigating one incident or comparing two harnesses.

## Operator workflow

1. Run the proposed `chaos tui` command. Pick a harness, scenario, repeat count, and backend. Start in deterministic replay with a zero-token budget. Show request and token caps before launch.
2. Start the run. The terminal follows the current trial, tool calls, injected faults, process exits and restarts, outcome, and remaining budget. It prints the local dashboard URL. The browser is read-only in the first release.
3. Open the run in the browser. Follow live events or pause the viewport to inspect a fault while the run continues. Select a fault to pin its timestamp. Read **What the agent saw** alongside **What committed**.
4. Select a clean trial to compare with the disrupted trial. Switch to the saved run after the benchmark exits. Export through the existing explorer workflow.

## First browser screen

| Region | What belongs there |
| --- | --- |
| Header | Run, harness, scenario, connection state, live or replay mode |
| Summary | Verified outcome, refunds committed, requests used and cap, tokens reserved and cap |
| Timeline | Tool activity, actual fault activation, process exit and restart, ledger changes. All lanes share elapsed time. |
| Selected event | Tool response or lost acknowledgement beside the verified state at that point |
| Trial table | Harness, scenario, repetition, fault fired, recovery outcome, elapsed time |

Use a separate small chart for cumulative token reservations. Keep latency in milliseconds and money in cents or dollars on separate scales. Use labels and marker shapes as well as color. On narrow screens, stack the selected event below the timeline and keep trial selection visible. Support keyboard navigation, reduced motion, and loading, empty, disconnected, and completed states.

## Implementation board

### 1. Run events and history

- [x] Stream ordered, timestamped replay events from the worker. Include trial boundaries, the tool result and verified ledger, fired fault, process exit and restart, and budget updates.
- [x] Journal one stream per run. Preserve normal CLI JSON and existing import formats. Render historical playback on the recorded step order.
- [x] Resume the browser feed by event ID from the supervisor's in-memory journal. Keep browser writes separate from worker delivery.
- [ ] Add tool-start and fault-armed events and a durable history view across supervisor sessions.

### 2. Terminal control and live web view

- [x] Add a Bubble Tea TUI for starting, tracking, and cancelling a replay. Keep detailed comparison in the browser.
- [x] Serve the read-only browser UI on loopback and stream observations with Server-Sent Events. Keep the harnesses in one isolated worker.
- [x] Cancel the owned worker and save partial results. Verify replay, reconnection, budgets, and control and crash pairing.

### 3. Prometheus and Grafana

- [x] Expose a local `/metrics` exporter over saved reports with bounded labels and gauges for trials, fired faults, resolved tickets, and budgets. Keep run IDs and tool payloads in the journal.
- [x] Provision Prometheus and a Grafana dashboard for cross-run trends. Keep the incident explorer for request-level drill-down.
- [ ] Add latency distributions when saved reports carry enough timing data.

### Later

- [x] Add a synthetic support workflow with a refund, a read of payment status, and ticket closure. Run it against a lost acknowledgement and stale status.

## Acceptance

- Starting a zero-token crash replay in the TUI drives the live dashboard and a saved report with the same event sequence.
- Selecting a crash shows whether the refund committed before the process died, what the restart observed, and how the trial ended.
- Reconnecting loses no recorded events and draws no duplicates. Historical traces distinguish measured time from event order.
- Starting, restarting, reconnecting, and switching views preserve the shared budget. The UI labels token reservations accurately.
- The first release needs only the existing local runner plus the observability supervisor. Prometheus and Grafana are optional.
