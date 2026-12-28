# Your AI agent works until production happens

A refund service can move money and lose the reply. The client sees a dropped connection. The ledger sees a completed refund. The next action determines whether the customer receives one refund or two.

Agent Chaos Lab lets you test that decision without touching a payment service. It runs a synthetic $120 refund in an isolated Go fixture, injects failure through a loopback proxy, and checks the ledger separately from the harness. Its incident explorer shows the tool response and the recorded side effect together.

## The duplicate refund

In the compound scenario, the first refund commits but its response disappears. The harness asks for status and gets the older balance. It retries, reports success, and leaves a $240 refund total. The same schedule can be replayed against a change. A regression check passes only when the ledger shows one correct refund and the agent confirms it.

## Kill the harness on both sides of the write

We ran Pi and Claude Code twice through five scenarios in Docker with networking disabled. For one crash scenario we sent SIGKILL just before the write. For the other we waited until the ledger recorded the write, then killed the process before it received a response. Every restart opened a fresh harness session and kept the original fixture state.

All eight replay crash trials ended with exactly $120 refunded. With the scripted restart decisions, the replacement process checked status. It submitted the refund only when the ledger showed zero. In the separate compound scenario, the stale status was enough to make both clients refund twice.

The replay matrix used 64 requests and zero model tokens. We also ran the two real clients with the same small local model. Once we used a scripted first write to hit the crash boundary, all four trials kept the ledger at one refund. The model read that ledger repeatedly and left the task unconfirmed. That run reserved 2,840 of 4,096 tokens. The [benchmark report](BENCHMARK.md) includes both modes and links to the raw traces.

## Try the fault before it happens in production

Open the [incident explorer](examples/incident-explorer.html), choose a crash trial, and inspect the first refund call. The connection is gone in both crash variants. The ledger tells you whether the write already happened.

Start with one side effect your workflow must never duplicate. Make its ground truth observable, inject a failure between commit and acknowledgement, then keep the resulting incident as a regression test.

## One model, four lanes

We then ran Pi, Claude Code, Harness² with Pi, and a fixed-key Pi control through the same support workflow with one local Qwen model. Pi and Claude Code duplicated the refund on all three held-out outage trials. Harness² selected the stable-key policy and matched the fixed-key control. Both completed all three without a duplicate. The comparison reserved 15,762 tokens under a hard cap of 43,008. [See the benchmark](BENCHMARK.md#same-model-support-comparison) · [Watch the Grafana demo](README.md#run-the-grafana-demo)
