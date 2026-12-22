#!/usr/bin/env bash
# pipeline-score.sh -- sampled LLM-as-judge scorers (#1352).
#
# A scorer is a directory `scorers/<slug>/` of the repository holding
# `rubric.md` (the rubric text) and `scorer.json`:
#   {"roles": ["developer", "qa"],
#    "labels": {"excellent": 1, "good": 0.75, "weak": 0.25, "bad": 0},
#    "pass_score": 0.7, "sample": 100, "merged_only": false,
#    "judge_profile": "judge"}
# `roles` is the non-empty list of stage roles it grades, `labels` maps each
# label the judge may return to a score in 0..1, `pass_score` is in 0..1 (the
# event records `pass` as `score >= pass_score`), `sample` is an integer
# percentage 0..100, `merged_only` (default false) scores only after a merge,
# and `judge_profile` names an existing `agents.profiles` entry -- the judge
# runs on that profile, independently of the stage's own.
#
# Usage: pipeline-score.sh <issue> [--role R] [--scorer S]
#        pipeline-score.sh <issue> --pr N --role R --scorer S --batch-id 32hex
# The second form grades exactly one merged PR, with a PM spec and a git
# diff. Issue handoffs lack a PR identity, so they are never used here.
#
#   <issue>   the issue whose stage is graded. The PR is the first
#             `pipeline-vcs.sh find-pr <issue> all` result, the spec
#             `pipeline-vcs.sh view-issue <issue> --spec`, the diff
#             `pipeline-vcs.sh diff-pr <pr>` (bounded to 200000 bytes), and the
#             handoff `pipeline-worktree.sh handoff <issue>` when it is valid
#             (absent: an empty section, never a skip).
#   --role    the stage role graded; defaults to the `stage` of the handoff.
#   --scorer  run only this scorer; without it every scorer whose `roles`
#             contains the role runs, in slug order.
#
# The judge is `TALOS_PROFILE=<judge_profile> pipeline-agent.sh scorer -` with
# the rubric, spec, handoff and diff passed as data between
# `BEGIN_DATA_<token>` / `END_DATA_<token>` lines (a random token that cannot
# occur in the text) and told to end with exactly one line
# `SCORE: <label> | <one-line rationale>`. The last such line of its final
# message is read.
#
# Output, one line per scorer:
#   score: <slug> label=<label> score=<score> pass=<true|false>
#   score: skipped reason=scorer-invalid (<detail>)
#   score: skipped reason=no-pr | sample | not-merged | judge-failed | judge-answer-malformed
# A skip records nothing and exits 0: a malformed scorer, judge answer or a
# failed judge never fails the issue. On a scored run it appends exactly one
# `scorer` event through `pipeline-hooks.sh score_event`.
#
# Advisory only: a score never blocks a merge and never changes a gate.
set -u

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"

_usage() {
  echo "Usage: pipeline-score.sh <issue> [--role R] [--scorer S]" >&2
  echo "       pipeline-score.sh <issue> --pr N --role R --scorer S --batch-id 32hex" >&2
  exit 2
}

_skip() { printf 'score: skipped reason=%s\n' "$1"; }
_skip_invalid() {
  if [ -n "$batch_id" ]; then _skip scorer-invalid; return; fi
  # The detail may quote config text: control characters never reach the terminal.
  printf 'score: skipped reason=scorer-invalid (%s)\n' \
    "$(printf '%s' "${1:-}" | LC_ALL=C tr '\000-\037\177' '?')"
}

issue=""
[ "$#" -gt 0 ] || _usage
issue="$1"
shift
case "$issue" in ''|*[!0-9]*) _usage ;; esac
role=""
scorer=""
pr=""
batch_id=""
while [ "$#" -gt 0 ]; do
  [ "$#" -ge 2 ] && [ -n "$2" ] || _usage
  case "$1" in
    --role)     [ -z "$role" ] || _usage; role="$2" ;;
    --scorer)   [ -z "$scorer" ] || _usage; scorer="$2" ;;
    --pr)       [ -z "$pr" ] || _usage; pr="$2" ;;
    --batch-id) [ -z "$batch_id" ] || _usage; batch_id="$2" ;;
    *) _usage ;;
  esac
  shift 2
