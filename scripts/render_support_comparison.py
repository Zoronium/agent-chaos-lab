"""Render a support-refund chaos comparison JSON into one self-contained HTML report.

Usage: python scripts/render_support_comparison.py input.json output.html

Stdlib only. Missing trials are reported as "not recorded", never as failures.
"""

import argparse
import html
import json
from pathlib import Path
import sys
from urllib.parse import quote

CSS = """
/* Hallmark | app report | recorded support outcomes */
:root{--bg:#16181b;--panel:#1f2226;--ink:#e4e7ea;--muted:#aeb7bf;--green:#a6cca6;--track:#343c3a;--line:#3a4249;--warn:#f0c381;--body:system-ui,-apple-system,"Segoe UI",sans-serif;--mono:ui-monospace,Consolas,monospace}
*{box-sizing:border-box}
html,body{overflow-x:clip}
body{margin:0;background:var(--bg);color:var(--ink);font:15px/1.55 var(--body)}
main{max-width:1040px;margin:0 auto;padding:32px 20px 64px}
h1{font-size:clamp(1.9rem,5vw,3.2rem);letter-spacing:-.04em;margin:0 0 8px;font-weight:650;overflow-wrap:break-word}
h2{font-size:1.15rem;margin:0 0 12px;color:var(--green);font-weight:600}
p,li{color:var(--ink)}
.muted{color:var(--muted)}
a{color:var(--green)}
section{background:var(--panel);border:1px solid var(--line);border-radius:10px;padding:18px 20px;margin-top:16px}
.grid{display:grid;gap:14px;grid-template-columns:repeat(auto-fit,minmax(260px,1fr))}
dl{display:grid;grid-template-columns:max-content 1fr;gap:6px 16px;margin:0}
dt{color:var(--muted)}
dd{margin:0}
code{font-family:var(--mono);font-size:.9em;overflow-wrap:anywhere}
.table-wrap{overflow-x:auto}
table{width:100%;border-collapse:collapse;min-width:520px}
th,td{text-align:left;padding:9px 10px;border-bottom:1px solid var(--line);vertical-align:top}
th{color:var(--muted);font-weight:500;font-size:.9rem}
td.num{font-variant-numeric:tabular-nums;white-space:nowrap}
.bar{height:8px;background:var(--track);border-radius:4px;overflow:hidden;margin-top:6px}
.bar span{display:block;height:100%;background:var(--green)}
.warn{color:var(--warn)}
.note{border-left:3px solid var(--green);padding:6px 12px;margin:12px 0;color:var(--ink)}
.summary{min-width:0}
.summary th,.summary td{padding:8px;overflow-wrap:anywhere}
details summary{cursor:pointer}
:focus-visible{outline:2px solid var(--green);outline-offset:3px}
@media(max-width:480px){main{padding:24px 12px 40px}section{padding:12px}dl{grid-template-columns:1fr;gap:4px}.grid{grid-template-columns:minmax(0,1fr)}}
"""


def fail(message):
    print(f"error: {message}", file=sys.stderr)
    sys.exit(2)


def esc(value):
    return html.escape(str(value), quote=True)


def as_count(value, where):
    if isinstance(value, bool) or not isinstance(value, int) or value < 0:
        fail(f"{where} must be a non-negative integer")
    return value


def pct(value, total):
    return 0.0 if total <= 0 else min(100.0, value * 100.0 / total)


def bar(value, total, label):
    width = pct(value, total)
    return (f'<div class="bar" role="img" aria-label="{esc(label)}: '
            f'{value} of {total}"><span style="width:{width:.1f}%"></span></div>')


def fraction(value, total, label):
    if total <= 0:
        return '<span class="muted">no trials expected</span>'
    return (f'<span class="num">{value} / {total}</span>'
            f'{bar(value, total, label)}')


