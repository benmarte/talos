#!/usr/bin/env bash
# pipeline-bench.sh -- replay one suite's tasks under several configurations
# and print one comparison table (#1353). Entry point: `talos.sh bench --suite
# <file>`; on demand only, like the eval set. Each configuration x task is a
# real stage run in a throwaway detached worktree at the task's pinned commit,
# so a prompt, profile or routing change can be measured on the same task.
#
# Usage: pipeline-bench.sh --suite <file> [--measurements <new.jsonl>]
#   Export requires one configuration, a repo slug from origin, and an explicit
#   TALOS_VERIFY_ENV_ID. Only a successful stage followed by passing verify
#   counts as PASS. Compare independent exports with effectiveness --baseline.
#
#   A suite is a JSON object:
#     stage           developer | reviewer (one stage per suite)
#     configurations  [{"name": "<label>", "profile": "<profile>"}, ...]
#                     name is unique, [A-Za-z0-9._-]+; an optional profile is
#                     exported as TALOS_PROFILE for that configuration's runs
#     tasks           [{"id": "<label>", "prompt": "<path>", "base": "<sha>",
#                       "verify": "<command>"}, ...]
#                     id is unique; prompt is the file whose text goes to the
#                     stage on stdin (a relative path resolves against the
#                     suite file's directory); base is a full 40-hex commit;
#                     an optional verify runs in the worktree after a stage
#                     that exits 0 and decides tests=pass / tests=fail
#
#   For every configuration x task, in configuration order then task order, it
#   creates <git common dir>/talos/bench/<run-id>/<configuration>/<task>
#   checked out detached at base, runs `pipeline-agent.sh <stage> -` there with
#   the prompt on stdin, runs verify when the stage exits 0, and records the
#   sum of attempt `talos:usage ... tokens=<n>` as cost (n/a if incomplete)
#   and the whole seconds spent in the stage and verify as time_s. A worktree
#   that cannot be created is one error=base-sha row and the other rows still
#   run. Every worktree and the run directory are removed on exit, then
#   `git worktree prune` runs; the suite never claims a lease, takes a lane,
#   writes an event, changes a label or touches the operator's checkout. Each
#   stage runs with the caller's per-run state removed, a private project
#   config (the worktree's own, with the events log and hooks off) and a private
#   TALOS_HOME whose config keeps the user layer but drops its projects section
#   (that section merges above the project config), so it cannot reach the
#   operator's shared log or run their hooks.
#
#   Output is only the table on stdout, tab-separated, header first:
#     configuration<TAB>task<TAB>outcome<TAB>cost<TAB>time_s
#   outcome is tests=pass, tests=fail, stage=ok, stage=fail or error=base-sha.
#   Exit 0 when the suite is valid and every row was attempted, 1 when the
#   repository state cannot be read, 2 for usage or an invalid suite (one
#   `bench: <reason>` line on stderr, nothing created).
set -u

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)" || exit 1
if ! command -v python3 > /dev/null 2>&1; then
  echo "bench: python3 missing; reinstall Talos" >&2
  exit 1
fi

python3 -I - "$SCRIPT_DIR" "$@" <<'PYEOF'
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import resource
import shutil
import signal
import subprocess
import sys
import time
import uuid

script_dir = sys.argv[1]
args = sys.argv[2:]

STAGES = ("developer", "reviewer")
SAFE = re.compile(r"[A-Za-z0-9._-]+\Z")
HEX40 = re.compile(r"[0-9a-fA-F]{40}\Z")
USAGE = {"tokens": "tokens", "input": "input_tokens", "output": "output_tokens",
         "cache_write": "cache_write_tokens", "cache_read": "cache_read_tokens"}
# Per-run state the stage driver exports: a bench stage is not part of any real
# run, so none of it may reach the stage (an inherited TALOS_ISSUE would make it
# checkpoint and write the shared handoff/baseline, TALOS_WRITE_LOG its log).
STAGE_ENV_DROP = (
    "TALOS_ISSUE", "TALOS_PR", "TALOS_ISSUE_NUMBER", "TALOS_WORKTREE_PATH",
    "TALOS_ROLE", "TALOS_ROLE_PROFILE", "TALOS_STAGE_DURATION_S",
    "TALOS_USAGE_FILE", "TALOS_WRITE_LOG", "TALOS_RUN_BASE_CONFIG",
)