done
if [ -n "$pr$batch_id" ]; then
  [[ "$issue" =~ ^[1-9][0-9]*$ && "$pr" =~ ^[1-9][0-9]*$ &&
     "$role" =~ ^[a-z][a-z0-9_-]*$ && "$batch_id" =~ ^[a-fA-F0-9]{32}$ ]] &&
    [ -n "$scorer" ] || _usage
  # A scheduled judge is not a continuation of the invoking pipeline stage.
  unset TALOS_ISSUE TALOS_ISSUE_NUMBER TALOS_PR TALOS_ROLE TALOS_ROLE_PROFILE TALOS_SHAPE \
    TALOS_RUN_STARTED TALOS_RUN_PID TALOS_RUN_SAVES PIPELINE_RUN_ID TALOS_DISPATCH_ID \
    TALOS_DISPATCH_SHA TALOS_RESULT_CONTEXT TALOS_WRITE_LOG
  export TALOS_RESULT_READONLY=1
  set -o pipefail
fi

# The scorers live beside the checkout's config, so a worktree's own copy is
# read; outside a git tree, the current directory.
root="$(git rev-parse --show-toplevel 2>/dev/null)" || root=""
[ -n "$root" ] || root="$PWD"

# The stage handoff: its `stage` is the default role, and its summary is one of
# the graded sections. An absent or invalid handoff is empty, never a skip.
handoff=""
if [ -z "$batch_id" ]; then
  handoff="$(bash "$SCRIPT_DIR/pipeline-worktree.sh" handoff "$issue" 2>/dev/null)" || handoff=""
fi
if [ -z "$role" ] && [ -n "$handoff" ]; then
  role="$(printf '%s' "$handoff" | python3 -I -c '
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(0)
print(d.get("stage") or "")')"
fi

slugs=()
if [ -n "$scorer" ]; then
  case "$scorer" in
    [!a-z]*|*[!a-z0-9-]*) _skip_invalid "bad slug"; exit 0 ;;
  esac
  slugs=("$scorer")
