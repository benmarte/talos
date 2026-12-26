#!/usr/bin/env bash
# Tests for #1359: the Mission Control redesign of the Fleet, project Dashboard
# and Settings pages. Each test is named by the spec's AC id.
#
#   AC1 the Fleet deck's parts, in order, each a data-part
#   AC2 the Dashboard deck (a project's map page) without the three fleet-only
#       parts, and the header order #1339 shipped
#   AC3 the aggregates worked out by hand from the fixture events log
#   AC4 the live pipeline draws the resolved flow, then Merge
#   AC5 a stage with a stage_when condition is conditional and names it
#   AC6 in-flight issues are chips under their stage; Lanes has one card per
#       record and one free card per empty slot
#   AC7 the Gate verdicts cells follow the verdict mapping, and a conditional
#       stage with no run is skipped
#   AC8 observer findings badge the stage node and the issue's lane card
#   AC9 Quality's report window, advisory scores and empty state
#   AC10 is prose (the harness has no layout engine): the responsive rules are read
#       from the stylesheet instead
#   AC11 the Settings profile cards equal the loader's merged profile names
#   AC12 Cascade's rows carry an origin badge; RESOLVED equals --show
#   AC13 Stages in flow order with their conditions; pipeline.stages is a repo key
#   AC14 one Observers card per entry, and the empty state
#   AC15 the save bar hidden at rest, its live-run reason, and the save 409
#   AC16 stage switches are aria-pressed buttons, and developer has none
#   AC17 the stylesheet's reduced-motion block turns animation off
#   AC18 the map page has no script and its range chips are fragment targets
#   AC19 no page links a web font or an external script
#   AC20 no served CSS sets a font size under 0.75rem
#   AC21 the stylesheet gives every interactive control a 44 px minimum
#
# Sandboxed: TALOS_HOME and every fixture repo live inside $SANDBOX. Every
# request goes to 127.0.0.1 only. Markup is read with an HTML parser; no browser
# renders it, so layout criteria are prose or read from the stylesheet.
set -u
. "$(dirname "$0")/helpers.sh"
make_sandbox || exit 1

TALOS="$TALOS_ROOT/scripts/talos.sh"
CFG_SH="$TALOS_ROOT/scripts/pipeline-config.sh"
MAPPY="$TALOS_ROOT/scripts/talos-map.py"
BOX="$(cd "$SANDBOX" && pwd -P)" || exit 1
# Hermetic HOME: the Fleet page's nearby-project scan walks $HOME, so it must
# never be the developer's real one.
export HOME="$BOX/home"
mkdir -p "$HOME" || exit 1
GHOME="$BOX/talos-home"
REPO="$BOX/widget"
OLD="$BOX/old"
IDLE="$BOX/idle"
mkdir -p "$GHOME/maps" "$REPO" "$OLD" "$IDLE" || exit 1
for d in "$REPO" "$OLD" "$IDLE"; do git -C "$d" init -q || exit 1; done
git -C "$REPO" remote add origin git@github.com:acme/widget.git || exit 1

export TALOS_HOME="$GHOME"
# 2026-12-07T12:00:00Z: the deck reads "now" the way talos-map.py does.
TALOS_NOW="$(python3 -c 'import datetime;print(int(datetime.datetime(2026,12,7,12,tzinfo=datetime.timezone.utc).timestamp()))')"
export TALOS_NOW
unset TALOS_PROFILE TALOS_HARNESS CLAUDECODE PIPELINE_CONFIG TALOS_SETTINGS_IDLE_S TALOS_SETTINGS_NO_OPEN
unset PIPELINE_REPO PIPELINE_PROJECT_NUMBER PIPELINE_BOARD_OWNER PIPELINE_STATUS_FIELD MAX_FIX_ATTEMPTS
unset PIPELINE_SLACK_CHANNEL PIPELINE_DISCORD_CHANNEL PIPELINE_BUZZ_CHANNEL PIPELINE_BUZZ_RELAY TALOS_CONFIG_STRICT_KEYS
# The notifier's credentials: an exported one would light a sink the fixture left dark.
unset SLACK_WEBHOOK_URL SLACK_BOT_TOKEN DISCORD_WEBHOOK_URL DISCORD_BOT_TOKEN TEAMS_WEBHOOK_URL BUZZ_BOT_PRIVATE_KEY BUZZ_RELAY_URL

GFILE="$GHOME/talos.pipeline.json"
PFILE="$REPO/talos.pipeline.json"
# The user file: two global profiles, and projects.acme/widget picking "local".
cat > "$GFILE" <<'JSON'
{"agents": {"profile": "claude",
            "profiles": {"claude": {"runner": "claude", "model": "sonnet"},
                         "local": {"runner": "custom", "runner_cmd": "/bin/true", "model": "qwen3.8",
                                   "base_url": "https://user:secret@gateway.test:8080/v1"}}},
 "projects": {"acme/widget": {"agents": {"profile": "local"}}}}
JSON
# The project file: a declared flow (threat omitted, qa before reviewer), two
# conditions, a project-layer profile, one observer and a token cap.
cat > "$PFILE" <<'JSON'
{"pipeline": {"stages": ["validator", "pm", "developer", "qa", "reviewer"],
              "stage_when": {"qa": ["labels:has-tests"], "pm": ["labels:design"]}},
 "run": {"max_lanes": 3},
 "agents": {"profiles": {"repo-prof": {"model": "haiku", "runner_args": "--url https://user:hidden@args.test:81/v1"}},
            "roles": {"validator": {"effort": "low"}, "pm": {"effort": "medium"},
                      "developer": {"effort": "high"}, "qa": {"effort": "max"}}},
 "observers": [{"name": "lint", "collect": "true", "stages": ["developer"],
                "on_findings": {"developer": "fail", "*": "attach"},
                "on_error": "warn", "timeout_s": 30},
               {"name": "fmt", "collect": "true", "stages": ["qa"]},
               {"name": "types", "collect": "true", "stages": ["qa"]},
               {"name": "broken", "stages": ["qa"]}],
 "notifications": {"events": ["pr-opened", "merged"]},
 "limits": {"tokens_per_issue": 1000, "warn_at": 0.5}}
JSON

# The run records of the widget checkout, under its git common dir.
STATE="$REPO/.git/talos"
mkdir -p "$STATE/lanes" "$STATE/observers/103/reviewer/results" || exit 1
cat > "$STATE/events.jsonl" <<'JSONL'
{"ts": "2026-12-01T10:00:00Z", "event": "merged", "issue": 101, "pr": 201, "role": "developer", "tokens": 100, "duration_s": 10, "cache_read_tokens": 100}
{"ts": "2026-12-02T10:00:00Z", "event": "merged", "issue": 102, "pr": 202, "role": "qa", "tokens": 200, "duration_s": 20}
{"ts": "2026-12-02T09:00:00Z", "event": "adversarial", "issue": 102, "role": "adversarial", "verdict": "FINDINGS"}
{"ts": "2026-12-02T09:30:00Z", "event": "qa", "issue": 102, "role": "qa", "verdict": "CHANGES"}
{"ts": "2026-12-03T10:00:00Z", "event": "merged", "issue": 103, "pr": 203, "role": "reviewer", "tokens": 300, "duration_s": 30, "cache_read_tokens": 100}
{"ts": "2026-12-05T10:00:00Z", "event": "stage", "issue": 104, "role": "qa", "tokens": 50, "duration_s": 40, "verdict": "PASS"}
{"ts": "2026-12-04T10:00:00Z", "event": "blocked", "issue": 108, "summary": "stale, no longer blocked"}
{"ts": ["not a time"], "event": "reviewer", "issue": 109, "role": "reviewer", "verdict": 7}
{"ts": "2026-12-05T11:00:00Z", "event": "stage_complete", "issue": 104, "role": "reviewer", "verdict": "PASS"}
{"ts": "2026-12-05T11:00:01Z", "event": "reviewer", "issue": 104, "role": "reviewer", "verdict": "CHANGES"}
{"ts": "2026-12-05T11:30:00Z", "event": "stage_complete", "issue": 104, "role": "developer", "verdict": "PASS"}
{"ts": "2026-12-05T11:30:01Z", "event": "developer", "issue": 104, "role": "developer", "verdict": "PR_OPENED"}
{"ts": "2026-12-05T11:40:00Z", "event": "stage_complete", "issue": 104, "role": "validator", "verdict": "PASS"}
{"ts": "2026-12-05T11:50:00Z", "event": "qa", "issue": 104, "role": "qa", "verdict": "FAIL", "summary": "PASS: every criterion holds"}
{"ts": "2026-12-05T11:50:01Z", "event": "blocked", "issue": 104, "role": "orchestrator", "summary": "QA failed in PR #204; observer fmt: 1 new finding(s)"}
{"ts": "2026-12-06T10:00:00Z", "event": "blocked", "issue": 105, "summary": "waiting on you"}
{"ts": "2026-12-06T11:00:00Z", "event": "scorer", "issue": 102, "score": 0.8, "stage": "qa", "scorer": "judge", "model": "sonnet", "stage_profile": "judge-prof"}
{"ts": "2026-12-06T12:00:00Z", "event": "scorer", "issue": 103, "score": 0.6, "stage": "reviewer", "scorer": "judge", "model": "haiku", "stage_profile": "judge-prof"}
JSONL
cat > "$STATE/state.json" <<'JSON'
{"collect": {"blocked": [["issue", 105], ["PR", 210]], "queued": [106, 107],
             "prs": [{"issue": 103, "n": 203, "stage": "reviewer"}, {"issue": 110, "n": 210, "stage": "blocked"}], "inflight": [103]}}
JSON
# A lane record with this test's own pid: live for the save's 409, and one
# lane card for the Lanes part. A second record is dead: its process is gone
# and its timestamp is older than the run's stale window.
python3 - "$STATE/lanes/1.json" "$$" "$REPO" <<'PY' || exit 1
import datetime, json, sys
now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
json.dump({"worktree": sys.argv[3], "issue": 103, "role": "reviewer",
           "stage_start": "2026-12-07T11:00:00Z", "ts": now, "pid": int(sys.argv[2])},
          open(sys.argv[1], "w"))
PY
cat > "$STATE/lanes/2.json" <<'JSON'
{"worktree": "/nonexistent/dead-lane", "issue": 999, "role": "qa",
 "stage_start": "2026-11-01T00:00:00Z", "ts": "2026-11-01T00:00:00Z", "pid": 2147483647}
JSON
printf '%s\n' '{"observer": "lint", "role": "reviewer", "findings": [{"id": "a"}, {"id": "b"}]}' \
  > "$STATE/observers/103/reviewer/results/lint.json"
touch -t 202612010000 "$STATE/observers/103/reviewer/results/lint.json" || exit 1
# What a finished run leaves behind: <issue>/last.json, the per-observer state
# records being removed. 104 is lint's newest result.
mkdir -p "$STATE/observers/104" || exit 1
printf '%s\n' '{"observer": "lint", "role": "developer", "findings": [{"id": "c"}, {"id": "d"}, {"id": "e"}]}' \
  > "$STATE/observers/104/last.json"

# fmt ran on 103 and found nothing; types has never left a record.
printf '%s\n' '{"observer": "fmt", "role": "qa", "findings": []}' > "$STATE/observers/103/last.json"
# A second live lane, entered later than the first: the oldest in flight is 103.
python3 - "$STATE/lanes/3.json" "$$" "$REPO" <<'PY' || exit 1
import datetime, json, sys
now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
json.dump({"worktree": sys.argv[3] + "-lane-7", "issue": 104, "role": "qa",
           "stage_start": "2026-12-07T11:50:00Z", "ts": now, "pid": int(sys.argv[2])},
          open(sys.argv[1], "w"))
PY
# The title cache `talos.sh map` fills: one title.
mkdir -p "$BOX/run/talos/meta" "$BOX/titles" || exit 1
printf 'Cache the widget list\n' > "$BOX/run/talos/meta/acme_widget.issue.103"
cp "$BOX/run/talos/meta/acme_widget.issue.103" "$BOX/titles/"
export XDG_RUNTIME_DIR="$BOX/run"
# One skill name in two scopes: the repo's wins, the global one is shadowed.
mkdir -p "$REPO/skills/house-style" "$GHOME/skills/house-style" || exit 1
printf 'x\n' > "$REPO/skills/house-style/SKILL.md"
printf 'x\n' > "$GHOME/skills/house-style/SKILL.md"

# q.py <html-file> <verb> ...: read the page's markup, never its layout.
cat > "$BOX/q.py" <<'PY'
import sys
from html.parser import HTMLParser

VOID = ("meta", "link", "br", "input", "hr", "img")

class Node:
    def __init__(self, tag, attrs, parent):
        self.tag, self.attrs, self.parent, self.kids = tag, attrs, parent, []
    def walk(self):
        yield self
        for k in self.kids:
            if isinstance(k, Node):
                yield from k.walk()
    def text(self):
        return " ".join("".join(k if isinstance(k, str) else " " + k.text() + " "
                                for k in self.kids).split())
    def find(self, tag=None, **attrs):
        want = {k.replace("_", "-"): v for k, v in attrs.items()}
        return [n for n in self.walk() if n is not self and (tag is None or n.tag == tag)
                and all(n.attrs.get(k) == v for k, v in want.items())]
    def classes(self):
        return self.attrs.get("class", "").split()
    def has(self, name):
        return [n for n in self.walk() if n is not self and name in n.classes()]

class Tree(HTMLParser):
    def __init__(self):
        super().__init__()
        self.root = self.cur = Node("root", {}, None)
    def handle_starttag(self, tag, attrs):
        n = Node(tag, {k: v or "" for k, v in attrs}, self.cur)
        self.cur.kids.append(n)
        if tag not in VOID:
            self.cur = n
    def handle_endtag(self, tag):
        n = self.cur
        while n.parent and n.tag != tag:
            n = n.parent
        if n.parent:
            self.cur = n.parent
    def handle_data(self, data):
        self.cur.kids.append(data)

t = Tree()
with open(sys.argv[1], encoding="utf-8") as f:
    t.feed(f.read())
root, verb, args = t.root, sys.argv[2], sys.argv[3:]

def part(name):
    for n in root.walk():
        if n.attrs.get("data-part") == name:
            return n
    return None