class BenchError(Exception):
    pass


def show(value):
    """A JSON value for one stderr line: no control character, bounded."""
    if not isinstance(value, str):
        value = json.dumps(value)
    out = "".join(c if 32 <= ord(c) < 127 else "?" for c in value)
    return out if len(out) <= 120 else out[:117] + "..."


def die(code, msg):
    print("bench: " + msg, file=sys.stderr)
    sys.exit(code)


def usage(msg):
    die(2, msg + " (usage: talos.sh bench --suite <file> [--measurements <new.jsonl>])")


def parse_args(argv):
    opts = {}
    it = iter(argv)
    for arg in it:
        key, eq, value = arg.partition("=")
        if key not in ("--suite", "--measurements") or key in opts:
            usage("unknown or repeated argument " + show(key))
        if not eq:
            value = next(it, "")
        if not value or value.startswith("--"):
            usage(key + " needs a value")
        opts[key] = value
    if "--suite" not in opts:
        usage("--suite is required")
    return opts["--suite"], opts.get("--measurements")


def unique(pairs):
    obj = dict(pairs)
    if len(obj) != len(pairs):
        raise BenchError("duplicate JSON key in suite")
    return obj


def load_suite(path):
    try:
        with open(path, "rb") as fh:
            raw = fh.read()
    except OSError:
        raise BenchError("cannot read suite " + show(path))
    try:
        data = json.loads(raw.decode("utf-8"), object_pairs_hook=unique)
    except (ValueError, UnicodeDecodeError):
        raise BenchError("invalid JSON in " + show(path))
    if not isinstance(data, dict):
        raise BenchError("suite must be a JSON object")

    allowed = ("stage", "configurations", "tasks")
    for key in data:
        if key not in allowed:
            raise BenchError("unknown key " + show(key))
    for key in allowed:
        if key not in data:
            raise BenchError("missing required key " + key)

    stage = data["stage"]
    if stage not in STAGES:
        raise BenchError("unknown stage " + show(stage) + " (developer or reviewer)")

    configs = data["configurations"]
    if not isinstance(configs, list) or not configs:
        raise BenchError("configurations must be a non-empty list")
    out_configs, names = [], set()
    for i, c in enumerate(configs):
        where = "configurations[%d]" % i
        if not isinstance(c, dict):
            raise BenchError(where + " must be an object")
        for key in c:
            if key not in ("name", "profile"):
                raise BenchError(where + ": unknown key " + show(key))
        if "name" not in c:
            raise BenchError(where + ": missing required key name")
        name = c["name"]
        if not isinstance(name, str) or not SAFE.match(name):
            raise BenchError(where + ": name must match [A-Za-z0-9._-]+, got " + show(name))
        if name in names:
            raise BenchError("duplicate configuration name " + show(name))
        names.add(name)
        profile = c.get("profile")
        if profile is not None and (not isinstance(profile, str) or not profile or "\0" in profile):
            raise BenchError(where + ": profile must be a non-empty string")
        out_configs.append({"name": name, "profile": profile})

    tasks = data["tasks"]
    if not isinstance(tasks, list) or not tasks:
        raise BenchError("tasks must be a non-empty list")
    suite_dir = os.path.dirname(os.path.abspath(path))
    out_tasks, ids = [], set()
    for i, t in enumerate(tasks):
        where = "tasks[%d]" % i
        if not isinstance(t, dict):
            raise BenchError(where + " must be an object")
        for key in t:
            if key not in ("id", "prompt", "base", "verify"):
                raise BenchError(where + ": unknown key " + show(key))
        for key in ("id", "prompt", "base"):
            if key not in t:
                raise BenchError(where + ": missing required key " + key)
        tid = t["id"]
        if not isinstance(tid, str) or tid == "":
            raise BenchError(where + ": id must be a non-empty string")
        if tid in ids:
            raise BenchError("duplicate task id " + show(tid))
        ids.add(tid)
        prompt = t["prompt"]
        if not isinstance(prompt, str) or prompt == "":
            raise BenchError("task " + show(tid) + ": prompt must be a non-empty path")
        prompt_path = prompt if os.path.isabs(prompt) else os.path.join(suite_dir, prompt)
        if not os.path.isfile(prompt_path) or not os.access(prompt_path, os.R_OK):
            raise BenchError("task " + show(tid) + ": cannot read prompt " + show(prompt))
        base = t["base"]
        if not isinstance(base, str) or not HEX40.match(base):
            raise BenchError("task " + show(tid) + ": base must be a full 40-hex commit sha")
        verify = t.get("verify")
        if verify is not None and (not isinstance(verify, str) or not verify or "\0" in verify):
            raise BenchError("task " + show(tid) + ": verify must be a non-empty string")
        out_tasks.append({"id": tid, "prompt_path": prompt_path, "base": base, "verify": verify})
    return stage, out_configs, out_tasks