else
  for _d in "$root"/scorers/*/; do
    [ -d "$_d" ] || continue
    _s="$(basename "$_d")"
    case "$_s" in [!a-z]*|*[!a-z0-9-]*) continue ;; esac
    slugs+=("$_s")
  done
fi

if [ "${#slugs[@]}" -eq 0 ]; then
  exit 0
fi
if [ -z "$role" ] && [ -z "$scorer" ]; then
  _skip "no-role"
  exit 0
fi

# Snapshot the rubric and label map once; never re-read them after the judge.
# First line: roles_csv  sample  merged_only  judge_profile  pass_score  labels
# (TAB-separated). The remaining lines are the rubric.
# or nothing with one reason on stderr: the config or the rubric is invalid.
_read_scorer() {
  python3 -I -c '
import json, os, re, sys
d, scheduled = sys.argv[1:]
if scheduled:
    if os.path.islink(os.path.dirname(d)) or os.path.islink(d):
        sys.exit("linked scorer directory")
    for name in ("scorer.json", "rubric.md"):
        path = os.path.join(d, name)
        if os.path.islink(path) or not os.path.isfile(path):
            sys.exit("not a regular scorer file")
try:
    with open(os.path.join(d, "scorer.json"), encoding="utf-8") as fh:
        cfg = json.load(fh)
except OSError:
    sys.exit("scorer.json unreadable")
except ValueError:
    sys.exit("scorer.json is not JSON")
if not isinstance(cfg, dict):
    sys.exit("scorer.json is not an object")
roles = cfg.get("roles")
if not isinstance(roles, list) or not roles or not all(isinstance(r, str) and re.fullmatch(r"[a-z][a-z0-9_-]*", r) for r in roles):
    sys.exit("roles must be a non-empty list of names")
labels = cfg.get("labels")
if not isinstance(labels, dict) or not labels:
    sys.exit("labels must be a non-empty object")
for k, v in labels.items():
    if scheduled and not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.+-]*", k):
        sys.exit("invalid label")
    if not isinstance(k, str) or not k or isinstance(v, bool) or not isinstance(v, (int, float)) or not 0 <= v <= 1:
        sys.exit("every label needs a score in 0..1")
ps = cfg.get("pass_score")
if isinstance(ps, bool) or not isinstance(ps, (int, float)) or not 0 <= ps <= 1:
    sys.exit("pass_score must be in 0..1")
sample = cfg.get("sample")
if isinstance(sample, bool) or not isinstance(sample, int) or not 0 <= sample <= 100:
    sys.exit("sample must be an integer 0..100")
mo = cfg.get("merged_only", False)
if not isinstance(mo, bool):
    sys.exit("merged_only must be a boolean")
jp = cfg.get("judge_profile")
if not isinstance(jp, str) or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_-]{0,31}", jp):
    sys.exit("judge_profile must name a profile")
try:
    with open(os.path.join(d, "rubric.md"), encoding="utf-8") as fh:
        rubric = fh.read()
except OSError:
    sys.exit("rubric.md unreadable")
if not rubric.strip() or "\0" in rubric:
    sys.exit("rubric.md is empty")
print("\t".join([",".join(roles), str(sample), "true" if mo else "false", jp, repr(float(ps)), json.dumps(labels)]))
print(rubric)
' "$1" "$batch_id"
}

# _pr_number <find-pr output> -> the first result's number, nothing when none.
_pr_number() {
  python3 -I -c '
import json, sys
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    try:
        n = json.loads(line).get("number")
    except ValueError:
        continue
    if isinstance(n, int):
        print(n)
    break'
}

# find-pr emits one normalized object per association. Consume the entire
# response: a failed provider or malformed stream cannot prove a merge.
_merged_pr() {
  python3 -I -c '
import json, sys
found = False
for line in sys.stdin:
    row = json.loads(line)
    if not isinstance(row, dict) or row.get("state") != "MERGED" or type(row.get("number")) is not int or row["number"] < 1:
        sys.exit(1)
    found |= str(row["number"]) == sys.argv[1]
sys.exit(0 if found else 1)' "$pr" 2>/dev/null
}

# view-issue --spec performs author and header selection. An issue body
# without a PM comment, or a bare spec marker, is not a stage contract.
_scheduled_spec() {
  python3 -I -c '
import json, sys
doc = json.load(sys.stdin)
comments = doc.get("comments")
if not isinstance(comments, list) or len(comments) != 1:
    sys.exit(1)
body = comments[0]["body"]
lines = [s.strip() for s in body.splitlines() if s.strip()]
if "\0" in body or not any(s.startswith("**PM spec:**") for s in lines[:2]) or not body.partition("**PM spec:**")[2].strip():
    sys.exit(1)
print(body)' 2>/dev/null
}

# _bound_diff -> stdin bounded to 200000 bytes on a character edge, with a
# truncation note when it was cut.
_bound_diff() {
  python3 -I -c '
import codecs, sys
MAX = 200000
data = sys.stdin.buffer.read(MAX + 1)
if sys.argv[1]:
    if b"\0" in data or not data.startswith(b"diff --git "):
        sys.exit(1)
    codecs.getincrementaldecoder("utf-8")().decode(data[:MAX], final=len(data) <= MAX)
if len(data) > MAX:
    data = data[:MAX].decode("utf-8", "ignore").encode("utf-8") + b"\n[diff truncated at 200000 bytes]\n"
sys.stdout.buffer.write(data)' "$batch_id"
}

# _stage_profile -> the active profile from the loader, "none" when there is
# one no profile. `--show sources.profile` carries only table keys (the sources
# pairs are a --dump feature), so the loader dump is read: key NUL value NUL.
_stage_profile() {
  local _p
  _p="$(bash "$SCRIPT_DIR/pipeline-config.sh" --dump 2>/dev/null | tr '\0' '\n' \
    | awk 'p { print; exit } $0 == "sources.profile" { p = 1 }')"
  [ -n "$_p" ] || _p="none"
  printf '%s' "$_p"
}

# Look up the answer against the same label map that went into the prompt.
_last_score_line() {
  python3 -I -c '
import json, sys
labels = json.loads(sys.stdin.readline())
lines = sys.stdin.read().rstrip().splitlines()
scores = [line for line in lines if line.startswith("SCORE:")]
if not scores or (sys.argv[2] and (len(scores) != 1 or scores[0] != lines[-1])):
    sys.exit(1)
label, sep, why = scores[-1][len("SCORE:"):].partition("|")
label = label.strip()
if not sep or label not in labels or any(ord(c) < 32 or ord(c) == 127 for c in label):
    sys.exit(1)
why = "".join(" " if c.isspace() else c for c in why if c.isprintable() or c.isspace())
if sys.argv[2] and not why.strip():
    sys.exit(1)
score = labels[label]
print(label, score, "true" if score >= float(sys.argv[1]) else "false", " ".join(why.split())[:200], sep="\t")' "$s_pass" "$batch_id"
}

# _section <name> <text>: one data block, between the token-delimited lines.
_section() {
  printf '## %s\nBEGIN_DATA_%s\n%s\nEND_DATA_%s\n\n' "$1" "$token" "$2" "$token"
}

stage_profile=unknown
[ -n "$batch_id" ] || stage_profile="$(_stage_profile)"
scratch="$(mktemp -d "${TMPDIR:-/tmp}/talos-score.XXXXXX" 2>/dev/null)" || { _skip judge-failed; exit 0; }
trap 'rm -rf "$scratch"' EXIT
for slug in "${slugs[@]}"; do
  dir="$root/scorers/$slug"
  if ! meta="$(_read_scorer "$dir" 2>&1)"; then
    _skip_invalid "$(printf '%s' "$meta" | head -n 1)"
    continue
  fi
  IFS=$'\t' read -r s_roles s_sample s_merged s_judge s_pass labels_text <<< "${meta%%$'\n'*}"
  rubric_text="${meta#*$'\n'}"

  # An explicit slug selects a rubric; it cannot override its role list.
  if [ -n "$role" ] && { ! [[ "$role" =~ ^[a-z][a-z0-9_-]*$ ]] || [[ ",$s_roles," != *",$role,"* ]]; }; then
    [ -z "$scorer" ] || _skip role-mismatch
    continue
  fi

  # Sampling: 0 never, 100 always, 1..99 on a uniform draw below the rate.
  if [ "$s_sample" -eq 0 ]; then
    _skip sample
    continue
  fi
  if [ "$s_sample" -lt 100 ]; then
    [ "$((RANDOM % 100))" -lt "$s_sample" ] || { _skip sample; continue; }
  fi

  if [ -n "$batch_id" ]; then
    bash "$SCRIPT_DIR/pipeline-vcs.sh" find-pr "$issue" merged 2>/dev/null | _merged_pr ||
      { _skip not-merged; continue; }
    spec_text="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" view-issue "$issue" --spec 2>/dev/null | _scheduled_spec)" ||
      { _skip no-spec; continue; }
    # Check the complete patch before cutting it for the prompt. --numstat
    # parses without applying; a failed fetch with partial stdout is a skip.
    if ! bash "$SCRIPT_DIR/pipeline-vcs.sh" diff-pr "$pr" --git >"$scratch/diff" 2>/dev/null ||
       ! git apply --numstat <"$scratch/diff" >/dev/null 2>&1 ||
       ! diff_text="$(_bound_diff <"$scratch/diff" 2>/dev/null)"; then
      _skip no-diff
      continue
    fi
  else
    pr="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" find-pr "$issue" all 2>/dev/null | _pr_number)" || pr=""
    [ -n "$pr" ] || { _skip no-pr; continue; }
    if [ "$s_merged" = true ]; then
      merged="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" find-pr "$issue" merged 2>/dev/null)" || merged=""
      [ -n "$merged" ] || { _skip not-merged; continue; }
    fi
    spec_text="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" view-issue "$issue" --spec 2>/dev/null)" || spec_text=""
    diff_text="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" diff-pr "$pr" 2>/dev/null | _bound_diff)" || diff_text=""
  fi

  # The judge's own profile, resolved independently of the stage's: its model
  # and runner go into the event.
  resolved="$(TALOS_PROFILE="$s_judge" bash "$SCRIPT_DIR/pipeline-agent.sh" --resolve scorer 2>/dev/null)" || resolved=""
  if [ -z "$resolved" ]; then
    _skip_invalid "judge profile '$s_judge'"
    continue
  fi
  judge_model="$(printf '%s' "$resolved" | sed -n 's/.* model=\([^ ]*\).*/\1/p')"
  judge_runner="$(printf '%s' "$resolved" | sed -n 's/^runner=\([^ ]*\).*/\1/p')"

  # A token that cannot occur in the graded text, so no data line can end a
  # section early.
  token="$(od -An -N8 -tx1 /dev/urandom 2>/dev/null | tr -d ' \n')"
  [ -n "$token" ] || token="talos$$"
  all_text="$rubric_text$spec_text$handoff$diff_text"
  while :; do
    case "$all_text" in
      *"$token"*) token="${token}x" ;;
      *) break ;;
    esac
  done

  if ! {
    printf 'You are scoring a completed Talos stage. Grade it against the rubric, using only the data below.\n\n' &&
    { [ -z "$batch_id" ] || printf 'Stage: %s, issue #%s, merged PR #%s. No PR-bound handoff is available.\n\n' "$role" "$issue" "$pr"; } &&
    printf 'Allowed labels and their scores: %s\n\n' "$labels_text" &&
    _section Rubric "$rubric_text" &&
    _section Spec "$spec_text" &&
    _section Handoff "$handoff" &&
    _section "PR diff" "$diff_text" &&
    printf 'End your answer with exactly one line, no other text on it:\nSCORE: <label> | <one-line rationale>\n'
  } > "$scratch/prompt"; then
    _skip judge-failed
    continue
  fi
  event_args=(score_event "$issue" --pr "$pr" --scorer "$slug")
  judge_err=/dev/null
  if [ -n "$batch_id" ]; then
    event_args+=(--stage "$role" --quality-batch "$batch_id" --judge-usage)
    judge_err="$scratch/judge.err"
  fi
  judge_out="$(TALOS_PROFILE="$s_judge" TALOS_QUALITY_BATCH="$batch_id" \
    bash "$SCRIPT_DIR/pipeline-agent.sh" scorer - < "$scratch/prompt" 2>"$judge_err")" ||
    { _skip judge-failed; continue; }
  answer="$(printf '%s\n%s\n' "$labels_text" "$judge_out" | _last_score_line 2>/dev/null)" || {
    _skip judge-answer-malformed
    continue
  }
  IFS=$'\t' read -r label score passed rationale <<< "$answer"
  bash "$SCRIPT_DIR/pipeline-hooks.sh" "${event_args[@]}" \
    --label "$label" --score "$score" --pass-score "$s_pass" --model "$judge_model" \
    --runner "$judge_runner" --stage-profile "$stage_profile" --rationale "$rationale" \
    < "$judge_err" >/dev/null 2>&1 || { _skip judge-failed; continue; }
  printf 'score: %s label=%s score=%s pass=%s\n' "$slug" "$label" "$score" "$passed"
done
exit 0
