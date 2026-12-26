"""Scope approvals to a SPEC correction, even when the PR SHA is unchanged."""
import hashlib
import json
import os
import re
import secrets
import sys


REVIEWS = ('reviewer', 'security', 'adversarial')
GENERATION = re.compile(r'spec: generation=([a-f0-9]{32})')
RETAINED = re.compile(r'spec: retained=(reviewer|security|adversarial):([a-f0-9]{64})')
QA_FAIL = re.compile(r'<!-- talos:qa-verdict sha=[a-f0-9]{40} digest=[a-f0-9]{64} -->')
# Either QA verdict as the whole last line; group 1 is set for a PASS. The FAIL
# before #1109 carried no digest.
QA_VERDICT = re.compile(r'<!-- talos:(?:qa-verdict sha=[a-f0-9]{40}(?: digest=[a-f0-9]{64})?'
                        r'|approval sha=[a-f0-9]+ (role=qa)) -->')


def author(comment):
    return (comment.get('author') or {}).get('login')


def fingerprint(comment, body):
    # Normalize provider line endings and ignore the cloud-session footer.
    value = (author(comment) or '') + '\0' + body
    return hashlib.sha256(value.encode()).hexdigest()


class Judgments:
    """A trusted, upserted stamp is the single commit point, not comment order.

    The nonce changes even on A -> B -> A. Only a fresh dispatch can write it.
    A prior review can survive by exact receipt, never by role or SHA alone.
    """
    def __init__(self, comments, trusted, lines):
        self.lines = lines
        self.trusted = trusted
        self.epoch = ''
        self.retained = {}
        self.latest = {}
        self.qa_kinds = set()
        self.qa_run = []
        for c in reversed(comments):
            body = c.get('body') or ''
            if '<!-- talos:spec -->' not in body or not self.trusts(c):
                continue
            rows = lines(body)
            if rows[-1].strip() != '<!-- talos:spec -->':
                continue
            for row in rows:
                if row.startswith('spec: generation='):
                    m = GENERATION.fullmatch(row)
                    if not m or self.epoch:
                        raise ValueError('invalid spec generation')
                    self.epoch = m[1]
                else:
                    m = RETAINED.fullmatch(row)
                    if m:
                        self.retained[m[1]] = m[2]
            break
        if self.epoch:
            self._index(comments)
        else:
            self._index_qa(comments)

    def _index_qa(self, comments):
        """With no generation, thread order decides between QA's verdicts.

        qa_run is the trailing run of trusted verdicts of one kind: a PASS that
        a FAIL follows is spent, and so is a FAIL that a PASS follows.
        """
        kind = None
        for c in comments:
            body = c.get('body') or ''
            if '<!-- talos:' not in body or not self.trusts(c):
                continue
            m = QA_VERDICT.fullmatch(self.lines(body)[-1].strip())
            if not m:
                continue
            if kind != ('pass' if m[1] else 'fail'):
                kind = 'pass' if m[1] else 'fail'
                self.qa_run = []
            self.qa_kinds.add(kind)
            self.qa_run.append(c)

    def failed(self, role):
        """A trusted QA FAIL, and no generation: only a later PASS counts."""
        return role == 'qa' and 'fail' in self.qa_kinds

    @staticmethod
    def finding(body, header):
        before, sep, after = (header or '**Agent:** {role} (talos)').partition('{role}')
        if not sep:
            return None
        first = body.lstrip().split('\n', 1)[0].strip()
        match = re.fullmatch(re.escape(before.strip()) + r'\s*([a-z]+)\s*' +
                             re.escape(after.strip()) + r'(?: — re-stamp)?', first)
        return match[1] if match else None

    def current(self, c):
        """Unlike recovery, QA's block ownership needs the sequence of verdicts."""
        if not self.epoch:
            return True
        return self.judged(self.lines(c.get('body') or ''))

    def judged(self, rows):
        """The judged line sits directly above the marker, for every approval.

        post-verdict once left one blank line between them. Only its own digest
        marker, always a FAIL, is still read that way: it can revoke a PASS, and
        nothing written with the gap can grant one.
        """
        line = 'spec: judged=' + self.epoch
        if rows[-2:-1] == [line]:
            return True
        return rows[-3:-1] == [line, ''] and QA_FAIL.fullmatch(rows[-1].strip()) is not None

    def _index(self, comments):
        # Recovery, including a duplicate post, must not reach back past a
        # new verdict. All these readers pass the original comment objects.
        header = os.getenv('TALOS_COMMENT_HEADER')
        for c in comments:
            if not self.trusts(c):
                continue
            body = c.get('body') or ''
            rows = self.lines(body)
            last = rows[-1].strip()
            m = re.fullmatch(r'<!-- talos:approval sha=[0-9a-f]+ role=([a-z]+) -->', last)
            if m:
                role = m[1]
                if role in self.retained and self.retained[role] == fingerprint(c, '\n'.join(rows)):
                    self.latest[role] = c
                    continue
            elif last.startswith('<!-- talos:qa-verdict '):
                role = 'qa'
            elif last.startswith('<!-- talos:reviewed '):
                self.latest.pop(self.finding(body, header), None)
                continue
            else:
                continue
            if self.judged(rows):
                self.latest[role] = c

    def trusts(self, c):
        return self.trusted is None or author(c) in self.trusted

    def allows(self, c, role):
        if role == 'docs':
            return True
        if self.epoch:
            return self.latest.get(role) is c
        if role != 'qa' or any(c is v for v in self.qa_run):
            return True
        # Outside the run only a verdict nothing trusted ever contradicted
        # keeps the legacy reading (loose markers, any author's duplicate).
        last = self.lines(c.get('body') or '')[-1].strip()
        return ('pass' if last.startswith('<!-- talos:qa-verdict ') else 'fail') not in self.qa_kinds

    def rotate(self, comments, head, header, keys):
        from talos_review import coverage
        retained = {}
        for role, key in zip(REVIEWS, keys):
            if not self.trusted or not re.fullmatch('[a-f0-9]{64}', key):
                continue
            for c in reversed(comments):
                if not self.trusts(c):
                    continue
                rows = self.lines(c.get('body') or '')
                last = rows[-1].strip()
                if last.startswith('<!-- talos:reviewed ') and self.finding(c['body'], header) == role:
                    break  # an older approval cannot overrule a later finding
                if not re.fullmatch(r'<!--\s*talos:approval\s+sha=\S+\s+role=' + role + r'\s*-->', last):
                    continue
                body = '\n'.join(rows)
                if (last == f'<!-- talos:approval sha={head} role={role} -->' and self.allows(c, role)
                        and [s for s in rows if s.startswith('Policy ')] == ['Policy ' + key]
                        and coverage(body, head) and '[Important]' not in body):
                    retained[role] = fingerprint(c, body)
                break
        self.retained = retained
        self.epoch = secrets.token_hex(16)

    def fields(self):
        if self.epoch:
            print('spec: generation=' + self.epoch)
            for role, digest in self.retained.items():
                print(f'spec: retained={role}:{digest}')


def read_gate(lines, enforce, authors):
    comments = json.load(sys.stdin)['comments']
    if not isinstance(comments, list):
        raise ValueError('invalid comment thread')
    return comments, Judgments(comments, set(authors.splitlines()) if enforce == '1' else None, lines)