if verb == "parts":            # every data-part, in document order
    print(" ".join(n.attrs["data-part"] for n in root.walk() if "data-part" in n.attrs))
elif verb == "header-pieces":  # the header's pieces, in order
    box = part("header")
    print(" ".join(n.attrs["data-piece"] for n in box.walk() if "data-piece" in n.attrs) if box else "")
elif verb == "lanes-chip":    # the header's lanes-live chip text
    chip = next((n for n in root.walk() if n.attrs.get("data-piece") == "lanes-live"), None)
    print(chip.text() if chip else "")
elif verb == "kpi":           # <name> <b|small|class|spark>
    box = next((n for n in root.walk() if n.attrs.get("data-kpi") == args[0]), None)
    what = args[1]
    if box is None:
        print("")
    elif what == "b":
        print(" ".join(b.text() for b in box.find("b")))
    elif what == "text":
        print(box.text())
    elif what == "small":
        print(" ".join(s.text() for s in box.find("small")))
    elif what == "class":
        print(" ".join(box.classes()))
    elif what == "spark":
        svg = box.find("svg")
        print(svg[0].attrs.get("data-values", "") if svg else "")
elif verb == "fact":          # <name>: its data-value, else its text
    found = [n for n in root.walk() if n.attrs.get("data-fact") == args[0]]
    print(found[0].attrs.get("data-value", found[0].text()) if found else "")
elif verb == "node":          # <stage> <count|class|when|obs|chips|avg>
    found = [n for n in root.walk() if n.attrs.get("data-stage") == args[0] and "mc-node" in n.classes()]
    node, what = (found[0] if found else None), args[1]
    if node is None:
        print("")
    elif what == "count":
        print(" ".join(b.text() for b in node.find("b")))
    elif what == "class":
        print(" ".join(node.classes()))
    elif what == "when":
        print(" ".join(w.text() for w in node.has("mc-when")))
    elif what == "obs":
        badges = node.has("mc-obs-badge")
        print(badges[0].attrs.get("data-observer", "") if badges else "")
    elif what == "chips":
        print(" ".join(c.attrs.get("data-issue", "") for c in node.has("mc-issue-chip")))
    elif what == "avg":
        avgs = node.has("mc-avg")
        print(avgs[0].attrs.get("data-avg", "") if avgs else "")
    elif what == "order":     # not used per node
        print("")
elif verb == "flow":          # every node's data-stage, in order (Merge included)
    print(" ".join(n.attrs["data-stage"] for n in root.walk()
                   if "mc-node" in n.classes() and "data-stage" in n.attrs))
elif verb == "lane":          # <count|free|issues|obs>
    box = part("lanes")
    cards = box.find(article=("")) if box else []
    cards = [n for n in box.walk() if n.tag == "article" and "mc-lane" in n.classes()] if box else []
    what = args[0]
    if what == "count":
        print(len([c for c in cards if "free" not in c.classes()]))
    elif what == "free":
        print(len([c for c in cards if "free" in c.classes()]))
    elif what == "issues":
        print(" ".join(c.attrs.get("data-issue", "") for c in cards if "data-issue" in c.attrs))
    elif what == "obs":
        print(" ".join(b.attrs.get("data-observer", "") for c in cards for b in c.has("mc-obs-badge")))
elif verb == "gate":          # <stage> <cells|rate>
    row = next((n for n in root.walk() if n.tag == "tr" and n.attrs.get("data-stage") == args[0]
                and part("gates") is not None and any(x is n for x in part("gates").walk())), None)
    if row is None:
        print("")
    elif args[1] == "cells":
        print(" ".join(c.attrs.get("data-cell", "") for c in row.walk() if "mc-cell" in c.classes()))
    else:
        rate = [td for td in row.find("td") if "data-rate" in td.attrs]
        print(rate[0].attrs["data-rate"] if rate else "")
elif verb == "quality":       # <avg|rows|empty|text>
    box = part("quality")
    what = args[0]
    if what == "avg":
        gauge = box.has("mc-gauge-big") if box else []
        print(gauge[0].attrs.get("data-score", "") if gauge else "")
    elif what == "rows":
        print(" ".join("%s=%s" % (n.attrs["data-stage"], n.attrs["data-score"])
                       for n in box.walk() if n.tag == "li" and "data-stage" in n.attrs) if box else "")
    elif what == "empty":
        empties = [n for n in box.walk() if "data-empty" in n.attrs] if box else []
        print(empties[0].attrs["data-empty"] if empties else "")
    elif what == "text":
        print(box.text() if box else "")
elif verb == "role-tokens":   # <role>
    box = part("tokens")
    rows = [n for n in box.walk() if n.tag == "li" and n.attrs.get("data-role") == args[0]] if box else []
    print(rows[0].attrs.get("data-tokens", "") if rows else "")
elif verb == "cache":
    found = [n for n in root.walk() if "data-cache-share" in n.attrs]
    print(found[0].attrs["data-cache-share"] if found else "")
elif verb == "spend":          # the Limits & spend bars' issues, in order
    box = part("limits")
    print(" ".join(n.attrs.get("data-issue", "") for n in (box.walk() if box else [])
                   if n.tag == "li" and "data-issue" in n.attrs))
elif verb == "spend-warn":    # the warn line's percentage and its class
    box = part("limits")
    bars = next((n for n in (box.walk() if box else []) if "mc-spend" in n.classes()), None)
    print("%s %s" % (bars.attrs.get("data-warn", ""), " ".join(bars.classes())) if bars else "")
elif verb == "needs":          # the Needs you entries' issues, in order
    box = part("needs")
    print(" ".join(n.attrs.get("data-issue", "") for n in (box.walk() if box else [])
                   if n.tag == "li" and "data-issue" in n.attrs))
elif verb == "avg":           # <stage>
    found = [n for n in root.walk() if n.attrs.get("data-stage") == args[0] and "mc-node" in n.classes()]
    avgs = found[0].has("mc-avg") if found else []
    print(avgs[0].attrs.get("data-avg", "") if avgs else "")
elif verb == "bar":           # <day>: the throughput bar's count
    box = part("throughput")
    bars = [n for n in box.walk() if n.attrs.get("data-day") == args[0]] if box else []
    print(bars[0].attrs.get("data-count", "") if bars else "")
elif verb == "project-clean": # <slug>: the no-fix bar's class
    card = next((n for n in root.walk() if n.attrs.get("data-project") == args[0]
                 and "mc-project" in n.classes()), None)
    bar = next((n for n in card.has("mc-clean")[0].walk() if n.tag == "i"), None) if card else None
    print(bar.attrs.get("class", "") if bar else "")
elif verb == "profiles":      # the Settings profile cards' names
    box = part("profiles")
    print(" ".join(n.attrs["data-profile"] for n in (box.walk() if box else [])
                   if "data-profile" in n.attrs and n.attrs["data-profile"] != "__new"))
elif verb == "profile-field":  # <profile> <field>: the field's value
    box = part("profiles")
    card = next((n for n in (box.walk() if box else []) if n.attrs.get("data-profile") == args[0]), None)
    field = next((n for n in card.walk() if n.attrs.get("data-field") == args[1]), None) if card else None
    print(field.find("b")[0].text() if field and field.find("b") else "")
elif verb == "cascade":       # one line per row: layer=origin=value
    for n in root.walk():
        if "mc-cascade-row" in n.classes():
            print("%s=%s=%s" % (n.attrs.get("data-layer", ""), n.attrs.get("data-origin", ""),
                                n.attrs.get("data-value", "")))
elif verb == "cascade-state": # one line per row: layer=state
    for n in root.walk():
        if "mc-cascade-row" in n.classes():
            state = next((c for c in n.classes() if c in ("win", "set", "dim")), "")
            print("%s=%s" % (n.attrs.get("data-layer", ""), state))
elif verb == "stage-rows":    # one line per Settings stage row: stage=saves-to
    box = part("stages")
    for n in (box.walk() if box else []):
        if n.tag == "tr" and "data-stage" in n.attrs:
            print("%s=%s" % (n.attrs["data-stage"], n.attrs.get("data-saves-to", "")))
elif verb == "stage-cell":    # <stage> <col>: the cell's text
    box = part("stages")
    row = next((n for n in (box.walk() if box else []) if n.tag == "tr"
                and n.attrs.get("data-stage") == args[0]), None)
    cell = next((td for td in row.find("td") if td.attrs.get("data-col") == args[1]), None) if row else None
    print(cell.text() if cell else "")
elif verb == "effort-bars":   # <stage>: the effort meter's lit bars
    box = part("stages")
    row = next((n for n in (box.walk() if box else []) if n.tag == "tr"
                and n.attrs.get("data-stage") == args[0]), None)
    meter = next((n for n in row.walk() if "mc-effort" in n.classes()), None) if row else None
    print(len([i for i in meter.walk() if i.tag == "i" and "on" in i.classes()]) if meter else "")
elif verb == "switch":        # <stage>: control:aria-pressed, or none
    box = part("stages")
    row = next((n for n in (box.walk() if box else []) if n.tag == "tr"
                and n.attrs.get("data-stage") == args[0]), None)
    if row is None:
        print("")
    else:
        buttons = [n for n in row.walk() if n.tag == "button" and "mc-switch" in n.classes()]
        inputs = [n for n in row.walk() if n.tag == "input" and n.attrs.get("role") == "switch"]
        if buttons:
            print("button:%s" % buttons[0].attrs.get("aria-pressed", ""))
        elif inputs:
            print("input")
        else:
            print("none")
elif verb == "observer-cards":  # one line per Observers card: name|stages|rules
    box = part("observers")
    for n in (box.walk() if box else []):
        if n.tag == "article" and "data-observer" in n.attrs:
            stages = " ".join(c.text() for c in n.has("mc-stage-chip"))
            rules = " ".join(r.attrs.get("data-rule", "") for r in n.has("mc-rule"))
            print("%s|%s|%s" % (n.attrs["data-observer"], stages, rules))
elif verb == "observer-last":  # one card's last-result line
    box = part("observers")
    for n in (box.walk() if box else []):
        if n.tag == "article" and n.attrs.get("data-observer") == args[0]:
            print(" ".join(c.text() for c in n.has("mc-last")))
elif verb == "event-chips":    # name:on|off per notification event chip
    box = part("notifications")
    print(" ".join("%s:%s" % (n.attrs["data-event"], "on" if "on" in n.classes() else "off")
                   for n in (box.walk() if box else []) if "data-event" in n.attrs))
elif verb == "fact-text":     # one facts-strip value
    found = [n for n in root.walk() if n.attrs.get("data-fact") == args[0]]
    print(" ".join(b.text() for b in found[0].find("b")) if found else "")
elif verb == "unread":
    print(" ".join(n.text() for n in root.walk() if "data-unread" in n.attrs))
elif verb == "resolved-row":   # <key>: its layer|badge class|value
    for n in part("resolved").walk():
        if n.tag == "tr" and n.attrs.get("data-resolved-key") == args[0]:
            cells = n.find("td")
            print("%s|%s|%s" % (n.attrs.get("data-resolved-layer", ""), " ".join(cells[1].classes()), cells[0].text()))
elif verb == "fact-layer":     # <key>: the fact card's layer|badge text
    for n in part("facts").walk():
        if n.attrs.get("data-fact") == args[0]:
            print("%s|%s" % (n.attrs.get("data-layer", ""), " ".join(b.text() for b in n.has("mc-badge"))))
elif verb == "unnamed-layers":  # fact badges and resolved rows naming a layer the legend does not have
    named = {n.attrs["data-legend"] for n in root.walk() if "data-legend" in n.attrs}
    used = {b.text() for b in part("facts").has("mc-badge")}
    used |= {n.attrs["data-resolved-layer"] for n in part("resolved").walk() if "data-resolved-layer" in n.attrs}
    print(" ".join(sorted(used - named)))
elif verb == "part-text":      # <part>
    print(part(args[0]).text())
elif verb == "resolved-text":
    print(part("resolved").text())
elif verb == "observers-empty":
    box = part("observers")
    print(" ".join(n.text() for n in box.walk() if "data-empty" in n.attrs) if box else "")
elif verb == "repo-keys":
    found = [n for n in root.walk() if "data-repo-keys" in n.attrs]
    print(found[0].attrs["data-repo-keys"] if found else "")
elif verb == "saves-to":      # the Saves to select's option values
    found = [n for n in root.walk() if n.tag == "select" and n.attrs.get("id") == "saves-to"]
    print(" ".join(o.attrs.get("value", "") for o in found[0].find("option")) if found else "")
elif verb == "savebar":       # <hidden|live|reason|disabled|text>
    found = [n for n in root.walk() if n.attrs.get("id") == "savebar"]
    bar = found[0] if found else None
    what = args[0]
    if bar is None:
        print("")
    elif what == "hidden":
        print("yes" if "hidden" in bar.attrs else "no")
    elif what == "live":
        print(bar.attrs.get("data-live", ""))
    elif what == "reason":
        print(" ".join(n.text() for n in bar.walk() if n.attrs.get("id") == "savebar-live"))
    elif what == "disabled":
        save = [n for n in bar.walk() if n.attrs.get("id") == "save"]
        print("yes" if save and "disabled" in save[0].attrs else "no")
elif verb == "chip-targets":  # the range chips' fragment targets
    print(" ".join(a.attrs["href"][1:] for a in root.walk()
                   if a.tag == "a" and "data-range-chip" in a.attrs
                   and a.attrs.get("href", "").startswith("#")))
elif verb == "ids":
    print(" ".join(n.attrs["id"] for n in root.walk() if n.attrs.get("id")))
elif verb == "external":      # every link/script that is not served by this app
    for n in root.walk():
        if n.tag == "link" and n.attrs.get("href") not in ("", "/style.css", "/favicon.svg"):
            print("link %s" % n.attrs.get("href"))
        if n.tag == "script" and n.attrs.get("src") not in ("/ui.js", "/app.js", "/live.js", "/menus.js"):
            print("script %s" % n.attrs.get("src"))
elif verb == "fact-text":     # <name>: the fact's whole text
    found = [n for n in root.walk() if n.attrs.get("data-fact") == args[0]]
    print(found[0].text() if found else "")
