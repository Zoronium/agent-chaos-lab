"""Run Google's Harness² recursion against the synthetic support fixture."""

import argparse
import json
import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
from threading import Lock

from harness2.core import tree
from harness2.core.proposer import Proposer, ProposerError, Reply
from harness2.core.recursion import run_parallel
from harness2.core.spec import BenchPrompts, BenchSpec, ChannelSpec, RunView
from harness2.substrate.opencode import OpencodeSubstrate


REVISION = "6868817518876de8fd170c6a8354daca273b6191"
TASK = "support-1042"
GUIDANCE = "tool_descriptions/tool_guidance.md"
POLICIES = ("unkeyed", "stable")


class Budget:
    def __init__(self, cap):
        self.cap = cap
        self.used = 0
        self.editors = 0
        self.lock = Lock()

    def charge_editor(self):
        with self.lock:
            if self.used >= self.cap:
                raise ProposerError("shared replay request cap exhausted")
            self.used += 1
            self.editors += 1


class SupportAdapter:
    def __init__(self, root, chaos, budget):
        self.root = root
        self.chaos = chaos
        self.budget = budget
        self.reports = {}
        # Harness² uses the OpenCode tree schema. No OpenCode process runs.
        self.substrate = OpencodeSubstrate()
        channel = ChannelSpec("opencode", "local/deterministic")
        self.spec = BenchSpec(
            name="chaos-support",
            runs_root=root / "runs",
            install_mode="workspace_config",
            prompts=BenchPrompts(work="resolve a returned-order support ticket"),
            channels={"proposer": channel, "selector": channel},
        )
        self.base = {
            "systemprompt.md": "Refund order 1234 once and resolve support ticket CS-1042.\n",
            GUIDANCE: "unkeyed\n",
        }
        tree.write_tree(self.substrate.surface(), self.base, self.base_harness(), stubs=False)

    def tasks(self, split="all"):
        return [TASK]

    def domain_of(self, task_id):
        return "support"

    def task_prompt(self, task_id):
        return "Reconcile the $120 refund for order 1234 and close ticket CS-1042."

    def task_files(self, task_id):
        return None

    def base_harness(self):
        return self.root / "base"

    def validate_tree(self, candidate):
        if candidate.get(GUIDANCE, "").strip() not in POLICIES:
            raise ValueError(f"Choose a fixed support policy in {GUIDANCE}.")

    def execute(self, task_id, harness_dir, run_id, *, timeout=None):
        out = self.root / "executions" / run_id
        if run_id in self.reports:
            return out
        policy = ((harness_dir or self.base_harness()) / GUIDANCE).read_text().strip()
        if policy not in POLICIES:
            raise ValueError("Unknown support replay policy")
        with self.budget.lock:
            remaining = self.budget.cap - self.budget.used
            if remaining < 1:
                raise RuntimeError("shared replay request cap exhausted")
            env = {name: os.environ[name] for name in ("PATH", "SystemRoot") if name in os.environ}
            try:
                run = subprocess.run(
                    [self.chaos, "support-demo", "-out-dir", str(out),
                     "-policy", policy, "-max-requests", str(remaining)],
                    timeout=min(timeout or 20, 20), capture_output=True, text=True, env=env,
                )
                report = json.loads(run.stdout)
                calls = report["model_requests"]
                if not isinstance(calls, int) or not 0 <= calls <= remaining:
                    raise ValueError("invalid request accounting")
                if report["token_cap"] != 0 or report["tokens_reserved"] != 0:
                    raise ValueError("support replay must use zero model tokens")
            except (OSError, subprocess.TimeoutExpired, ValueError, KeyError):
                self.budget.used += remaining
                raise
            self.budget.used += calls
        self.reports[run_id] = (policy, report)
        if run.returncode:
            raise RuntimeError(run.stderr.strip() or "support replay stopped")
        (out / "answer.txt").write_text(self.summary(report), encoding="utf-8")
        return out

    @staticmethod
    def summary(report):
        lines = []
        for trial in report["trials"]:
            run = trial["run"]
            state = run["state"]
            lines.append(
                f"{trial['scenario']}: {run['outcome']}, refunds={state['count']}, "
                f"ticket_closed={state.get('ticket_closed', False)}"
            )
            for event in run.get("events") or []:
                lines.append(f"[ACTION] {event['operation']}\n[OBSERVATION] {json.dumps(event)}")
        return "\n".join(lines)

    def delivered(self, run_dir):
        return (run_dir / "answer.txt").is_file()

    def trajectory(self, run_dir, *, obs_trunc):
        return self.deliverable_text(run_dir)[:obs_trunc]

    def deliverable_text(self, run_dir):
        return (run_dir / "answer.txt").read_text(encoding="utf-8")

    def deliverable_files(self, run_dir):
        return {"answer.txt": self.deliverable_text(run_dir)}


