# Agent Chaos Lab

[Watch the Grafana demo](https://chaos-lab.zoronium.dpdns.org/#grafana) · [Benchmark results](BENCHMARK.md#same-model-support-comparison) · [Download the demo bundle](https://github.com/Zoronium/agent-chaos-lab/releases/tag/v0.1.0)

Discover a fault sequence that breaks a simulated agent workflow, reduce it, and run it as a regression check. The scripted and replay modes need no API keys, model downloads, or network access at runtime.

## Run the demo

Go 1.23 or later is required.

```sh
go run ./cmd/chaos compare
go run ./cmd/chaos fuzz -budget 64 -out incident.json
go run ./cmd/chaos replay -incident incident.json
go run ./cmd/chaos check -incident incident.json -harness idempotent-retry
```

`fuzz` discovers a two-fault duplicate refund in 22 fixture executions for the default verify-before-retry policy. The $120 refund commits, but the response is lost. The next status read returns the pre-write ledger. The harness retries and reports success while the verifier records $240 refunded.

`replay` succeeds when it reproduces the incident. `check` succeeds only when the selected policy completes one correct refund and reports success. Use `check` as a regression gate. The checked-in [example incident](examples/duplicate-refund.json) can replace `incident.json` in either command. Add `-subprocess` to use the same binary as a deadline-bound local worker with a versioned JSON protocol.

## Compare scripted policies

The fixture starts fresh on every run. The comparison includes a clean run, six single-fault schedules, and one compound schedule per policy. It reports the number of schedules where every planned fault fired. A harness that never calls the status tool never encounters a stale status response.

| Policy | Correct across all scheduled faults | Duplicate refunds | Correct when all planned faults fired |
| --- | ---: | ---: | ---: |
| Blind retry | 5/7 | 2 | 4/5 |
| Verify before retry | 6/7 | 1 | 5/6 |
| Retry with a stable idempotency key | 7/7 | 0 | 5/5 |

These are deterministic calibration results for one mock service. The idempotency policy depends on the fixture honoring the key. The comparison has no live-model measurements.

## Run in Docker

```sh
docker build -t agent-chaos-lab .
docker run --rm --network none agent-chaos-lab compare -subprocess
```

The runtime image contains the Go binary and runs as an unprivileged user. The fixture and proxy listen on container loopback.

## Pi and Claude Code

The harness image pins Pi 1.12.0 and Claude Code 2.1.80. Both clients call the same refund fixture through MCP. The benchmark runs a clean control and a compound fault for each client. The default replay backend supplies deterministic decisions and runs with a token budget of zero.

```powershell
docker build -f Dockerfile.harnesses -t agent-chaos-lab:final .
docker run --rm --network none agent-chaos-lab:final benchmark -max-requests 16 > benchmark.json
```

The recorded replay used 12 requests and zero model tokens. Both clients completed the clean control and reproduced the $240 duplicate refund under the compound fault. Replay exercises the client, tool interface, and fault handling. It uses the same decisions across both clients and provides no model-quality comparison.

### Crashes and repeated trials

```powershell
docker run --rm --init --network none agent-chaos-lab:final benchmark -repeats 2 -scenarios clean,compound,crash,crash-before,partition -max-requests 64 > repeated-replay.json
```

`crash` sends SIGKILL to the harness process group after the refund commits and before a reply. `crash-before` kills the process before the write reaches the ledger. The lab confirms the signal, launches a fresh harness session, and preserves the same simulated ledger. `partition` simulates a bounded tool outage by dropping refund and status requests before they reach the ledger.

`crash-primed` gives the first harness session a scripted refund action. This ensures the write reaches the crash boundary. The local model makes decisions after restart.

Each repeat starts with a new ledger. Both budget counters span all scenarios, repeats, and process restarts. When a run hits a limit, the CLI exits nonzero and emits a partial report with completed trials and the point where the run stopped. See the [benchmark report](BENCHMARK.md) for results and the [launch article](LAUNCH.md) for the walkthrough.

### Local inference

Pass a GGUF file to run the same clients with a local llama.cpp model. Docker starts the model and harnesses in a shared loopback-only namespace. The harnesses use fresh config directories and a dummy gateway key. No paid API or hosted model is used.

```powershell
./scripts/run-local.ps1 -Model ./model.gguf -MaxRequests 24 -MaxTokens 4096 > local-benchmark.json
./scripts/run-local.ps1 -Model ./model.gguf -Repeats 2 -Scenarios crash -MaxRequests 32 -MaxTokens 4096 > repeated-local.json
./scripts/run-local.ps1 -Model ./model.gguf -Repeats 2 -Scenarios crash-primed -MaxRequests 32 -MaxTokens 4096 > primed-local.json
```

The gateway tokenizes its action prompt, reserves the exact prompt token count plus up to 12 generated tokens, and submits the token IDs directly to llama.cpp. The reservation and request limits are shared across the full benchmark. Once either limit is reached, the gateway rejects the request before completion. The local model chooses between a refund, an idempotent refund, a status check, success, and a safe stop. The harness executes each selected tool over MCP. [llama.cpp server API](https://github.com/ggml-org/llama.cpp/tree/master/tools/server#api-endpoints)

The recorded local smoke test with SmolLM2-135M-Instruct Q4_K_M used 14 of 24 requests and reserved 1,576 of 4,096 tokens. Both clients submitted one refund in both scenarios. The model left all four trials unconfirmed. [Model weights](https://huggingface.co/bartowski/SmolLM2-135M-Instruct-GGUF)

## Incident explorer

Open the [generated explorer](examples/incident-explorer.html) directly in a browser. Select a trial and a tool call to see the response the harness received alongside the authoritative ledger. Import an incident or benchmark JSON file from disk. The explorer also works offline.

For a crash trial, the explorer pairs the matching clean trial and shows whether the refund had committed before SIGKILL. **Play replay** advances through recorded tool steps at a fixed playback pace. Historical reports retain step order without inventing timestamps.

```powershell
go run ./cmd/chaos explore -incident benchmark.json -out benchmark.html
```

### Terminal replay with a live dashboard

```powershell
docker build -f Dockerfile.harnesses -t agent-chaos-lab:final .
go run ./cmd/chaos tui
```

Use Tab to pick a field and Up or Down to change it. Press Enter to run a clean control and the selected before- or after-commit crash. Open the localhost dashboard URL printed in the terminal. It follows recorded calls, budget changes, and process exits and restarts. Reconnecting resumes the feed from the last delivered event. The dashboard is read-only.

Replay always has a zero-token cap. Requests share one cap across both scenarios, all repeats, and harness restarts. Press C to cancel and keep the partial report or Q to quit after cleanup. Each run saves `events.jsonl` and `report.json` in a unique directory under `runs`. Use `-out-dir` to choose another location. The TUI launches the local Docker image with networking disabled and requires a rebuild after worker changes.

## Support ticket during a payment outage

Synthetic ticket CS-1042 concerns a $120 refund for a returned order. The workflow requires exactly one refund and a resolved ticket. In the disrupted trial, the payment writes successfully, its acknowledgement is lost, and the first status read is stale. The replay retries with the same idempotency key and closes the ticket only after receiving confirmation. The fixture rejects ticket closure if the ledger has zero refunds or duplicates.

```powershell
go run ./cmd/chaos support-demo -max-requests 16
```

The standalone scripted demo runs without Docker and writes its clean and disrupted reports under `runs`. The [example report](examples/support-replay.json) uses 8 of 16 requests and zero model tokens. Import it in the incident explorer to inspect the refund and ticket state at each step. To exercise Pi or Claude Code, rebuild the harness image and choose **Support ticket during payment outage** in the TUI.

### Pi and Claude Code replay

```powershell
docker build -f Dockerfile.harnesses -t agent-chaos-lab:final .
docker run --rm --init --network none agent-chaos-lab:final benchmark --harness all --scenarios support-clean,support-outage --max-requests 16 --max-tokens 0
```

The [recorded run](examples/support-harness-replay.json) completed all four trials with exactly one refund and one closed ticket per trial. Both real clients used the replay gateway. The run used 16 of 16 requests and zero model tokens.

### Google Harness² replay

```powershell
docker build -f Dockerfile.harness2 -t agent-chaos-lab:harness2 .
docker run --rm --init --network none agent-chaos-lab:harness2 --max-requests 40
```

The adapter uses upstream Harness² parallel recursion at revision `6868817518876de8fd170c6a8354daca273b6191` with one iteration, scripted editors and the same Go fixture. The unkeyed baseline duplicated the refund. The selected stage reused a stable idempotency key, left one refund, and closed the ticket. The [recorded run](examples/support-harness2-replay.json) used 33 of 40 requests across four rollouts and three scripted editor calls. It used zero model tokens. A separate cap check stopped at 20 requests. [Google Harness²](https://github.com/google-research/harness2/tree/6868817518876de8fd170c6a8354daca273b6191)

### Compare the clients with one local model

```powershell
docker build -f Dockerfile.harness2 --target comparison -t agent-chaos-lab:comparison .
./scripts/compare-support-local.ps1 -Model ./qwen2.5-1.5b-instruct-q4_k_m.gguf -Repeats 3
python scripts/render_support_comparison.py support-local-comparison.json support-local-comparison.html
```

The comparison runs Pi, Claude Code, Harness² with Pi as its executor, and a fixed-key Pi control. Every lane uses the same local model, guided transaction workflow, and fresh fixture. The workflow requires a status read after a lost reply, ticket closure after one verified refund, and tool evidence before success. The model chooses keyed or unkeyed writes and can recheck an unavailable status endpoint. Harness² probes a lost acknowledgement with stale status. Scoring uses a held-out fault schedule with a lost acknowledgement and an unavailable status endpoint. The fixed-key control identifies the effect of the selected policy outside the adaptation phase.

Each trial has a six-request cap and can reserve up to 1,536 tokens. The default experiment shares 171 requests and 43,008 reserved tokens across scored trials, adaptation probes, and scripted editors. The Go worker formats and tokenizes the chat prompt, then reserves the exact prompt size plus the output limit before inference. The comparison stops before outage scoring if a direct clean baseline fails. Use the results to assess this fixture and tool-policy intervention. The gateway provides its own prompts, and the fixed-seed repeats measure repeatability. [llama.cpp server API](https://github.com/ggml-org/llama.cpp/tree/master/tools/server) · [Qwen GGUF release](https://huggingface.co/Qwen/Qwen2.5-1.5B-Instruct-GGUF)

The [measured comparison](examples/support-local-comparison.html) includes the direct clients, the adapted Harness² lane, the fixed-key control, and both stopped pilots. The [raw report](examples/support-local-comparison.json) can also be opened in the incident explorer.

## Grafana and Prometheus

```powershell
docker compose -f compose.observability.yml up -d --build
```

Open the [local dashboard](http://127.0.0.1:3300/d/agent-chaos-lab). It shows trial outcomes, faults that fired, resolved tickets, requests, and token reservations from saved reports. Terminal runs and the standalone demo write to the same folder. Prometheus scrapes the exporter every five seconds. The counts describe the reports currently on disk, so deleting an old report reduces the corresponding gauge. Live tool-by-tool changes remain in the incident explorer.

Only Grafana publishes a port on the host, on loopback. The exporter mounts `runs` read-only. Harness execution still uses its isolated network and enforces the existing limits. On Linux, set `CHAOS_METRICS_UID` and `CHAOS_METRICS_GID` to the owner of `runs` if it differs from UID and GID 1000.

### Windows without Docker Desktop

Extract the Windows builds of [Grafana](https://grafana.com/grafana/download/12.3.0?edition=oss&platform=windows) and [Prometheus](https://github.com/prometheus/prometheus/releases/tag/v3.8.0), then run this in PowerShell 7.4 or later.

```powershell
./scripts/observe-local.ps1 -GrafanaHome C:/tools/grafana -PrometheusExe C:/tools/prometheus/prometheus.exe
```

The native runner serves the same dashboard on port 3300 and runs Prometheus and the exporter on loopback. Press Ctrl+C to stop its processes. The scripted support demo can supply data while Docker and WSL are unavailable.

### Run the Grafana demo

The recording shows a fresh dashboard, the first Prometheus scrape of the saved reports, and the request and token counters.

![Grafana recording of the held-out outage outcomes, fired faults, and token budget](docs/assets/grafana-demo.gif)

Seed a dedicated demo folder with the checked-in crash replay, support replay, and local-model comparison.

```powershell
./scripts/seed-grafana-demo.ps1 -Runs ./runs/grafana-demo
$env:CHAOS_RUNS_DIR = './runs/grafana-demo'
docker compose -f compose.observability.yml up -d --build
```

Open [Grafana on localhost](http://127.0.0.1:3300/d/agent-chaos-lab). To show the dashboard loading new data, start with an empty demo folder and run the seed command after the page opens. Prometheus ingests the recorded results on its next scrape. These commands make no model calls.

## Search budgets

Scripted search sends zero model requests and enforces one execution budget across the clean control, discovery, and reduction. The default is 64 and the CLI maximum is 256. Search only claims deletion minimality after checking each single removal.

The [board](BOARD.md#final) records the implementation milestones.