elif verb == "chip-link":     # <issue>: the href of its chip under a stage node
    chip = next((n for n in root.walk() if "mc-issue-chip" in n.classes()
                 and n.attrs.get("data-issue") == args[0]), None)
    links = chip.find("a") if chip else []
    print(links[0].attrs.get("href", "") if links else "")
elif verb == "live-nodes":    # the stages whose connector carries the spark
    print(" ".join(n.attrs["data-stage"] for n in root.walk()
                   if "mc-node" in n.classes() and "live" in n.classes()))
elif verb == "range-total":   # <range>: that range's own total
    box = next((n for n in root.walk() if n.attrs.get("data-range") == args[0]), None)
    total = next((n for n in box.walk() if "data-total" in n.attrs), None) if box else None
    print(total.attrs["data-total"] if total else "")
elif verb == "score-group":   # <profile|model>: name=score rows of one grouping
    print(" ".join("%s=%s" % (n.attrs["data-" + args[0]], n.attrs["data-score"])
                   for n in part("quality").walk() if n.tag == "li" and "data-" + args[0] in n.attrs))
elif verb == "lane-text":     # <issue>: the lane card's text
    print(" ".join(n.text() for n in root.walk()
                   if "mc-lane" in n.classes() and n.attrs.get("data-issue") == args[0]))
elif verb == "forget":        # the slugs whose project card has the Remove button
    print(" ".join(n.attrs["data-forget"] for n in part("projects").walk()
                   if n.tag == "button" and "data-forget" in n.attrs))
elif verb == "forms-to":      # every form action in a part
    print(" ".join(n.attrs.get("action", "") for n in part(args[0]).walk() if n.tag == "form"))
elif verb == "skills":        # name=scope(shadowed...)
    print(" ".join("%s=%s(%s)" % (n.attrs["data-skill"], n.attrs["data-scope"],
                                  " ".join(s.text() for s in n.find("s")))
                   for n in part("skills").walk() if "data-skill" in n.attrs))
elif verb == "rail":          # the rail's links that name no element of the page
    have = {n.attrs["id"] for n in root.walk() if n.attrs.get("id")}
    nav = next(n for n in root.walk() if n.tag == "nav" and "side" in n.classes())
    print(" ".join(a.attrs["href"] for a in nav.find("a")
                   if a.attrs.get("href", "").startswith("#") and a.attrs["href"][1:] not in have))
elif verb == "legend":
    print(" ".join(n.attrs["data-legend"] for n in root.walk() if "data-legend" in n.attrs))
elif verb == "edit-target":   # <path>: the file its control writes, and whether it is a repo key
    for n in root.walk():
        if "edit" in n.classes() and n.attrs.get("data-path") == args[0]:
            print("%s repo=%s" % (n.attrs.get("data-file", ""), "yes" if "data-repo" in n.attrs else "no"))
            break
elif verb == "scripts":
    print(len(root.find("script")))
PY
q() { python3 -I "$BOX/q.py" "$@"; }

PIDS=""
trap '_is_trap_owner && { [ -z "$PIDS" ] || kill $PIDS 2>/dev/null; }; _sandbox_cleanup' EXIT
exited() { ! kill -0 "$SRV_PID" 2>/dev/null; }
started() { grep -q '^settings=' "$SRV_OUT" || exited; }
SRV_OUT="$BOX/server.out"
: > "$SRV_OUT"
( cd "$REPO" && exec bash "$TALOS" settings --no-open --port 0 ) > "$SRV_OUT" 2> "$BOX/server.err" &
SRV_PID=$!
PIDS="$PIDS $SRV_PID"
wait_until 30 started
URL="$(sed -n 's/^settings=//p' "$SRV_OUT")"
HOSTPORT="${URL#*://}"; HOSTPORT="${HOSTPORT%%/*}"
BASE="http://$HOSTPORT"
TOKEN="${URL##*\?t=}"
if [ -z "$TOKEN" ]; then
  fail "the dashboard server did not start" "$(head -5 "$BOX/server.err")"
  finish
fi
req() { curl -s --max-time 30 --noproxy '*' "$@"; }
page() { : > "$2"; req -o "$2" -b "talos_settings=$TOKEN" "$BASE$1"; }

# The registry, written after the server started (the launcher re-renders this
# checkout's entry first): three projects, widget newest.
python3 - "$GHOME/maps/index.json" "$BOX" <<'PY' || exit 1
import json, sys
path, box = sys.argv[1], sys.argv[2]
reg = {
    "acme/widget": {"root": box + "/widget", "file": "acme-widget.html", "provider": "github",
                    "updated": "2026-12-07T10:00:00Z", "state_read": "2026-12-07T10:00:00Z",
                    "line": "x", "run": {"going": True, "lanes": 1}},
    "acme/old": {"root": box + "/old", "file": "acme-old.html", "provider": "github",
                 "updated": "2026-12-01T10:00:00Z", "state_read": "2026-12-01T10:00:00Z", "line": "x"},
    "acme/idle": {"root": box + "/idle", "file": "acme-idle.html", "provider": "github",
                  "updated": "2026-12-02T10:00:00Z", "state_read": "2026-12-02T10:00:00Z", "line": "x"},
}
json.dump(reg, open(path, "w"), indent=1)
PY

mkdir -p "$STATE/quality" || exit 1
cat > "$STATE/quality/latest.json" <<'JSON'
{"version":1,"repo":"acme/widget","period_end":"2026-12-05T16:00:00+00:00","merged":7,"scores":1,
 "judging":{"recorded":1,"skipped":2,"failed":3},"detail":"private-report-text"}
JSON

FLEET="$BOX/fleet.html"
PROJ="$BOX/project.html"
GLOB="$BOX/global.html"
page / "$FLEET"
page /project/acme/widget "$PROJ"
page /global "$GLOB"
page /style.css "$BOX/style.css"
page /app.js "$BOX/app.js"

# The Dashboard page: a project's map page, rendered by talos-map.py itself.
render_map() {  # <repo> <slug> <config>
  printf '' | python3 -I "$MAPPY" --events "$1/.git/talos/events.jsonl" --state "$1/.git/talos/state.json" \
    --home "$GHOME" --provider github --repo "$2" --scripts "$TALOS_ROOT/scripts" \
    --titles "$BOX/titles" --stage-timeouts "default=21600" --root "$1" --config "$3" \
    --profile "" --profiles "" > /dev/null 2> "$BOX/map.err"
}
# Every script the render starts is logged: a run redraws the map as each stage starts.
mkdir -p "$BOX/bin"
printf '#!/bin/sh\nprintf "%%s\\n" "$*" >> "%s/started"\nexec "%s" "$@"\n' "$BOX" "$(command -v bash)" > "$BOX/bin/bash"
chmod +x "$BOX/bin/bash"
PATH="$BOX/bin:$PATH" render_map "$REPO" acme/widget "$PFILE"
assert_contains "$(cat "$BOX/started")" "pipeline-config.sh --show" "AC6 the map render reads the resolved config"
assert_not_contains "$(cat "$BOX/started")" "pipeline-agent.sh" "AC6 and never starts the agent script"
render_map "$OLD" acme/old ""
DASH="$GHOME/maps/acme-widget.html"
DASH_OLD="$GHOME/maps/acme-old.html"

# ── AC1: the Fleet deck's parts, in order ────────────────────────────────────
PARTS="$(q "$FLEET" parts)"
WANT="header ticker hero kpis pipeline lanes needs throughput tokens gates quality projects add-project config-files"
MISSING=""
for want in $WANT; do
  case " $PARTS " in *" $want "*) ;; *) MISSING="$MISSING $want" ;; esac
done
assert_eq "" "$MISSING" "AC1 the Fleet page renders every deck part"
ORDERED="$(python3 - "$PARTS" "$WANT" <<'PY'
import sys
have, want = sys.argv[1].split(), sys.argv[2].split()
i = 0
for name in have:
    if i < len(want) and name == want[i]:
        i += 1
print("yes" if i == len(want) else "no")
PY
)"
assert_eq "yes" "$ORDERED" "AC1 the parts appear in the design's order"
assert_contains "$(q "$FLEET" kpi running class)" "mc-kpi" "AC1 the KPI tiles are stable elements"

# ── AC2: the Dashboard deck, and the header order ───────────────────────────
DPARTS="$(q "$DASH" parts)"
assert_eq "" "$(printf '%s' "$DPARTS" | grep -o -E 'projects|add-project|config-files' | tr '\n' ' ')" \
  "AC2 the Dashboard has no Projects, Add a project or Config files part"
assert_contains "$DPARTS" "pipeline" "AC2 the Dashboard renders the deck"
assert_contains "$DPARTS" "quality" "AC2 the Dashboard renders the deck's last part"
assert_eq "brand switcher tabs profile meta lanes-live theme" "$(q "$DASH" header-pieces)" \
  "AC2 the Dashboard header keeps the order #1339 shipped"
assert_eq "brand switcher tabs meta lanes-live theme" "$(q "$FLEET" header-pieces)" \
  "AC2 the Fleet header has the same pieces in order (no profile control without a project)"

# ── AC3: the aggregates, worked out by hand ─────────────────────────────────
assert_eq "1,1,1,0,0,0,0" "$(q "$FLEET" kpi merged spark)" "AC3 the merged sparkline is one value per day"
assert_eq "100,200,300,0,50,0,0" "$(q "$FLEET" kpi tokens spark)" "AC3 the tokens sparkline is one value per day"
assert_eq "3" "$(q "$FLEET" kpi merged b)" "AC3 Merged 7d sums the fixture's merged events"
assert_eq "650" "$(q "$FLEET" kpi tokens b | sed 's/^0$/0/')" "AC3 Tokens 7d sums the fixture's tokens"
for day in 2026-12-01:1 2026-12-02:1 2026-12-03:1 2026-12-04:0; do
  assert_eq "${day#*:}" "$(q "$FLEET" bar "${day%%:*}")" "AC3 the throughput bar for ${day%%:*} is ${day#*:}"
done
assert_eq "100" "$(q "$FLEET" role-tokens developer)" "AC3 7-day tokens per role: developer"
assert_eq "250" "$(q "$FLEET" role-tokens qa)" "AC3 7-day tokens per role: qa (200 + 50)"
assert_eq "300" "$(q "$FLEET" role-tokens reviewer)" "AC3 7-day tokens per role: reviewer"
# 200 cache reads of (650 stage tokens + 200 cache reads) = 23.5% -> 24%
assert_eq "24" "$(q "$FLEET" cache)" "AC3 the cache share is cache reads over every input token"
assert_eq "10" "$(q "$FLEET" avg developer)" "AC3 average duration_s: developer"
assert_eq "30" "$(q "$FLEET" avg qa)" "AC3 average duration_s: qa ((20 + 40) / 2)"
assert_eq "67" "$(q "$FLEET" fact no-fix)" "AC3 merged with no fix round: 2 of 3 merged issues"
assert_eq "v-67" "$(q "$FLEET" project-clean acme/widget)" "AC3 the no-fix bar sets its share as a v-N class"
assert_eq "v-0" "$(q "$FLEET" project-clean acme/old)" "AC3 each project card shows its own no-fix share"

# ── AC4: the live pipeline draws the resolved flow, then Merge ──────────────
assert_eq "validator pm developer qa reviewer merge" "$(q "$DASH" flow)" \
  "AC4 the declared flow omits threat and puts qa before reviewer"
DEFAULT_FLOW="validator planner pm designer threat developer qa docs reviewer security adversarial merge"
assert_eq "$DEFAULT_FLOW" "$(q "$DASH_OLD" flow)" "AC4 no declared flow draws the built-in default order"

# ── AC5: a conditional stage ────────────────────────────────────────────────
assert_contains "$(q "$DASH" node qa class)" "conditional" "AC5 a stage with a condition is conditional"
assert_eq "when labels:has-tests" "$(q "$DASH" node qa when)" "AC5 the when tag names the condition"
assert_not_contains "$(q "$DASH" node developer class)" "conditional" "AC5 an unconditional stage is not"

# ── AC6: in-flight chips and Lanes ──────────────────────────────────────────
assert_eq "103" "$(q "$DASH" node reviewer chips)" "AC6 the in-flight issue is a chip under its stage"
assert_eq "" "$(q "$DASH" node developer chips)" "AC6 no chip under a stage with nothing in flight"
assert_eq "2" "$(q "$DASH" lane count)" "AC6 one card per live lane record"
assert_eq "1" "$(q "$DASH" lane free)" "AC6 one free card per empty slot up to run.max_lanes (3 - 2)"
assert_eq "2 / 3 lanes live" "$(q "$DASH" lanes-chip)" "AC6 a dead lane record is not counted live"

# ── AC7: gate verdict cells ────────────────────────────────────────────────
QA_CELLS="$(q "$DASH" gate qa cells)"
assert_contains "$QA_CELLS" "fix-round" "AC7 a CHANGES verdict is a fix-round cell"
assert_contains "$QA_CELLS" "pass" "AC7 a PASS verdict is a pass cell"
assert_contains "$(q "$DASH" gate pm cells)" "skipped" "AC7 a conditional stage with no run is skipped"
assert_eq "33" "$(q "$DASH" gate qa rate)" "AC7 the pass rate is pass cells over the verdicts (1 of 3)"

# ── AC8: observer badges ───────────────────────────────────────────────────
assert_eq "2" "$(q "$DASH" node reviewer obs)" "AC8 the stage node badges the finding count"
assert_eq "2 3" "$(q "$DASH" lane obs)" "AC8 each issue's lane card badges its own findings"

# ── AC9: Quality ───────────────────────────────────────────────────────────
assert_eq "0.700" "$(q "$DASH" quality avg)" "AC9 the gauge averages the scorer events ((0.8 + 0.6) / 2)"
assert_eq "qa=0.800 reviewer=0.600" "$(q "$DASH" quality rows)" "AC9 one row per stage with its average"
assert_eq "scores" "$(q "$DASH_OLD" quality empty)" "AC9 with no scorer events the empty state shows"
assert_contains "$(q "$DASH_OLD" quality text)" "No scores yet" "AC9 the empty state's text"
assert_contains "$(q "$DASH_OLD" quality text)" "talos.sh quality run" "AC9 suggest a report before the first score"
QUALITY="$(q "$DASH" quality text)"
assert_contains "$QUALITY" "Window ending 2026-12-05" "AC9 the report date is the window end, not today"
assert_contains "$QUALITY" "7 merged · 1 score" "AC9 report counts are independent of log totals"
assert_contains "$QUALITY" "1 recorded · 2 skipped · 3 failed" "AC9 disclose incomplete judging"
assert_contains "$QUALITY" "2 advisory scores · 3 stage runs" "AC9 the gauge describes the event log"
assert_not_contains "$(cat "$DASH")" "private-report-text" "AC9 free text in reports stays private"
assert_not_contains "$(q "$FLEET" quality text)" "Latest report" "AC9 a project report is not a fleet report"
mkdir -p "$OLD/.git/talos/quality" || exit 1
printf '%s\n' '{"version":1,"repo":"acme/old","period_end":"2026-12-06T00:00:00+00:00","merged":4,"scores":0}' \
  > "$OLD/.git/talos/quality/latest.json"
