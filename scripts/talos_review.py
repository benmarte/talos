"""Head-bound evidence and conservative grouping of independent reviews."""
from collections import Counter, defaultdict, deque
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
SITE = r'[^\s|](?:(?! — )[^|])*?:[1-9]\d*(?:-[1-9]\d*)?'  # path (spaces, no ` — `):line or range
# The one finding line: stated to every review stage, and read by `findings`
# alone. The slug suffix is optional: without it the finding is its own task.
FINDING = '- [Important] <path>:<line> — <text> [cause=<slug>; fix=<slug>; test=<slug>]'
SHAPE = re.compile(rf'- \[Important\] ({SITE}) — \S.*?(?: \[cause=({SLUG}); fix=({SLUG}); test=({SLUG})\])?')
# Lines that start so are evidence: they cite files but name no finding.
EVIDENCE = ('Coverage ', 'Policy ', 'Origin ', 'Resolved ')
TWO_SITES = re.compile(r':\d+(?:-\d+)?[,;\s]')  # `a.sh:10, b.sh:20` is not one path
ATTEMPT = re.compile(r'\s*(?:(?:[-*+]|\d+\.)\s+)?\**\[Important\]')  # meant as a finding
UNSURE = {'unknown', 'uncertain', 'none'}  # such a slug groups nothing
REPORTED = ('unresolved', 'duplicate')  # what a stage itself said at a head
RESOLUTION = re.compile(rf'Resolved ({SLUG}) (fixed|rejected) ({SHA}) {SITE} \S.+')
JUDGED = re.compile(rf'(?:^Coverage |talos:reviewed\s+sha=)({SHA})\b', re.M)  # the head a report is about
VERDICT = re.compile(r'\s*(APPROVED|CLEAR|CHANGES|FINDINGS):')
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


def findings(lines):
    """([(site, line, slugs or None)], how many finding lines are not in the shape)."""
    found, unread = [], 0
    for line in lines:
        line = line.rstrip()
        match = SHAPE.fullmatch(line)
        if match and not TWO_SITES.search(match[1]):
            site, *slugs = match.groups()
            found.append((site, line, None if slugs[0] is None or UNSURE & set(slugs) else tuple(slugs)))
        elif ATTEMPT.match(line):
            unread += 1
    return found, unread


def outstanding(reviews, trusted):
    """Carry earlier findings as data, never as coverage for the newest head."""
    pending = {}
    for head, body in reviews:
        lines = body.splitlines()
        found, unread = findings(lines)
        if trusted and re.fullmatch(SHA, head):
            decisions = defaultdict(list)
            for line in lines:
                match = RESOLUTION.fullmatch(line)
                if match:
                    decisions[match[1]].append((match[2], match[3]))
            for cause, answers in decisions.items():
                if len(answers) != 1:
                    continue
                decision, source = answers[0]
                if decision == 'fixed' and source == head:
                    continue
                matches = [key for key, (tag, _) in pending.items()
                           if key[0] == source and tag == cause]
                if len(matches) == 1:
                    del pending[matches[0]]
        for _, line, tags in found:
            pending[head, line] = (tags[0] if tags else None, body)
        if unread:
            for line in lines:
                if ATTEMPT.match(line) and (head, line.rstrip()) not in pending:
                    pending[head, line] = (None, body)
    return pending


def restated(bodies, reviews, trusted):
    """(what a prompt says of the previous reviews, the comments it comes from).

    `bodies` mark the newest reviewed head. Older comments supply findings only:
    their Coverage/Policy lines would make a valid latest receipt ambiguous, or
    mask a missing one. With one trusted newest comment, text it already holds
    is not said again; any doubt about which finding is meant keeps the whole
    line. Every source stays listed, so its original is there on demand."""
    sources, earlier = dict.fromkeys(bodies), {}
    for (head, line), (_, body) in outstanding(reviews, trusted).items():
        if body not in bodies:
            earlier.setdefault(line, []).append(head)
            sources[body] = None

    def wording(site, line):  # a fix moves a finding's line number, not its text
        return site.rsplit(':', 1)[0], line.split(site, 1)[1]

    previous, stated = list(bodies), {}
    if trusted and len(bodies) == 1:
        lines = bodies[0].split('\n')
        previous = ['\n'.join(s for s in lines if not (s.startswith('Blocked by: ') and s[12:] in lines))]
        found, _ = findings(bodies[0].splitlines())
        sites = Counter(site for site, _, _ in found)
        texts = Counter(wording(site, line) for site, line, _ in found)
        stated = {wording(site, line): site for site, line, _ in found
                  if sites[site] == 1 and texts[wording(site, line)] == 1}
    for line, heads in earlier.items():
        found, _ = findings([line])
        now = stated.get(wording(*found[0][:2])) if found else None
        if now:
            line = min(line, f'{found[0][0]}, stated above at {now}', key=len)
        previous.append(f'Earlier finding at {", ".join(heads)}: {line}')
    return previous, sources


