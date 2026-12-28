"""Compare support recovery under one local model and a shared experiment budget."""

import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from tempfile import TemporaryDirectory
from threading import Lock
import time

from adapter import GUIDANCE, REVISION, TASK, ScriptedEditor, SupportAdapter
from harness2.core.proposer import ProposerError
from harness2.core.recursion import run_parallel
from harness2.core.spec import RunView

CLEAN = "support-clean"
PROBE = "support-outage"
HELDOUT = "support-heldout"
TRIAL_REQUESTS = 6
TRIAL_TOKENS = 1536
EDITOR_LIMIT = 3
LANES = (
    ("Pi", "pi", "model"),
    ("Claude Code", "claude-code", "model"),
    ("Harness² + Pi", "pi", None),
    ("Pi + fixed key", "pi", "stable"),
)


class ExperimentBudget:
    def __init__(self, request_cap, token_cap, port):
        self.cap = request_cap
        self.token_cap = token_cap
        self.port = port
        self.used = 0
        self.reserved = 0
        self.editors = 0
        self.lock = Lock()

    def charge_editor(self):
        with self.lock:
            if self.used >= self.cap or self.editors >= EDITOR_LIMIT:
                raise ProposerError("scripted editor cap exhausted")
            self.used += 1
            self.editors += 1

    def trial(self, harness, policy, scenario):
        with self.lock:
            requests = min(TRIAL_REQUESTS, self.cap - self.used)
            tokens = min(TRIAL_TOKENS, self.token_cap - self.reserved)
            if requests <= 0 or tokens <= 0:
                raise RuntimeError("shared experiment budget exhausted")
            started = time.monotonic()
            try:
                # Each subprocess has access to one loopback inference server and a bounded slice.
                child = subprocess.run(
                    ["/usr/local/bin/chaos", "benchmark", "-harness", harness,
                     "-scenarios", scenario, "-support-policy", policy,
                     "-llama-server", str(self.port), "-max-requests", str(requests),
                     "-max-tokens", str(tokens)],
                    env={"PATH": "/usr/local/bin:/usr/bin:/bin", "HOME": "/tmp"},
                    timeout=55, text=True, capture_output=True,
                )
                report = json.loads(child.stdout)
                used = report["model_requests"]
                reserved = report["tokens_reserved"]
                if (report["request_cap"] != requests or report["token_cap"] != tokens
                    or not isinstance(used, int) or not 0 <= used <= requests
                    or not isinstance(reserved, int) or not 0 <= reserved <= tokens):
                    raise ValueError("unexpected accounting")
            except (OSError, subprocess.TimeoutExpired, KeyError, ValueError) as exc:
                # Without a valid final report, the whole slice is charged.
                self.used += requests
                self.reserved += tokens
                raise RuntimeError(f"worker usage unknown: {exc}") from exc
            self.used += used
            self.reserved += reserved
            if not report["trials"]:
                raise RuntimeError(child.stderr.strip()[-400:] or "worker returned no trial")
            result = report["trials"][0]
            result["requests"] = used
            result["tokens_reserved"] = reserved
            result["elapsed_ms"] = round(1000 * (time.monotonic() - started))
            if child.returncode:
                result["interrupted"] = True
                result["error"] = child.stderr.strip()[-400:]
            return result


class LiveSupportAdapter(SupportAdapter):
    def execute(self, task_id, harness_dir, run_id, *, timeout=None):
        out = self.root / "executions" / run_id
        if run_id in self.reports:
            return out
        policy = ((harness_dir or self.base_harness()) / GUIDANCE).read_text().strip()
        self.validate_tree({GUIDANCE: policy})
        trial = self.budget.trial("pi", policy, PROBE)
        report = {"trials": [trial]}
        self.reports[run_id] = (policy, report)
        if trial.get("interrupted"):
            raise RuntimeError(trial["error"])
        out.mkdir(parents=True, exist_ok=True)
        (out / "answer.txt").write_text(self.summary(report), encoding="utf-8")
        return out


def outcome(trial):
    if trial.get("interrupted"):
        return "interrupted"
    return trial["run"]["outcome"]