class ScriptedEditor(Proposer):
    def call(self, mission, context_dir, label, **kwargs):
        self.budget.charge_editor()
        context = Path(context_dir)
        workspace = context / "harness"
        policy = "unkeyed"
        notes = "Keep the unkeyed comparison candidate."
        if label.startswith("inv"):
            policy = "stable"
            notes = "Reuse one idempotency key across ambiguous payment retries."
        elif label.startswith("agg"):
            for candidate in sorted((context / "pool").iterdir()):
                trajectory = candidate / "rollout.md"
                if trajectory.is_file() and "support-outage: correct" in trajectory.read_text(encoding="utf-8"):
                    policy = (candidate / "harness" / GUIDANCE).read_text(encoding="utf-8").strip()
                    notes = "Adopt the candidate that resolved the outage trial."
                    break
        (workspace / GUIDANCE).write_text(policy + "\n", encoding="utf-8")
        reply = Reply(label=label, text=f"<notes>{notes}</notes>", ok=True, attempts=1, workspace=workspace)
        self._calls.append(reply)
        return reply


def run_experiment(chaos, cap):
    with TemporaryDirectory(prefix="chaos-harness2-") as temp:
        root = Path(temp)
        budget = Budget(cap)
        adapter = SupportAdapter(root, chaos, budget)
        editor = ScriptedEditor(adapter.spec.channels["proposer"])
        editor.budget = budget
        result = None
        error = ""
        try:
            base = adapter.execute(TASK, None, "base")
            result = run_parallel(
                TASK, 1, [RunView("base", "base", base, True, True)],
                adapter=adapter, prop=editor, work_dir=root / "recursion",
                run_id_of=lambda label: label, base_tree=adapter.base,
                propose_workers=1, rollout_workers=1,
            )
        except (OSError, RuntimeError, ValueError) as exc:
            error = str(exc)

        trials = []
        summary = []
        stopped = None
        for index, (stage, (policy, report)) in enumerate(adapter.reports.items(), 1):
            outcome = next((t["run"]["outcome"] for t in report["trials"]
                            if t["scenario"] == "support-outage"), None)
            summary.append({"stage": stage, "policy": policy, "outage_outcome": outcome})
            for trial in report["trials"]:
                trial["stage"] = stage
                trial["repetition"] = index
                trial["run"]["harness"] = "harness2"
                trials.append(trial)
            if report.get("stopped"):
                stopped = {"harness": "harness2", "scenario": report["stopped"]["scenario"], "repetition": index}
        chosen = result.finals[0] if result and result.finals else None
        ok = (
            not error and result is not None and result.ok and not result.fell_back
            and all(rollout.ok and rollout.delivered for rollout in result.rollouts.values())
            and any(row["stage"] == "base" and row["outage_outcome"] == "duplicate_refund" for row in summary)
            and any(row["stage"] == chosen and row["outage_outcome"] == "correct" for row in summary)
        )
        return {
            "version": 1, "fixture": "refund-v1", "backend": "deterministic-replay",
            "model_requests": budget.used, "request_cap": cap, "token_cap": 0, "tokens_reserved": 0,
            "trials": trials, "stopped": None if ok else stopped or {},
            "harness2": {
                "revision": REVISION, "scripted_editor_calls": budget.editors,
                "stages": summary, "selected": chosen, "ok": ok, "error": error,
                "recursion": result.to_dict() if result else None,
            },
        }, ok


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--max-requests", type=int, default=40)
    parser.add_argument("--chaos", default="/usr/local/bin/chaos")
    args = parser.parse_args()
    if not 1 <= args.max_requests <= 64:
        parser.error("require 1–64 shared replay requests")
    report, ok = run_experiment(args.chaos, args.max_requests)
    print(json.dumps(report, indent=2))
    return 0 if ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
