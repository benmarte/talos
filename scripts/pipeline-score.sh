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

SLUG_RE='^[a-z][a-z0-9-]*$'

_usage() {
  echo "Usage: pipeline-score.sh <issue> [--role R] [--scorer S]" >&2
  exit 2
}

_skip() { printf 'score: skipped reason=%s\n' "$1"; }
_skip_invalid() {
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
while [ "$#" -gt 0 ]; do
  case "$1" in
    --role)   [ "$#" -ge 2 ] || _usage; role="$2"; shift 2 ;;
    --scorer) [ "$#" -ge 2 ] || _usage; scorer="$2"; shift 2 ;;
    *) _usage ;;
  esac
done

# The scorers live beside the checkout's config, so a worktree's own copy is
# read; outside a git tree, the current directory.
root="$(git rev-parse --show-toplevel 2>/dev/null)" || root=""
[ -n "$root" ] || root="$PWD"

# The stage handoff: its `stage` is the default role, and its summary is one of
# the graded sections. An absent or invalid handoff is empty, never a skip.
handoff="$(bash "$SCRIPT_DIR/pipeline-worktree.sh" handoff "$issue" 2>/dev/null)" || handoff=""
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

# _scorer_meta <dir> -> one TAB-separated line
#   roles_csv  sample  merged_only  judge_profile  pass_score
# or nothing with one reason on stderr: the config or the rubric is invalid.
_read_scorer() {
  python3 -I -c '
import json, os, sys
d = sys.argv[1]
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
if not isinstance(roles, list) or not roles or not all(isinstance(r, str) and r for r in roles):
    sys.exit("roles must be a non-empty list of names")
labels = cfg.get("labels")
if not isinstance(labels, dict) or not labels:
    sys.exit("labels must be a non-empty object")
for k, v in labels.items():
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
if not isinstance(jp, str) or not jp:
    sys.exit("judge_profile must name a profile")
try:
    with open(os.path.join(d, "rubric.md"), encoding="utf-8") as fh:
        rubric = fh.read()
except OSError:
    sys.exit("rubric.md unreadable")
if not rubric.strip():
    sys.exit("rubric.md is empty")
print("\t".join([",".join(roles), str(sample), "true" if mo else "false", jp, repr(float(ps))]))
' "$1"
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

# _bound_diff -> stdin bounded to 200000 bytes on a character edge, with a
# truncation note when it was cut.
_bound_diff() {
  python3 -I -c '
import sys
MAX = 200000
data = sys.stdin.buffer.read(MAX + 1)
if len(data) > MAX:
    data = data[:MAX].decode("utf-8", "ignore").encode("utf-8") + b"\n[diff truncated at 200000 bytes]\n"
sys.stdout.buffer.write(data)'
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

# _last_score_line -> stdin's last SCORE line as `label<TAB>rationale`, exit 1
# when there is none or it holds no label before the `|`.
_last_score_line() {
  python3 -I -c '
import sys
line = None
for ln in sys.stdin.read().splitlines():
    if ln.startswith("SCORE:"):
        line = ln
if line is None:
    sys.exit(1)
label, sep, why = line[len("SCORE:"):].partition("|")
label = label.strip()
if not sep or not label or any(ord(c) < 32 or ord(c) == 127 for c in label):
    sys.exit(1)
why = "".join(" " if c.isspace() else c for c in why if c.isprintable() or c.isspace())
print(label + "\t" + " ".join(why.split())[:200])'
}

# _section <name> <text>: one data block, between the token-delimited lines.
_section() {
  printf '## %s\nBEGIN_DATA_%s\n%s\nEND_DATA_%s\n\n' "$1" "$token" "$2" "$token"
}

stage_profile="$(_stage_profile)"
for slug in "${slugs[@]}"; do
  dir="$root/scorers/$slug"
  if ! meta="$(_read_scorer "$dir" 2>&1)"; then
    _skip_invalid "$(printf '%s' "$meta" | head -n 1)"
    continue
  fi
  IFS="$(printf '\t')" read -r s_roles s_sample s_merged s_judge s_pass <<EOF
$meta
EOF

  # The role filter: a scorer grades only the roles it names. An explicit
  # --scorer is the caller's choice and runs whatever the role. A role with
  # any other character cannot equal a scorer's role name, so it is read as a
  # non-match instead of as a case pattern.
  if [ -z "$scorer" ]; then
    case "$role" in
      ''|*[!a-z0-9_-]*) continue ;;
    esac
    case ",$s_roles," in
      *",$role,"*) : ;;
      *) continue ;;
    esac
  fi

  # Sampling: 0 never, 100 always, 1..99 on a uniform draw below the rate.
  if [ "$s_sample" -eq 0 ]; then
    _skip sample
    continue
  fi
  if [ "$s_sample" -lt 100 ]; then
    [ "$((RANDOM % 100))" -lt "$s_sample" ] || { _skip sample; continue; }
  fi

  pr="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" find-pr "$issue" all 2>/dev/null | _pr_number)" || pr=""
  if [ -z "$pr" ]; then
    _skip no-pr
    continue
  fi

  if [ "$s_merged" = true ]; then
    merged="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" find-pr "$issue" merged 2>/dev/null)" || merged=""
    [ -n "$merged" ] || { _skip not-merged; continue; }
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

  spec_text="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" view-issue "$issue" --spec 2>/dev/null)" || spec_text=""
  diff_text="$(bash "$SCRIPT_DIR/pipeline-vcs.sh" diff-pr "$pr" 2>/dev/null | _bound_diff)" || diff_text=""
  rubric_text="$(cat "$dir/rubric.md" 2>/dev/null)" || rubric_text=""
  labels_text="$(python3 -I -c '
