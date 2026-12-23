"""Head-bound evidence and conservative grouping of independent reviews."""
from collections import defaultdict
from datetime import datetime, timezone
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import sys

if __name__ == '__main__':
    sys.path.insert(0, str(Path(__file__).resolve().parent))
import talos_events

ROLES = ('reviewer', 'security', 'adversarial')
SHA = r'[0-9a-f]{40}'
SLUG = r'[a-z][a-z0-9-]{2,63}'
SITE = r'\S+:[1-9]\d*'
IMPORTANT = re.compile(rf'- \[Important\] ({SITE}) — (.+)')
KEY = re.compile(rf' \[cause=({SLUG}); fix=({SLUG}); test=({SLUG})\]$')
BLOCK = re.compile(r'(reviewer|security|adversarial) findings:\nBEGIN_DATA_([A-Za-z0-9]{24})\n')


def coverage(body, head):
    rows = [line for line in body.splitlines() if line.startswith('Coverage ')]
    if len(rows) != 1 or not re.fullmatch(SHA, head):
        return False
    fields = rows[0].split(' | ')
    return (len(fields) == 5 and fields[0] == 'Coverage ' + head and
            all(re.fullmatch(name + '=' + SITE + r' \S[^|]*', field)
                for name, field in zip(('behavior', 'callers', 'boundary', 'edges'), fields[1:])))


def reusable(body, head):
    key = os.getenv('TALOS_REVIEW_KEY', '')
    return (re.fullmatch('[a-f0-9]{64}', key) and coverage(body, head) and
            [s for s in body.splitlines() if s.startswith('Policy ')] == ['Policy ' + key])


def identity(text):
    match = KEY.search(text)
    if match and text.count('[cause=') == 1 and not set(match.groups()) & {'unknown', 'uncertain', 'none'}:
        return match.groups()


def brief(data):
    # Only parse outer driver-created frames. Never interpret a role label or
    # delimiter inside a report, or the owner's answer following the batch.
    tasks = {}
    pos = 0
    while match := BLOCK.match(data, pos):
        role, token = match.groups()
        end = '\nEND_DATA_' + token
        stop = data.find(end, match.end())
        if stop < 0:
            return data
        for line in data[match.end():stop].splitlines():
            report = IMPORTANT.fullmatch(line)
            if not report:
                continue
            site, text = report.groups()
            key = identity(text) or len(tasks)
            tasks.setdefault(key, []).append(f'{role} {site}')
        pos = stop + len(end)
        while data[pos:pos+1] == '\n':
            pos += 1
    if not tasks:
        return data
    index = []
    for n, (key, sites) in enumerate(tasks.items(), 1):
        title = '/'.join(key) if isinstance(key, tuple) else 'independent'
        index.append(f'Task {n} {title}: ' + ', '.join(sites))
    return '\n'.join(index) + '\nOriginal reports (all repros and expectations apply):\n' + data


def digest(*parts):
    return sha256(json.dumps(parts).encode()).hexdigest()


def history(path, repo, issue, pr):
    # A truncated history is unknown, never a reason to close a finding.
    try:
        with open(path, 'rb') as stream:
            offset = max(0, stream.seek(0, 2) - 2**20)
            stream.seek(offset)
            if offset:
                stream.readline(2**20)
            for line in stream.read(2**20).splitlines():
                try:
                    row = talos_events.parse_line(line)
                except RecursionError:
                    continue
                if (row and row.get('event') == 'finding_outcome' and row.get('role') == 'orchestrator'
                        and (row.get('repo'), row.get('issue'), row.get('pr')) == (repo, issue, pr)
                        and row.get('stage') in ROLES and re.fullmatch(SHA, str(row.get('head')))
                        and re.fullmatch('[a-f0-9]{64}', str(row.get('task')))):
                    yield row
    except OSError:
        return


