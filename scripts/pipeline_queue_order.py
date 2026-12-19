
# pipeline_queue_order.py -- the one copy of the "written last" rule (#1514,
# #1553, #1566) that picks a PR's trusted talos:queue marker. Two readers run it
# and must agree on which marker is newest: pipeline-vcs.sh's
# _vcs_queue_ejected_at and talos.sh's _TALOS_QUEUE_PY. Both run `python3 -I -c`,
# so this file is never imported: each reads it as text and puts it in its
# program string, and refuses to answer when it cannot be read (#1574). Keep it
# starting and ending on a newline, and keep its names (re, datetime, STAMP,
# written, newest) clear of the code it is pasted between.
import re
from datetime import datetime
STAMP = re.compile(r"([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?:\.([0-9]+))?(Z|[+-][0-9]{2}:?[0-9]{2})?\Z")
def written(c):
    for k in ("updatedAt", "updated_at", "createdAt"):
        v = c.get(k)
        if isinstance(v, str) and v:
            m = STAMP.match(v.strip())
            if not m:
                return None
            z = (m.group(3) or "Z").replace("Z", "+0000").replace(":", "")
            try:
                t = datetime.strptime(m.group(1) + z, "%Y-%m-%dT%H:%M:%S%z")
            except ValueError:
                return None
            return int(t.timestamp()) * 10**6 + int(((m.group(2) or "") + "000000")[:6])
    return None
# newest(marks): marks is a list of (written(c), payload) pairs in read-comments
# order; the payload of the one written last, a tie going to the later one in
# read order. When any time is missing or unparseable, the last in read order
# (a total order). None for an empty list.
def newest(marks):
    if not marks:
        return None
    if any(at is None for at, _ in marks):
        return marks[-1][1]
    return max(enumerate(marks), key=lambda im: (im[1][0], im[0]))[1][1]
