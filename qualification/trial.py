#!/usr/bin/env python3
"""trial.py -- prepare, guard, measure and judge a disposable Talos qualification
trial for #1722 (AC37), #1727 (AC65) and #1738 (no default change).

Every command is offline except `guard --remote` and `score-review`, which make
read-only GitHub API calls with the operator's own `gh`, and `guard --preflight`,
which also asks `claude auth status`. Nothing here launches Talos or a model or
writes to GitHub; drive.py does that, run by the operator.

  guard    --config C --phase bootstrap|trial [--plan P --session ID] [--talos BIN] [--remote] [--preflight]
  install-home --config C --talos BIN     candidate assets into TALOS_HOME only (sandboxed HOME)
  seed     --out DIR                      files for the first trial commit on the target
  corpus   --out DIR [--talos BIN]        synthetic issues, review cases, answer key
  plan     --out FILE [--pairs N]         rotated, matched AC65 sessions
  session  start|end --config C --plan P --session ID
  replay   --candidate BIN [--before BIN] --out DIR
  collect  --plan P --session ID --log EVENTS --since TS --until TS --as-of TS --talos BIN --out DIR
  verdict  --results DIR
  lanes    --plan P --session ID --issues MAP     one `--refill` list per lane
  score-review --key K --prs MAP --repo R --out F (read-only gh) review cases vs the private key

Exit 0 on success; a refusal prints one `trial: stop reason=<r> ...` line on
stderr and exits 1; a usage error exits 2. Python 3.8+, standard library only.
"""

import argparse
import datetime
import hashlib
import json
import os
import re
import shutil
import statistics
import subprocess
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
SEED = os.path.join(HERE, "seed")
ROLES = ["validator", "pm", "designer", "planner", "developer", "reviewer", "security", "adversarial", "qa", "docs"]
DEFAULT_MODELS = ["claude-sonnet-5-5", "claude-opus-5-5", "claude-haiku-5-5"]
SHA = re.compile(r"^[0-9a-f]{40}$")
REPO = re.compile(r"^[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}$")
# Any of these set to a non-empty value can route a launch to a paid API, a
# gateway or another vendor. Names only are ever printed, never values.
PAID_ENV = re.compile(r"^(ANTHROPIC_[A-Z0-9_]+|CLAUDE_CODE_USE_[A-Z0-9_]+|AWS_BEARER_TOKEN_BEDROCK|OPENAI_[A-Z0-9_]+|"
                      r"AZURE_OPENAI_[A-Z0-9_]+|GEMINI_API_KEY|GOOGLE_API_KEY|GOOGLE_GENAI_[A-Z0-9_]+|OPENROUTER_[A-Z0-9_]+|"
                      r"CODEX_[A-Z0-9_]+|VERTEX_[A-Z0-9_]+|CLOUD_ML_REGION)$")


class Stop(Exception):
    def __init__(self, reason, detail=""):
        Exception.__init__(self, reason)
        self.reason, self.detail = reason, detail


def stop(reason, detail=""):
    raise Stop(reason, detail)


def read_json(path, what):
    try:
        with open(path, encoding="utf-8") as f:
            return json.load(f)
    except (OSError, ValueError) as e:
        stop(what + "-unreadable", "%s (%s)" % (os.path.basename(path), type(e).__name__))


def write_json(path, doc):
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(doc, f, indent=2, sort_keys=True)
        f.write("\n")
    os.replace(tmp, path)


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(65536), b""):
            h.update(chunk)
    return h.hexdigest()


def real(path):
    return os.path.realpath(os.path.expanduser(path))


def inside(path, root):
    path, root = real(path), real(root)
    return path == root or path.startswith(root.rstrip(os.sep) + os.sep)


# ── guard ────────────────────────────────────────────────────────────────────

def git(target, *args):
    """A read-only git call that never takes an optional lock (no index refresh)."""
    env = dict(os.environ, GIT_OPTIONAL_LOCKS="0", GIT_TERMINAL_PROMPT="0")
    p = subprocess.run(["git", "-C", target] + list(args), capture_output=True, text=True, env=env)
    return p.returncode, p.stdout.strip()


def load_config(path):
    c = read_json(path, "config")
    need = {"repo": str, "target": str, "trial_root": str, "baseline": str, "base_branch": str}
    for key, kind in need.items():
        if not isinstance(c.get(key), kind) or not c[key]:
            stop("config-invalid", "key=" + key)
    if not REPO.match(c["repo"]):
        stop("config-invalid", "key=repo")
    if not SHA.match(c["baseline"]):
        stop("config-invalid", "key=baseline")
    for key in ("target", "trial_root"):
        if not os.path.isabs(c[key]):
            stop("config-invalid", "key=%s must be absolute" % key)
    c.setdefault("allowed_models", DEFAULT_MODELS)
    if not all(isinstance(m, str) and re.match(r"^claude-[a-z]+-5-5$", m) for m in c["allowed_models"]):
        stop("config-invalid", "key=allowed_models (Claude 5.5 model ids only)")
    return c


def origin_matches(url, repo):
    url = url.strip()
    for pattern in (r"^https://github\.com/(.+?)(?:\.git)?/?$", r"^git@github\.com:(.+?)(?:\.git)?$",
                    r"^ssh://git@github\.com/(.+?)(?:\.git)?/?$"):
        m = re.match(pattern, url)
        if m:
            return m.group(1).lower() == repo.lower()
    return False


def guard_target(c, phase):
    target = c["target"]
    if not os.path.isdir(target) or os.path.islink(target):
        stop("target-missing")
    if real(target) != os.path.normpath(target):
        stop("target-moved", "the configured path is not its own real path")
    if not inside(target, c["trial_root"]) or real(target) == real(c["trial_root"]):
        stop("target-outside-trial-root")
    rc, top = git(target, "rev-parse", "--show-toplevel")
    if rc != 0 or real(top) != real(target):
        stop("target-not-a-repo")
    _, gitdir = git(target, "rev-parse", "--absolute-git-dir")
    _, common = git(target, "rev-parse", "--path-format=absolute", "--git-common-dir")
    if real(gitdir) != real(common):
        stop("target-linked-worktree", "a disposable target has its own history")
    if os.path.exists(os.path.join(target, "cmd", "talos", "main.go")) or os.path.exists(os.path.join(target, "scripts", "talos.sh")):
        stop("target-is-talos", "the trial never runs on a Talos source checkout")
    _, remotes = git(target, "remote")
    names = [r for r in remotes.split() if r]
    if names != ["origin"]:
        stop("target-remotes", "want exactly one remote, origin")
    for kind in ("url", "pushurl"):
        rc, url = git(target, "config", "--get-all", "remote.origin." + kind)
        for u in url.splitlines() if rc == 0 else []:
            if not origin_matches(u, c["repo"]):
                stop("target-origin-mismatch", "remote.origin.%s is not the configured repository" % kind)
    rc, url = git(target, "config", "--get", "remote.origin.url")
    if rc != 0:
        stop("target-origin-mismatch", "no remote.origin.url")
    rc, base = git(target, "rev-parse", "--verify", "-q", "refs/heads/%s^{commit}" % c["base_branch"])
    if rc != 0 or not SHA.match(base):
        stop("target-base-missing")
    if phase == "bootstrap":
        rc, head = git(target, "rev-parse", "--verify", "-q", "HEAD^{commit}")
        if base != c["baseline"] or head != c["baseline"]:
            stop("target-not-at-baseline", "bootstrap starts from the configured baseline")
    else:
        rc, _ = git(target, "merge-base", "--is-ancestor", c["baseline"], base)
        if rc != 0:
            stop("target-history-rewritten", "the baseline is not an ancestor of the base")
        trial_base = c.get("trial_base")
        if not isinstance(trial_base, str) or not SHA.match(trial_base):
            stop("config-invalid", "key=trial_base (set it after the seed commit)")
        rc, _ = git(target, "merge-base", "--is-ancestor", c["baseline"], trial_base)
        if rc != 0:
            stop("target-history-rewritten", "the trial base does not descend from the baseline")
    return base