def git(repo, *argv):
    return subprocess.run(["git", "-C", repo] + list(argv),
                          stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE)


def component(name, used):
    """A path component for a suite label: safe characters kept, a clash numbered."""
    base = re.sub(r"[^A-Za-z0-9._-]", "_", name)
    if base in ("", ".", ".."):
        base = "_"
    out, n = base, 2
    while out in used:
        out = "%s-%d" % (base, n)
        n += 1
    used.add(out)
    return out


def parse_usage(stderr):
    # The driver emits one stderr marker per attempt, even when usage is null.
    # Never consume lookalikes in the agent's answer. Gaps affect each sum
    # independently: missing cache figures don't invalidate known tokens.
    totals = dict.fromkeys(USAGE.values(), 0)
    attempts = 0
    for line in stderr.decode("utf-8", "replace").splitlines():
        if not line.startswith("talos:usage "):
            continue
        attempts += 1
        fields = {}
        for item in line.split()[1:]:
            key, _, value = item.partition("=")
            fields[key] = value if key not in fields else ""
        for key, metric in USAGE.items():
            value = fields.get(key, "")
            if totals[metric] is None or not re.fullmatch("[0-9]{1,19}", value):
                totals[metric] = None
            else:
                total = totals[metric] + int(value)
                totals[metric] = total if total < 2**63 else None
    if not attempts:
        return dict.fromkeys((*USAGE.values(), "retries"))
    return dict(totals, retries=attempts - 1)


def digest(*parts):
    return hashlib.sha256(json.dumps(parts).encode()).hexdigest()


