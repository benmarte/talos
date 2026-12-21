#!/usr/bin/env python3
"""pipeline-window.py: the one reader of a stage's output files (#1677).

  pipeline-window.py window <file>...     the text the claude classifier and
        _quota_reset_s read: per file, the last 20 lines of its last 64 KB, then
        the strings Claude Code meant to show from each of those lines that is a
        JSON object (or an array of objects) with "type":"result": its `result`
        string and each string of its `errors` array, newlines folded to spaces,
        one per line.
  pipeline-window.py tail <file>          the last 64 KB, as text
  pipeline-window.py last-failed <file>   the value of the last
        `pipeline-agent: last-failed=` line

Every read takes the bytes, decodes them with errors="replace" and splits lines
on "\\n" only (never str.splitlines(), which also splits on U+2028, U+2029 and
U+0085, characters JSON may hold unescaped). No locale and no byte value cuts a
read short, which the BSD tr/sed/grep reads this replaces could (a byte that is
not valid UTF-8 stopped them under a UTF-8 locale). An unreadable file is empty.
"""
import json
import sys

LIMIT = 65536
LINES = 20
MARK = "pipeline-agent: last-failed="


def tail_text(path):
    """The last LIMIT bytes of path, NULs dropped, decoded."""
    try:
        with open(path, "rb") as f:
            f.seek(0, 2)
            f.seek(max(0, f.tell() - LIMIT))
            data = f.read(LIMIT)
    except OSError:
        return None
    return data.replace(b"\0", b"").decode("utf-8", "replace")


def last_lines(text):
    lines = text.split("\n")
    if lines and lines[-1] == "":
        lines.pop()
    return lines[-LINES:]


def result_strings(line):
    try:
        obj = json.loads(line)
    except ValueError:
        return
    for o in obj if isinstance(obj, list) else [obj]:
        if not isinstance(o, dict) or o.get("type") != "result":
            continue
        errs = o.get("errors")
        for v in [o.get("result")] + (errs if isinstance(errs, list) else []):
            if isinstance(v, str):
                yield " ".join(v.split("\n"))


def out(text):
    sys.stdout.buffer.write(text.encode("utf-8", "replace"))


def main(argv):
    mode, files = (argv[1], argv[2:]) if len(argv) > 1 else ("", [])
    if mode == "window":
        for path in files:
            text = tail_text(path)
            if text is None:
                continue
            lines = last_lines(text)
            out("\n".join(lines) + "\n")
            for line in lines:
                if '"result"' in line:
                    for s in result_strings(line):
                        out(s + "\n")
    elif mode == "tail" and len(files) == 1:
        out(tail_text(files[0]) or "")
    elif mode == "last-failed" and len(files) == 1:
        found = ""
        for line in (tail_text(files[0]) or "").split("\n"):
            if line.startswith(MARK):
                found = line[len(MARK):]
        out(found)
    else:
        print("usage: pipeline-window.py window <file>... | tail <file> | last-failed <file>", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