def guard_env(env, c, session=None):
    bad = sorted(k for k, v in env.items() if v and PAID_ENV.match(k))
    if bad:
        stop("paid-route-env", "names=" + ",".join(bad))
    home = env.get("TALOS_HOME", "")
    if not home or not os.path.isabs(home):
        stop("talos-home-unset", "export TALOS_HOME inside the trial root")
    if not inside(home, c["trial_root"]) or inside(home, c["target"]):
        stop("talos-home-outside-trial-root")
    user_home = env.get("HOME", "")
    if user_home and real(home) == real(os.path.join(user_home, ".talos")):
        stop("talos-home-is-live")
    if env.get("TALOS_RESOURCE_SLOTS"):
        # Without it the router's only cap is the issue-lease cap, which the
        # session sets to the arm's lane count: a lane stopped on cap is then a
        # harness fault, never mistaken for a provider limit.
        stop("resource-slots-env", "unset TALOS_RESOURCE_SLOTS")
    if session:
        # Each session has its own base and label, so lanes see only its issues.
        for name, want in (("PIPELINE_BASE_BRANCH", session["base_branch"]), ("PIPELINE_LABEL_FILTER", session["label"])):
            if env.get(name) != want:
                stop("session-env-mismatch", "export %s=%s" % (name, want))


def claude_settings_files(env):
    root = env.get("CLAUDE_CONFIG_DIR") or os.path.join(env.get("HOME", ""), ".claude")
    return [os.path.join(root, "settings.json"), os.path.join(root, "settings.local.json")]


def guard_claude_settings(env, target):
    files = claude_settings_files(env) + [os.path.join(target, ".claude", "settings.json"),
                                          os.path.join(target, ".claude", "settings.local.json")]
    for path in files:
        if not os.path.exists(path):
            continue
        if os.path.islink(path) or not os.path.isfile(path) or os.path.getsize(path) > 262144:
            stop("claude-settings-unreadable", os.path.basename(path))
        try:
            with open(path, encoding="utf-8") as f:
                doc = json.load(f)
        except (OSError, ValueError):
            stop("claude-settings-unreadable", os.path.basename(path))
        if not isinstance(doc, dict):
            stop("claude-settings-unreadable", os.path.basename(path))
        if doc.get("apiKeyHelper"):
            stop("paid-route-settings", "apiKeyHelper in " + os.path.basename(path))
        envs = doc.get("env") or {}
        if not isinstance(envs, dict):
            stop("claude-settings-unreadable", os.path.basename(path))
        bad = sorted(k for k, v in envs.items() if v and PAID_ENV.match(str(k)))
        if bad:
            stop("paid-route-settings", "names=%s in %s" % (",".join(bad), os.path.basename(path)))


def talos(binary, args, cwd, env):
    p = subprocess.run([binary] + args, cwd=cwd, env=env, capture_output=True)
    return p.returncode, p.stdout.decode("utf-8", "replace"), p.stderr.decode("utf-8", "replace")


def dump_config(binary, target, env):
    rc, out, err = talos(binary, ["config", "--dump"], target, env)
    if rc != 0:
        stop("talos-config-unreadable", (err.strip().splitlines() or ["rc=%d" % rc])[-1][:120])
    parts = out.split("\0")
    if parts and parts[-1] == "":
        parts.pop()
    if len(parts) % 2:
        stop("talos-config-unreadable", "odd dump")
    return dict(zip(parts[0::2], parts[1::2]))


def guard_talos(binary, c, env, arm):
    if not binary:
        stop("talos-binary-unset", "pass --talos <candidate binary>")
    cfg = dump_config(binary, c["target"], env)
    allowed = set(c["allowed_models"])
    for key, value in sorted(cfg.items()):
        leaf = key.rsplit(".", 1)[-1]
        scoped = key.startswith("agents.") or key.startswith("profile.")
        if scoped and leaf == "runner" and value not in ("", "claude"):
            stop("non-claude-runner", "key=" + key)
        if scoped and leaf == "fallback" and value.strip():
            stop("fallback-configured", "key=" + key)
        if scoped and leaf in ("runner_cmd", "model_from") and value.strip():
            stop("runner-override", "key=" + key)
        if scoped and leaf in ("model", "restamp_model") and value and value not in allowed:
            stop("model-not-allowed", "key=" + key)
        if key == "agents.claude_api_credits" and value.lower() not in ("", "false"):
            stop("paid-api-credits", "key=" + key)
        if key.startswith("admission.provider_slots") and value.strip() not in ("", "[]"):
            stop("admission-default-changed", "#1738 keeps provider slots opt-in and unset in this trial")
        if key == "admission.mode" and value not in ("", "static"):
            stop("admission-default-changed", "key=" + key)
        if (key.startswith("hooks.") and leaf in ("pre_dispatch", "post_stage") or key.startswith("notifications.")
                and leaf not in ("threading", "templates_dir", "cmd_timeout_s", "buzz_timeout_s")) and value.strip():
            stop("side-channel-configured", "key=" + key)
        if key.startswith("dashboard.remote.") and value.strip():
            stop("side-channel-configured", "key=" + key)
    if cfg.get("events.enabled", "true").lower() == "false":
        stop("events-off", "the trial needs the events log")
    for role in ROLES:
        rc, out, err = talos(binary, ["agents", "--resolve", role], c["target"], env)
        if rc != 0:
            stop("role-unresolved", "role=" + role)
        fields = dict(re.findall(r"(\w+)=(\S*)", out))
        if fields.get("runner") != "claude" or fields.get("runner_cmd") or fields.get("fallback"):
            stop("role-route-not-claude", "role=" + role)
        if fields.get("model") not in allowed:
            stop("role-model-not-explicit", "role=%s (every role needs an explicit Claude 5.5 model)" % role)
    if arm:
        # issues.max_parallel is the router's lease cap (default 1): below the
        # lane count, the extra lanes stop on cap at their first pass. The value
        # read is the effective one, after an active profile's max_parallel.
        want = {"run.max_lanes": str(arm["lanes"]), "issues.max_parallel": str(arm["lanes"]),
                "merge.queue": "talos", "merge.queue_lock": "remote",
                "merge.queue_batch": str(arm["batch"]), "merge.queue_parallel": str(arm["parallel"])}
        for key, value in want.items():
            rc, out, _ = talos(binary, ["config", "get", key], c["target"], env)
            if rc != 0 or out.strip() != value:
                stop("arm-mismatch", "key=%s want=%s" % (key, value))
    return cfg


def guard_claude_auth(env):
    """The Claude CLI the claude runner calls is logged in to a claude.ai
    subscription on the first-party API: no API key, console login or cloud
    provider. Nothing it reports is printed."""
    try:
        p = subprocess.run(["claude", "auth", "status", "--json"], env=env, capture_output=True, text=True, timeout=60)
    except (OSError, subprocess.TimeoutExpired):
        stop("claude-auth-unreadable")
    try:
        d = json.loads(p.stdout)
    except ValueError:
        stop("claude-auth-unreadable")
    if not isinstance(d, dict) or d.get("loggedIn") is not True:
        stop("claude-not-logged-in")
    if d.get("authMethod") != "claude.ai" or not d.get("subscriptionType"):
        stop("claude-auth-not-subscription", "authMethod must be claude.ai with a subscription")
    if d.get("apiProvider") != "firstParty":
        stop("claude-provider-not-first-party")


