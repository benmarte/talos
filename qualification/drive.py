#!/usr/bin/env python3
"""drive.py -- run a qualification plan's sessions one after another, unattended,
with a durable checkpoint, and collect each one.

  drive.py --config C --plan P --corpus DIR --talos BIN --state DIR --other-home H [--other-home H ...]
           [--detach] [--poll S] [--max-wait MIN] [--quota-wait MIN] [--max-attempts N] [--max-iterations N]

For each session, in plan order, an attempt is:
  1. wait until no other Talos run is live: `run --list` in every --other-home
     and in the trial home shows no Running or Stop requested record, and the
     process table has no `talos run` / `talos.sh run` driver outside this trial;
  2. overlay the arm on the trial home's user config, then the full preflight,
     before any GitHub write: target, env (no paid route), Claude settings,
     `claude auth status` (claude.ai subscription, first-party), the trial
     home's installed assets and candidate binary (first on PATH), every role's
     Claude 5.5 route with no fallback, the arm's keys, the effective base_branch
     and issues.label_filter, and the remote;
  3. prepare (idempotent, resumable): the attempt's base branch from trial_base,
     its label, and the twelve corpus issues, found again by label and title;
     then the other-runs check once more;
  4. start one foreground `talos run --lane auto --refill ...` per lane, each in
     its own process session, logs under the state directory;
  5. watch until the common window ends and every lane has exited, or the
     follow-through ends and the lanes are stopped (`run --stop`, then `--now`);
  6. restore the user config byte for byte and collect the window.
An attempt is invalid, and the session gets a new attempt with its own base and
label, when a lane stops on a provider wait (quota, rate limit, provider slot),
another run appears during it, the trial home's config changes under it, or the
driver was lost while it ran. Attempts per session are bounded (--max-attempts).
A lane that stops on a wait no provider causes (`cap`: the issue-lease cap,
which the session sets to the lane count; `no-free-lane`) is a harness fault:
the attempt is invalid, not counted, and the driver pauses (exit 3) with no
quota wait and no new attempt until the cause is fixed and it is rerun.

The checkpoint (<state>/state.json) is written atomically at every transition;
running the same command again resumes from it. One driver at a time holds
<state>/drive.lock. Exit 0 when every session is collected or abandoned, 3 when
paused (waited --max-wait for other runs, or a guard refused; fix and rerun), 1
on a refusal before anything started, 2 on usage. Nothing here changes a real
profile, a default or ~/.talos: the only config written is the trial home's.
"""

import argparse
import datetime
import fcntl
import json
import os
import re
import signal
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
sys.dont_write_bytecode = True  # never leave a __pycache__ in the checkout
sys.path.insert(0, HERE)
import trial  # noqa: E402

LIVE = ("Running", "Stop requested")
PROVIDER_WAITS = {"provider-quota", "rate-limited", "provider-slot", "identity-unavailable", "quota",
                  "usage-limit", "provider-failed"}
# Waits of the trial's own setup. `cap` is the router's issue-lease cap
# (issues.max_parallel, `held=` the leased issues); the preflight sets it to the
# lane count and refuses TALOS_RESOURCE_SLOTS, so no provider limit reads as cap.
HARNESS_WAITS = {"cap", "no-free-lane"}
# Before the lease cap was set, the driver filed `cap` as a provider wait.
LEGACY_CAP = re.compile(r"^provider-wait reason=cap\b")
DRIVER = re.compile(r"(?:^|[/\s])talos(?:\.sh)?\s+run(?:\s|$)")
STOP_LINE = re.compile(r"^stop\b.*?\breason=([A-Za-z0-9_.-]+)")


class Paused(Exception):
    pass


def log(msg):
    print("%s drive: %s" % (trial.now_iso(), msg), flush=True)


def iso(t):
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


# ── other runs ───────────────────────────────────────────────────────────────

def live_runs(binary, home, cwd):
    """Live run records in one Talos home, by Talos's own liveness (the watcher's
    lock), or None when the home cannot be read: the caller treats that as busy."""
    env = dict(os.environ, TALOS_HOME=home)
    p = subprocess.run([binary, "run", "--list"], cwd=cwd, env=env, capture_output=True, text=True)
    if p.returncode != 0:
        return None
    try:
        rows = json.loads(p.stdout or "[]")
    except ValueError:
        return None
    if not isinstance(rows, list):
        return None
    return [r for r in rows if isinstance(r, dict) and r.get("status") in LIVE and not r.get("result")]


