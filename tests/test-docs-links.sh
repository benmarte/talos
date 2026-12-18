#!/usr/bin/env bash
# test-docs-links.sh -- every relative markdown link in the docs, playbooks, role
# profiles and templates resolves: the file exists and, for a #fragment into a
# markdown file, the heading exists. A link labelled with a heading GitHub
# numbered (#slug-1) must not point at a sibling with the same base slug. Also:
# nothing points at the removed docs/user-guide.md. No prose is pinned.
set -u
. "$(dirname "$0")/helpers.sh"

# The checker is held in a variable first: a heredoc with backticks inside $( )
# is a parse trap on bash 3.2.
IFS= read -r -d '' LINK_PY <<'TALOS_PYlnk9Hx3Vt6Bd' || true
import os
import re

FILES = ["README.md", "CHANGELOG.md", "CLAUDE.md"]
for top in ("docs", "skills", "agents", "templates"):
    for d, _, names in os.walk(top):
        FILES += [os.path.join(d, n) for n in names if n.endswith(".md")]

def slug(h):
    h = h.strip().replace("`", "").lower()
    h = re.sub(r"[^a-z0-9 _-]", "", h)
    return h.replace(" ", "-")

def anchors(path):
    """slug -> (base slug, heading text without backticks)"""
    found, fence = {}, False
    for line in open(path, encoding="utf-8"):
        if line.startswith("```"):
            fence = not fence
        m = None if fence else re.match(r"#{1,6}\s+(.*)", line)
        if m:
            # GitHub suffixes a repeated slug -1, -2, ... in document order.
            base = s = slug(m.group(1))
            n = 0
            while s in found:
                n += 1
                s = "%s-%d" % (base, n)
            found[s] = (base, m.group(1).replace("`", "").strip())
    return found

LINK = re.compile(r"(?:\[([^\[\]]*))?\]\(([^)\s]+)\)")
INLINE_CODE = re.compile(r"`[^`]*`")
OPEN, CLOSE = "\ue000", "\ue001"
bad = []
for f in sorted(FILES):
    text, fence = [], False
    for line in open(f, encoding="utf-8"):
        if line.startswith("```"):
            fence = not fence
            continue
        if not fence:
            # A code span keeps its text minus link syntax: a backticked label
            # still reads as a label, a link written inside a span is no link.
            # Its parentheses become placeholders LINK cannot match, and turn
            # back into parentheses in the label before it is compared.
            text.append(INLINE_CODE.sub(
                lambda m: re.sub(r"[`\[\]]", "", m.group(0))
                .replace("(", OPEN).replace(")", CLOSE), line))
    for label, target in LINK.findall("".join(text)):
        if re.match(r"[a-z][a-z0-9+.-]*:", target):
            continue
        path, _, frag = target.partition("#")
        full = os.path.normpath(os.path.join(os.path.dirname(f), path)) if path else f
        if not os.path.exists(full):
            bad.append("%s: %s -> missing file" % (f, target))
        elif frag and full.endswith(".md"):
            heads = anchors(full)
            if frag not in heads:
                bad.append("%s: %s -> no heading #%s in %s" % (f, target, frag, full))
                continue
            # [Same](#same) where "Same" is the heading GitHub numbered #same-1;
            # a fragment whose own heading reads as the label is fine.
            label = label.replace("`", "").replace(OPEN, "(").replace(CLOSE, ")").strip()
            fbase, ftext = heads[frag]
            for s, (b, t) in sorted(heads.items()):
                if ftext != label and s != b and b == fbase and t == label:
                    bad.append("%s: %s -> label names heading #%s in %s"
                               % (f, target, s, full))
print("\n".join(bad))
TALOS_PYlnk9Hx3Vt6Bd

out="$(cd "$TALOS_ROOT" && python3 -I -c "$LINK_PY")"
assert_eq "" "$(printf '%s\n' "$out" | grep -v ' -> label names heading ' || true)" \
  "every relative markdown link resolves"