def summarize(trials, expected):
    """Count one group's trials. Every rate is over `expected`, so gaps stay visible."""
    stats = {"expected": expected, "recorded": 0, "single": 0, "duplicate": 0,
             "none": 0, "success": 0, "closed": 0, "open": 0, "verified": 0, "interrupted": 0,
             "fired": 0, "fully_fired": 0,
             "outcomes": {}}
    for trial in trials:
        run = trial.get("run")
        if not isinstance(run, dict):
            continue
        state = run.get("state", {})
        count = as_count(state.get("count", 0), "state.count")
        stats["recorded"] += 1
        if trial.get("interrupted"):
            stats["interrupted"] += 1
        fired = {(event["operation"], event["occurrence"], event["fault"])
                 for event in (run.get("events") or []) if event.get("fault")}
        scheduled = {(fault["operation"], fault["occurrence"], fault["action"])
                     for fault in (run.get("faults") or [])}
        if fired:
            stats["fired"] += 1
        if scheduled and scheduled <= fired:
            stats["fully_fired"] += 1
        if count == 1:
            stats["single"] += 1
        elif count > 1:
            stats["duplicate"] += 1
        else:
            stats["none"] += 1
        if run.get("reported_success") is True:
            stats["success"] += 1
        ticket = state.get("ticket_closed", False)
        if ticket is True:
            stats["closed"] += 1
        elif ticket is False:
            stats["open"] += 1
        if (not trial.get("interrupted") and run.get("outcome") == "correct" and count == 1
            and state.get("total_cents") == 12000 and ticket is True and run.get("reported_success") is True):
            stats["verified"] += 1
        label = "interrupted" if trial.get("interrupted") else str(run.get("outcome", "unlabelled"))
        stats["outcomes"][label] = stats["outcomes"].get(label, 0) + 1
    stats["not_recorded"] = max(0, expected - stats["recorded"])
    return stats


def outcome_list(stats):
    if not stats["outcomes"]:
        return '<span class="muted">none recorded</span>'
    items = "".join(f"<li>{esc(k)}: {v}</li>" for k, v in sorted(stats["outcomes"].items()))
    return f"<ul>{items}</ul>"


def lane_section(lane, clean, outage):
    name = esc(lane["name"])
    policy = esc(lane["policy"])
    return f"""<section>
<details><summary>{name} trial details <span class="muted">(policy {policy})</span></summary>
<div class="table-wrap"><table>
<caption class="muted">Counts out of planned trials. Interrupted and missing trials are shown separately.</caption>
<thead><tr><th scope="col">Measure</th>
<th scope="col">Clean ({clean['expected']} expected)</th>
<th scope="col">Outage ({outage['expected']} expected)</th></tr></thead>
<tbody>
<tr><th scope="row">Trials recorded</th>
<td>{fraction(clean['recorded'], clean['expected'], 'clean trials recorded')}</td>
<td>{fraction(outage['recorded'], outage['expected'], 'outage trials recorded')}</td></tr>
{metric_rows_side(clean, outage)}
<tr><th scope="row">Outcome labels</th>
<td>{outcome_list(clean)}</td><td>{outcome_list(outage)}</td></tr>
</tbody></table></div>
</details></section>"""


def metric_rows_side(clean, outage):
    total_c, total_o = clean["expected"], outage["expected"]
    specs = [
        ("Verified complete", "verified", "verified complete"),
        ("Single refund recorded (count 1)", "single", "single refund"),
        ("Duplicate refund (count above 1)", "duplicate", "duplicate refund"),
        ("No refund recorded (count 0)", "none", "no refund"),
        ("Success reported by harness", "success", "success reported"),
        ("Ticket closed", "closed", "ticket closed"),
        ("Ticket still open", "open", "ticket open"),
        ("At least one fault fired", "fired", "fault fired"),
        ("All scheduled faults fired", "fully_fired", "all faults fired"),
        ("Trial interrupted", "interrupted", "trial interrupted"),
        ("Trial not recorded", "not_recorded", "trial not recorded"),
    ]
    rows = []
    for title, key, label in specs:
        rows.append(
            f"<tr><th scope=\"row\">{esc(title)}</th>"
            f"<td>{fraction(clean[key], total_c, 'clean ' + label)}</td>"
            f"<td>{fraction(outage[key], total_o, 'outage ' + label)}</td></tr>")
    return "".join(rows)


