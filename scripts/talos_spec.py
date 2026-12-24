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
        rows = self.lines(c.get('body') or '')
        return len(rows) >= 2 and rows[-2] == 'spec: judged=' + self.epoch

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
            if len(rows) >= 2 and rows[-2] == 'spec: judged=' + self.epoch:
                self.latest[role] = c

    def trusts(self, c):
        return self.trusted is None or author(c) in self.trusted

    def allows(self, c, role):
        if role == 'docs' or not self.epoch:
            return True
        return self.latest.get(role) is c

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