def export_open(path, common, configs):
    if len(configs) != 1:
        raise BenchError("--measurements requires exactly one configuration")
    env_id = os.getenv("TALOS_VERIFY_ENV_ID", "")
    if not env_id.strip():
        raise BenchError("--measurements requires TALOS_VERIFY_ENV_ID")
    # Use the shared splitter without passing a possibly credentialed URL in argv.
    origin = subprocess.run(["bash", "-c", '''
        . "$1/pipeline-paths.sh" || exit 1
        url=$(git remote get-url --all origin) || exit 1
        [[ "$url" != *[[:space:]]* ]] || exit 1
        case "$url" in https://*|http://*|ssh://*|*@*:*) ;; *) exit 1 ;; esac
        _talos_remote_slug "$url"
    ''', "bench", script_dir], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    slug = origin.stdout.decode("utf-8", "replace")
    parts = slug.split("/")
    if origin.returncode or len(parts) < 2 or any(
            not SAFE.fullmatch(p) or p in (".", "..") for p in parts):
        raise BenchError("--measurements requires one unambiguous origin repo slug")
    target = Path(path)
    if (target.suffix != ".jsonl" or ".." in target.parts or not path.isprintable()
            or not path.endswith(target.name)):
        raise BenchError("unsafe --measurements path")
    try:
        parent = target.parent.resolve(strict=True)
        # Reject redirected directories, except macOS system aliases (/tmp, /var).
        absolute = target.absolute().parent
        if (parent != absolute and not (sys.platform == "darwin"
                and absolute.parts[1:2] in (("tmp",), ("var",))
                and parent == Path("/private", *absolute.parts[1:]))):
            raise BenchError("unsafe --measurements directory")
        if Path(common).resolve() in (parent, *parent.parents):
            raise BenchError("cannot write measurements inside git metadata")
        fd = os.open(parent / target.name, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    except (OSError, RuntimeError):
        raise BenchError("--measurements requires a new file in an existing directory")
    return os.fdopen(fd, "w", encoding="utf-8"), dict(
        event="workload_complete", repo=slug, run_id=uuid.uuid4().hex,
        environment_digest=digest(platform.system(), platform.release(), platform.machine(), env_id))


def child_cpu():
    usage = resource.getrusage(resource.RUSAGE_CHILDREN)
    return usage.ru_utime + usage.ru_stime


def stage_config(wt, path):
    """The private project config for one stage run: the worktree's own config
    with the events log and both hooks off, so a bench stage can never append
    the operator's shared events log or run their hooks. events.path is an
    absolute path inside the run directory as a second guard, should another
    config layer re-enable the log."""
    data = {}
    try:
        with open(os.path.join(wt, "talos.pipeline.json"), "rb") as fh:
            found = json.load(fh)
        if isinstance(found, dict):
            data = found
    except (OSError, ValueError):
        data = {}
    events = data.get("events")
    events = dict(events) if isinstance(events, dict) else {}
    events["enabled"] = False
    events["path"] = os.path.join(os.path.dirname(path), "events.jsonl")
    data["events"] = events
    hooks = data.get("hooks")
    hooks = dict(hooks) if isinstance(hooks, dict) else {}
    hooks["pre_dispatch"] = ""
    hooks["post_stage"] = ""
    data["hooks"] = hooks
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(data, fh)
    return path


def stage_home(home):
    """A private TALOS_HOME for one stage run: the operator's user directory,
    every entry linked in except the config, whose `projects` section is dropped.
    That section merges above PIPELINE_CONFIG, so it could re-enable the events
    log or a hook the private config turned off."""
    os.makedirs(home, exist_ok=True)
    user = os.environ.get("TALOS_HOME")
    if not user and os.environ.get("HOME"):
        user = os.path.join(os.environ["HOME"], ".talos")
    if user and os.path.isdir(user):
        for name in os.listdir(user):
            if name == "talos.pipeline.json":
                continue
            try:
                os.symlink(os.path.join(user, name), os.path.join(home, name))
            except OSError:
                pass
        try:
            with open(os.path.join(user, "talos.pipeline.json"), "rb") as fh:
                data = json.load(fh)
        except (OSError, ValueError):
            data = {}
        if not isinstance(data, dict):
            data = {}
        data.pop("projects", None)
        with open(os.path.join(home, "talos.pipeline.json"), "w", encoding="utf-8") as fh:
            json.dump(data, fh)
    return home


def main():
    suite, measurements = parse_args(args)

    top = git(os.getcwd(), "rev-parse", "--show-toplevel")
    if top.returncode != 0 or not top.stdout.strip():
        die(1, "not a git repository")
    repo = top.stdout.decode("utf-8", "surrogateescape").strip()

    common = git(repo, "rev-parse", "--git-common-dir")
    if common.returncode != 0 or not common.stdout.strip():
        die(1, "cannot read the git common dir")
    common = common.stdout.decode("utf-8", "surrogateescape").strip()
    if not os.path.isabs(common):
        common = os.path.join(repo, common)
    common = os.path.normpath(common)

    try:
        stage, configs, tasks = load_suite(suite)
        if measurements:
            for task in tasks:
                verify = task["verify"]
                if verify is not None and not any(
                        line.strip() and not line.lstrip().startswith("#") for line in verify.splitlines()):
                    raise BenchError("verify must contain a command")
            receipts, identity = export_open(measurements, common, configs)
    except BenchError as exc:
        die(2, str(exc))

    run_id = time.strftime("%Y%m%dT%H%M%SZ", time.gmtime()) + "-%d" % os.getpid()
    bench_root = os.path.join(common, "talos", "bench")
    run_dir = os.path.join(bench_root, run_id)
    try:
        os.makedirs(run_dir)
    except OSError as exc:
        die(1, "cannot create " + show(run_dir) + ": " + show(exc.strerror or "error"))

    used = set()
    config_dirs = [component(c["name"], used) for c in configs]
    used = set()
    task_dirs = [component(t["id"], used) for t in tasks]
    # A name no suite label can be: '+' is outside [A-Za-z0-9._-], so this can
    # never collide with a configuration or task worktree path.
    configs_root = os.path.join(run_dir, ".bench+configs")

    worktrees = []

    def cleanup():
        for wt in reversed(worktrees):
            if not os.path.exists(wt):
                continue
            if git(repo, "worktree", "remove", "--force", wt).returncode != 0:
                shutil.rmtree(wt, ignore_errors=True)
        git(repo, "worktree", "prune")
        shutil.rmtree(run_dir, ignore_errors=True)
        try:
            os.rmdir(bench_root)
        except OSError:
            pass

    def on_term(signum, _frame):
        raise SystemExit(128 + signum)

    for sig in (signal.SIGTERM, signal.SIGHUP):
        try:
            signal.signal(sig, on_term)
        except (ValueError, OSError):
            pass

    try:
        print("\t".join(["configuration", "task", "outcome", "cost", "time_s"]), flush=True)
        for cfg, cfg_dir in zip(configs, config_dirs):
            for task, task_dir in zip(tasks, task_dirs):
                wt = os.path.join(run_dir, cfg_dir, task_dir)
                outcome, duration = "error=base-sha", None
                stderr = b""
                test_cpu = test_elapsed = None
                if measurements:
                    # Hash the exact bytes sent, not a later read of the path.
                    prompt = Path(task["prompt_path"]).read_bytes()
                    workload = digest(task["base"].lower(), stage, hashlib.sha256(prompt).hexdigest(), task["id"])
                try:
                    os.makedirs(os.path.dirname(wt), exist_ok=True)
                    added = git(repo, "worktree", "add", "--detach", wt, task["base"]).returncode == 0
                except OSError:
                    added = False
                if added:
                    worktrees.append(wt)
                    env = os.environ.copy()
                    for key in STAGE_ENV_DROP:
                        env.pop(key, None)
                    if cfg["profile"]:
                        env["TALOS_PROFILE"] = cfg["profile"]
                    else:
                        env.pop("TALOS_PROFILE", None)
                    cfg_path = os.path.join(configs_root, cfg_dir, task_dir, "talos.pipeline.json")
                    home_path = os.path.join(configs_root, cfg_dir, task_dir, "home")
                    started = time.monotonic()
                    try:
                        env["PIPELINE_CONFIG"] = stage_config(wt, cfg_path)
                        env["TALOS_HOME"] = stage_home(home_path)
                        cmd = ["bash", os.path.join(script_dir, "pipeline-agent.sh"), stage, "-"]
                        if measurements:
                            proc = subprocess.run(cmd, cwd=wt, input=prompt, stdout=subprocess.DEVNULL,
                                                  stderr=subprocess.PIPE, env=env)
                        else:
                            with open(task["prompt_path"], "rb") as stdin:
                                proc = subprocess.run(cmd, cwd=wt, stdin=stdin, stdout=subprocess.DEVNULL,
                                                      stderr=subprocess.PIPE, env=env)
                    except OSError:
                        proc = None
                    if proc is None:
                        outcome = "stage=fail"
                    else:
                        stderr = proc.stderr
                        if proc.returncode != 0:
                            outcome = "stage=fail"
                        elif task["verify"] is not None:
                            if measurements:
                                cpu, wall = child_cpu(), time.monotonic()
                            try:
                                checked = subprocess.run(
                                    ["bash", "-c", task["verify"]], cwd=wt,
                                    stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                                    stderr=subprocess.DEVNULL, env=env)
                            except OSError:
                                outcome = "tests=fail"
                            else:
                                if measurements:
                                    test_elapsed = time.monotonic() - wall
                                    test_cpu = child_cpu() - cpu
                                outcome = "tests=pass" if checked.returncode == 0 else "tests=fail"
                        else:
                            outcome = "stage=ok"
                    duration = time.monotonic() - started
                metrics = parse_usage(stderr)
                if measurements:
                    row = dict(identity, **metrics, workload_digest=workload,
                               policy_digest=digest(task["verify"]),
                               verdict="PASS" if outcome == "tests=pass" else "FAIL",
                               duration_s=duration, test_cpu_s=test_cpu, test_elapsed_s=test_elapsed)
                    print(json.dumps(row), file=receipts, flush=True)
                cost = "n/a" if metrics["tokens"] is None else str(metrics["tokens"])
                elapsed = int(duration or 0)
                print("\t".join([cfg["name"], task["id"], outcome, cost, str(elapsed)]), flush=True)
        return 0
    except OSError as exc:
        die(1, "benchmark I/O failed: " + show(exc.strerror or "error"))
    except KeyboardInterrupt:
        return 130
    finally:
        cleanup()
        if measurements:
            receipts.close()


sys.exit(main())
PYEOF