ASSETS = "home-assets.json"


def home_assets(home):
    """Hashes of what a stage reads from the trial home: the role profiles, the
    pipeline playbook and the Talos program stages call."""
    files = {}
    for rel in ["bin/talos", "skills/pipeline/SKILL.md"] + ["agents/%s.md" % r for r in ROLES]:
        path = os.path.join(home, rel)
        files[rel] = sha256_file(path) if os.path.isfile(path) and not os.path.islink(path) else None
    return files


def guard_home_assets(env, binary):
    home = env["TALOS_HOME"]
    have = home_assets(home)
    missing = sorted(k for k, v in have.items() if v is None)
    if missing:
        stop("home-assets-missing", "run trial.py install-home (first missing: %s)" % missing[0])
    if not binary or sha256_file(binary) != have["bin/talos"]:
        stop("home-binary-not-candidate", "TALOS_HOME/bin/talos must be the candidate binary")
    want = read_json(os.path.join(home, ASSETS), "home-assets").get("files")
    if want != have:
        changed = sorted(k for k in have if (want or {}).get(k) != have[k])
        stop("home-assets-changed", "since install-home: %s" % (changed[0] if changed else "manifest"))
    found = shutil.which("talos", path=env.get("PATH", ""))
    if not found or real(found) != real(os.path.join(home, "bin", "talos")):
        stop("talos-on-path-not-candidate", "put TALOS_HOME/bin first on PATH")


def guard_effective(binary, c, env, base, label):
    """The branch and label each lane routes by, as the candidate resolves them."""
    for key, want in (("base_branch", base), ("issues.label_filter", label)):
        rc, out, _ = talos(binary, ["config", "get", key], c["target"], env)
        if rc != 0 or out.strip() != want:
            stop("effective-config-mismatch", "key=%s want=%s" % (key, want))


def preflight(c, env, binary, arm, base, label, remote=True):
    """Every check a launch needs, in one place, before any GitHub write."""
    local = guard_target(c, "trial")
    guard_env(env, c, {"base_branch": base, "label": label})
    guard_claude_settings(env, c["target"])
    guard_claude_auth(env)
    guard_home_assets(env, binary)
    guard_talos(binary, c, env, arm)
    guard_lane_homes(binary, c, env)
    guard_effective(binary, c, env, base, label)
    if remote:
        guard_remote(c, local)
    return local


def guard_lane_homes(binary, c, env):
    """No lane home is left from an earlier attempt. `run --lane auto` counts an
    auto lane against run.max_lanes and claims a kept one again, so a leftover
    would cost the arm a lane or start it on another attempt's branch."""
    rc, out, _ = talos(binary, ["config", "get", "run.lanes_dir"], c["target"], env)
    if rc != 0:
        stop("lanes-dir-unreadable")
    d = out.strip()
    root = os.path.join(c["target"], d) if d and not os.path.isabs(d) else d or os.path.dirname(c["target"])
    if not inside(root, c["trial_root"]):
        stop("lanes-dir-outside-trial-root")
    names = sorted(os.listdir(root)) if os.path.isdir(root) else []
    left = [n for n in names if os.path.lexists(os.path.join(root, n, ".talos-lane-home"))]
    if left:
        stop("lane-homes-left", "names=%s (remove them once their work is pushed or kept)" % ",".join(left))


def cmd_install_home(a):
    """Installs the candidate's assets into the trial home only: HOME, the Claude
    config and the agents home point into <trial_root>/install-sandbox, and the
    generic harness writes no Claude plugin, status line or agent skills."""
    c = load_config(a.config)
    env = dict(os.environ)
    guard_env(env, c)
    sandbox = os.path.join(c["trial_root"], "install-sandbox")
    os.makedirs(sandbox, exist_ok=True)
    ienv = {"PATH": "/usr/bin:/bin", "HOME": sandbox, "TALOS_HOME": env["TALOS_HOME"],
            "CLAUDE_CONFIG_DIR": os.path.join(sandbox, "claude"), "TALOS_AGENTS_HOME": os.path.join(sandbox, "agents")}
    p = subprocess.run([a.talos, "install", "--global", "--harness", "generic", "--no-statusline", "--no-agent-skills",
                        "--no-oracles", "--no-agents-md"], cwd=sandbox, env=ienv, capture_output=True, text=True)
    if p.returncode != 0:
        stop("install-failed", (p.stdout + p.stderr).strip().splitlines()[-1][:160] if (p.stdout + p.stderr).strip() else "")
    have = home_assets(env["TALOS_HOME"])
    missing = sorted(k for k, v in have.items() if v is None)
    if missing:
        stop("home-assets-missing", missing[0])
    if have["bin/talos"] != sha256_file(a.talos):
        stop("home-binary-not-candidate")
    write_json(os.path.join(env["TALOS_HOME"], ASSETS), {"version": 1, "candidate_sha256": have["bin/talos"],
                                                       "installed": now_iso(), "files": have})
    print("trial: install-home=%s roles=%d candidate=%s" % (env["TALOS_HOME"], len(ROLES), have["bin/talos"][:12]))


def gh_json(args):
    p = subprocess.run(["gh", "api"] + args, capture_output=True, text=True)
    if p.returncode != 0:
        stop("remote-unreadable", "gh api %s" % args[-1].split("?")[0])
    try:
        return json.loads(p.stdout)
    except ValueError:
        stop("remote-unreadable", "gh api %s" % args[-1].split("?")[0])


def guard_remote(c, base):
    repo = c["repo"]
    info = gh_json(["repos/" + repo])
    if info.get("private") is not True or info.get("visibility") not in (None, "private"):
        stop("remote-not-private")
    if str(info.get("full_name", "")).lower() != repo.lower() or info.get("archived"):
        stop("remote-mismatch")
    perms = gh_json(["repos/%s/actions/permissions/workflow" % repo])
    if perms.get("default_workflow_permissions") != "read" or perms.get("can_approve_pull_request_reviews"):
        stop("remote-actions-writable")
    secrets = gh_json(["repos/%s/actions/secrets?per_page=1" % repo])
    if secrets.get("total_count") != 0:
        stop("remote-has-secrets", "count only, never names")
    variables = gh_json(["repos/%s/actions/variables?per_page=1" % repo])
    if variables.get("total_count") != 0:
        stop("remote-has-variables")
    envs = gh_json(["repos/%s/environments" % repo])
    if envs.get("total_count", 0) != 0:
        stop("remote-has-environments")
    ref = gh_json(["repos/%s/git/ref/heads/%s" % (repo, c["base_branch"])])
    if (ref.get("object") or {}).get("sha") != base:
        stop("remote-base-differs", "push or fetch so the local and remote base agree")


def cmd_guard(a):
    c = load_config(a.config)
    arm = session = None
    if a.session:
        plan = read_json(a.plan, "plan") if a.plan else stop("plan-unset")
        session = session_of(plan, a.session)
        arm = session["arm"]
    base = guard_target(c, a.phase)
    env = dict(os.environ)
    guard_env(env, c, session)
    guard_claude_settings(env, c["target"])
    checks = 3
    if a.preflight:
        if not session:
            stop("session-unset", "--preflight needs --plan and --session")
        preflight(c, env, a.talos, arm, session["base_branch"], session["label"], remote=a.remote)
        print("trial: guard=ok phase=trial preflight=yes session=%s base=%s" % (a.session, base))
        return
    if a.phase == "trial" or a.talos:
        guard_talos(a.talos, c, env, arm)
        checks += 1
    if a.remote:
        guard_remote(c, base)
        checks += 1
    print("trial: guard=ok phase=%s checks=%d base=%s%s" % (a.phase, checks, base,
                                                            " session=" + a.session if a.session else ""))