def adapt(budget):
    with TemporaryDirectory(prefix="chaos-harness2-live-") as temp:
        root = Path(temp)
        adapter = LiveSupportAdapter(root, "/usr/local/bin/chaos", budget)
        editor = ScriptedEditor(adapter.spec.channels["proposer"])
        editor.budget = budget
        base = adapter.execute(TASK, None, "base")
        result = run_parallel(
            TASK, 1, [RunView("base", "base", base, True, True)],
            adapter=adapter, prop=editor, work_dir=root / "recursion",
            run_id_of=lambda label: label, base_tree=adapter.base,
            propose_workers=1, rollout_workers=1,
        )
        if not result.ok or result.fell_back or not all(rollout.ok for rollout in result.rollouts.values()):
            raise RuntimeError("Harness² did not finish its bounded adaptation")
        stages = [
            {"stage": stage, "policy": policy, "outcome": outcome(report["trials"][0]),
             "trial": report["trials"][0]}
            for stage, (policy, report) in adapter.reports.items()
        ]
        selected = adapter.reports[result.finals[0]][0]
        return {
            "selected_policy": selected, "model_requests": budget.used,
            "tokens_reserved": budget.reserved, "scripted_editor_calls": budget.editors,
            "revision": REVISION, "stages": stages, "recursion": result.to_dict(),
        }


def compare(args):
    budget = ExperimentBudget(args.max_requests, args.max_tokens, args.llama_port)
    lanes = [{"name": name, "policy": policy or "pending", "trials": []} for name, _, policy in LANES]
    adaptation = {"selected_policy": "not run", "model_requests": 0, "tokens_reserved": 0, "stages": []}
    status = "complete"
    message = ""

    def record(lane, scenario, repetition):
        _, harness, _ = LANES[lane]
        trial = budget.trial(harness, lanes[lane]["policy"], scenario)
        trial["repetition"] = repetition
        lanes[lane]["trials"].append(trial)
        print(f"{lanes[lane]['name']} / {scenario} / run {repetition}: {outcome(trial)}", file=sys.stderr)

    try:
        for repeat in range(1, args.repeats + 1):
            for lane in (repeat % 2, 1 - repeat % 2):
                record(lane, CLEAN, repeat)
        if not all(outcome(trial) == "correct" for lane in lanes[:2] for trial in lane["trials"]):
            status = "clean baseline failed"
            message = "At least one direct clean trial failed. Outage scoring was withheld."
        else:
            before_requests, before_tokens = budget.used, budget.reserved
            print("Running four Harness² adaptation probes under the same caps.", file=sys.stderr)
            adaptation = adapt(budget)
            adaptation["model_requests"] -= before_requests
            adaptation["tokens_reserved"] -= before_tokens
            lanes[2]["policy"] = adaptation["selected_policy"]
            for repeat in range(1, args.repeats + 1):
                for lane in (2 + repeat % 2, 3 - repeat % 2):
                    record(lane, CLEAN, repeat)
                for offset in range(len(LANES)):
                    record((repeat + offset) % len(LANES), HELDOUT, repeat)
    except RuntimeError as exc:
        status, message = "interrupted", str(exc)

    return {
        "version": 1, "fixture": "refund-v1", "backend": "local-llama.cpp",
        "model": {"name": args.model_name, "sha256": args.model_sha256},
        "repetitions": args.repeats, "request_cap": budget.cap, "model_requests": budget.used,
        "token_cap": budget.token_cap, "tokens_reserved": budget.reserved,
        "per_trial_request_cap": TRIAL_REQUESTS, "per_trial_token_cap": TRIAL_TOKENS,
        "status": status, "message": message,
        "training_scenario": PROBE, "evaluation_fault": HELDOUT,
        "workflow": "shared guided transaction state machine",
        "lanes": lanes, "adaptation": adaptation,
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--llama-port", type=int, default=8080)
    parser.add_argument("--model-name", required=True)
    parser.add_argument("--model-sha256", required=True)
    parser.add_argument("--repeats", type=int, default=3)
    parser.add_argument("--max-requests", type=int, default=171)
    parser.add_argument("--max-tokens", type=int, default=43008)
    args = parser.parse_args()
    if not 1 <= args.repeats <= 4 or not 1024 <= args.llama_port <= 65535:
        parser.error("require one to four repeats and a loopback server port")
    if not re.fullmatch(r"[0-9a-f]{64}", args.model_sha256):
        parser.error("provide the exact lowercase GGUF SHA-256")
    planned = len(LANES) * args.repeats * 2 + 4
    if not planned * TRIAL_REQUESTS + EDITOR_LIMIT <= args.max_requests <= 256:
        parser.error("request cap must cover every planned trial and scripted editor")
    if not planned * TRIAL_TOKENS <= args.max_tokens <= 65536:
        parser.error("token cap must cover every planned trial")
    report = compare(args)
    print(json.dumps(report, ensure_ascii=True, indent=2))
    return int(report["status"] != "complete")


if __name__ == "__main__":
    raise SystemExit(main())