def progress(reviews, current, rounds):
    """(policy key, causes the newest round closed) when one role's rounds
    converge on the PR's `current` head, else None. `reviews` is every findings
    comment of the role since the owner last decided, oldest first, as
    (head, body), from trusted authors only: the caller checks that, and that
    the key is still the live one.

    Counting proves nothing: a finding is its three slugs and the files it cites.
    Of the newest `rounds` rounds, each one after the first (always the newest)
    must close at least one with a `Resolved <cause> fixed <head that raised it>`
    line, at a head not reviewed before, and restate every other open one
    unchanged, with none added. A finding that is
    only missing stays open. Anything unreadable, untagged or under another
    policy, in any round, proves nothing."""
    batches, policies = [], set()
    for head, body in reviews:
        lines = body.splitlines()
        policies.add(tuple(line for line in lines if line.startswith('Policy ')))
        if batches and batches[-1][0] == head:
            batches[-1][1].extend(lines)  # a second look at one head
        else:
            batches.append((head, lines))
    heads = [head for head, _ in batches]
    policy = policies.pop() if len(policies) == 1 else ()
    if (len(policy) != 1 or not re.fullmatch('Policy [a-f0-9]{64}', policy[0]) or not all(heads)
            or len(set(heads)) != len(heads) or heads[-1] != current):
        return None
    opened, sites, steps = {}, {}, []
    for head, lines in batches:
        found, unread = findings(lines)
        if unread or not found or any(tags is None for _, _, tags in found):
            return None
        locations = defaultdict(set)
        for site, _, tags in found:
            locations[tags].add(site)
        now = {tags: Counter(site.rsplit(':', 1)[0] for site in group)
               for tags, group in locations.items()}
        answers = defaultdict(set)
        for line in lines:
            if match := RESOLUTION.fullmatch(line):
                if answers[match[1]]:
                    return None  # ambiguous, even when two lines cite the same head
                answers[match[1]].add((match[2], match[3]))
        closed = {}
        for cause, said in answers.items():
            tasks = [tags for tags in sites if tags[0] == cause]
            if len(said) != 1 or len(tasks) != 1 or any(tags[0] == cause for tags in now):
                continue
            (decision, source), = said
            # The commit that raised a finding cannot hold its fix.
            if source == opened[tasks[0]] and (decision == 'rejected' or source != head):
                del opened[tasks[0]], sites[tasks[0]]
                closed[cause] = decision
        # A withdrawn finding is closed, but alone it is no progress on the code.
        steps.append(sorted(closed) if 'fixed' in closed.values() and sites == now else [])
        for tags, files in now.items():
            opened.setdefault(tags, head)
            sites[tags] = sites.get(tags, Counter()) | files
    if not all(steps[-max(rounds - 1, 1):]):
        return None
    return policy[0].split()[1], steps[-1]


def blocking(lines):
    """A stage's final message, or a driver body, that did not pass."""
    for line in lines:
        if match := VERDICT.match(line):
            return match[1] in ('CHANGES', 'FINDINGS')
    return any(line.startswith('**Blocked**') for line in lines)


def same_site(tasks, loose):
    """{site: its 'role cause/fix/test' reports} where one inspection can serve
    several roles' differently tagged findings. Any doubt leaves a site out: an
    untagged finding, two from one role, or a cause also cited at another site,
    with another fix or by a partly tagged finding (`loose`)."""
    at, sites, fixes = defaultdict(list), defaultdict(set), defaultdict(set)
    for key, reports in tasks.items():
        for role, site in reports:
            at[site].append((role, key))
            if isinstance(key, tuple):
                sites[key[0]].add(site)
                fixes[key[0]].add(key[1])
    return {site: [f'{role} {"/".join(key)}' for role, key in reports]
            for site, reports in at.items()
            if len({key for _, key in reports}) > 1
            and len({role for role, _ in reports}) == len(reports)
            and all(isinstance(key, tuple) and len(sites[key[0]]) == len(fixes[key[0]]) == 1
                    and key[0] not in loose for _, key in reports)}