# ── seed and corpus ───────────────────────────────────────────────────────────

# The seed's one test command, for CI and the full `verify` run alike.
FULL_SUITE = "python3 -m unittest discover -s tests -t ."
CHECKOUT_ACTION = "actions/checkout@11d5960a326750d5838078e36cf38b85af677262 # v4.4.0"

WORKFLOW = """name: test
on:
  pull_request:
  push:
    branches: [main, 'trial/**', 'talos/queue/**']
permissions:
  contents: read
jobs:
  test:
    runs-on: ubuntu-latest
    timeout-minutes: 10
    steps:
      - uses: %s
        with:
          persist-credentials: false
      - name: Unit tests
        run: %s
""" % (CHECKOUT_ACTION, FULL_SUITE)


# QA, the red and frozen runs and the developer's targeted runs name one test
# file. Appended to FULL_SUITE, a file becomes discover's start directory, which
# unittest refuses ("Start directory is not importable"), so a test file runs
# through this entry instead: unittest by path, from the repo root. An import
# error, a failing test or a file with no test still exits non-zero.
# A criterion's case is labelled with its id, as the developer is told: in
# `unittest -v` that is a method named test_ac<n>_... (`test_ac1_empty (...) ...
# ok`) or a docstring whose first line starts with AC<n> (`AC1 ... ok`). A skip
# or an expected failure is no result; ERROR and an unexpected success fail.
_CASE = r"^(test_[Aa][Cc]{n}(_[A-Za-z0-9_]*)? [(].*[)]|AC{n}([^0-9].*)?) [.][.][.] "
TARGETED = {"match": "tests/**/*.py", "run": "python3 -m unittest -v {file}",
            "pass": _CASE + "ok$", "fail": _CASE + "(FAIL|ERROR|unexpected success)$"}


def repo_config():
    return {
        "vcs": {"provider": "github"},
        "base_branch": "main",
        "verify": {"commands": [FULL_SUITE], "qa_mode": "local", "targeted_commands": [TARGETED]},
        "merge": {"required_checks": ["test"], "queue": "talos", "queue_lock": "remote", "queue_ci": "pr"},
        "roles": {"designer": False, "planner": False, "adversarial": False},
        "docs": {"paths": ["README.md"]},
        "events": {"enabled": True},
        "dashboard": {"autostart": False},
    }


def cmd_seed(a):
    out = a.out
    if os.path.exists(out):
        stop("out-exists")
    shutil.copytree(SEED, out, ignore=shutil.ignore_patterns("__pycache__", "*.pyc"))
    os.makedirs(os.path.join(out, ".github", "workflows"))
    with open(os.path.join(out, ".github", "workflows", "test.yml"), "w") as f:
        f.write(WORKFLOW)
    with open(os.path.join(out, ".gitignore"), "w") as f:
        f.write("__pycache__/\n*.pyc\n")
    write_json(os.path.join(out, "talos.pipeline.json"), repo_config())
    print("trial: seed=%s files=%d" % (out, sum(len(f) for _, _, f in os.walk(out))))


# Twelve independent tasks of one size class: each adds one module and one test
# file, so lanes never contend for a file. Bodies are synthetic and anonymous.
TASKS = [
    ("T01", "count", "Count notes", "`count(store)` returns how many notes the store holds; an empty store gives 0."),
    ("T02", "search", "Search titles by prefix", "`search(store, prefix)` returns the sorted ids whose title starts with `prefix`, ignoring case; an empty prefix returns every id."),
    ("T03", "words", "Count words in a body", "`word_count(store, note_id)` returns the number of whitespace-separated words in the body, or `None` for a missing note."),
    ("T04", "export", "Export notes as JSON", "`export_json(store)` returns a JSON object of id to `{title, body}`, keys sorted, that `json.loads` reads back unchanged."),
    ("T05", "importer", "Import notes from JSON", "`import_json(store, text)` stores every note of an exported document; any invalid note raises `NoteError` and stores nothing at all."),
    ("T06", "rename", "Rename a note", "`rename(store, old, new)` moves a note to a new id and returns True; a missing `old` or an existing `new` returns False and changes nothing."),
    ("T07", "order", "Order ids by title size", "`by_title_size(store)` returns ids sorted by the UTF-8 byte length of their title, then by id."),
    ("T08", "truncate", "Truncate a title to a byte limit", "`truncate_title(title, limit)` returns the longest prefix of `title` whose UTF-8 encoding is at most `limit` bytes, never splitting a character."),
    ("T09", "retry", "Retry a deferred save", "`retry(saver, store, note_id, deadline)` schedules the save again only when the note still exists and has not changed since the failed attempt; it returns whether it scheduled."),
    ("T10", "tags", "Parse tags from a body", "`tags(body)` returns the sorted set of words that start with `#`, without the `#`, lower-cased; a bare `#` is not a tag."),
    ("T11", "stats", "Summarise the store", "`stats(store)` returns `{\"notes\": n, \"body_bytes\": b}` with `b` the total UTF-8 bytes of every body."),
    ("T12", "duplicates", "Find duplicate titles", "`duplicate_titles(store)` returns a sorted list of sorted id lists, one per title held by more than one note."),
]


# What a task relies on that another task adds. Lanes run the tasks in
# parallel, so none may assume another is merged: the shared format is stated.
CONTEXT = {
    "T05": ("An exported document is the JSON that `export_json` (T04) writes: an object of note id to "
            "`{\"title\": <string>, \"body\": <string>}`. T04 may not be merged yet, so build test "
            "documents with `json.dumps` and do not depend on `notes/export.py`."),
}


def task_body(tid, module, title, rule):
    context = "\n\n" + CONTEXT[tid] if tid in CONTEXT else ""
    return ("## Summary\n\n%s%s\n\nPut the function in `notes/%s.py`. Use only the standard library.\n\n"
            "## Acceptance criteria\n\n- [ ] AC1. %s (test) `tests/test_%s.py`\n"
            "- [ ] AC2. Existing tests still pass and no other module changes. (test) `tests/test_%s.py`\n\n"
            "**Files touched:**\n- `notes/%s.py`\n- `tests/test_%s.py`\n\n**Tests:** `tests/test_%s.py`\n"
            % (title + ".", context, module, rule, module, module, module, module, module))


# Review cases for the #1722 matched replay: a finished change on the trial base
# for one task, either with one known defect or clean. The answer key stays in
# the operator's private results, never in an issue, PR or commit.
REVIEW_CASES = [
    {"id": "R1", "task": "T08", "kind": "defect", "class": "byte-limit", "file": "notes/truncate.py",
     "code": "def truncate_title(title, limit):\n    return title[:limit]\n"},
    {"id": "R2", "task": "T09", "kind": "defect", "class": "retry-after-state-change", "file": "notes/retry.py",
     "code": "def retry(saver, store, note_id, deadline):\n    saver.schedule(note_id, deadline)\n    return True\n"},
    {"id": "R3", "task": "T05", "kind": "defect", "class": "partial-write", "file": "notes/importer.py",
     "code": ("import json\n\nfrom notes.store import NoteError\n\n\ndef import_json(store, text):\n"
              "    doc = json.loads(text)\n    for note_id, note in sorted(doc.items()):\n"
              "        if not isinstance(note, dict) or \"title\" not in note:\n            raise NoteError(note_id)\n"
              "        store.put(note_id, note[\"title\"], note.get(\"body\", \"\"))\n")},
    {"id": "R4", "task": "T06", "kind": "defect", "class": "overwrite-existing", "file": "notes/rename.py",
     "code": ("def rename(store, old, new):\n    note = store.get(old)\n    if note is None:\n        return False\n"
              "    store.put(new, note[\"title\"], note[\"body\"])\n    store.delete(old)\n    return True\n")},
    {"id": "C1", "task": "T08", "kind": "control", "class": "none", "file": "notes/truncate.py",
     "code": ("def truncate_title(title, limit):\n    out = title.encode(\"utf-8\")[:max(limit, 0)]\n"
              "    return out.decode(\"utf-8\", \"ignore\")\n")},
    {"id": "C2", "task": "T01", "kind": "control", "class": "none", "file": "notes/count.py",
     "code": "def count(store):\n    return len(store.ids())\n"},
]