render_map "$OLD" acme/old ""
QUALITY="$(q "$DASH_OLD" quality text)"
assert_contains "$QUALITY" "4 merged · 0 scores" "AC9 a report needs no model scores"
assert_not_contains "$QUALITY" "Judging" "AC9 no judging results are invented"
assert_not_contains "$QUALITY" "quality run" "AC9 no first-run hint once a report exists"
assert_eq "" "$(q "$DASH_OLD" quality avg)" "AC9 no gauge without scores"

# ── AC10 is prose: the responsive rules are read from the stylesheet ───────
assert_contains "$(cat "$BOX/style.css")" "@media (max-width:700px)" "AC10 the narrow layout stacks the pipeline and KPI tiles"

# ── AC11: profile cards equal the loader's merged profile names ────────────
LOADER_PROFILES="$( ( cd "$REPO" && bash "$CFG_SH" --show --profiles 2>/dev/null ) \
  | awk -F'\t' '$1 == "sources.profiles" {print $2}' | tr ',' ' ')"
assert_eq "claude local repo-prof" "$(printf '%s' "$LOADER_PROFILES" | tr ' ' '\n' | sort | tr '\n' ' ' | sed 's/ $//')" \
  "AC11 fixture: the loader merges the project layer's profile"
assert_eq "$(printf '%s' "$LOADER_PROFILES" | tr ' ' '\n' | sort | tr '\n' ' ' | sed 's/ $//')" \
             "$(q "$PROJ" profiles | tr ' ' '\n' | sort | tr '\n' ' ' | sed 's/ $//')" \
  "AC11 the Settings profile cards are exactly the loader's merged names"
assert_contains "$(q "$PROJ" profiles)" "repo-prof" "AC11 the project layer's profile is there"
assert_eq "args.test:81" "$(q "$PROJ" profile-field repo-prof endpoint)" "AC11 a URL only the runner's arguments name is the card's endpoint, without its user info"

# ── AC12: the cascade ─────────────────────────────────────────────────────
CASCADE="$(q "$PROJ" cascade)"
assert_eq "6" "$(printf '%s\n' "$CASCADE" | grep -c .)" "AC12 one row per layer (DEFAULT GLOBAL REPO PROJECT ENV RESOLVED)"
assert_eq "" "$(printf '%s\n' "$CASCADE" | awk -F= '$2 == ""')" "AC12 every row carries an origin badge"
SHOWN_PROFILE="$( ( cd "$REPO" && bash "$CFG_SH" agents.profile 2>/dev/null ) )"
assert_eq "RESOLVED=$SHOWN_PROFILE" "$(printf '%s\n' "$CASCADE" | awk -F= '$1 == "RESOLVED" {print "RESOLVED=" $3}')" \
  "AC12 the RESOLVED row equals pipeline-config.sh's agents.profile"
assert_contains "$(printf '%s\n' "$CASCADE" | grep '^PROJECT=')" "local" \
  "AC12 the project layer's value is the one in the user file"
assert_eq "GLOBAL=global" "$(printf '%s\n' "$CASCADE" | awk -F= '$1 == "GLOBAL" {print $1 "=" $2}')" \
  "R4 every cascade row badges its own layer, not the winner's"
assert_eq "PROJECT=user-project" "$(printf '%s\n' "$CASCADE" | awk -F= '$1 == "PROJECT" {print $1 "=" $2}')" \
  "R4 the PROJECT row is the --show user-project layer"
assert_eq "win" "$(q "$PROJ" cascade-state | awk -F= '$1 == "PROJECT" {print $2}')" \
  "R4 the PROJECT row is highlighted when the user-project layer wins"
assert_eq "set" "$(q "$PROJ" cascade-state | awk -F= '$1 == "GLOBAL" {print $2}')" \
  "R4 a layer that sets a value is marked set"
assert_eq "dim" "$(q "$PROJ" cascade-state | awk -F= '$1 == "DEFAULT" {print $2}')" \
  "R4 a layer that sets nothing is dimmed"

# ── AC13: Stages in flow order, conditions, and repo keys ──────────────────
assert_eq "validator=repo pm=repo developer=repo qa=repo reviewer=repo" \
             "$(q "$PROJ" stage-rows | tr '\n' ' ' | sed 's/ $//')" \
  "AC13 the Settings stage rows follow the resolved flow order"
assert_eq "labels:design" "$(q "$PROJ" stage-cell pm when)" "AC13 a stage row shows its stage_when conditions"
assert_eq "always" "$(q "$PROJ" stage-cell developer when)" "AC13 a stage with no condition reads always"
assert_contains "$(q "$PROJ" repo-keys)" "pipeline.stages" "AC13 pipeline.stages is declared a repo key"
assert_contains "$(q "$PROJ" repo-keys)" "pipeline.stage_when" "AC13 pipeline.stage_when is declared a repo key"
SAVES="$(q "$PROJ" saves-to)"
assert_contains "$SAVES" "repo" "AC13 the Saves to picker offers this project, committed"

# ── AC14: Observers ───────────────────────────────────────────────────────
assert_eq "lint|developer|* developer
fmt|qa|
types|qa|
broken|qa|" "$(q "$PROJ" observer-cards)" \
  "AC14 one card per observers entry, with its stages and on_findings rules"
assert_eq "3 findings · #104 developer" "$(q "$PROJ" observer-last lint)" \
  "AC14 the card shows the observer's newest result: its count and issue/stage"
assert_eq "clean · #103 qa" "$(q "$PROJ" observer-last fmt)" "AC14 an observer whose newest record has no finding reads clean"
assert_eq "no result recorded" "$(q "$PROJ" observer-last types)" \
  "AC14 an observer no record names is not called clean"
assert_eq "3" "$(q "$DASH" node developer obs)" "AC8 a finished run's last.json badges its stage node"
# A later stage without the observer emptied last.json; its result file stays.
mkdir -p "$STATE/observers/105/qa/results" || exit 1
printf '[]' > "$STATE/observers/105/last.json"
printf '%s\n' '{"observer": "types", "role": "qa", "findings": [{"id": "t"}, {"id": "u"}]}' \
  > "$STATE/observers/105/qa/results/types.json"
page /project/acme/widget "$BOX/kept.html"
assert_eq "2 findings · #105 qa" "$(q "$BOX/kept.html" observer-last types)" \
  "AC44 the card counts a result file's findings when last.json is empty"
rm -rf "${STATE:?}/observers/105"
assert_eq "merged:on blocked:off pr-opened:on issue-closed:off orchestrator:off info:off" "$(q "$PROJ" event-chips)" \
  "R9 the chips are events Talos sends, the configured ones lit"
assert_eq "" "$(q "$GLOB" observer-cards)" "AC14 no entry: no card"
assert_contains "$(q "$GLOB" observers-empty)" "No observers yet" "AC14 no entry: the empty state"

# ── AC15: the save bar ────────────────────────────────────────────────────
assert_eq "yes" "$(q "$PROJ" savebar hidden)" "AC15 the save bar is hidden with no pending change"
assert_eq "true" "$(q "$PROJ" savebar live)" "AC15 a live run marks the save bar"
assert_contains "$(q "$PROJ" savebar reason)" "run is in flight" "AC15 the in-flight reason is shown"
assert_eq "yes" "$(q "$PROJ" savebar disabled)" "AC15 Save is disabled while a run is live"
# That the page script keeps Save disabled then runs in test-dashboard-redesign.sh's node harness.
SHA="$(python3 -c 'import hashlib,sys;print(hashlib.sha256(open(sys.argv[1],"rb").read()).hexdigest())' "$PFILE")"
BODY="$(python3 - "$PFILE" "$SHA" <<'PY'
import json, sys
print(json.dumps({"project": "acme/widget", "files": [
    {"file": "project", "path": sys.argv[1], "sha256": sys.argv[2],
     "changes": [{"op": "set", "key": "agents.effort", "value": "high"}]}]}))
PY
)"
CODE="$(req -o "$BOX/save.json" -w '%{http_code}' -X POST -H "Origin: $BASE" \
  -H 'Content-Type: application/json' -b "talos_settings=$TOKEN" --data-binary "$BODY" "$BASE/save")"
assert_eq "409" "$CODE" "AC15 a save under a live run still answers 409"
assert_contains "$(cat "$BOX/save.json")" "run going" "AC15 and the 409 says a run is going"

# ── Fix round (PR #1371): no stale rows ───────────────────────────────────
assert_eq "103 104 110" "$(q "$PROJ" spend)" \
  "R1 Limits & spend lists in-flight issues only, not every issue that ever recorded tokens"
assert_not_contains "$(q "$FLEET" needs)" "108" \
  "R2 Needs you drops an issue whose blocked event is stale (the collect is authoritative)"
assert_eq "105 110" "$(q "$FLEET" needs)" \
  "R7 a blocked [\"PR\", n] entry shows the issue its PR belongs to, never the PR number"

# ── Fix round (PR #1371): the effort meter ────────────────────────────────
for pair in validator:1:low pm:2:medium developer:3:high qa:4:max reviewer:0:default; do
  stage="${pair%%:*}"; rest="${pair#*:}"; bars="${rest%%:*}"; label="${rest#*:}"
  assert_eq "$bars" "$(q "$PROJ" effort-bars "$stage")" "R3 $stage effort $label lights $bars of 4 bars"
  assert_eq "$label" "$(q "$PROJ" stage-cell "$stage" effort)" "R3 $stage effort is labelled $label"
done

# ── Fix round (PR #1371): the other review notes ─────────────────────────
assert_eq "50 mc-spend v-50" "$(q "$PROJ" spend-warn)" \
  "R5 the spend warn line is drawn at limits.warn_at, not a fixed 80%"
assert_eq "https://gateway.test:8080/v1" "$(q "$PROJ" profile-field local endpoint)" \
  "R6 a profile card reads base_url, the endpoint key that exists"
assert_not_contains "$(q "$PROJ" profile-field local endpoint)" "secret" \
  "R6 the endpoint is still masked"
MC_REDUCE="$(python3 - "$BOX/style.css" <<'PY'
import sys
text = open(sys.argv[1], encoding="utf-8").read()
start = text.find("@media (prefers-reduced-motion:reduce){.mc-part")
if start < 0:
    print("")
else:
    depth = 0
    for j in range(text.index("{", start), len(text)):
        if text[j] == "{":
            depth += 1
        elif text[j] == "}":
            depth -= 1
            if depth == 0:
                print(text[start:j + 1])
                break
PY
)"
assert_contains "$MC_REDUCE" ".livepill" \
  "R8 the header's lanes-live dot stops under prefers-reduced-motion"

# ── The owner's visual round (PR #1371): what the panels claim is true ──────
assert_not_contains "$(q "$DASH" gate reviewer cells)" "pass" \
  "V1 a stage_complete record is not a second verdict beside the role's own"
assert_eq "100" "$(q "$DASH" gate developer rate)" "V1 PR_OPENED is the developer gate's pass"
assert_eq "100" "$(q "$DASH" gate validator rate)" "V1 a stage with only stage_complete records still shows them"
assert_contains "$(q "$DASH" fact-text oldest)" "#103" "V2 oldest in flight is the earliest stage_start, not the latest"
assert_eq "qa reviewer" "$(q "$DASH" live-nodes)" "V3 every stage with work in flight is live, so its spark shows"
assert_eq "https://github.com/acme/widget/issues/104" "$(q "$DASH" chip-link 104)" "V4 an issue chip links its issue"
assert_eq "https://github.com/acme/widget/issues/104" "$(q "$FLEET" chip-link 104)" "V4 on the Fleet page too"
assert_contains "$(q "$FLEET" lane-text 103)" "Cache the widget list" "V5 a lane card shows the cached issue title"
assert_eq "3 3 3" "$(q "$FLEET" range-total 7D) $(q "$FLEET" range-total 14D) $(q "$FLEET" range-total 30D)" \
  "V6 each range states its own total"
assert_eq "acme/widget acme/idle acme/old" "$(q "$FLEET" forget)" \
  "V7 every project card's Remove is the button the page script answers"
assert_eq "" "$(q "$FLEET" forms-to projects)" "V7 and no card posts a form the server refuses"
assert_eq "judge-prof=0.700" "$(q "$DASH" score-group profile)" "V8 scores group by profile"
assert_eq "haiku=0.600 sonnet=0.800" "$(q "$DASH" score-group model)" "V8 scores group by model"
assert_eq "house-style=repo(global)" "$(q "$PROJ" skills)" "V9 Skills names the winner and what it shadows"
assert_eq "" "$(q "$PROJ" rail)" "V10 every rail link names a part of the page"
assert_eq "default global repo user-project env" "$(q "$PROJ" legend)" "V10 the rail explains the five layers"
assert_eq "qwen3.8" "$(q "$PROJ" stage-cell qa model)" "V11 a stage row shows the model the role resolver answered"
assert_eq "project repo=yes" "$(q "$PROJ" edit-target pipeline.stages)" \
  "AC13 a change to pipeline.stages targets the repo file whatever Saves to names"
assert_eq "project repo=yes" "$(q "$PROJ" edit-target pipeline.stage_when.qa)" \
  "AC13 a change to a stage_when condition does too"

assert_eq "ignored: collect is missing" "$(q "$PROJ" observer-last broken)" \
  "AC14 an entry the loader drops is not shown as one that runs"