def unlisted(lines, found):
    """Whether a line outside the finding shape may still name a finding. Only
    evidence and a `Blocked by:` that repeats a line of the report do not."""
    known, whole = {line for _, line, _ in found}, {line.rstrip() for line in lines}
    return any('[important]' in line.lower() and line not in known and not line.startswith(EVIDENCE)
               and not (line.startswith('Blocked by: ') and line[12:] in whole) for line in whole)


def brief(data, consolidate=False):
    """The developer's task index above the untouched reports. `consolidate`
    (only a real True) also puts same_site findings in one inspection task."""
    # Only parse outer driver-created frames. Never interpret a role label or
    # delimiter inside a report, or the owner's answer following the batch.
    # `loose`: causes named by findings whose tags are not all known.
    tasks, closed, loose = {}, defaultdict(set), set()
    pos = 0
    while match := BLOCK.match(data, pos):
        role, token = match.groups()
        end = '\nEND_DATA_' + token
        stop = data.find(end, match.end())
        if stop < 0:
            return data
        lines = data[match.end():stop].splitlines()
        found, unread = findings(lines)
        # One unreadable report and the batch goes on whole: an index would hide it.
        if unread or not found or unlisted(lines, found):
            return data
        for site, line, key in found:
            tasks.setdefault(key or len(tasks), []).append((role, site))
            if not key:
                loose.update(re.findall(rf'\bcause=({SLUG})', line))
        answers = defaultdict(list)
        for line in lines:
            if resolved := RESOLUTION.fullmatch(line):
                answers[resolved[1]].append((resolved[2], resolved[3]))
        heads = JUDGED.findall(data[match.end():stop])
        for cause, said in answers.items():
            # The head under review cannot hold a fix of what it raised. None: no clear answer.
            clear = len(said) == 1 and not (said[0][0] == 'fixed' and said[0][1] in heads)
            closed[cause].add(said[0] if clear else None)
        pos = stop + len(end)
        while data[pos:pos+1] == '\n':
            pos += 1
    # A report after text that is no frame (an owner reply) is in no task, so
    # the batch goes on whole. A reply that only quotes a header does too.
    if not tasks or BLOCK.search(data, pos):
        return data
    index, shown = [], set()
    packets = same_site(tasks, loose) if consolidate is True else {}
    for key, reports in tasks.items():
        site = reports[0][1]
        if site in shown:
            continue
        if site in packets:
            shown.add(site)
            title, cited = 'same-site ' + site, packets[site]
        else:
            title = '/'.join(key) if isinstance(key, tuple) else 'independent'
            cited = [' '.join(report) for report in reports]
        index.append(f'Task {len(index) + 1} {title}: ' + ', '.join(cited))
    if packets:
        index.append('A same-site Task is one inspection, not one cause: verify every listed obligation and all its cited'
                     ' expectations. Only causes you confirm identical share one repair; fix and answer the others separately.')
    # What the reviews closed with one clear answer is no task, unless a finding still names it.
    loose.update(key[0] for key in tasks if isinstance(key, tuple))
    done = sorted(f'{cause} {answer[0]}' for cause, said in closed.items() for answer in said
                  if len(said) == 1 and answer and cause not in loose)
    if done:
        index.append('Closed by review, not to be reworked or broken again: ' + ', '.join(done))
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


def when(ts):
    try:
        return datetime.fromisoformat(str(ts)).timestamp()
    except ValueError:
        return float('inf')  # never proven older than a reply