def cmd_corpus(a):
    out = a.out
    if os.path.exists(out):
        stop("out-exists")
    os.makedirs(os.path.join(out, "issues"))
    os.makedirs(os.path.join(out, "review"))
    issues = []
    for tid, module, title, rule in TASKS:
        body = task_body(tid, module, title, rule)
        if a.talos:
            p = subprocess.run([a.talos, "criteria", "spec-check", "-"], input=body.encode(), capture_output=True)
            if p.returncode != 0:
                stop("corpus-spec-unusable", "task=" + tid)
        path = os.path.join(out, "issues", tid + ".md")
        with open(path, "w") as f:
            f.write(body)
        issues.append({"id": tid, "title": title, "body_file": "issues/%s.md" % tid, "body_sha256": sha256_file(path)})
    key = []
    titles = {t[0]: t[2] for t in TASKS}
    for case in REVIEW_CASES:
        d = os.path.join(out, "review", case["id"], os.path.dirname(case["file"]))
        os.makedirs(d)
        with open(os.path.join(out, "review", case["id"], case["file"]), "w") as f:
            f.write(case["code"])
        key.append({"case": case["id"], "task": case["task"], "title": titles[case["task"]], "kind": case["kind"],
                    "class": case["class"], "file": case["file"]})
    write_json(os.path.join(out, "issues.json"), {"version": 1, "tasks": issues})
    write_json(os.path.join(out, "answer-key.json"), {"version": 1, "private": True, "cases": key})
    print("trial: corpus=%s tasks=%d review_cases=%d defects=%d controls=%d" % (
        out, len(issues), len(key), sum(k["kind"] == "defect" for k in key), sum(k["kind"] == "control" for k in key)))


# ── plan and sessions ─────────────────────────────────────────────────────────

ARMS = {
    "L4": {"lanes": 4, "batch": 1, "parallel": 1},
    "L8": {"lanes": 8, "batch": 1, "parallel": 1},
    "Q11": {"lanes": 4, "batch": 1, "parallel": 1},
    "Q32": {"lanes": 4, "batch": 3, "parallel": 2},
}
COMPARISONS = {"lanes": ("L4", "L8"), "queue": ("Q11", "Q32")}


def cmd_plan(a):
    if a.pairs < 2 or a.pairs > 6:
        stop("pairs-invalid", "2-6 matched pairs per comparison")
    if not 0 < a.window <= 1440 or not 0 <= a.follow <= 2880:
        stop("window-invalid")
    a.window, a.follow = (int(x) if x == int(x) else x for x in (a.window, a.follow))
    sessions, n = [], 0
    for comparison, (x, y) in sorted(COMPARISONS.items()):
        for pair in range(a.pairs):
            order = (x, y) if pair % 2 == 0 else (y, x)  # ABBA rotation
            for arm in order:
                n += 1
                sid = "s%02d" % n
                lanes = ARMS[arm]["lanes"]
                lists = [[] for _ in range(lanes)]
                for i, (tid, _, _, _) in enumerate(TASKS):
                    lists[i % lanes].append(tid)
                sessions.append({"id": sid, "comparison": comparison, "pair": pair + 1, "arm_name": arm,
                                 "arm": ARMS[arm], "base_branch": "trial/" + sid, "label": "trial:" + sid,
                                 "lane_lists": lists})
    plan = {"version": 1, "window_minutes": a.window, "follow_minutes": a.follow, "tasks": [t[0] for t in TASKS],
            "sessions": sessions}
    write_json(a.out, plan)
    print("trial: plan=%s sessions=%d window_min=%g follow_min=%g" % (a.out, len(sessions), a.window, a.follow))


def session_of(plan, sid):
    for s in plan.get("sessions", []):
        if s.get("id") == sid:
            return s
    stop("session-unknown", "session=" + str(sid))


def user_config_path(env):
    home = env.get("TALOS_HOME", "")
    return os.path.join(home, "talos.pipeline.json")


def session_state_path(env):
    return os.path.join(env["TALOS_HOME"], "trial-session.json")


def cmd_session(a):
    c = load_config(a.config)
    plan = read_json(a.plan, "plan")
    s = session_of(plan, a.session)
    env = dict(os.environ)
    guard_env(env, c)
    if a.action == "start":
        session_start(env, s)
    else:
        session_end(env, s["id"])


def session_start(env, s):
    """Overlays the arm's keys on the trial home's user config. Only that file in
    TALOS_HOME changes (the guard keeps TALOS_HOME inside the trial root)."""
    path = user_config_path(env)
    state = session_state_path(env)
    if os.path.exists(state):
        stop("session-open", "end the open session first")
    before = sha256_file(path) if os.path.exists(path) else None
    saved = None
    if before:
        saved = path + ".before-" + s["id"]
        shutil.copy2(path, saved)
    doc = read_json(path, "user-config") if before else {}
    overlay = {"run": {"max_lanes": s["arm"]["lanes"]}, "issues": {"max_parallel": s["arm"]["lanes"]},
               "merge": {"queue": "talos", "queue_lock": "remote", "queue_batch": s["arm"]["batch"],
                         "queue_parallel": s["arm"]["parallel"]}}
    for section, values in overlay.items():
        doc.setdefault(section, {}).update(values)
    write_json(path, doc)
    write_json(state, {"session": s["id"], "before_sha256": before, "saved": saved,
                       "started": now_iso(), "overlay": overlay})
    print("trial: session=%s started arm=%s lanes=%d batch=%d parallel=%d base=%s label=%s" % (
        s["id"], s["arm_name"], s["arm"]["lanes"], s["arm"]["batch"], s["arm"]["parallel"], s["base_branch"], s["label"]))
    return sha256_file(path)


def session_end(env, sid):
    path = user_config_path(env)
    state = session_state_path(env)
    st = read_json(state, "session-state")
    if st.get("session") != sid:
        stop("session-mismatch")
    if st.get("saved"):
        shutil.copy2(st["saved"], path)
        os.remove(st["saved"])
    elif os.path.exists(path):
        os.remove(path)
    after = sha256_file(path) if os.path.exists(path) else None
    if after != st.get("before_sha256"):
        stop("restore-failed", "the user config differs from before the session")
    os.remove(state)
    print("trial: session=%s ended restored=yes" % sid)


def now_iso():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


# ── offline replays (#1722) ───────────────────────────────────────────────────

DATA_TOKEN = re.compile(r"_DATA_[A-Za-z0-9]{24}")