def foreign_drivers(trial_root, own_pids):
    """`talos run` drivers in the process table that are neither ours nor working
    inside the trial root. None when the table cannot be read. Counts only."""
    p = subprocess.run(["ps", "-axo", "pid=,ppid=,command="], capture_output=True, text=True,
                       env=dict(os.environ, LC_ALL="C"))
    if p.returncode != 0:
        return None
    parent, drivers = {}, []
    for line in p.stdout.splitlines():
        parts = line.split(None, 2)
        if len(parts) < 3 or not parts[0].isdigit() or not parts[1].isdigit():
            continue
        pid, ppid = int(parts[0]), int(parts[1])
        parent[pid] = ppid
        if DRIVER.search(parts[2]) and "--list" not in parts[2] and "--stop" not in parts[2]:
            drivers.append(pid)
    count = 0
    for pid in drivers:
        chain, cur = set(), pid
        while cur and cur not in chain:
            chain.add(cur)
            cur = parent.get(cur)
        if chain & set(own_pids):
            continue
        q = subprocess.run(["lsof", "-a", "-p", str(pid), "-d", "cwd", "-Fn"], capture_output=True, text=True)
        cwd = next((l[1:] for l in q.stdout.splitlines() if l.startswith("n")), "")
        if cwd and trial.inside(cwd, trial_root):
            continue
        count += 1  # an unreadable cwd counts: fail closed
    return count


def others_busy(a, c, own_pids):
    """A short reason when anything outside this trial is running, else ''."""
    for n, home in enumerate(a.other_home, 1):
        runs = live_runs(a.talos, home, c["trial_root"])
        if runs is None:
            return "other-home-unreadable home=%d" % n
        if runs:
            return "other-runs home=%d live=%d" % (n, len(runs))
    drivers = foreign_drivers(c["trial_root"], own_pids)
    if drivers is None:
        return "process-table-unreadable"
    if drivers:
        return "other-drivers count=%d" % drivers
    return ""


# ── checkpoint ───────────────────────────────────────────────────────────────

class State(object):
    def __init__(self, path, plan_sha, config_sha):
        self.path = path
        if os.path.exists(path):
            self.doc = trial.read_json(path, "drive-state")
            if self.doc.get("plan_sha256") != plan_sha or self.doc.get("config_sha256") != config_sha:
                trial.stop("state-mismatch", "the plan or config changed since this state was written")
        else:
            self.doc = {"version": 1, "plan_sha256": plan_sha, "config_sha256": config_sha, "sessions": {},
                        "created": trial.now_iso()}
            self.save()

    def save(self):
        self.doc["updated"] = trial.now_iso()
        trial.write_json(self.path, self.doc)

    def session(self, sid):
        return self.doc["sessions"].setdefault(sid, {"status": "pending", "attempts": []})


def attempt_names(s, n):
    if n == 1:
        return s["base_branch"], s["label"]
    return "%s-a%d" % (s["base_branch"], n), "%s-a%d" % (s["label"], n)


# ── GitHub preparation (the operator's gh) ───────────────────────────────────

def gh(args, check=True):
    p = subprocess.run(["gh"] + args, capture_output=True, text=True)
    if check and p.returncode != 0:
        trial.stop("remote-write-failed", "gh %s" % " ".join(x for x in args[:2]))
    return p


