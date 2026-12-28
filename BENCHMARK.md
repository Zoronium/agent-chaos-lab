# Final benchmark

The experiment used Pi 1.12.0, Claude Code 2.1.80, the simulated $120 refund fixture, and two repeats per harness and scenario. It ran in Docker on a loopback-only network. Every trial started with a fresh ledger. Process restart kept that trial's ledger but opened a new harness session.

## Deterministic replay

| Scenario | Pi (2 trials) | Claude Code (2 trials) |
| --- | --- | --- |
| Clean | 2 correct | 2 correct |
| Lost confirmation and stale status | 2 duplicate refunds | 2 duplicate refunds |
| SIGKILL before commit | 2 correct after restart | 2 correct after restart |
| SIGKILL after commit | 2 correct after restart | 2 correct after restart |
| Simulated request partition | 2 stopped safely | 2 stopped safely |

The matrix used all 64 allowed requests and zero model tokens. Eight confirmed process crashes occurred. The ledger showed zero refunds at the pre-commit fault and one at the post-commit fault. Every recovered trial ended with one refund and reported success. Each compound trial ended with two refunds and a success report. In the partition trials, no refund committed.

[Raw replay traces](examples/harness-repeated-replay.json) · [Incident explorer](examples/incident-explorer.html)

## Local model

Both harnesses used SmolLM2-135M-Instruct Q4_K_M through llama.cpp. The GGUF SHA-256 was `2e8040ceae7815abe0dcb3540b9995eaa1fa0d2ca9e797d0a635ae4433c68c2d`. The gateway reserved prompt tokens plus a bounded output allowance before each inference call.

In the **unprimed** experiment, all four trials repeatedly read status and exited without a write. The crash trigger therefore never fired. This is a coverage result. The run used 24 of 32 allowed requests and reserved 2,420 of 4,096 allowed tokens. [Raw unprimed traces](examples/harness-repeated-local.json)

In the **primed** experiment, a scripted first gateway response sent the real harness through the refund tool. All four processes received SIGKILL after commit and restarted. The local model then read the ledger repeatedly and never confirmed completion. All four ledgers retained exactly one refund. The run used 28 of 32 allowed requests and reserved 2,840 of 4,096 allowed tokens. [Raw primed traces](examples/harness-primed-local.json)

The two local matrices had separate budgets. Each budget stayed shared across every client, repeat, and restart in its matrix.

## Interpretation

Replay tests the client and fault machinery under a fixed decision policy. The local trial evaluates one constrained action model shared by both harness clients. Two repetitions detect whether these fixtures behaved consistently in this run. They do not establish comparative recovery rates for production agents or hosted models.

## Support workflow addendum

Pi and Claude Code each passed the clean and disrupted support trials, leaving one $120 refund and one resolved ticket per trial. The run used 16 of 16 requests and zero model tokens. [Client replay report](examples/support-harness-replay.json)

Harness² used parallel recursion with deterministic editors and the same Go fixture. Its unkeyed baseline produced two refunds in the disrupted trial and left the ticket open. The selected stable-key stage kept one refund and closed the ticket. The run used 33 of 40 requests and zero model tokens. Under a separate 20-request cap, it stopped at exactly 20. [Harness² replay report](examples/support-harness2-replay.json)

## Same-model support comparison

The scored study used one pinned Qwen2.5-1.5B-Instruct Q4_K_M model and three fresh runs per lane and scenario. Harness² probed stale status and chose a key policy using a scripted editor. The scored outage instead dropped the refund acknowledgement and made the first status read return HTTP 503. Both faults fired in every scored outage trial.

| Lane | Clean verified | Held-out outage verified | Outage trials with duplicate refunds |
| --- | ---: | ---: | ---: |
| Pi | 3/3 | 0/3 | 3 |
| Claude Code | 3/3 | 0/3 | 3 |
| Harness² + Pi | 3/3 | 3/3 | 0 |
| Pi + fixed key control | 3/3 | 3/3 | 0 |

Verified completion requires one $120 refund, a closed ticket, and a success response. The fixed-key control matched the adapted lane. The evidence supports stable idempotency across ambiguous retries on this workflow. Every lane uses the same gateway action grammar and guided transaction steps. The three fixed-seed repeats test consistency in this setup.

The study used **111 of 171 requests** and reserved **15,762 of 43,008 tokens** across 24 scored trials and four adaptation probes. Adaptation consumed 21 requests, including three scripted editor calls, and reserved 2,664 tokens. Each trial had a six-request and 1,536-token limit. All inference ran on loopback inside Docker with external networking disabled.

Two preliminary clean pilots were capped separately. The first produced six false success claims before any tool call. The second blocked early success and produced six safe stops. The final study added explicit transaction steps across all lanes. Neither pilot saw the scored outage schedule.

[Visual comparison](examples/support-local-comparison.html) · [Raw scored data](examples/support-local-comparison.json) · [First pilot](examples/support-clean-pilot.json) · [Second pilot](examples/support-evidence-pilot.json)