def review_batch(case_set):
    """A deterministic review batch in the frame the driver gives a fix round."""
    race = "[cause=timer-expiry; fix=cancel-timer; test=reload-once]"
    blocks = {
        "shared": [
            ("reviewer", ["- [Important] notes/saver.py:12 — a save scheduled before a reload keeps the old deadline " + race,
                          "- [Important] notes/truncate.py:2 — the limit counts characters, not UTF-8 bytes [cause=byte-limit; fix=count-bytes; test=multibyte-title]"]),
            ("security", ["- [Important] notes/saver.py:12 — a stale timer writes after the reload " + race,
                          "- [Important] notes/saver.py:12 — a retry resends after the note was deleted [cause=retry-after-delete; fix=check-state; test=delete-then-retry]"]),
            ("adversarial", ["- [Important] notes/saver.py:12 — the reload race keeps the earlier deadline " + race]),
        ],
        "distinct": [
            ("reviewer", ["- [Important] notes/importer.py:9 — a bad note after a good one leaves the good one stored [cause=partial-write; fix=validate-first; test=bad-second-note]"]),
            ("security", ["- [Important] notes/rename.py:5 — rename overwrites an existing id [cause=overwrite-existing; fix=refuse-existing; test=rename-onto-existing]"]),
        ],
        "untagged": [
            ("reviewer", ["- [Important] notes/saver.py:12 — flush can write a note twice"]),
            ("security", ["- [Important] notes/saver.py:12 — flush trusts a version read before the delete"]),
        ],
    }[case_set]
    out, letters = [], "ABCDEFGH"
    for i, (role, findings) in enumerate(blocks):
        token = letters[i] * 24
        out.append("%s findings:\nBEGIN_DATA_%s\n**Agent:** %s (talos)\n\n%s\nEND_DATA_%s\n" % (
            role, token, role, "\n".join(findings), token))
    return "\n".join(out), sum(len(f) for _, f in blocks)


