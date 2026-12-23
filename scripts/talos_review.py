"""Head-bound evidence and conservative grouping of independent reviews."""
from collections import defaultdict, deque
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
FORMAT = ('Coverage {} | behavior=file:line result | callers=file:line result'
          ' | boundary=file:line result | edges=file:line result')
HISTORY_ROWS = 2000  # one PR's finding rows: about a hundred full judgments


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
    """(this PR's rows, complete). Incomplete means unknown, never a first report.

    The whole log is read, so other issues' events cannot push a finding out;
    memory is bounded by the PR's own rows."""
    rows, complete = deque(maxlen=HISTORY_ROWS), True
    try:
        with open(path, 'rb') as stream:
            while line := stream.readline(2**20):
                if b'"finding_outcome"' not in line:
                    continue
                try:
                    row = talos_events.parse_line(line)
                except RecursionError:
                    continue
                if (row and row.get('event') == 'finding_outcome' and row.get('role') == 'orchestrator'
                        and (row.get('repo'), row.get('issue'), row.get('pr')) == (repo, issue, pr)
                        and row.get('stage') in ROLES and re.fullmatch(SHA, str(row.get('head')))
                        and re.fullmatch('[a-f0-9]{64}', str(row.get('task')))):
                    complete = complete and len(rows) < HISTORY_ROWS
                    rows.append(row)
    except FileNotFoundError:
        pass
    except OSError:
        complete = False
    return rows, complete


def record(path, repo, issue, pr, role, head, lines, replies):
    """Advisory observations only. A verdict, tag or missing site proves no fix."""
    if not repo or role not in ROLES or not re.fullmatch(SHA, head):
        return
    previous, sites = {}, defaultdict(set)
    elsewhere, heads = set(), set()
    rows, complete = history(path, repo, issue, pr)
    for row in rows:
        heads.add(row['head'])
        task = row['task']
        if row['stage'] != role:
            if row['head'] == head:
                elsewhere.add(task)
        elif row.get('outcome') in ('fixed', 'rejected'):
            previous.pop(task, None)
            sites.pop(task, None)
        elif row.get('outcome') in ('unknown', 'duplicate', 'unresolved'):
            # A carried row has no discovery of its own: keep the report's.
            previous[task] = dict(previous.get(task, {}), **row)
            sites[task].add(str(row.get('site')))
    base = dict(event='finding_outcome', role='orchestrator', repo=repo, issue=issue, pr=pr,
                head=head, stage=role, ts=datetime.now(timezone.utc).isoformat())
    scope = repo, issue, pr
    marks = {}
    for line in replies:
        mark = re.fullmatch(rf'FINDING ({SITE}) (fixed|wrong|intentional|not-worth-it)(?: (\S+))?:.*', line)
        if mark:
            cause = mark[3] if mark[3] in talos_events.FINDING_CAUSES else None
            marks.setdefault(digest(scope, mark[1]), (mark[2], cause))

    def answered(row, *cited):
        """The developer's word and cause stay with the finding. Neither closes it."""
        for site in cited:
            if site in marks:
                reply, cause = marks[site]
                return dict(row, reply=reply, cause=cause or row.get('cause'))
        return row

    def kept(prior):
        return {k: prior[k] for k in ('reply', 'cause') if prior.get(k)}

    resolutions = defaultdict(list)
    origins = defaultdict(list)
    for line in lines:
        match = re.fullmatch(rf'Resolved ({SLUG}) (fixed|rejected) ({SHA}) {SITE} \S.+', line)
        if match:
            resolutions[digest(scope, match[1])].append((match[2], match[3]))
        match = re.fullmatch(rf'Origin ({SLUG}) (missed-earlier|introduced-by-fix|newly-in-scope) ({SHA}) {SITE} \S.+', line)
        if match and match[3] in heads and match[3] != head:
            origins[digest(scope, match[1])].append(match[2])
    current, reported = set(), {}
    for line in lines:
        match = IMPORTANT.fullmatch(line)
        if not match:
            continue
        key = identity(match[2])
        task = digest(scope, key or (role, line))
        site = digest(scope, match[1])
        if task in reported:  # another site of the same finding
            yield answered(dict(reported[task], site=site), site)
            continue
        root = digest(scope, key[0]) if key else None
        prior = previous.pop(task, {})
        discovery = 'unknown'
        if prior:
            # The same head again is a restart, not a finding that survived a fix.
            discovery = 'repeat' if prior.get('opened') != head else prior.get('discovery', 'unknown')
        elif root and len(origins[root]) == 1:
            discovery = origins[root][0]
        elif complete and not heads - {head}:
            discovery = 'first'
        # Another role already reported it here; a restart keeps its first answer.
        duplicate = (key and task in elsewhere
                     and (prior.get('head'), prior.get('outcome')) != (head, 'unresolved'))
        opened = prior.get('opened')
        row = dict(base, task=task, root=root, site=site, discovery=discovery,
                   outcome='duplicate' if duplicate else 'unresolved',
                   opened=opened if isinstance(opened, str) and re.fullmatch(SHA, opened) else head,
                   **kept(prior))
        reported[task] = answered(row, site, *sorted(sites[task]))
        current.add(root)
        yield reported[task]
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
            # The commit that raised a finding cannot hold its fix. Rejecting a
            # false alarm needs no new commit.
            if source == opened and (decision == 'rejected' or source != head):
                outcome = decision
        row = dict(base, task=task, root=root, opened=opened, site=site, outcome=outcome, **kept(prior))
        yield answered(row, *sorted(sites[task]))
    if not current and not previous:
        yield dict(base, task=digest(scope, role, head, 'reviewed'), outcome='reviewed')


if __name__ == '__main__':
    mode, path, head = sys.argv[1:]
    try:
        body = Path(path).read_text(encoding='utf-8')
    except OSError:
        body = ''  # an approval with no body
    if mode == 'reuse':
        if not reusable(body, head):
            sys.exit(1)
        # Drop boilerplate from clean approvals, never the findings or the
        # original comment (its digest still selects it on demand).
        if body.rstrip().splitlines()[-1].startswith('<!-- talos:approval ') and '[Important]' not in body:
            keep = ('Coverage ', 'Policy ', 'Origin ', 'Resolved ', '<!-- talos:approval ')
            Path(path).write_text('\n'.join(s for s in body.splitlines() if s.startswith(keep)) + '\n',
                                  encoding='utf-8')
    elif mode != 'coverage' or not coverage(body, head):
        sys.exit('talos: the approval body (--body-file -) needs exactly one line:\n' + FORMAT.format(head))