def record(path, repo, issue, pr, role, head, lines, replies):
    """Advisory observations only. A verdict, tag or missing site proves no fix."""
    if not repo or role not in ROLES or not re.fullmatch(SHA, head):
        return
    previous = {}
    seen = set()
    heads = set()
    for row in history(path, repo, issue, pr):
        heads.add(row['head'])
        task = row['task']
        if row['head'] == head:
            seen.add(task)
        if row['stage'] == role:
            if row.get('outcome') in ('fixed', 'rejected'):
                previous.pop(task, None)
            elif row.get('outcome') in ('unknown', 'duplicate', 'unresolved'):
                previous[task] = row
    base = dict(event='finding_outcome', role='orchestrator', repo=repo, issue=issue, pr=pr,
                head=head, stage=role, ts=datetime.now(timezone.utc).isoformat())
    scope = repo, issue, pr
    marks = defaultdict(list)
    for line in replies:
        mark = re.fullmatch(rf'FINDING ({SITE}) (fixed|wrong|intentional|not-worth-it) (\S+): .+', line)
        if mark and mark[3] in talos_events.FINDING_CAUSES:
            marks[digest(scope, mark[1])].append(mark[3])
    resolutions = defaultdict(list)
    origins = defaultdict(list)
    for line in lines:
        match = re.fullmatch(rf'Resolved ({SLUG}) (fixed|rejected) ({SHA}) {SITE} \S.+', line)
        if match:
            resolutions[digest(scope, match[1])].append((match[2], match[3]))
        match = re.fullmatch(rf'Origin ({SLUG}) (missed-earlier|introduced-by-fix|newly-in-scope) ({SHA}) {SITE} \S.+', line)
        if match and match[3] in heads and match[3] != head:
            origins[digest(scope, match[1])].append(match[2])
    current = set()
    for line in lines:
        match = IMPORTANT.fullmatch(line)
        if not match:
            continue
        key = identity(match[2])
        task = digest(scope, key or (role, line))
        root = digest(scope, key[0]) if key else None
        prior = previous.pop(task, None)
        discovery = 'unknown'
        if prior:
            discovery = 'repeat'
        elif root and len(origins[root]) == 1:
            discovery = origins[root][0]
        elif not heads - {head}:
            discovery = 'first'
        opened = prior.get('opened') if prior else None
        yield dict(base, task=task, root=root, site=digest(scope, match[1]), discovery=discovery,
                   outcome='duplicate' if task in seen and key else 'unresolved',
                   opened=opened if isinstance(opened, str) and re.fullmatch(SHA, opened) else head)
        seen.add(task)
        current.add(root)
        if len(current) >= 20:
            return
    for task, prior in previous.items():
        root, opened, site = prior.get('root'), prior.get('opened'), prior.get('site')
        if not all(re.fullmatch('[a-f0-9]{64}', str(v)) for v in (site, task)) or not re.fullmatch(SHA, str(opened)):
            continue
        if not isinstance(root, str) or not re.fullmatch('[a-f0-9]{64}', root):
            root = None
        outcome = 'unknown'
        if (root and root not in current and len(resolutions[root]) == 1 and
                sum(r.get('root') == root for r in previous.values()) == 1):
            decision, source = resolutions[root][0]
            if source == opened and source != head:
                outcome = decision
        yield dict(base, task=task, root=root, opened=opened, site=site, outcome=outcome,
                   cause=marks[site][0] if len(marks[site]) == 1 else None)
    if not current and not previous:
        yield dict(base, task=digest(scope, role, head, 'reviewed'), outcome='reviewed')


if __name__ == '__main__':
    mode, path, head = sys.argv[1:]
    body = Path(path).read_text(encoding='utf-8')
    if mode == 'reuse':
        if not reusable(body, head):
            sys.exit(1)
        # Drop boilerplate from clean approvals, never the findings or the
        # original comment (its digest still selects it on demand).
        if body.rstrip().splitlines()[-1].startswith('<!-- talos:approval ') and '[Important]' not in body:
            keep = ('Coverage ', 'Policy ', 'Origin ', 'Resolved ', '<!-- talos:approval ')
            Path(path).write_text('\n'.join(s for s in body.splitlines() if s.startswith(keep)) + '\n',
                                  encoding='utf-8')
    elif not coverage(body, head):
        sys.exit(1)