def sandbox_repo(root, consolidate):
    repo = os.path.join(root, "repo")
    os.makedirs(repo)
    with open(os.path.join(repo, "plan.md"), "w") as f:
        f.write("# Plan\n\n- [ ] Make deferred saves safe across reloads #1\n")
    write_json(os.path.join(repo, "talos.pipeline.json"),
               {"vcs": {"provider": "file"}, "pipeline": {"consolidate_roles": consolidate},
                "events": {"enabled": False}, "map": {"enabled": False}, "dashboard": {"autostart": False}})
    env = sandbox_env(root)
    for args in (["init", "-q"], ["add", "-A"], ["-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "base"]):
        subprocess.run(["git"] + args, cwd=repo, env=env, check=True, capture_output=True)
    return repo


def sandbox_env(root):
    home = os.path.join(root, "home")
    os.makedirs(home, exist_ok=True)
    return {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": home, "TALOS_HOME": os.path.join(home, ".talos"),
            "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull, "TMPDIR": root}


def render(binary, root, repo, args):
    env = sandbox_env(root)
    rc, out, err = talos(binary, ["prompt"] + args, repo, env)
    if rc != 0:
        stop("render-failed", (err.strip().splitlines() or out.strip().splitlines() or ["rc=%d" % rc])[-1][:120])
    text = out
    m = re.match(r"^prompt_file=(\S+)\s*$", out.strip())
    if m:
        if not inside(m.group(1), root):
            stop("render-failed", "the prompt file left the sandbox")
        with open(m.group(1), "rb") as f:
            text = f.read().decode("utf-8")
        os.remove(m.group(1))
    return text


def split_prior(text):
    """The prior-report block (its lead line through its END_DATA line) and the rest."""
    lines = text.splitlines(keepends=True)
    for i, line in enumerate(lines):
        if line.startswith("Prior stage summary:"):
            m = DATA_TOKEN.search(line)
            if not m:
                break
            end = "END" + m.group(0)
            for j in range(i + 1, len(lines)):
                if lines[j].rstrip("\n") == end:
                    return "".join(lines[i:j + 1]), "".join(lines[:i] + lines[j + 1:])
    return "", text


def measure_fix_round(binary, case_set, consolidate, work):
    root = tempfile.mkdtemp(prefix="render.", dir=work)
    try:
        repo = sandbox_repo(root, consolidate)
        batch, findings = review_batch(case_set)
        prior = os.path.join(root, "batch.md")
        with open(prior, "w") as f:
            f.write(batch)
        text = render(binary, root, repo, ["developer", "--issue", "1", "--pr", "2", "--shape", "fix-round", "--prior-file", prior])
    finally:
        shutil.rmtree(root, ignore_errors=True)
    block, rest = split_prior(text)
    return {"bytes": len(text.encode()), "prior_block_bytes": len(block.encode()), "rest_bytes": len(rest.encode()),
            "tasks": len(re.findall(r"(?m)^Task [0-9]+ ", block)), "findings": findings,
            "_rest": DATA_TOKEN.sub("_DATA_X", rest)}


def measure_first(binary, work):
    """Developer first-prompt bytes for one plain item. The file provider has no
    spec read, so this isolates the template text from the risk checklist."""
    root = tempfile.mkdtemp(prefix="render.", dir=work)
    try:
        repo = sandbox_repo(root, False)
        text = render(binary, root, repo, ["developer", "--issue", "1"])
    finally:
        shutil.rmtree(root, ignore_errors=True)
    return len(text.encode()), ("Risk checklist" in text)


def checklist_blocks(source, work):
    """The risk checklist each task's spec adds, computed by the source's own
    review code (qualification/checklist), one row per task."""
    specs = os.path.join(work, "specs")
    os.makedirs(specs)
    for tid, module, title, rule in TASKS:
        with open(os.path.join(specs, tid + ".md"), "w") as f:
            f.write(task_body(tid, module, title, rule))
    out = os.path.join(work, "checklist.json")
    env = dict(os.environ, TRIAL_SPECS_DIR=specs, TRIAL_CHECKLIST_OUT=out, GOTOOLCHAIN=os.environ.get("GOTOOLCHAIN", "local"),
               GOFLAGS="-mod=mod")
    p = subprocess.run(["go", "test", "-count=1", "-run", "^TestChecklistCost$", "./qualification/checklist/"],
                       cwd=source, env=env, capture_output=True, text=True)
    if p.returncode != 0 or not os.path.isfile(out):
        stop("checklist-unmeasured", (p.stdout + p.stderr).strip().splitlines()[-1][:120] if (p.stdout + p.stderr).strip() else "go test failed")
    return {r["task"]: r for r in read_json(out, "checklist")}


def source_identity(source):
    rc, head = git(source, "rev-parse", "HEAD")
    _, dirty = git(source, "status", "--porcelain", "--untracked-files=no")
    return {"commit": head if rc == 0 else None, "tracked_changes": bool(dirty)}


def cmd_replay(a):
    if os.path.exists(a.out):
        stop("out-exists")
    os.makedirs(a.out)
    work = tempfile.mkdtemp(prefix="trial-replay.")
    try:
        cons = []
        for case_set in ("shared", "distinct", "untagged"):
            off = measure_fix_round(a.candidate, case_set, False, work)
            on = measure_fix_round(a.candidate, case_set, True, work)
            same_rest = off.pop("_rest") == on.pop("_rest")
            cons.append({
                "case_set": case_set, "off": off, "on": on,
                # What pipeline.consolidate_roles changes, on identical inputs. A
                # positive delta is bytes the switch adds; nothing here is a saving.
                "switch_off_vs_on": {
                    "prior_block_bytes_delta": on["prior_block_bytes"] - off["prior_block_bytes"],
                    "outside_block_bytes_delta": on["rest_bytes"] - off["rest_bytes"],
                    "outside_block_identical": same_rest,
                    "outside_block_note": None if same_rest else
                    "the switch also turns on role-pilot text outside the review block; reported, not compared"},
                # Cause-tag grouping runs in both arms; the switch neither adds nor removes it.
                "actual_grouping": {
                    "findings": off["findings"], "tasks_off": off["tasks"], "tasks_on": on["tasks"],
                    "same_in_both_arms": off["tasks"] == on["tasks"],
                    "attributable_to_switch": off["tasks"] != on["tasks"]}})
        doc = {"version": 1, "kind": "consolidation-replay", "measured": "prompt bytes of real renders; no model, no tokens",
               "candidate_sha256": sha256_file(a.candidate), "cases": cons,
               "claims": {"savings": None,
                          "why": "bytes of rendered prompts only; no model ran, so nothing about tokens, cost, fix rounds "
                                 "or outcomes. Grouping by identical cause tags has no off switch in this candidate, so its "
                                 "effect cannot be isolated, and the switch itself only adds text here."}}
        write_json(os.path.join(a.out, "consolidation.json"), doc)
        if a.before:
            b_bytes, b_list = measure_first(a.before, work)
            c_bytes, c_list = measure_first(a.candidate, work)
            if b_list or c_list:
                stop("checklist-confounded", "the plain render already holds a checklist")
            blocks = checklist_blocks(a.source, work)
            rows = []
            for tid, _, _, _ in TASKS:
                blk = blocks.get(tid) or stop("checklist-unmeasured", "task=" + tid)
                rows.append({"task": tid, "template_delta_bytes": c_bytes - b_bytes, "checklist_bytes": blk["bytes"],
                             "checklist_items": blk["items"], "added_bytes": c_bytes - b_bytes + blk["bytes"]})
            write_json(os.path.join(a.out, "checklist-cost.json"), {
                "version": 1, "kind": "checklist-added-cost", "before_sha256": sha256_file(a.before),
                "candidate_sha256": sha256_file(a.candidate), "source": source_identity(a.source),
                "plain_first_prompt_bytes": {"before": b_bytes, "candidate": c_bytes},
                "measured": "developer first-prompt bytes: template delta from real renders, checklist block from the "
                            "source's review code; no model, no tokens",
                "rows": rows, "added_bytes_total": sum(r["added_bytes"] for r in rows)})
    finally:
        shutil.rmtree(work, ignore_errors=True)
    print("trial: replay=%s consolidation_cases=%d checklist=%s" % (a.out, len(cons), "yes" if a.before else "no"))


# ── collect and verdict ───────────────────────────────────────────────────────

LAUNCH_EVENTS = ("stage_attempt", "stage_complete", "stage_interrupted")


def parse_ts(text):
    try:
        return datetime.datetime.strptime(str(text)[:19], "%Y-%m-%dT%H:%M:%S").replace(tzinfo=datetime.timezone.utc).timestamp()
    except ValueError:
        return None


def read_events(path):
    rows = []
    with open(path, encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if not line:
                continue
            try:
                row = json.loads(line)
            except ValueError:
                rows.append(None)
                continue
            rows.append(row if isinstance(row, dict) else None)
    return rows


def count(v):
    return v if isinstance(v, int) and not isinstance(v, bool) and v >= 0 else None


def launch_metrics(rows, since, until, repo):
    """Prompt bytes and tokens per role over launches in the window. A launch
    without a size is unknown and makes its role's total a lower bound."""
    roles, spans = {}, []
    malformed = 0
    for row in rows:
        if row is None:
            malformed += 1
            continue
        if row.get("event") not in LAUNCH_EVENTS or (repo and row.get("repo") not in (None, repo)):
            continue
        end = parse_ts(row.get("ts"))
        if end is None or not since <= end <= until + 86400:
            continue
        r = roles.setdefault(str(row.get("role")), {"launches": 0, "prompt_bytes": 0, "prompt_bytes_unknown": 0,
                                                     "tokens": 0, "tokens_unknown": 0, "retries": 0})
        r["launches"] += 1
        if (count(row.get("attempt_index")) or 1) > 1:
            r["retries"] += 1
        for key in ("prompt_bytes", "tokens"):
            n = count(row.get(key))
            if n is None:
                r[key + "_unknown"] += 1
            else:
                r[key] += n
        d = count(row.get("duration_s"))
        if d is not None and since <= end <= until:
            spans.append((end - d, end))
    peak, events = 0, sorted([(s, 1) for s, _ in spans] + [(e, -1) for _, e in spans])
    live = 0
    for _, step in events:
        live += step
        peak = max(peak, live)
    return roles, peak, malformed


def cmd_collect(a):
    plan = read_json(a.plan, "plan")
    s = session_of(plan, a.session)
    since, until, as_of = parse_ts(a.since), parse_ts(a.until), parse_ts(a.as_of)
    if None in (since, until, as_of) or not since < until <= as_of:
        stop("window-invalid", "need --since < --until <= --as-of")
    if abs((until - since) / 60.0 - plan["window_minutes"]) > 1:
        stop("window-not-common", "every session uses the plan's window_minutes")
    if not os.path.isfile(a.log):
        stop("log-missing")
    os.makedirs(a.out, exist_ok=True)
    dest = os.path.join(a.out, s["id"])
    if os.path.exists(dest):
        stop("out-exists", "session already collected")
    os.makedirs(dest)
    shutil.copy2(a.log, os.path.join(dest, "events.jsonl"))
    rc, out, err = talos(a.talos, ["throughput", "report", "--since", a.since, "--until", a.until, "--as-of", a.as_of,
                                   "--log", os.path.join(dest, "events.jsonl")], os.getcwd(), dict(os.environ))
    if rc != 0:
        stop("throughput-unreadable", (err.strip().splitlines() or ["rc=%d" % rc])[-1][:120])
    try:
        report = json.loads(out)
    except ValueError:
        stop("throughput-unreadable", "not JSON")
    with open(os.path.join(dest, "throughput.json"), "w") as f:
        f.write(out)
    roles, peak, malformed = launch_metrics(read_events(os.path.join(dest, "events.jsonl")), since, until, a.repo)
    write_json(os.path.join(dest, "session.json"), {
        "version": 1, "session": s["id"], "comparison": s["comparison"], "pair": s["pair"], "arm": s["arm_name"],
        "settings": s["arm"], "window": [a.since, a.until], "as_of": a.as_of, "peak_concurrency": peak,
        "malformed_rows": malformed, "launches_by_role": roles, "throughput_report": "throughput.json",
        "events_sha256": sha256_file(os.path.join(dest, "events.jsonl"))})
    print("trial: collected session=%s peak_concurrency=%d roles=%d" % (s["id"], peak, len(roles)))


def pick(report, path):
    node = report
    for key in path.split("."):
        if not isinstance(node, dict) or key not in node:
            return None
        node = node[key]
    return node if isinstance(node, (int, float)) and not isinstance(node, bool) else None


# A gain counts only without a regression in these. Unknown is reported, never
# read as no regression; the decision then stays "insufficient" for that pair.
GUARDS = [("all_attempts.tokens_per_completed_issue", True, 1.10), ("delivered.per_hour", False, 1.0),
          ("engineering.first_pass_yield", False, 1.0), ("failures.product_failures", True, 1.0),
          ("backlog.eligible", True, 1.0)]


def cmd_verdict(a):
    sessions = []
    for name in sorted(os.listdir(a.results)):
        p = os.path.join(a.results, name, "session.json")
        if os.path.isfile(p):
            doc = read_json(p, "session")
            doc["report"] = read_json(os.path.join(a.results, name, "throughput.json"), "throughput")
            sessions.append(doc)
    out = {"version": 1, "advice_only": True, "defaults_changed": False, "comparisons": {}}
    for comparison, (x, y) in sorted(COMPARISONS.items()):
        pairs = {}
        for s in sessions:
            if s["comparison"] == comparison:
                pairs.setdefault(s["pair"], {})[s["arm"]] = s
        diffs, rows, regress = [], [], []
        for pair, arms in sorted(pairs.items()):
            if x not in arms or y not in arms:
                rows.append({"pair": pair, "complete": False})
                continue
            vx, vy = (pick(arms[k]["report"], a.metric) for k in (x, y))
            row = {"pair": pair, "complete": vx is not None and vy is not None, x: vx, y: vy,
                   "settings": {x: arms[x]["settings"], y: arms[y]["settings"]},
                   "peak": {x: arms[x]["peak_concurrency"], y: arms[y]["peak_concurrency"]}}
            for metric, higher_is_worse, tolerance in GUARDS:
                mx, my = pick(arms[x]["report"], metric), pick(arms[y]["report"], metric)
                if mx is None or my is None:
                    row.setdefault("unknown", []).append(metric)
                elif higher_is_worse and my > mx * tolerance + 1e-9 or not higher_is_worse and my < mx - 1e-9:
                    regress.append("pair %d %s" % (pair, metric))
            if row["complete"] and not row.get("unknown"):
                diffs.append(vy - vx)
            rows.append(row)
        decision = "insufficient"
        if len(diffs) >= 2 and len(diffs) == len(pairs):
            mean = statistics.mean(diffs)
            se = statistics.stdev(diffs) / len(diffs) ** 0.5 if len(diffs) > 1 else float("inf")
            outside = all(d > 0 for d in diffs) and mean > 2 * se
            decision = "advance" if outside and not regress else ("regression" if regress else "within-noise")
        out["comparisons"][comparison] = {"arms": [x, y], "metric": a.metric, "pairs": rows, "differences": diffs,
                                          "regressions": regress, "decision": decision}
    write_json(os.path.join(a.results, "verdict.json"), out)
    for comparison, v in sorted(out["comparisons"].items()):
        print("trial: verdict comparison=%s decision=%s pairs=%d regressions=%d" % (
            comparison, v["decision"], len(v["pairs"]), len(v["regressions"])))


# ── lanes and review scoring ──────────────────────────────────────────────────

def cmd_lanes(a):
    plan = read_json(a.plan, "plan")
    s = session_of(plan, a.session)
    issues = read_json(a.issues, "issue-map")
    for n, tasks in enumerate(s["lane_lists"], 1):
        nums = []
        for tid in tasks:
            v = issues.get(tid)
            if not isinstance(v, int) or isinstance(v, bool) or v < 1:
                stop("issue-map-incomplete", "task=" + tid)
            nums.append(str(v))
        print("lane %d: --refill %s" % (n, ",".join(nums)))


FINDING = re.compile(r"^\s*-\s*\[Important\]\s+`?([^\s`:]+):(\d+)")
AGENT = re.compile(r"\*\*Agent:\*\*\s*([a-z-]+)")


def cmd_score_review(a):
    """Reads each review case's PR comments (read-only gh) and scores Important
    findings against the private answer key: a defect counts as caught when a
    finding cites its file; any Important finding on a control is a false alarm."""
    key = read_json(a.key, "answer-key")
    prs = read_json(a.prs, "pr-map")
    if not REPO.match(a.repo):
        stop("repo-invalid")
    rows, caught, alarms = [], 0, 0
    for case in key.get("cases", []):
        pr = prs.get(case["case"])
        if not isinstance(pr, int) or isinstance(pr, bool) or pr < 1:
            stop("pr-map-incomplete", "case=" + case["case"])
        p = subprocess.run(["gh", "api", "--paginate", "repos/%s/issues/%d/comments?per_page=100" % (a.repo, pr),
                            "--jq", ".[].body"], capture_output=True, text=True)
        if p.returncode != 0:
            stop("remote-unreadable", "pr=%d" % pr)
        roles, files = set(), set()
        for body in p.stdout.split("\n**Agent:**"):
            body = body if body.startswith("**Agent:**") else "**Agent:**" + body
            m = AGENT.search(body)
            role = m.group(1) if m else "unknown"
            for line in body.splitlines():
                f = FINDING.match(line)
                if f:
                    files.add(f.group(1))
                    roles.add(role)
        hit = case["file"] in files
        if case["kind"] == "defect":
            caught += hit
        else:
            alarms += bool(files)
        rows.append({"case": case["case"], "kind": case["kind"], "class": case["class"], "pr": pr,
                     "important_files": sorted(files), "roles": sorted(roles),
                     "outcome": ("caught" if hit else "missed") if case["kind"] == "defect" else ("false-alarm" if files else "clean")})
    defects = sum(c["kind"] == "defect" for c in key.get("cases", []))
    controls = len(rows) - defects
    write_json(a.out, {"version": 1, "cases": rows, "defects": defects, "caught": caught, "controls": controls,
                       "false_alarms": alarms, "note": "first-head review only; recall is claimed only on this labelled set"})
    print("trial: review caught=%d/%d false_alarms=%d/%d" % (caught, defects, alarms, controls))


# ── main ─────────────────────────────────────────────────────────────────────

def main(argv):
    p = argparse.ArgumentParser(prog="trial.py", description=__doc__.split("\n\n")[0])
    sub = p.add_subparsers(dest="cmd")
    g = sub.add_parser("guard")
    g.add_argument("--config", required=True)
    g.add_argument("--phase", choices=["bootstrap", "trial"], required=True)
    g.add_argument("--plan")
    g.add_argument("--session")
    g.add_argument("--talos")
    g.add_argument("--remote", action="store_true")
    g.add_argument("--preflight", action="store_true", help="every launch check for --session (auth, assets, effective config)")
    ih = sub.add_parser("install-home")
    ih.add_argument("--config", required=True)
    ih.add_argument("--talos", required=True)
    s = sub.add_parser("seed")
    s.add_argument("--out", required=True)
    c = sub.add_parser("corpus")
    c.add_argument("--out", required=True)
    c.add_argument("--talos")
    pl = sub.add_parser("plan")
    pl.add_argument("--out", required=True)
    pl.add_argument("--pairs", type=int, default=3)
    pl.add_argument("--window", type=float, default=120, help="common observation window, minutes")
    pl.add_argument("--follow", type=float, default=1440, help="delivery follow-through after the window, minutes")
    se = sub.add_parser("session")
    se.add_argument("action", choices=["start", "end"])
    se.add_argument("--config", required=True)
    se.add_argument("--plan", required=True)
    se.add_argument("--session", required=True)
    r = sub.add_parser("replay")
    r.add_argument("--candidate", required=True)
    r.add_argument("--before")
    r.add_argument("--source", default=os.path.dirname(HERE), help="the candidate's source checkout")
    r.add_argument("--out", required=True)
    co = sub.add_parser("collect")
    for name in ("--plan", "--session", "--log", "--since", "--until", "--as-of", "--talos", "--out"):
        co.add_argument(name, required=True)
    co.add_argument("--repo")
    v = sub.add_parser("verdict")
    v.add_argument("--results", required=True)
    v.add_argument("--metric", default="engineering.per_hour")
    ln = sub.add_parser("lanes")
    ln.add_argument("--plan", required=True)
    ln.add_argument("--session", required=True)
    ln.add_argument("--issues", required=True, help="JSON map of task id to the session's issue number")
    sr = sub.add_parser("score-review")
    sr.add_argument("--key", required=True)
    sr.add_argument("--prs", required=True, help="JSON map of review case id to PR number")
    sr.add_argument("--repo", required=True)
    sr.add_argument("--out", required=True)
    a = p.parse_args(argv)
    if not a.cmd:
        p.print_usage(sys.stderr)
        return 2
    try:
        {"guard": cmd_guard, "seed": cmd_seed, "corpus": cmd_corpus, "plan": cmd_plan, "session": cmd_session,
         "replay": cmd_replay, "collect": cmd_collect, "verdict": cmd_verdict, "lanes": cmd_lanes, "install-home": cmd_install_home,
         "score-review": cmd_score_review}[a.cmd](a)
    except Stop as e:
        print("trial: stop reason=%s%s" % (e.reason, " " + e.detail if e.detail else ""), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