# ── a config the loader warns about still renders, and says what is ignored ──
cp "$PFILE" "$BOX/pfile.good"
python3 - "$PFILE" <<'PY' || exit 1
import json, sys
d = json.load(open(sys.argv[1]))
ok = {"collect": "true", "stages": ["qa"]}
d["limits"].update(warn_at="abc", tokens_per_issue="lots")
d["notifications"] = {"events": {"merged": True}}
d["observers"] = [dict(ok, name="rules-list", on_findings=["fail"]), dict(ok, name="rules-word", on_findings={"warn": "fail"}),
                  dict(ok, name="stages-number", stages=3), dict(ok, name="stages-unknown", stages=["deploy"]),
                  dict(ok, name="every", stages="*"), dict(ok, name="Bad Name"), dict(ok, name="twice"), dict(ok, name="twice"),
                  dict(ok, name="bad-error", on_error=["x"]), 7]
json.dump(d, open(sys.argv[1], "w"))
PY
page /project/acme/widget "$BOX/bad.html"
for part in limits observers notifications resolved; do
  assert_contains " $(q "$BOX/bad.html" parts) " " $part " "AC14 a malformed config value does not take down the Settings page: $part"
done
assert_contains "$(q "$BOX/bad.html" observer-cards)" "every|*|" "AC14 an observer on every stage shows *"
for pair in "rules-list:on_findings" "rules-word:on_findings" "stages-number:stages" "stages-unknown:stages" "bad-error:on_error" "Bad Name:name"; do
  assert_contains "$(q "$BOX/bad.html" observer-last "${pair%%:*}")" "ignored: ${pair#*:}" \
    "AC14 an entry the loader drops says so: ${pair%%:*}"
done
cp "$BOX/pfile.good" "$PFILE"

# ── a record of the wrong shape reads as absent; the pages still render ──────
EVENTS="$REPO/.git/talos/events.jsonl"; SNAP="$REPO/.git/talos/state.json"
cp "$EVENTS" "$BOX/events.good"; cp "$SNAP" "$BOX/state.good"
printf '%s\n' '{"ts": "2026-12-06T10:00:00Z", "event": "qa", "role": ["qa"], "issue": [104], "verdict": {"a": 1}}' \
  '{"ts": ["x"], "event": "qa", "role": "qa", "issue": 104, "verdict": ["PASS"], "summary": {}}' >> "$EVENTS"
printf '\377\376 not text\n' >> "$EVENTS"
for snap in '7' '{"run": "x", "collect": 7}' '{"ts": 7, "collect": "x"}' '{"collect": {"blocked": 7, "queued": 7, "prs": 7, "inflight": 7, "held": 7}}'; do
  printf '%s\n' "$snap" > "$SNAP"
  page / "$BOX/bad-fleet.html"; page /project/acme/widget "$BOX/bad-settings.html"
  assert_contains " $(q "$BOX/bad-fleet.html" parts) " " config-files " "AC3 the Fleet page renders over a malformed record: $snap"
  assert_contains " $(q "$BOX/bad-settings.html" parts) " " skills " "AC14 the Settings page renders over a malformed record: $snap"
  cp "$DASH" "$BOX/dash.good"; rm -f "$DASH"
  render_map "$REPO" acme/widget "$PFILE"
  assert_contains " $(q "$DASH" parts 2>/dev/null) " " quality " "AC2 the Dashboard renders over a malformed record: $snap"
  cp "$BOX/dash.good" "$DASH"
done
cp "$BOX/events.good" "$EVENTS"; cp "$BOX/state.good" "$SNAP"
mkdir -p "$BOX/lanes.keep" && mv "$REPO/.git/talos/lanes" "$BOX/lanes.keep/"
printf '%s\n' '{"run": "x"}' > "$SNAP"
page / "$BOX/bad-fleet.html"
assert_contains " $(q "$BOX/bad-fleet.html" parts) " " config-files " "AC3 the Fleet page renders when the run entry is malformed and no lane exists"
mv "$BOX/lanes.keep/lanes" "$REPO/.git/talos/lanes"; cp "$BOX/state.good" "$SNAP"

# Nothing merged this week is no share, not "every PR needed a fix".
python3 - "$EVENTS" <<'PY' || exit 1
import sys
keep = [line for line in open(sys.argv[1]) if '"event": "merged"' not in line]
open(sys.argv[1], "w").writelines(keep)
PY
DASH_KEEP="$BOX/dash.good"; cp "$DASH" "$DASH_KEEP"; render_map "$REPO" acme/widget "$PFILE"
assert_eq "—" "$(q "$DASH" fact-text no-fix)" "AC4 with nothing merged the no-fix share is not 0%"
# A loader that fails is said, not drawn as if it were the project's.
mkdir -p "$BOX/noshow"
printf '#!/bin/sh\ncase "$*" in *--show*) exit 1 ;; esac\nexec "%s" "$@"\n' "$(command -v bash)" > "$BOX/noshow/bash"
chmod +x "$BOX/noshow/bash"
PATH="$BOX/noshow:$PATH" render_map "$REPO" acme/widget "$PFILE"
assert_contains "$(q "$DASH" unread)" "acme/widget" "AC4 the pipeline names a project whose config could not be read"
cp "$DASH_KEEP" "$DASH"; cp "$BOX/events.good" "$EVENTS"
assert_eq "" "$(q "$DASH" unread)" "AC4 and says nothing when it could"

# runner_args may hold a literal key: the resolved table counts them.
cp "$PFILE" "$BOX/pfile.good"
python3 - "$PFILE" <<'PY' || exit 1
import json, sys
d = json.load(open(sys.argv[1]))
d.setdefault("agents", {})["runner_args"] = ["--api-key", "placeholder-value-1"]
json.dump(d, open(sys.argv[1], "w"))
PY
page /project/acme/widget "$BOX/args.html"
assert_not_contains "$(q "$BOX/args.html" resolved-text)" "placeholder-value-1" "AC12 Resolved values never prints runner_args"
assert_contains "$(q "$BOX/args.html" resolved-text)" "2 arguments" "AC12 it says how many there are"
cp "$BOX/pfile.good" "$PFILE"