assert_eq "" "$(printf '%s\n' "$out" | grep ' -> label names heading ' || true)" \
  "AC3 no link labelled with a numbered heading points at its sibling"

# The checker against a fixture: GitHub numbers repeated headings -1, -2, ...
FIX="$(safe_mktemp_dir "${TMPDIR:-/tmp}/talos-links.XXXXXX")" || exit 1
trap 'rm -rf "${FIX:?}"' EXIT
: > "$FIX/CHANGELOG.md"
: > "$FIX/CLAUDE.md"
printf '## Same\n\n### Same\n' > "$FIX/twice.md"
printf '## Same\n\n```\n## Same\n```\n\n## Same\n' > "$FIX/fenced.md"
printf '#### same.*\n\n### Same\n' > "$FIX/keys.md"
refused() {  # $1=target file -> the fragments the checker refuses
  printf '[a](%s#same) [b](%s#same-1) [c](%s#same-2)\n' "$1" "$1" "$1" > "$FIX/README.md"
  (cd "$FIX" && python3 -I -c "$LINK_PY")
}
assert_eq "README.md: twice.md#same-2 -> no heading #same-2 in twice.md" \
  "$(refused twice.md)" "AC1 a repeated heading is linked as #slug-1, and no further"
assert_eq "README.md: fenced.md#same-2 -> no heading #same-2 in fenced.md" \
  "$(refused fenced.md)" "AC2 a heading inside a fence does not count toward the numbering"
printf '[Same](keys.md#same) [Same](keys.md#same-1)\n' > "$FIX/README.md"
assert_eq "README.md: keys.md#same -> label names heading #same-1 in keys.md" \
  "$(cd "$FIX" && python3 -I -c "$LINK_PY")" \
  "AC3 a link labelled with a numbered heading is refused at its sibling slug"
checked() {  # $1=README line -> what the checker prints for it
  printf '%s\n' "$1" > "$FIX/README.md"
  (cd "$FIX" && python3 -I -c "$LINK_PY")
}
# Fixture lines with backticks sit in variables: a backtick inside $( ) is a
# parse trap on bash 3.2.
same_code='[`Same`](keys.md#same)'
span_link='see `[x](nope.md)` here'
same_code_own='[`Same`](keys.md#same-1)'
paren_code='[`f(x)`](p.md#fx)'
span_bracket='x `x]`(nope.md) y'
span_parens='x [x]`(nope.md)` y'
assert_eq "README.md: keys.md#same -> label names heading #same-1 in keys.md" \
  "$(checked "$same_code")" \
  "AC4 a code-formatted label naming a numbered heading is refused at its sibling slug"
assert_eq "" "$(checked "$span_link")" \
  "AC5 a link written inside an inline code span is not checked"
assert_eq "" "$(checked "$same_code_own")" \
  "AC6 a code-formatted label whose own heading reads as the label is not refused"
printf '## f(x)\n\n### fx\n' > "$FIX/p.md"
assert_eq "" "$(checked "$paren_code")" \
  "AC7 a code-formatted label with parentheses naming its own heading is not refused"
printf '## fx\n\n### f(x)\n' > "$FIX/p.md"
assert_eq "README.md: p.md#fx -> label names heading #fx-1 in p.md" \
  "$(checked "$paren_code")" \
  "AC8 a code-formatted label with parentheses naming the numbered sibling is refused"
assert_eq "" "$(checked "$span_bracket")" \
  "AC11 a code span holding a closing bracket forms no link"
assert_eq "" "$(checked "$span_parens")" \
  "AC12 a code span holding the parentheses forms no link"

stale="$(cd "$TALOS_ROOT" && grep -rIl 'user-guide\.md' README.md CLAUDE.md docs/reference.md skills agents templates scripts install.sh tests talos.pipeline.json.example 2>/dev/null | grep -v '^tests/test-docs-links.sh$' || true)"
assert_eq "" "$stale" "nothing references the removed docs/user-guide.md"

finish
