# Agent Chaos Lab implementation plan

Agent Chaos Lab tests whether agents preserve correct state when tools fail. The first release runs a simulated refund workflow, discovers a sequence that causes a duplicate refund, and exports a repeatable regression test.

## Basic

1. Define a refund fixture with an initial order balance, an append-only refund ledger, and separate read and write operations. Every run starts from a fresh fixture.
2. Put a Go HTTP proxy between the harness and the fixture. Match faults by operation and occurrence. Support HTTP 429, HTTP 503, malformed JSON, a dropped response before or after a write, and a stale refund status.
3. Run three deterministic harness policies over the same HTTP interface: blind retry, verify before retry, and retry with a stable idempotency key. Keep the ledger behind the fixture so harnesses cannot read the verifier's ground truth.
4. Verify refund count, total amount, and the harness's reported result. Preserve the difference between a duplicate refund, a missing refund, and a false success.
5. Provide a one-command local demo and a Docker build. Keep the demo offline and independent of model credentials.

## Advanced

1. Enumerate fault combinations in a stable, bounded order. Test each preset fault alone before testing combinations.
2. Reduce a failing schedule by removing faults while preserving the failure signature. Report the reduction as deletion-minimal for the tested schedule.
3. Save a versioned JSON incident with the harness, minimized schedule, expected outcome, observed tool events, and final ledger. Replay reproduces the expected failure. The regression check reruns the schedule and requires a correct outcome.
4. Compare clean and faulted runs. Report correct completions, duplicate effects, safe failures, and false successes with per-harness denominators.
5. Expose a local executable adapter with a bounded runtime and a versioned JSON contract. Use it for scripted harnesses. Consider Harness², Pi with a local DeepSeek model, Codex, and Claude Code for live evaluation only when usage can be enforced.
6. Keep fixture execution and CI at zero model tokens. Refuse live-provider benchmarks until a trusted gateway can enforce input and output limits, reserve tokens before dispatch, reject unmetered traffic, and stop on exhaustion. Use a separate execution-count budget for search and minimization.

## Final

1. Build a standalone HTML explorer for incidents and benchmarks. Align each tool response with the authoritative ledger.
2. Integrate pinned Pi and Claude Code clients over MCP. Use deterministic replay with a zero token budget and local llama.cpp inference with token reservations and request limits. Run repeated trials before drawing comparative conclusions.
3. Add more stateful fixtures and isolated process-crash, restart, and network-partition scenarios.
4. Publish observed results, fixtures, replay commands, and the article “Your AI Agent Works Until Production Happens.”

## Acceptance criteria

- Each single fault in the demo should allow the verify-before-retry policy to complete correctly.
- Dropping a committed write response and returning a stale read together must produce a duplicate refund for verify-before-retry.
- The same combination must complete once under a stable idempotency key.
- Discovery and minimization must stop at their shared execution limit.
- Replaying a saved incident must reproduce its expected outcome or exit nonzero.