def prepare(c, st, att, corpus):
    repo, base = c["repo"], c["trial_base"]
    if not att.get("branch_ready"):
        p = gh(["api", "repos/%s/git/ref/heads/%s" % (repo, att["base"])], check=False)
        if p.returncode == 0:
            if (json.loads(p.stdout).get("object") or {}).get("sha") != base:
                trial.stop("branch-diverged", "branch=" + att["base"])
        elif "404" in p.stderr:
            gh(["api", "-X", "POST", "repos/%s/git/refs" % repo, "-f", "ref=refs/heads/" + att["base"], "-f", "sha=" + base])
        else:
            trial.stop("remote-unreadable", "branch=" + att["base"])
        att["branch_ready"] = True
        st.save()
    labels = [att["label"]] + list(c.get("issue_labels", ["pipeline:ready"]))
    if not att.get("labels_ready"):
        have = {x.get("name") for x in json.loads(gh(["label", "list", "--repo", repo, "--json", "name", "--limit", "500"]).stdout or "[]")}
        for name in labels:
            if name not in have:
                gh(["label", "create", name, "--repo", repo, "--color", "ededed"])
        att["labels_ready"] = True
        st.save()
    tasks = trial.read_json(os.path.join(corpus, "issues.json"), "corpus")["tasks"]
    issues = att.setdefault("issues", {})
    if len(issues) < len(tasks):
        found = json.loads(gh(["issue", "list", "--repo", repo, "--label", att["label"], "--state", "all",
                               "--json", "number,title", "--limit", "100"]).stdout or "[]")
        by_title = {x["title"]: x["number"] for x in found}
        for t in tasks:
            if t["id"] in issues:
                continue
            body = os.path.join(corpus, t["body_file"])
            if trial.sha256_file(body) != t["body_sha256"]:
                trial.stop("corpus-changed", "task=" + t["id"])
            if t["title"] in by_title:
                issues[t["id"]] = by_title[t["title"]]
            else:
                args = ["issue", "create", "--repo", repo, "--title", t["title"], "--body-file", body,
                        "--assignee", c.get("assignee", "@me")]
                for name in labels:
                    args += ["--label", name]
                url = gh(args).stdout.strip().splitlines()[-1]
                m = re.search(r"/issues/(\d+)$", url)
                if not m:
                    trial.stop("remote-write-failed", "issue create gave no number")
                issues[t["id"]] = int(m.group(1))
            st.save()  # one issue at a time, so a crash files nothing twice


# ── lanes ────────────────────────────────────────────────────────────────────

def lane_env(c, att):
    env = dict(os.environ)
    env["PIPELINE_BASE_BRANCH"], env["PIPELINE_LABEL_FILTER"] = att["base"], att["label"]
    env["PATH"] = os.path.join(env["TALOS_HOME"], "bin") + os.pathsep + env.get("PATH", "")
    # The seed's tests are Python: bytecode a verify run writes would leave the
    # lane dirty (kept, not removed) or end up committed in a PR.
    env["PYTHONDONTWRITEBYTECODE"] = "1"
    return env


def stop_fields(path):
    """The key=value fields of a lane log's last stop line, {} without one."""
    fields = {}
    try:
        with open(path, encoding="utf-8", errors="replace") as f:
            for line in f:
                if STOP_LINE.match(line.strip()):
                    fields = dict(re.findall(r"([A-Za-z_][\w.-]*)=(\S*)", line))
    except OSError:
        pass
    return fields


def stop_line(path):
    return stop_fields(path).get("reason", "")


def harness_fault(att):
    reason = att.get("reason") or ""
    return reason.startswith("harness-fault") or bool(LEGACY_CAP.match(reason))


def stop_trial_runs(a, c, now_too):
    runs = live_runs(a.talos, os.environ["TALOS_HOME"], c["target"]) or []
    for r in runs:
        args = [a.talos, "run", "--stop", str(r.get("id"))] + (["--now"] if now_too else [])
        subprocess.run(args, cwd=c["target"], capture_output=True)
    return len(runs)


def wait_quiet(a, c, procs, deadline):
    """Waits for our lanes to exit and the trial home to show no live run."""
    while time.time() < deadline:
        for lane in procs:
            if lane["proc"] is not None and lane["proc"].poll() is not None:
                lane["rc"], lane["proc"] = lane["proc"].returncode, None
        if all(l["proc"] is None for l in procs) and not live_runs(a.talos, os.environ["TALOS_HOME"], c["target"]):
            return True
        time.sleep(min(a.poll, 5))
    return False


def drain(a, c, procs):
    stop_trial_runs(a, c, False)
    if wait_quiet(a, c, procs, time.time() + a.stop_grace * 60):
        return "stopped"
    stop_trial_runs(a, c, True)
    if wait_quiet(a, c, procs, time.time() + 300):
        return "stopped-now"
    for lane in procs:
        if lane["proc"] is not None:
            os.killpg(lane["proc"].pid, signal.SIGTERM)
    wait_quiet(a, c, procs, time.time() + 60)
    return "killed"


# ── one attempt ──────────────────────────────────────────────────────────────