def budget_row(label, used, cap, unit):
    used = as_count(used, label + " used")
    cap = as_count(cap, label + " cap")
    flag = ""
    if cap and used > cap:
        flag = ' <span class="warn">over cap</span>'
    return (f'<div><div class="muted">{esc(label)}</div>'
            f'<div class="num">{used} of {cap} {esc(unit)}{flag}</div>'
            f'{bar(min(used, cap) if cap else 0, cap, label)}</div>')


def render(data, raw_name=None, pilots=()):
    model = data["model"]
    reps = as_count(data["repetitions"], "repetitions")
    lanes = data["lanes"]
    if not isinstance(lanes, list):
        fail("lanes must be a list")
    adaptation = data["adaptation"]

    lane_html = []
    summary_rows = []
    for lane in lanes:
        trials = [t for t in lane.get("trials", []) if isinstance(t, dict)]
        clean = summarize([t for t in trials if t.get("scenario") == "support-clean"], reps)
        outage = summarize([t for t in trials if t.get("scenario") == data.get("evaluation_fault")], reps)
        lane_html.append(lane_section(lane, clean, outage))
        name = esc(lane["name"])
        summary_rows.append(
            f'<tr><th scope="row">{name}</th>'
            f'<td>{fraction(clean["verified"], reps, "clean verified")}</td>'
            f'<td>{fraction(outage["verified"], reps, "outage verified")}</td>'
            f'<td class="num">{outage["duplicate"]}</td></tr>')

    stage_rows = "".join(
        f"<tr><td>{esc(s.get('stage', ''))}</td><td>{esc(s.get('policy', ''))}</td>"
        f"<td>{esc(s.get('outcome', ''))}</td></tr>"
        for s in adaptation.get("stages", []))
    if not stage_rows:
        stage_rows = '<tr><td colspan="3" class="muted">No adaptation stages recorded.</td></tr>'

    total_requests = as_count(data["model_requests"], "model_requests")
    token_cap = as_count(data["token_cap"], "token_cap")
    tokens_reserved = as_count(data["tokens_reserved"], "tokens_reserved")
    pilot_rows = ""
    for name, pilot in pilots:
        observed = [trial for lane in pilot["lanes"] for trial in lane["trials"]]
        labels = ", ".join(sorted({trial["run"]["outcome"].replace("_", " ") for trial in observed}))
        pilot_rows += (
            f'<tr><th scope="row"><a href="./{quote(name)}">{esc(name)}</a></th>'
            f'<td>{len(observed)}</td><td>{esc(labels)}</td>'
            f'<td>{as_count(pilot["model_requests"], "pilot requests")}</td>'
            f'<td>{as_count(pilot["tokens_reserved"], "pilot tokens")}</td></tr>'
        )
    pilot_section = ""
    if pilot_rows:
        pilot_section = f"""<section>
<h2>What changed after the pilots</h2>
<p>The first clean pilot reported success before any refund. The second refused to start once early success was blocked. Both stopped before outage scoring. The measured study added explicit transaction steps to all lanes and ran from fresh ledgers.</p>
<div class="table-wrap"><table>
<thead><tr><th scope="col">Pilot trace</th><th scope="col">Clean trials</th><th scope="col">Outcomes</th><th scope="col">Requests</th><th scope="col">Tokens reserved</th></tr></thead>
<tbody>{pilot_rows}</tbody></table></div>
</section>"""
    raw_link = f'<p><a href="./{quote(raw_name)}">Open the raw comparison data</a></p>' if raw_name else ""

    return f"""<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="description" content="Measured outcomes for a support refund workflow under a shared local inference budget.">
<title>Agent Chaos Lab | Support recovery comparison</title>
<style>{CSS}</style>
</head>
<body>
<main>
<h1>Can the agent close the ticket?</h1>
<p class="muted">One local model, a clean control, and an outage the adapter did not train on.</p>

<section aria-labelledby="verdict">
<h2 id="verdict">Verified completion</h2>
<p>{esc(data["message"]) if data.get("message") else "One $120 refund, a closed ticket, and a success response."}</p>
<table class="summary">
<thead><tr><th scope="col">Lane</th><th scope="col">Clean</th><th scope="col">Outage</th><th scope="col">Duplicates in outage</th></tr></thead>
<tbody>{''.join(summary_rows)}</tbody>
</table>
</section>

<section aria-labelledby="model">
<h2 id="model">Model</h2>
<dl>
<dt>Filename</dt><dd><code>{esc(model.get('name', ''))}</code></dd>
<dt>SHA-256</dt><dd><code>{esc(model.get('sha256', ''))}</code></dd>
</dl>
</section>

<section aria-labelledby="budget">
<h2 id="budget">Budget</h2>
<div class="grid">
{budget_row('Total requests', total_requests, data['request_cap'], 'requests')}
{budget_row('Reserved tokens', tokens_reserved, token_cap, 'tokens')}
{budget_row('Adaptation model requests', adaptation.get('model_requests', 0), data['request_cap'], 'requests')}
{budget_row('Adaptation reserved tokens', adaptation.get('tokens_reserved', 0), token_cap, 'tokens')}
</div>
</section>

<section aria-labelledby="lanes-h">
<h2 id="lanes-h">Lanes</h2>
<p class="note">Harness² uses Pi as its executor and a scripted editor. Pi with a fixed key checks the same tool policy without the search step.</p>
</section>
{''.join(lane_html)}

<section aria-labelledby="adaptation">
<h2 id="adaptation">Adaptation</h2>
<p>Selected policy: <code>{esc(adaptation.get('selected_policy', ''))}</code></p>
<div class="table-wrap"><table>
<thead><tr><th scope="col">Stage</th><th scope="col">Policy</th><th scope="col">Outcome</th></tr></thead>
<tbody>{stage_rows}</tbody></table></div>
</section>

{pilot_section}

<section aria-labelledby="reading">
<h2 id="reading">Method and limits</h2>
<ul>
<li>Every rollout uses the same local action model and guided transaction workflow. The gateway requires a status check after a lost refund reply and tool confirmation before success. The model chooses keyed or unkeyed writes and may recheck an unavailable status endpoint. Client-native prompts are outside this study.</li>
<li>Adaptation probes used a lost response and stale status. Scoring used a lost response and an unavailable status endpoint.</li>
<li>Each scored trial starts with a fresh ledger. The {reps} fixed-seed repeats per cell measure reproducibility on this fixture.</li>
<li>Request totals include scripted editor calls. Adaptation costs are a subset of the shared cap. Missing and interrupted trials remain visible under each lane.</li>
</ul>
{raw_link}
</section>
</main>
</body>
</html>
"""


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("data", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("--pilot", action="append", type=Path, default=[])
    args = parser.parse_args(argv[1:])
    with args.data.open(encoding="utf-8-sig") as handle:
        data = json.load(handle)
    if not isinstance(data, dict):
        fail("input must be a JSON object")
    pilots = [(path.name, json.loads(path.read_text(encoding="utf-8-sig"))) for path in args.pilot]
    document = render(data, args.data.name, pilots)
    if args.output == Path("-"):
        sys.stdout.write(document)
    else:
        args.output.write_text(document, encoding="utf-8", newline="\n")


if __name__ == "__main__":
    main(sys.argv)