# The budget guard grants one more limit for each budget block an owner lifted.
cp "$REPO/.git/talos/events.jsonl" "$BOX/events.budget"; cp "$REPO/.git/talos/state.json" "$BOX/state.budget"
cat >> "$REPO/.git/talos/events.jsonl" <<'JSONL'
{"ts": "2026-12-06T13:00:00Z", "event": "stage_complete", "issue": 110, "role": "qa", "verdict": "PASS", "tokens": 1400}
{"ts": "2026-12-06T13:00:01Z", "event": "budget-blocked", "issue": 110, "role": "orchestrator", "summary": "1400 of 1000"}
{"ts": "2026-12-06T13:10:00Z", "event": "stage_start", "issue": 110, "role": "orchestrator", "stage": "developer"}
{"ts": "2026-12-06T13:00:00Z", "event": "stage_complete", "issue": 111, "role": "qa", "verdict": "PASS", "tokens": 1200}
{"ts": "2026-12-06T13:20:00Z", "event": "budget-blocked", "issue": 111, "role": "orchestrator", "summary": "1200 of 1000"}
JSONL
printf '%s\n' '{"collect": {"blocked": [["issue", 111]], "prs": [{"issue": 110, "n": 210, "stage": "developer"}]}}' > "$REPO/.git/talos/state.json"
printf 'SLACK_BOT_TOKEN=placeholder-value-2\n' > "$GHOME/.env"
python3 - "$PFILE" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
d["notifications"].update(slack_channel="C1", discord_channel="D1", teams={"webhook": "env:NO_SUCH_NAME"})
json.dump(d, open(sys.argv[1], "w"))
PY
chmod 644 "$GHOME/.env"
page /project/acme/widget "$BOX/budget.html"
sink() { grep -o "data-sink=\"$1\".*" "$BOX/budget.html" | head -1 | sed 's/<\/li>.*//; s/.*mc-sr">//; s/<.*//'; }
assert_eq " channel set, no key found" "$(sink slack)" "AC14 a user .env the notifier refuses (mode 0644) lights nothing"
assert_eq " its secret was not found" "$(sink teams)" "AC14 a reference to a name that is not set lights nothing"
chmod 600 "$GHOME/.env"
# The notifier also refuses a user .env inside a git work tree, which the sandbox is.
mv "$BOX/.git" "$BOX/.git.aside" || exit 1
page /project/acme/widget "$BOX/budget.html"
mv "$BOX/.git.aside" "$BOX/.git" || exit 1
limits_row() { python3 -I -c 'import re, sys
m = re.search(r"<li data-issue=\"%s\" data-tokens.*?</li>" % sys.argv[2], open(sys.argv[1]).read())
print(re.sub(r"<[^>]+>", " ", m.group(0)).split() if m else "none", re.findall(r"class=\"([\w-]*) c-", m.group(0)) if m else "")' "$BOX/budget.html" "$1"; }
assert_contains "$(limits_row 110)" "'of', '2K:'" "AC13 an issue whose budget block was lifted is measured against two limits"
assert_contains "$(limits_row 110)" "['warn']" "AC13 and is not shown as blocked"
assert_contains "$(limits_row 111)" "['budget-blocked']" "AC13 one still waiting on its budget block is"
assert_eq " configured" "$(sink slack)" "AC14 a bot token named in the user .env, with a channel, lights Slack"
assert_eq " channel set, no key found" "$(sink discord)" "AC14 a channel with no key says what is missing"
assert_eq " not configured" "$(sink buzz)" "AC14 Buzz with nothing set is not configured"
assert_not_contains "$(cat "$BOX/budget.html")" "placeholder-value-2" "AC14 the key's value is never on the page"
rm -f "$GHOME/.env"; cp "$BOX/pfile.good" "$PFILE"
cp "$BOX/events.budget" "$REPO/.git/talos/events.jsonl"; cp "$BOX/state.budget" "$REPO/.git/talos/state.json"

# ── the records real runs write, read by the renderer's own functions ───────
cat > "$BOX/derived.py" <<'PY'
import sys
import types
sys.dont_write_bytecode = True
sys.path.insert(0, sys.argv[1])
import json
import os
import re
import tempfile
from datetime import datetime, timedelta, timezone
import talos_mission_control as m
try:
    import talos_judge as j
except ImportError:
    j = m

NOW = datetime(2026, 12, 7, 12, 0, tzinfo=timezone.utc)
def at(hours):
    return (NOW - timedelta(hours=hours)).strftime("%Y-%m-%dT%H:%M:%SZ")

def deck(events, snap=None, last=None, lanes=()):
    """The Dashboard deck of one checkout with these records. Each event is
    (hours ago, event)."""
    box = tempfile.mkdtemp(dir=os.environ["BOX"])
    with open(box + "/events.jsonl", "w") as f:
        f.writelines(json.dumps(dict(e, ts=at(hours))) + "\n" for hours, e in events)
    with open(box + "/state.json", "w") as f:
        json.dump(snap or {}, f)
    for issue, found in (last or {}).items():
        os.makedirs("%s/observers/%d" % (box, issue))
        with open("%s/observers/%d/last.json" % (box, issue), "w") as f:
            json.dump(found, f)
    for n, lane in enumerate(lanes):
        os.makedirs(box + "/lanes", exist_ok=True)
        with open("%s/lanes/%d.json" % (box, n), "w") as f:
            json.dump(dict(lane, worktree="/w/lane-%d" % n, pid=os.getpid(), ts=at(0)), f)
    return m.Deck(box, NOW, only="a/b", roots={"a/b": box}, events=box + "/events.jsonl", state=box)

def rows(one):
    return [n for _, n, _, _ in one.blocked()]

def nodes(one):
    """{stage: its issue chips} of the pipeline."""
    return {stage: re.findall(r'data-issue="(\d+)"', body) for stage, body in
            re.findall(r'data-stage="([^"]*)">(.*?)(?=<div class="mc-node|<dl)', one.pipeline_html(), re.S)}

def fact(one, key):
    return " ".join(re.sub(r"<[^>]+>", " ", re.search(r'data-fact="%s".*?</div>' % key, one.facts_strip(), re.S).group(0).split(">", 1)[1]).split())

def ev(role, verdict, summary="", issue=1):
    return {"event": role, "role": role, "issue": issue, "verdict": verdict, "summary": summary}

def blocked(summary, issue=1):
    return {"event": "blocked", "role": "orchestrator", "issue": issue, "summary": summary}

def docs(issue, verdict=None):
    """A docs stage as a run writes it: no verdict unless it was a re-stamp."""
    own = {"event": "docs", "role": "docs", "issue": issue}
    return [(9, {"event": "stage_complete", "role": "docs", "issue": issue, "verdict": "PASS"}),
            (9, dict(own, verdict=verdict) if verdict else own)]

def listed(hours, **collect):
    return {"collect_ts": at(hours), "collect": dict({"blocked": [], "prs": []}, **collect)}

opened, qa_fail = ev("developer", "PR_OPENED"), ev("qa", "FAIL", "FAIL: AC2")
observed = blocked("reviewer: changes required; observer lint: 3 new finding(s)")
start = lambda stage: {"event": "stage_start", "role": "orchestrator", "stage": stage, "issue": 1}
over = {"event": "merged", "role": "orchestrator", "issue": 1}
changes = [ev("reviewer", "CHANGES", "CHANGES: 1 finding"), blocked("reviewer: changes required")]
def cells(count):
    one = types.SimpleNamespace(slug="a/b", observer_failed=set(), when={}, stages=["qa"])
    return m.Deck.verdicts(types.SimpleNamespace(all_events=[(one, ev("qa", "PASS", issue=n)) for n in range(count)]), "qa")
def scored(value):
    one = types.SimpleNamespace(slug="a/b")
    return m.Deck.scores(types.SimpleNamespace(scorers=dict, all_events=[
        (one, {"event": "scorer", "stage": "qa", "score": s}) for s in (0.5, value)]))
cases = {
    "block": lambda: sorted(j.open_blocks(changes)),
    "block-merged": lambda: sorted(j.open_blocks(changes + [over])),
    "block-other-gate": lambda: sorted(j.open_blocks(changes + [start("security"), ev("security", "CLEAR")])),
    "block-developer": lambda: sorted(j.open_blocks(changes + [start("developer")])),
    "block-again": lambda: sorted(j.open_blocks(changes + [start("reviewer")])),
    "block-closed": lambda: sorted(j.open_blocks([ev("validator", "ALREADY_FIXED"), blocked("Validator: ALREADY_FIXED")])),
    "block-reopened": lambda: sorted(j.open_blocks(
        [ev("validator", "DUPLICATE"), blocked("Validator: DUPLICATE"), start("validator"), blocked("QA failed")])),
    "block-twice": lambda: sorted(j.open_blocks(changes + [start("developer")] + changes)),
    "cells": lambda: len(cells(m.VERDICT_CELLS + 6)),
    "scores": lambda: [one["score"] for one in scored(float("nan"))],
    "quality-reports": lambda: quality_reports(),
    "quality-repeat": lambda: deck([(3, {"event": "stage_complete", "role": "qa", "issue": 1})] +
                                   [(2, {"event": "scorer", "stage": "qa", "issue": 1, "score": 0.8})] * 2).quality_html(),
    "rounds-qa": lambda: j.fix_attempts([opened, qa_fail, blocked("QA failed in PR #2"), opened, ev("qa", "PASS")])[0],
    "rounds-batch": lambda: j.fix_attempts([opened, ev("reviewer", "CHANGES"), ev("adversarial", "FINDINGS"), opened])[0],
    "rounds-ci": lambda: j.fix_attempts([opened, qa_fail, ev("qa", "PASS")])[0],
    "rounds-docs": lambda: j.fix_attempts([opened, ev("docs", "RESTAMP_FAIL"), ev("docs", "RESTAMP_PASS")])[0],
    "rounds-now": lambda: j.fix_attempts([opened, qa_fail], building=True)[0],
    "rounds-hand": lambda: j.fix_attempts([opened, ev("reviewer", "CHANGES"), ev("security", "CLEAR"), ev("reviewer", "CHANGES")]),
    "rounds-gates": lambda: j.fix_attempts([opened, ev("reviewer", "CHANGES"), opened, qa_fail, opened]),
    "needs-owner": lambda: rows(deck([], listed(2, owners=[{"n": 70, "status": "unanswered", "question": "Which?"}]))),
    "needs-merged": lambda: rows(deck([(1, dict(over, issue=5))], listed(2, blocked=[["issue", 5]]))),
    "needs-later": lambda: rows(deck([(1, one) for one in changes], listed(2))),
    "needs-verdict": lambda: rows(deck([(1, ev("developer", "BLOCKED", "BLOCKED: no access"))], listed(2))),
    "needs-order": lambda: rows(deck([(1, ev("qa", "PASS", issue=9)), (5, ev("docs", None, issue=5))], listed(2, blocked=[["issue", 5]]))),
    "rounds-mixed": lambda: j.fix_attempts([opened, qa_fail, ev("reviewer", "CHANGES"), opened]),
    "needs-lane": lambda: rows(deck([(1, one) for one in changes], listed(2), lanes=[{"issue": 1, "role": "security"}])),
    "docs-cells": lambda: [state for state, _ in deck(docs(1) + docs(2) + docs(3) + docs(4, "RESTAMP_FAIL")).verdicts("docs")],
    "gate-crashed": lambda: [state for state, _ in deck([(9, ev("qa", "PASS")), (8, {
        "event": "stage_complete", "role": "qa", "issue": 2, "verdict": "FAIL"})]).verdicts("qa")],
    "node-merge": lambda: nodes(deck([], listed(2, prs=[{"issue": n, "n": n + 100, "stage": stage} for n, stage in (
        (1, "merge"), (2, "ci"), (3, "ready"), (4, "human-merge"), (5, "qa"))])))["merge"],
    "node-blocked": lambda: nodes(deck([(3, one) for one in changes], listed(
        2, blocked=[["issue", 1]], prs=[{"issue": 1, "n": 101, "stage": "blocked"}])))["reviewer"],
    "node-unplaced": lambda: nodes(deck([], listed(2, inflight=[6])))[""],
    "node-merged": lambda: nodes(deck([(1, dict(over, issue=7))], listed(2, prs=[{"issue": 7, "n": 107, "stage": "merge"}])))["merge"],
    "badge-merged": lambda: "lint" in deck([(700, dict(over, issue=5))], last={
        5: {"observer": "lint", "role": "reviewer", "findings": [1, 2]}}).pipeline_html(),
    "badge-flight": lambda: "lint" in deck([], listed(2, prs=[{"issue": 5, "n": 105, "stage": "qa"}]), last={
        5: {"observer": "lint", "role": "reviewer", "findings": [1, 2]}}).pipeline_html(),
    "week": lambda: (lambda one: (sum(one.tokens_by_day(7).values()), sum(one.tokens_by_role().values())))(
        deck([(7 * 24 - 6, {"event": "stage_complete", "role": "qa", "issue": 1, "tokens": 100}),
              (6 * 24, {"event": "stage_complete", "role": "qa", "issue": 1, "tokens": 10})])),
    "no-tokens": lambda: "Tokens by stage" in deck([(1, {"event": "stage_complete", "role": "qa", "issue": 1, "tokens": 0})]).dashboard_parts(),
    "odd-snapshot": lambda: "Needs you" in deck([], listed(2, blocked=[["PR", 5]], prs=[{"n": 5, "issue": "x", "stage": "qa"}])).dashboard_parts(),
    "attempts": lambda: fact(deck([(3, one) for one in (opened, ev("reviewer", "CHANGES"), opened, qa_fail, opened, qa_fail, opened)],
                                  listed(2, prs=[{"issue": 1, "n": 101, "stage": "qa"}])), "attempts"),
    "no-merge": lambda: fact(deck([]), "fix-rounds"),
    "no-lane-run": lambda: re.sub(r"<[^>]+>", " ", deck([], {"ts": at(0), "run": {"active": True, "pid": os.getpid()}}).kpis_html()),
    "huge-score": lambda: [one["score"] for one in scored(1e308)],
    "run-end": lambda: deck([(1, {"event": "run_end", "role": "orchestrator", "verdict": "ask-owner"})]).ticker_rows()[0][4],
    "observer": lambda: sorted(m.observer_failures([ev("reviewer", "CHANGES", "APPROVED: no findings"), observed])),
    "observer-own": lambda: sorted(m.observer_failures([ev("reviewer", "CHANGES", "CHANGES: 2 findings"), observed])),
    "observer-other": lambda: sorted(m.observer_failures(
        [ev("reviewer", "CHANGES", "APPROVED"), blocked("observer lint: 3 new finding(s)", 2)])),
    "command-home": lambda: command_home(),
    "log-path": lambda: [m.events_log("/r/.git/talos", {"events.path": (v, "repo")} if v is not None else {}) for v in (
        "talos/events.jsonl", "talos/log/e.jsonl", "/var/log/e.jsonl", "talos/../../e.jsonl", "", None)],
    "log-refused": lambda: len(m.Project("acme/widget", os.environ["BOX"] + "/widget", m.now_utc(), events="").events),
    "odd-folder": lambda: odd_folder(),
    "role-profile": lambda: [list(m.Project.resolved(types.SimpleNamespace(cfg=lambda key, default="": borrowed.get(key, default)), role).values())
                             for role in ("developer", "qa", "pm", "docs")],
    "skill-link": lambda: linked_skill(),
    "scorer-slug": lambda: scorer_slugs(),
    "command": lambda: m.Deck.run_menu("Run", "/tmp/my app; $(id)", "icon", m.run_command("/nonexistent")).split("<code>")[1].split("</code>")[0],
    "fleet-passes": lambda: [state for state, _ in m.Deck.verdicts(types.SimpleNamespace(all_events=[
        (types.SimpleNamespace(slug=slug, observer_failed=set(), when={}, stages=["qa"]), one) for slug, one in (
            ("a/b", ev("qa", "PASS")), ("c/d", {"event": "stage_complete", "role": "qa", "issue": 1, "verdict": "PASS"}))]), "qa")],
    "ci-waits": lambda: ci_waits(),
    "run-failure": lambda: run_failure(),
    "lane-states": lambda: lane_states(),
    "mask-slash": lambda: m.mask_url("https://user:pa/ss?w@host:8080/v1"),
    "mask-digits": lambda: m.mask_url("https://user:123/abc@host/v1"),
    "mask-plain": lambda: m.mask_url("https://user:secret@host:8080/v1 http://[::1]:81/x \"http://h:80?x=a\",\"b@c\""),
}
# developer and qa borrow the profile "deep", qa with a model of its own; pm has no profile.
borrowed = {"agents.model": "fast", "agents.effort": "low", "agents.runner": "claude",
            "agents.roles.developer.profile": "deep", "agents.roles.qa.profile": "deep", "agents.roles.qa.model": "own",
            "agents.roles.docs.profile": "deep", "agents.profiles.deep.model": "deep-m", "agents.profiles.deep.runner": "custom",
            "agents.profiles.deep.roles.docs.model": "deep-docs"}


def ci_waits():
    """Fresh, stale, moved on, ended ci-pending after the read, and in a lane."""
    on_ci = dict(prs=[{"issue": 1, "n": 101, "stage": "ci"}])
    pending = dict(qa_fail, reason="ci-pending")
    drawn = deck([], listed(2, **on_ci))
    assert 'data-waiting-ci="1"' in drawn.pipeline_html() and "data-ready" not in drawn.pipeline_html()
    assert "waiting CI" in drawn.kpis_html() and "no lane held" in drawn.lanes_html()
    return [sorted(one.projects[0].judge.ci_waits) for one in (
        drawn, deck([], listed(7, **on_ci)), deck([(1, opened)], listed(2, **on_ci)),
        deck([(1, pending)], listed(2, prs=[{"issue": 1, "n": 101, "stage": "qa"}])),
        deck([], listed(2, **on_ci), lanes=[{"issue": 1, "role": "qa"}]))]


def run_failure():
    """A guarded stop names its next step, not its detail; a later read clears it."""
    end = "stop reason=state-unavailable detail=/private/secret"
    def ended(line, read):
        return deck([(2, {"event": "run_end", "role": "orchestrator"})],
                    dict(listed(read), run={"active": False, "started": at(3), "end": line}))
    failed = ended(end, 2.5)
    assert "Guard stopped" in failed.lanes_html() and "talos.sh doctor" in failed.lanes_html()
    assert "secret" not in failed.dashboard_parts() and 'data-state="failed"' in failed.projects_html()
    return [one.projects[0].judge.run_failure() for one in (
        failed, ended(end, 1), ended("stop reason=stop-requested", 2.5), ended("stop reason=unknown-reason", 2.5))]


def lane_states():
    """A live pid is not work: the driver's own stage, or an open start, is."""
    lane = {"issue": 1, "role": "qa"}
    def driver(**kw):
        return dict(dict(id="a" * 32, slug="a/b", worktree="/w/lane-0", pid=os.getpid(), issue=1, owner="me", log="/x",
                         stage="qa", status="Running", result=""), **kw)
    def drawn(events, *controls):
        one = deck(events, lanes=[lane])
        one.controls = controls
        return re.findall(r'<p class="mc-note" data-state="([^"]+)"', one.lanes_html())
    none = deck([])
    none.controls = [driver(stage="qa"), driver(id="b" * 32, stage="admitted", status="Failed", result="failed:state-unavailable")]
    page = none.lanes_html()
    assert "Guard stopped" in page and "talos.sh doctor" not in page, "a newer run took the issue"
    assert page.count('data-stop="now"') == 1, "only the live run can be stopped"
    states = [m.run_state(driver(**kw))[0] for kw in (
        dict(stage="admitted"), dict(stage="wait-blocked"), dict(stage="wait-none"), dict(stage="admitted", status="Failed",
        result="failed:driver-exited"), dict(status="Stale"), dict(status="Completed", result="ok:merged"))]
    return drawn([(1, start("qa"))]) + drawn([]) + drawn([], driver()) + drawn([], driver(stage="wait-ci-pending", issue=0)) + states


def linked_skill():
    root, home = (os.path.join(os.environ["BOX"], n) for n in ("skill-repo", "skill-home"))
    for top in (root, home):
        os.makedirs(os.path.join(top, "skills", "one"), exist_ok=True)
    with open(os.path.join(root, "skills", "one", "SKILL.md"), "w") as f:
        f.write("---\nname: one\ndescription: x\n---\n")
    link = os.path.join(home, "skills", "one", "SKILL.md")
    if not os.path.lexists(link):
        os.symlink(os.path.join(root, "skills", "one", "SKILL.md"), link)
    m.run_lines = lambda argv, cwd, env=None: ["skill=one scope=repo path=x"]
    return m.skill_rows(root, home, ["qa"])[0]["shadowed"]


def quality_reports():
    one = deck([])
    folder = os.path.join(one.projects[0].state, "quality")
    os.mkdir(folder)
    path = os.path.join(folder, "latest.json")
    good = dict(version=1, repo="a/b", period_end="2026-12-05T23:38:12.025631-05:00", merged=9, scores=0)
    with open(path, "w") as f:
        json.dump(good, f)
    assert 'datetime="2026-12-05T23:38:12.025631-05:00">2026-12-05</time>' in one.quality_html()
    leaked = []
    for change in (dict(version=True), dict(repo="other/b"), dict(period_end="2026-12-05<script>"),
                   dict(period_end="2026-12-05T23:38:12"), dict(merged=-1), dict(scores=True),
                   dict(scores=2**63), dict(judging=[]),
                   dict(judging={"failed": "secret"}), dict(extra="x" * 100000)):
        with open(path, "w") as f:
            json.dump(dict(good, **change), f)
        if "Latest report" in one.quality_html():
            leaked.append(next(iter(change)))
    with open(path, "w") as f:
        json.dump(good, f)
    os.rename(path, path + ".other")
    os.symlink(path + ".other", path)
    if "Latest report" in one.quality_html():
        leaked.append("link")
    return leaked


def scorer_slugs():
    root = os.path.join(os.environ["BOX"], "scorer-repo")
    for name in ("good-one", "Bad_Slug"):
        os.makedirs(os.path.join(root, "scorers", name), exist_ok=True)
        with open(os.path.join(root, "scorers", name, "scorer.json"), "w") as f:
            json.dump({"pass": 0.5}, f)
    return sorted(m.Deck.scorers(types.SimpleNamespace(projects=[types.SimpleNamespace(root=root)])))


def command_home():
    home = "/opt/my talos"
    real, m.os.path.isfile = m.os.path.isfile, lambda path: path == home + "/scripts/talos.sh"
    try:
        return m.run_command(home)
    finally:
        m.os.path.isfile = real


def odd_folder():
    state = os.path.join(os.environ["BOX"], "odd-state")
    folder = os.path.join(state, "observers", "\u00b2")
    os.makedirs(folder, exist_ok=True)
    with open(os.path.join(folder, "last.json"), "w") as f:
        json.dump({"role": "qa", "observer": "x", "findings": []}, f)
    return m.observer_results(state)


print(cases[sys.argv[2]]())
PY
derived() { BOX="$BOX" python3 -I "$BOX/derived.py" "$TALOS_ROOT/scripts" "$1" 2>&1 | tail -1; }
assert_eq "1" "$(derived rounds-qa)" "AC3 a PR that QA sent back to the developer took a fix round"
assert_eq "1" "$(derived rounds-batch)" "AC3 two gates failing one head are one fix round"
assert_eq "0" "$(derived rounds-ci)" "AC3 a QA FAIL no developer followed (CI still running) is no fix round"
assert_eq "0" "$(derived rounds-docs)" "AC3 a docs re-stamp is no fix round"
assert_eq "1" "$(derived rounds-now)" "AC6 the round the developer is in counts on its lane"
assert_eq "[0]" "$(derived observer)" "AC7 a pass an observer turned into a fail is told apart"
assert_eq "[]" "$(derived observer-own)" "AC7 a gate that failed by itself is not the observer's"
assert_eq "[]" "$(derived observer-other)" "AC7 another issue's block says nothing about this verdict"
assert_eq "cd &#x27;/tmp/my app; \$(id)&#x27; &amp;&amp; bash ~/.talos/scripts/talos.sh run" "$(derived command)" \
  "AC1 the run command quotes the project's folder"
assert_eq "bash '/opt/my talos/scripts/talos.sh' run" "$(derived command-home)" "AC1 and names the scripts of this TALOS_HOME"
assert_eq "['/r/.git/talos/events.jsonl', '/r/.git/talos/log/e.jsonl', '/var/log/e.jsonl', '', '', '/r/.git/talos/events.jsonl']" \
  "$(derived log-path)" "AC3 the events log is found by the writers' rule"
assert_eq "0" "$(derived log-refused)" "AC3 a Dashboard whose events.path is refused reads no log, not the default one"
assert_eq "[['deep-m', 'custom', ''], ['own', 'custom', ''], ['fast', 'claude', 'low'], ['deep-docs', 'custom', '']]" "$(derived role-profile)" \
  "AC6 a lane card names what a role that borrows a profile runs with"
assert_eq "[]" "$(derived skill-link)" "AC12 a linked SKILL.md, which no stage gets, is not shown as shadowed"
assert_eq "['good-one']" "$(derived scorer-slug)" "AC10 a scorer folder the run skips by its name is left out"
assert_eq "{}" "$(derived odd-folder)" "AC8 a folder whose name is a digit but no number is no issue"
assert_eq "https://[withheld]" "$(derived mask-slash)" "AC11 a password with a / or ? in it is withheld too"
assert_eq "https://[withheld]" "$(derived mask-digits)" "AC11 and one that starts like a port"
assert_eq "[1]" "$(derived block)" "AC3 with no collect, an issue's last block is a Needs you row"
assert_eq "[]" "$(derived block-merged)" "AC3 a merged issue is no longer blocked"
assert_eq "[1]" "$(derived block-other-gate)" "AC3 another gate passing the same head does not lift the block"
assert_eq "[]" "$(derived block-developer)" "AC3 the developer picking the issue up does"
assert_eq "[]" "$(derived block-again)" "AC3 and so does the gate that blocked running again"
assert_eq "[1]" "$(derived block-twice)" "AC3 a second block counts again"
assert_eq "[]" "$(derived block-closed)" "AC3 an issue the validator closed waits for nobody"
assert_eq "[1]" "$(derived block-reopened)" "AC3 reopened and blocked again, it is a row"
assert_eq "(2, 'reviewer', 2)" "$(derived rounds-hand)" "AC3 a gate failing again is a new round, whoever pushed the fix"
assert_eq "(2, 'qa', 1)" "$(derived rounds-gates)" "AC5 attempts count the rounds running at one gate, and all of them"
assert_eq "[70]" "$(derived needs-owner)" "AC3 an unanswered owner question is a Needs you row"
assert_eq "[]" "$(derived needs-merged)" "AC3 an issue merged after the collect is none"
assert_eq "[1]" "$(derived needs-later)" "AC3 a block after the collect is one"
assert_eq "[1]" "$(derived needs-verdict)" "AC3 a stage that ended BLOCKED is one, with no blocked event"
assert_eq "[5]" "$(derived needs-order)" "AC3 an event older than the collect lifts nothing, wherever the log holds it"
assert_eq "(2, 'reviewer', 1)" "$(derived rounds-mixed)" "AC3 a QA FAIL and a later review finding are two rounds"
assert_eq "[]" "$(derived needs-lane)" "AC3 a lane still on the issue takes a failing review to the developer itself"
assert_eq "['pass', 'pass', 'pass', 'fix-round']" "$(derived docs-cells)" "AC7 a docs run that writes no verdict is a pass, beside a failed re-stamp"
assert_eq "['pass', 'blocked']" "$(derived gate-crashed)" "AC7 a gate whose command failed is a failed cell"
assert_eq "['1', '2', '3', '4']" "$(derived node-merge)" "AC5 a PR past its gates waits at the Merge node"
assert_eq "['1']" "$(derived node-blocked)" "AC5 a blocked PR waits at the stage that blocked it"
assert_eq "['6']" "$(derived node-unplaced)" "AC5 an issue in flight that no record places is still drawn"
assert_eq "[]" "$(derived node-merged)" "AC5 an issue merged after the collect waits nowhere"
assert_eq "False" "$(derived badge-merged)" "AC8 a merged issue's last result badges no stage node"
assert_eq "True" "$(derived badge-flight)" "AC8 the result of an issue in flight does"
assert_eq "(10, 10)" "$(derived week)" "AC3 every 7-day figure covers the same seven days"
assert_eq "True" "$(derived no-tokens)" "AC3 a week of stages that recorded 0 tokens still renders"
assert_eq "True" "$(derived odd-snapshot)" "AC3 a blocked PR whose issue is no number still renders"
assert_eq "Fix attempts 2 / 3 #1: at QA / in all" "$(derived attempts)" "AC5 the facts strip shows attempts as count / total"
assert_eq "Fix rounds · 7d — per merged PR" "$(derived no-merge)" "AC5 with nothing merged the rounds per PR are unknown, not 0.0"
assert_contains "$(derived no-lane-run)" "a run is going without a lane" "AC3 a run with no lane record is not idle"
assert_eq "[[1], [], [], [1], []]" "$(derived ci-waits)" "status: only a fresh, newest CI wait with no lane is waiting for CI"
assert_eq "['state-unavailable', '', '', '']" "$(derived run-failure)" "status: a guarded stop shows until the state is read again"
assert_eq "['working', 'held', 'working', 'waiting-ci', 'starting', 'blocked', 'idle', 'failed', 'interrupted', 'ended']" \
  "$(derived lane-states)" "status: a lane is working only when its stage is confirmed"
assert_eq "[0.5]" "$(derived huge-score)" "AC9 a score outside 0 to 1 is left out"
assert_eq "[]" "$(derived quality-reports)" "AC9 ignore foreign, invalid, oversized and linked reports"
REPEATED="$(derived quality-repeat)"
assert_contains "$REPEATED" "2 advisory scores · 1 stage run" "AC9 two scorers can grade one run"
assert_not_contains "$REPEATED" "%" "AC9 score counts do not imply a sampling rate"
assert_eq "ask-owner" "$(derived run-end)" "AC3 the ticker says how a run ended"
assert_eq "14" "$(derived cells)" "AC7 a stage with more verdicts shows its last 14"
assert_eq "['pass', 'pass']" "$(derived fleet-passes)" \
  "AC54 one project's qa event does not hide another's pass that only a stage_complete records"
assert_eq "[0.5]" "$(derived scores)" "AC9 a score that is no number is left out of the average"
assert_eq 'https://host:8080/v1 http://[::1]:81/x "http://h:80?x=a","b@c"' "$(derived mask-plain)" \
  "AC11 an ordinary URL keeps its host, port and query"
assert_contains "$(q "$DASH" gate qa cells)" "observer-failed" "AC7 the Dashboard draws the observer's cell"
assert_eq "3" "$(q "$DASH" gate pm cells | tr ' ' '\n' | grep -c skipped)" \
  "AC7 a conditional stage is skipped once per merged issue that ran without it, and nowhere else"
assert_eq "1" "$(grep -o '<main' "$FLEET" | wc -l | tr -d ' ')" "AC1 the Fleet page has one main"
assert_eq "1" "$(grep -o '<h1' "$FLEET" | wc -l | tr -d ' ')" "AC1 and one h1"

# ── AC16: the switches ───────────────────────────────────────────────────
assert_eq "button:true" "$(q "$PROJ" switch qa)" "AC16 a stage switch is a button with aria-pressed"
assert_eq "none" "$(q "$PROJ" switch developer)" "AC16 the developer row has no switch"
# A press driving the Stages table's switch runs in test-dashboard-redesign.sh's node harness.

# ── AC17-AC21: stylesheet and page guards ─────────────────────────────────
CSS_TEXT="$(cat "$BOX/style.css")"
assert_contains "$CSS_TEXT" "@media (prefers-reduced-motion:reduce)" "AC17 a reduced-motion block exists"
assert_contains "$CSS_TEXT" "animation:none!important" "AC17 it turns animation off"
assert_eq "0" "$(q "$DASH" scripts)" "AC18 the map page has no script"
TARGETS="$(q "$DASH" chip-targets)"
IDS=" $(q "$DASH" ids) "
MISSING=""
for target in $TARGETS; do
  case "$IDS" in *" $target "*) ;; *) MISSING="$MISSING $target" ;; esac