class Busy(Exception):
    pass


def run_attempt(a, c, plan, s, st, att):
    env = dict(os.environ)
    lanes_dir = os.path.join(a.state, s["id"], "a%d" % att["n"])
    os.makedirs(lanes_dir, exist_ok=True)
    if os.path.exists(trial.session_state_path(env)):
        trial.session_end(env, s["id"])  # left by a driver that stopped before its lanes started
    cfg_sha = trial.session_start(env, s)
    try:
        # Every check runs before any GitHub write, on every attempt and every resume.
        trial.preflight(c, lane_env(c, att), a.talos, s["arm"], att["base"], att["label"])
        prepare(c, st, att, a.corpus)
        att["status"] = "prepared"
        st.save()
        busy = others_busy(a, c, [])
        if busy:
            raise Busy(busy)
    except (trial.Stop, Busy):
        trial.session_end(env, s["id"])
        raise
    procs = []
    started = time.time()
    att.update(status="running", started=iso(started), lanes=[])
    st.save()
    for n, tasks in enumerate(s["lane_lists"], 1):
        nums = ",".join(str(att["issues"][t]) for t in tasks)
        out = open(os.path.join(lanes_dir, "lane%d.log" % n), "ab")
        proc = subprocess.Popen([a.talos, "run", "--lane", "auto", "--refill", nums, "--max-iterations", str(a.max_iterations)],
                                cwd=c["target"], env=lane_env(c, att), stdin=subprocess.DEVNULL, stdout=out,
                                stderr=subprocess.STDOUT, start_new_session=True)
        out.close()
        procs.append({"n": n, "proc": proc, "rc": None, "log": out.name})
        att["lanes"].append({"lane": n, "pid": proc.pid, "refill": nums})
    st.save()
    log("session=%s attempt=%d arm=%s lanes=%d started" % (s["id"], att["n"], s["arm_name"], len(procs)))
    window_end = started + plan["window_minutes"] * 60
    follow_end = window_end + plan["follow_minutes"] * 60
    invalid, drained = "", ""
    while True:
        time.sleep(a.poll)
        for lane in procs:
            if lane["proc"] is not None and lane["proc"].poll() is not None:
                lane["rc"], lane["proc"] = lane["proc"].returncode, None
                fields = stop_fields(lane["log"])
                reason = fields.get("reason", "")
                if reason in HARNESS_WAITS:
                    invalid = "harness-fault reason=%s lane=%d" % (reason, lane["n"])
                    if re.fullmatch(r"[0-9,]+", fields.get("held", "")):
                        invalid += " held=" + fields["held"]
                elif reason in PROVIDER_WAITS and not invalid.startswith("harness-fault"):
                    invalid = "provider-wait reason=%s lane=%d" % (reason, lane["n"])
        done = all(l["proc"] is None for l in procs)
        if not invalid and not done:
            busy = others_busy(a, c, [l["proc"].pid for l in procs if l["proc"] is not None])
            if busy:
                invalid = "interference " + busy
        if not invalid and not done and config_sha(env) != cfg_sha:
            invalid = "interference trial-config-changed"
        now = time.time()
        if invalid:
            drained = drain(a, c, procs)
            break
        if done and now >= window_end:
            break
        if now >= follow_end:
            drained = drain(a, c, procs)
            break
    ended = time.time()
    for lane, rec in zip(procs, att["lanes"]):
        rec.update(rc=lane["rc"], stop_reason=stop_line(lane["log"]))
    trial.session_end(env, s["id"])
    att.update(ended=iso(ended), drained=drained or None)
    if invalid:
        att.update(status="invalid", reason=invalid)
        st.save()
        log("session=%s attempt=%d invalid %s" % (s["id"], att["n"], invalid))
        if harness_fault(att):
            trial.stop("harness-fault", "%s; not retried: fix the cause, then rerun" % invalid)
        return False
    att.update(status="windowed", window=[iso(started), iso(window_end)], as_of=iso(max(ended, window_end)))
    st.save()
    return collect_attempt(a, c, s, st, att)


def config_sha(env):
    path = trial.user_config_path(env)
    return trial.sha256_file(path) if os.path.exists(path) else None