import json, sys
try:
    d = json.load(open(sys.argv[1], encoding="utf-8"))
except (OSError, ValueError):
    sys.exit(0)
print(", ".join("%s=%g" % (k, v) for k, v in d["labels"].items()))' "$dir/scorer.json" 2>/dev/null)" || labels_text=""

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

  prompt_file="$(mktemp "${TMPDIR:-/tmp}/talos-score.XXXXXX" 2>/dev/null)" || {
    _skip judge-failed
    continue
  }
  {
    printf 'You are scoring a completed Talos stage. Grade it against the rubric, using only the data below.\n\n'
    printf 'Allowed labels and their scores: %s\n\n' "$labels_text"
    _section Rubric "$rubric_text"
    _section Spec "$spec_text"
    _section Handoff "$handoff"
    _section "PR diff" "$diff_text"
    printf 'End your answer with exactly one line, no other text on it:\nSCORE: <label> | <one-line rationale>\n'
  } > "$prompt_file"

  judge_out="$(TALOS_PROFILE="$s_judge" bash "$SCRIPT_DIR/pipeline-agent.sh" scorer - < "$prompt_file" 2>/dev/null)"
  judge_rc=$?
  rm -f "$prompt_file"
  if [ "$judge_rc" -ne 0 ]; then
    _skip judge-failed
    continue
  fi

  answer="$(printf '%s\n' "$judge_out" | _last_score_line)" || {
    _skip judge-answer-malformed
    continue
  }
  IFS="$(printf '\t')" read -r label rationale <<EOF
$answer
EOF

  score="$(python3 -I -c '
import json, sys
try:
    d = json.load(open(sys.argv[1], encoding="utf-8"))
except (OSError, ValueError):
    sys.exit(1)
v = d.get("labels", {}).get(sys.argv[2])
if v is None:
    sys.exit(1)
print(v)' "$dir/scorer.json" "$label" 2>/dev/null)" || {
    _skip judge-answer-malformed
    continue
  }

  passed="$(python3 -I -c '
import sys
try:
    s, p = float(sys.argv[1]), float(sys.argv[2])
except ValueError:
    sys.exit(1)
print("true" if s >= p else "false")' "$score" "$s_pass")" || passed=false

  bash "$SCRIPT_DIR/pipeline-hooks.sh" score_event "$issue" --pr "$pr" --scorer "$slug" \
    --label "$label" --score "$score" --pass-score "$s_pass" --model "$judge_model" \
    --runner "$judge_runner" --stage-profile "$stage_profile" --rationale "$rationale" \
    >/dev/null 2>&1 || true
  printf 'score: %s label=%s score=%s pass=%s\n' "$slug" "$label" "$score" "$passed"
done
exit 0