done
assert_eq "" "$MISSING" "AC18 every range chip's fragment is a target on the page"
assert_eq "" "$(q "$FLEET" external)" "AC19 the Fleet page loads no external resource"
assert_eq "" "$(q "$PROJ" external)" "AC19 the Settings page loads no external resource"
assert_eq "" "$(q "$DASH" external)" "AC19 the Dashboard page loads no external resource"
assert_not_contains "$CSS_TEXT" "@import" "AC19 the stylesheet imports nothing"
assert_not_contains "$CSS_TEXT" "url(http" "AC19 the stylesheet loads no remote asset"
SMALL="$(python3 - "$BOX/style.css" <<'PY'
import re, sys
text = open(sys.argv[1], encoding="utf-8").read()
bad = []
for m in re.finditer(r"font(?:-size)?\s*:\s*(?:[^;{}]*?\s)?([0-9.]+)(rem|px)", text):
    size, unit = float(m.group(1)), m.group(2)
    rem = size if unit == "rem" else size / 16.0
    if rem < 0.75 - 1e-9:
        bad.append(m.group(0))
print(" ".join(bad))
PY
)"
assert_eq "" "$SMALL" "AC20 no served CSS sets a font size under 0.75rem"
assert_contains "$CSS_TEXT" "min-height:44px;min-width:44px" "AC21 interactive controls get a 44 px minimum"
SMALL_HIT="$(python3 - "$BOX/style.css" <<'PY'
import re, sys
text = open(sys.argv[1], encoding="utf-8").read()
bad = []
for rule in re.findall(r"([^{}]+)\{([^{}]*)\}", text):
    selector, body = rule
    if not re.search(r"(^|[,\s])(a|button|summary|input|select)([,\s.:\[]|$)", selector):
        continue
    for m in re.finditer(r"min-height:([0-9.]+)px", body):
        if float(m.group(1)) < 44:
            bad.append(selector.strip()[:60] + " " + m.group(0))
print(" ".join(bad))
PY
)"
assert_eq "" "$SMALL_HIT" "AC21 no interactive control is declared smaller than 44 px"

# ── #1389: masking, layer names and escaping ──────────────────────────────
cp "$GFILE" "$BOX/gfile.good"
python3 - "$GFILE" <<'PY' || exit 1
import json, sys
d = json.load(open(sys.argv[1]))
d["agents"]["profiles"]["local"]["base_url"] = "https://user:8080/p'w@host/v1"
d["agents"]["profiles"]["plain"] = {"runner": "claude", "base_url": "http://localhost:9000/v1"}
d["agents"]["profiles"]["at"] = {"runner": "claude", "base_url": "https://user:p@ss/word@host/v1"}
d["agents"]["profiles"]["gate"] = {"runner": "claude", "base_url": "https://user:secret@gateway.test/v1"}
# A cap the profile lowers is the one --show credits to profile:<name>.
d["agents"]["profiles"]["local"]["max_parallel"] = 1
d["issues"] = {"max_parallel": 3}
d["notifications"] = {"cmd":"curl -H 'Authorization: Bearer placeholder-value-3' http://localhost:9000/hook"}
json.dump(d, open(sys.argv[1], "w"))
PY
chmod 600 "$GFILE"
page /project/acme/widget "$BOX/masked.html"
for part in "p'w" "p&#x27;w" "8080/p"; do
  assert_not_contains "$(cat "$BOX/masked.html")" "$part" "AC51 the Settings page holds no $part"
done
assert_eq "http://localhost:9000/v1" "$(q "$BOX/masked.html" profile-field plain endpoint)" \
  "AC51 an endpoint with no user info is shown whole"
for part in "ss/word" "word@host"; do
  assert_not_contains "$(cat "$BOX/masked.html")" "$part" "AC61 the Settings page holds no $part"
done
assert_eq "https://gateway.test/v1" "$(q "$BOX/masked.html" profile-field gate endpoint)" \
  "AC61 a plain password is still only removed"
assert_eq "set" "$(q "$BOX/masked.html" resolved-row notifications.cmd | cut -d'|' -f3)" \
  "AC52 Resolved values says a notifications.cmd is set"
assert_not_contains "$(q "$BOX/masked.html" resolved-text)" "placeholder-value-3" "AC52 and never prints the command"
assert_eq "global|global" "$(q "$BOX/masked.html" fact-layer issues.max_parallel)" \
  "AC53 a fact from a profile layer is badged by the file that holds the profile"