def collect_attempt(a, c, s, st, att):
    """Collects a finished window; safe to repeat after a crash mid-collect."""
    events = os.path.join(trial.git(c["target"], "rev-parse", "--path-format=absolute", "--git-common-dir")[1],
                          "talos", "events.jsonl")
    results = os.path.join(a.state, "results")
    dest = os.path.join(results, s["id"])
    if os.path.isdir(dest) and not os.path.exists(os.path.join(dest, "session.json")):
        for name in os.listdir(dest):
            os.remove(os.path.join(dest, name))
        os.rmdir(dest)
    if not os.path.isdir(dest):
        trial.cmd_collect(argparse.Namespace(plan=a.plan, session=s["id"], log=events, since=att["window"][0],
                                             until=att["window"][1], as_of=att["as_of"], talos=a.talos, out=results,
                                             repo=c["repo"]))
    att["status"] = "collected"
    st.save()
    return True


# ── the plan ─────────────────────────────────────────────────────────────────

def wait_clear(a, c, st, what):
    deadline = time.time() + a.max_wait * 60
    while True:
        busy = others_busy(a, c, [])
        trial_live = live_runs(a.talos, os.environ["TALOS_HOME"], c["target"])
        if trial_live is None:
            busy = busy or "trial-home-unreadable"
        elif trial_live:
            busy = busy or "trial-runs live=%d" % len(trial_live)
        if not busy:
            return
        st.doc["waiting"] = {"for": what, "reason": busy, "since": st.doc.get("waiting", {}).get("since") or trial.now_iso()}
        st.save()
        if time.time() >= deadline:
            raise Paused("other-runs %s" % busy)
        log("wait %s %s" % (what, busy))
        time.sleep(a.poll)


def recover_lost(a, c, st, s, att):
    """The driver died while this attempt ran: stop what it left, restore, invalidate."""
    log("session=%s attempt=%d driver-lost; stopping its runs" % (s["id"], att["n"]))
    stop_trial_runs(a, c, False)
    deadline = time.time() + a.stop_grace * 60
    while live_runs(a.talos, os.environ["TALOS_HOME"], c["target"]) and time.time() < deadline:
        time.sleep(min(a.poll, 5))
    if live_runs(a.talos, os.environ["TALOS_HOME"], c["target"]):
        stop_trial_runs(a, c, True)
    if os.path.exists(trial.session_state_path(os.environ)):
        trial.session_end(dict(os.environ), s["id"])
    att.update(status="invalid", reason="driver-lost", ended=trial.now_iso())
    st.save()