def record(path, repo, issue, pr, role, head, lines, replies, replied=0.0):
    """Advisory observations only. A verdict, tag or missing site proves no fix.
    `replied` is when the developer wrote `replies`."""
    if not repo or role not in ROLES or not re.fullmatch(SHA, head):
        return
    previous, recorded = {}, defaultdict(dict)  # task -> site -> first recorded
    elsewhere, heads = set(), set()
    rows, complete = history(path, repo, issue, pr)
    for row in rows:
        heads.add(row['head'])
        task = row['task']
        # A report is what a stage said at that head. A carried row is not one.
        report = row.get('outcome') in REPORTED
        if row['stage'] != role:
            if report and row['head'] == head:
                elsewhere.add(task)
        elif row.get('outcome') in ('fixed', 'rejected'):
            previous.pop(task, None)
            recorded.pop(task, None)
        elif report or row.get('outcome') == 'unknown':
            # A carried row has no discovery of its own: keep the report's.
            previous[task] = dict(previous.get(task, {}), **row)
            recorded[task].setdefault(str(row.get('site')), when(row.get('ts')))
    base = dict(event='finding_outcome', role='orchestrator', repo=repo, issue=issue, pr=pr,
                head=head, stage=role, ts=datetime.now(timezone.utc).isoformat())
    scope = repo, issue, pr
    marks = {}
    for line in replies:
        mark = re.fullmatch(rf'FINDING ({SITE}) (fixed|wrong|intentional|not-worth-it)(?: (\S+))?:.*', line)
        if mark:
            cause = mark[3] if mark[3] in talos_events.FINDING_CAUSES else None
            marks.setdefault(digest(scope, mark[1]), (mark[2], cause))

    def answered(row):
        """The developer's word and cause answer a finding recorded before they
        were written: a new finding at that site has neither. Neither closes it."""
        for site, first in sorted(recorded.get(row['task'], {}).items()):
            if site in marks and first <= replied:
                reply, cause = marks[site]
                return dict(row, reply=reply, cause=cause or row.get('cause'))
        return row

    def kept(prior):
        return {k: prior[k] for k in ('reply', 'cause') if prior.get(k)}

    resolutions = defaultdict(list)
    origins = defaultdict(list)
    for line in lines:
        match = RESOLUTION.fullmatch(line)
        if match:
            resolutions[digest(scope, match[1])].append((match[2], match[3]))
        match = re.fullmatch(rf'Origin ({SLUG}) (missed-earlier|introduced-by-fix|newly-in-scope) ({SHA}) {SITE} \S.+', line)
        if match and match[3] in heads and match[3] != head:
            origins[digest(scope, match[1])].append(match[2])
    found, unread = findings(lines)
    unreadable = unread or (not found and blocking(lines))
    if unreadable:  # first, so no cap on the rows can drop it
        yield dict(base, task=digest(scope, role, head, 'unreadable'), outcome='unreadable')
    current, reported = set(), {}
    for cited, line, key in found:
        task = digest(scope, key or (role, line))
        site = digest(scope, cited)
        if task in reported:  # another site of the same finding
            yield dict(reported[task], site=site)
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
        reported[task] = answered(row)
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
        yield answered(row)
    if not (found or previous or unreadable):
        yield dict(base, task=digest(scope, role, head, 'reviewed'), outcome='reviewed')


def _supersede(path, role):
    """Drop `role`'s reports from a fix round's summary file: it has a newer
    verdict. Only the outer frames `brief` reads count. Other roles' reports and
    the text after the frames (an owner reply) stay byte for byte, and a frame
    that is cut off leaves the whole file as it is."""
    data = Path(path).read_bytes().decode('utf-8', 'surrogateescape')
    kept, pos = [], 0
    while match := BLOCK.match(data, pos):
        end = f'\nEND_DATA_{match[2]}\n'
        stop = data.find(end, match.end())
        if stop < 0:
            return
        start, pos = pos, stop + len(end)
        while data[pos:pos+1] == '\n':
            pos += 1
        if match[1] != role:
            kept.append(data[start:pos])
    kept.append(data[pos:])
    Path(path).write_bytes(''.join(kept).encode('utf-8', 'surrogateescape'))


if __name__ == '__main__':
    if sys.argv[1:] == ['shape']:
        sys.exit(print(FINDING))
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
            keep = EVIDENCE + ('<!-- talos:approval ',)
            Path(path).write_text('\n'.join(s for s in body.splitlines() if s.startswith(keep)) + '\n',
                                  encoding='utf-8')
    elif mode != 'coverage' or not coverage(body, head):
        sys.exit('talos: the approval body (--body-file -) needs exactly one line:\n' + FORMAT.format(head))