assert_eq "global|o-global" "$(q "$BOX/masked.html" resolved-row issues.max_parallel | cut -d'|' -f1,2)" \
  "AC53 and so is its row in Resolved values"
assert_eq "" "$(q "$BOX/masked.html" unnamed-layers)" "AC53 the legend names every layer a badge shows"
cp "$BOX/gfile.good" "$GFILE"

cp "$EVENTS" "$BOX/events.markup"; cp "$SNAP" "$BOX/state.markup"
cp "$BOX/run/talos/meta/acme_widget.issue.103" "$BOX/title.103"
printf '%s\n' '{"ts": "2026-12-06T14:00:00Z", "event": "blocked", "issue": 105, "summary": "<b>summary-mark"}' >> "$EVENTS"
printf '%s\n' '{"collect": {"blocked": [["issue", 105]]}}' > "$SNAP"
for n in 103 105; do printf '<b>title-mark-%s\n' "$n" > "$BOX/run/talos/meta/acme_widget.issue.$n"; done
page / "$BOX/markup.html"
assert_contains "$(q "$BOX/markup.html" part-text ticker)" "<b>summary-mark" "AC55 the ticker shows a summary's markup as text"
assert_contains "$(q "$BOX/markup.html" part-text needs)" "<b>summary-mark" "AC55 Needs you shows it as text too"
assert_contains "$(q "$BOX/markup.html" part-text needs)" "<b>title-mark-105" "AC55 and an issue title's markup"
assert_contains "$(q "$BOX/markup.html" lane-text 103)" "<b>title-mark-103" "AC55 a lane card shows a title's markup as text"
assert_not_contains "$(cat "$BOX/markup.html")" "<b>summary-mark" "AC55 the summary's markup never reaches the page raw"
assert_not_contains "$(cat "$BOX/markup.html")" "<b>title-mark" "AC55 nor does a title's"
cp "$BOX/events.markup" "$EVENTS"; cp "$BOX/state.markup" "$SNAP"
cp "$BOX/title.103" "$BOX/run/talos/meta/acme_widget.issue.103"; rm -f "$BOX/run/talos/meta/acme_widget.issue.105"

kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null

# ── each project's records are read by its own config ─────────────────────
# "moved" sets events.path, with an old default log left behind. "pointed" was
# registered with a config file outside its checkout. The server runs with
# PIPELINE_CONFIG naming widget's file, which is neither's.
MOVED="$BOX/moved"; POINTED="$BOX/pointed"
for d in "$MOVED" "$POINTED"; do git init -q "$d" || exit 1; git -C "$d" remote add origin "git@github.com:acme/${d##*/}.git"; done
mkdir -p "$MOVED/.git/talos/log" "$POINTED/.git/talos"
printf '%s' '{"events": {"path": "talos/log/moved.jsonl"}, "vcs": {"provider": "gitlab"}, "issues": {"label_filter": "go:now"}, "limits": {"tokens_per_issue": 4000}, "run": {"max_lanes": 5}}' > "$MOVED/talos.pipeline.json"
printf '{"events": {"path": "%s/elsewhere.jsonl"}, "run": {"max_lanes": 6}, "limits": {"tokens_per_issue": 6000}}' "$BOX" > "$BOX/pointed.json"
echo '{"ts": "2026-12-05T10:00:00Z", "event": "merged", "issue": 9, "pr": 19, "role": "qa", "tokens": 9000}' \
  | tee "$MOVED/.git/talos/events.jsonl" > "$POINTED/.git/talos/events.jsonl"
cat > "$MOVED/.git/talos/log/moved.jsonl" <<'JSONL'
{"ts": "2026-12-05T10:00:00Z", "event": "merged", "issue": 1, "pr": 11, "role": "qa", "tokens": 70}
{"ts": "2026-12-05T11:00:00Z", "event": "stage_complete", "issue": 2, "role": "developer", "tokens": 500}
JSONL
echo '{"ts": "2026-12-05T12:00:00Z", "event": "stage_complete", "issue": 3, "role": "qa", "tokens": 30}' > "$BOX/elsewhere.jsonl"
echo '{"collect": {"blocked": [], "queued": [], "prs": [], "inflight": [2]}}' > "$MOVED/.git/talos/state.json"
SRV_OUT="$BOX/server2.out"
: > "$SRV_OUT"
( cd "$REPO" && PIPELINE_CONFIG="$PFILE" PIPELINE_LABEL_FILTER=widget:only exec bash "$TALOS" settings --no-open --port 0 ) > "$SRV_OUT" 2> "$BOX/server2.err" &
SRV_PID=$!
PIDS="$PIDS $SRV_PID"
wait_until 30 started
URL="$(sed -n 's/^settings=//p' "$SRV_OUT")"
HOSTPORT="${URL#*://}"; HOSTPORT="${HOSTPORT%%/*}"
BASE="http://$HOSTPORT"
TOKEN="${URL##*\?t=}"
python3 - "$GHOME/maps/index.json" "$BOX" <<'PY' || exit 1
import json, sys
path, box = sys.argv[1], sys.argv[2]
json.dump({"acme/" + n: dict({"root": box + "/" + n, "file": "acme-%s.html" % n, "provider": "github",
                              "updated": "2026-12-07T10:00:00Z", "state_read": "2026-12-07T10:00:00Z", "line": "x"}, **more)
           for n, more in (("moved", {"state_read": "2026-11-29T23:00:00Z"}), ("pointed", {"config": box + "/pointed.json"}))}, open(path, "w"))
PY
page / "$BOX/fleet2.html"
page /project/acme/moved "$BOX/moved.html"
python3 - "$GHOME/maps/index.json" "$BOX" <<'PY' || exit 1
import json, sys
reg = json.load(open(sys.argv[1]))
reg["acme/widget"] = {"root": sys.argv[2] + "/widget", "file": "acme-widget.html", "provider": "github", "updated": "2026-12-07T10:00:00Z"}
json.dump(reg, open(sys.argv[1], "w"))
PY
page / "$BOX/fleet3.html"
assert_contains "$(q "$BOX/fleet3.html" kpi queue text)" "go:now, pipeline:ready, widget:only, not yet picked" \
  "AC3 the server's own project keeps the variables the server was started with, as on its Settings page"
page /project/acme/pointed "$BOX/pointed.html"
assert_eq "600" "$(q "$BOX/fleet2.html" kpi tokens b)" "AC3 the Fleet reads each project's log where its events.path says"
assert_eq "1" "$(q "$BOX/fleet2.html" kpi merged b)" "AC3 and no merge from a default log left behind"
assert_contains "$(q "$BOX/fleet2.html" kpi queue text)" "go:now, pipeline:ready, not yet picked" \
  "AC3 the Queue tile names the label each project waits for, not the server's own override"
CARD="$(grep -o 'data-project="acme/moved".*' "$BOX/fleet2.html" | sed 's/<\/article>.*//')"
assert_contains "$CARD" 'data-state="stale"' "AC1 a state read seven and a half days ago is stale, as in the list below"
assert_contains "$CARD" "<span>gitlab</span>" "AC1 a card names the provider the config names now"
assert_not_contains "$(cat "$BOX/fleet2.html")" "reloads every" "AC2 the Fleet, which does not reload itself, does not say it does"
assert_contains "$(tr -d '\n' < "$BOX/moved.html" | grep -o '<tr data-stage="threat".*' | sed 's/<\/tr>.*//')" "off: no risk areas" \
  "AC13 the threat stage is off while pipeline.risk_areas is empty"
assert_contains "$(cat "$BOX/fleet2.html")" "0 of 11 slots held" \
  "AC3 each project answers with its own config, not the server's PIPELINE_CONFIG"
assert_contains "$(cat "$BOX/moved.html")" 'data-issue="2" data-tokens="500" data-limit="4000"' \
  "AC13 Limits and spend reads the log events.path names, against the project's own limit"
assert_contains "$(cat "$BOX/pointed.html")" "limits.tokens_per_issue <b>6" \
  "AC12 a project registered with a config file shows that file's values"
# ── AC71-AC73 (#1410): links that leave Talos open in a new tab ─────────────
ext_ok() {  # <page>: nothing when every http(s) anchor carries both attributes
  python3 -I -c '
import re, sys
bad = []
for m in re.finditer(r"<a\b[^>]*>", open(sys.argv[1]).read()):
    tag = m.group(0)
    h = re.search(r"href=\"([^\"]*)\"", tag)
    if not h or not re.match(r"https?://", h.group(1), re.I):
        continue
    if "target=\"_blank\"" not in tag or "rel=\"noopener noreferrer\"" not in tag:
        bad.append(h.group(1))
print(" ".join(bad))' "$1"
}
own_ok() {  # <page>: nothing when no Talos-page, relative or fragment anchor sets a target
  python3 -I -c '
import re, sys
bad = []
for m in re.finditer(r"<a\b[^>]*>", open(sys.argv[1]).read()):
    tag = m.group(0)
    h = re.search(r"href=\"([^\"]*)\"", tag)
    if not h:
        continue
    href = h.group(1)
    # the pages write their own pages as relative addresses, never absolute
    if not re.match(r"https?://", href, re.I) and "target=" in tag:
        bad.append(href)
print(" ".join(bad))' "$1"
}
for P in "$FLEET" "$PROJ" "$GLOB" "$DASH"; do
  assert_eq "" "$(ext_ok "$P")" "AC71 every external anchor on $(basename "$P") opens in a new tab"
  assert_eq "" "$(own_ok "$P")" "AC72 no Talos-page anchor on $(basename "$P") sets a target"
done

# The same fixture log rendered for each provider shape: the issue links of a
# gitlab, an azure and a self-hosted repo carry the attributes too.
render_prov() {  # <dir> <provider> <repo> <remote>: prints map=<page>
  git -C "$1" init -q && git -C "$1" remote add origin "$4" || return 1
  mkdir -p "$1/.git/talos"
  cp "$REPO/.git/talos/events.jsonl" "$1/.git/talos/events.jsonl"
  cp "$REPO/.git/talos/state.json" "$1/.git/talos/state.json"
  printf '%s\n' "$4" | python3 -I "$MAPPY" --events "$1/.git/talos/events.jsonl" --state "$1/.git/talos/state.json" \
    --home "$GHOME" --provider "$2" --repo "$3" --azure-org "" --azure-project "" --scripts "$TALOS_ROOT/scripts" \
    --titles "$BOX/titles" --stage-timeouts "default=21600" --root "$1" --config "" \
    --profile "" --profiles "" 2> "$BOX/map.err"
}
mkdir -p "$BOX/gl" "$BOX/az" "$BOX/sh"
GLPAGE="$(render_prov "$BOX/gl" gitlab acme/gadget https://gitlab.com/acme/gadget.git)"
AZPAGE="$(render_prov "$BOX/az" azure "" https://dev.azure.com/myorg/myproj/_git/myrepo)"
SHPAGE="$(render_prov "$BOX/sh" github team/app https://git.internal.example.com/team/app.git)"
assert_contains "$GLPAGE" "map=" "AC71 the gitlab fixture page renders: $(cat "$BOX/map.err" 2>/dev/null | head -2)"
assert_contains "$(cat "${GLPAGE#map=}" 2>/dev/null)" 'href="https://gitlab.com/acme/gadget/-/issues/105" target="_blank" rel="noopener noreferrer"' \
  "AC71 a gitlab issue link opens in a new tab"
assert_contains "$(cat "${AZPAGE#map=}" 2>/dev/null)" 'href="https://dev.azure.com/myorg/myproj/_workitems/edit/105" target="_blank" rel="noopener noreferrer"' \
  "AC71 an Azure DevOps work-item link opens in a new tab"
assert_contains "$(cat "${SHPAGE#map=}" 2>/dev/null)" 'href="https://git.internal.example.com/team/app/issues/105" target="_blank" rel="noopener noreferrer"' \
  "AC71 a self-hosted issue link opens in a new tab"
for P in "${GLPAGE#map=}" "${AZPAGE#map=}" "${SHPAGE#map=}"; do
  assert_eq "" "$(ext_ok "$P")" "AC71 every external anchor on $(basename "$P") opens in a new tab"
done

# The classifier itself, one case per address shape.
la() { python3 -I -B -c '
import sys; sys.path.insert(0, sys.argv[1])
import talos_ui
print("target" if talos_ui.link_attrs(sys.argv[2]) else "plain")' "$TALOS_ROOT/scripts" "$1"; }
# An owner, group or organisation named like a Talos path, and a site root, are
# as external as any other address: the path never decides.
for U in "https://github.com/o/r/issues/1" "https://gitlab.com/o/r/-/issues/1" \
         "https://dev.azure.com/o/p/_workitems/edit/1" "https://git.internal.example.com/o/r/issues/1" \
         "https://github.com/project/app/issues/1" "https://github.com/map/app/issues/7" \
         "https://gitlab.com/project/gadget/-/issues/105" "https://dev.azure.com/map/p/_workitems/edit/1" \
         "https://example.com/global" "https://example.com/" "https://github.com"; do
  assert_eq "target" "$(la "$U")" "AC71 $U is external"
done
for U in "/" "/global" "/project/a%2Fb" "/project/a/b?t=deadbeef" "/map/a-b.html" "a-b.html" "#needs"; do
  assert_eq "plain" "$(la "$U")" "AC72 $U stays in the tab"
done

# AC73: every dynamic anchor a page script writes goes through the helper, so
# a new link cannot miss it. A line with `<a ... href="%s"` must name
# link_attrs within its statement (the format arguments run to the next line).
MISSING=""
for F in "$TALOS_ROOT"/scripts/*.py; do
  while IFS=: read -r LN REST; do
    WINDOW="$(sed -n "${LN},$((LN + 2))p" "$F")"
    case "$WINDOW" in *link_attrs*) ;; *) MISSING="$MISSING $(basename "$F"):$LN" ;; esac
  done < <(grep -n '<a [^>]*href="%s"' "$F" 2>/dev/null || true)
done
assert_eq "" "$MISSING" "AC73 every dynamic anchor in a page script writes through talos_ui.link_attrs"

kill "$SRV_PID" 2>/dev/null; wait "$SRV_PID" 2>/dev/null
finish