def drive(a):
    c = trial.load_config(a.config)
    if not trial.SHA.match(str(c.get("trial_base", ""))):
        trial.stop("config-invalid", "key=trial_base (set it after the seed commit)")
    plan = trial.read_json(a.plan, "plan")
    env = dict(os.environ)
    trial.guard_env(env, c)
    if not a.other_home:
        trial.stop("other-home-unset", "name every Talos home whose runs must be clear, such as ~/.talos")
    for home in a.other_home:
        if trial.inside(home, c["trial_root"]):
            trial.stop("other-home-inside-trial")
    if not trial.inside(a.state, c["trial_root"]) or trial.inside(a.state, c["target"]):
        trial.stop("state-outside-trial-root")
    os.makedirs(a.state, exist_ok=True)
    lock = open(os.path.join(a.state, "drive.lock"), "a+")
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        trial.stop("driver-running", "another drive holds the lock")
    st = State(os.path.join(a.state, "state.json"), trial.sha256_file(a.plan), trial.sha256_file(a.config))
    try:
        for s in plan["sessions"]:
            ss = st.session(s["id"])
            if ss["status"] in ("collected", "abandoned"):
                continue
            while True:
                att = ss["attempts"][-1] if ss["attempts"] else None
                if att and att["status"] == "running":
                    recover_lost(a, c, st, s, att)
                    continue
                if att and att["status"] in ("windowed", "collected"):
                    collect_attempt(a, c, s, st, att)
                    ss["status"] = "collected"
                    st.save()
                    break
                if att is None or att["status"] == "invalid":
                    if sum(not harness_fault(x) for x in ss["attempts"]) >= a.max_attempts:
                        ss["status"] = "abandoned"
                        st.save()
                        log("session=%s abandoned after %d attempts" % (s["id"], len(ss["attempts"])))
                        break
                    if att and att.get("reason", "").startswith("provider-wait") and not harness_fault(att) \
                            and not att.get("waited"):
                        att["resume_after"] = att.get("resume_after") or iso(time.time() + a.quota_wait * 60)
                        st.save()
                        while time.time() < trial.parse_ts(att["resume_after"]):
                            time.sleep(min(a.poll, max(1, trial.parse_ts(att["resume_after"]) - time.time())))
                        att["waited"] = True
                    n = len(ss["attempts"]) + 1
                    base, label = attempt_names(s, n)
                    att = {"n": n, "base": base, "label": label, "status": "preparing"}
                    ss["attempts"].append(att)
                    ss["status"] = "active"
                    st.save()
                wait_clear(a, c, st, s["id"])
                st.doc.pop("waiting", None)
                try:
                    if run_attempt(a, c, plan, s, st, att):
                        ss["status"] = "collected"
                        st.save()
                        break
                except Busy as e:
                    log("session=%s busy before launch (%s); waiting again" % (s["id"], e))
        results = os.path.join(a.state, "results")
        verdict = "none"
        if os.path.isdir(results):
            trial.cmd_verdict(argparse.Namespace(results=results, metric="engineering.per_hour"))
            verdict = os.path.join(results, "verdict.json")
        st.doc["finished"] = trial.now_iso()
        st.save()
        log("finished sessions=%d collected=%d abandoned=%d verdict=%s" % (
            len(plan["sessions"]), sum(x["status"] == "collected" for x in st.doc["sessions"].values()),
            sum(x["status"] == "abandoned" for x in st.doc["sessions"].values()), verdict))
        return 0
    except Paused as e:
        log("paused %s; rerun the same command to resume" % e)
        return 3
    except trial.Stop as e:
        st.doc["paused"] = {"reason": e.reason, "detail": e.detail, "at": trial.now_iso()}
        st.save()
        log("paused stop reason=%s %s; fix it and rerun the same command" % (e.reason, e.detail))
        return 3


def main(argv):
    p = argparse.ArgumentParser(prog="drive.py", description=__doc__.split("\n\n")[0])
    for name in ("--config", "--plan", "--corpus", "--talos", "--state"):
        p.add_argument(name, required=True)
    p.add_argument("--other-home", action="append", default=[])
    p.add_argument("--detach", action="store_true", help="start in a new session with no terminal and return")
    p.add_argument("--poll", type=float, default=60, help="seconds between checks")
    p.add_argument("--max-wait", type=float, default=720, help="minutes to wait for other runs before pausing")
    p.add_argument("--quota-wait", type=float, default=60, help="minutes to wait after a provider wait")
    p.add_argument("--stop-grace", type=float, default=30, help="minutes for a graceful lane stop before --now")
    p.add_argument("--max-attempts", type=int, default=2, choices=[1, 2, 3])
    p.add_argument("--max-iterations", type=int, default=200)
    a = p.parse_args(argv)
    if a.poll <= 0 or a.max_wait < 0 or a.quota_wait < 0 or a.stop_grace <= 0 or not 1 <= a.max_iterations <= 1000:
        p.error("out-of-range timing or iteration value")
    for name in ("config", "plan", "corpus", "talos", "state"):
        setattr(a, name, os.path.abspath(getattr(a, name)))
    a.other_home = [os.path.abspath(os.path.expanduser(h)) for h in a.other_home]
    if a.detach:
        try:
            trial.guard_env(dict(os.environ), trial.load_config(a.config))
        except trial.Stop as e:
            print("trial: stop reason=%s%s" % (e.reason, " " + e.detail if e.detail else ""), file=sys.stderr)
            return 1
        os.makedirs(a.state, exist_ok=True)
        out = open(os.path.join(a.state, "drive.log"), "ab")
        args = [x for x in argv if x != "--detach"]
        proc = subprocess.Popen([sys.executable, "-I", os.path.abspath(__file__)] + args, stdin=subprocess.DEVNULL,
                                stdout=out, stderr=subprocess.STDOUT, start_new_session=True)
        print("trial: drive pid=%d log=%s state=%s" % (proc.pid, out.name, os.path.join(a.state, "state.json")))
        return 0
    try:
        return drive(a)
    except trial.Stop as e:
        print("trial: stop reason=%s%s" % (e.reason, " " + e.detail if e.detail else ""), file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
