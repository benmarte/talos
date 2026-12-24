"""Driver-owned identity and validation for read-only judgment stages."""
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import subprocess
import sys

HERE = Path(__file__).resolve().parent
LIMIT = 48 * 1024


def digest(data):
    return hashlib.sha256(data).hexdigest()


def command(*args, data=b''):
    return subprocess.run(args, input=data, stdout=subprocess.PIPE, check=True, timeout=60,
                          env=dict(os.environ, GIT_TERMINAL_PROMPT='0')).stdout


def identity(issue, base):
    # Do not store config, profile contents, issue text or the host's environment.
    ref = 'refs/heads/' + base
    command('git', 'check-ref-format', ref)
    remote = command('git', 'ls-remote', '--exit-code', 'origin', ref).decode().split()
    if len(remote) != 2 or remote[1] != ref or not re.fullmatch('[a-f0-9]{40}', remote[0]):
        raise ValueError('base')
    spec = command('bash', HERE / 'pipeline-vcs.sh', 'view-issue', issue, '--spec')
    doc = json.loads(spec)
    if not isinstance(doc, dict) or doc.get('number', int(issue)) != int(issue):
        raise ValueError('spec')
    comments = doc.get('comments') or []
    if not isinstance(comments, list) or any(not isinstance(row, dict) for row in comments):
        raise ValueError('spec')
    source = comments[-1].get('body') if comments else doc.get('body')
    if not isinstance(source, str) or not source.strip():
        raise ValueError('spec')
    key = command(sys.executable, '-I', HERE / 'pipeline-next.py', 'spec-key', data=spec).decode().strip()
    if not re.fullmatch('spec-[0-9a-f]{16}', key):
        raise ValueError('spec')
    config = command('bash', HERE / 'pipeline-config.sh', '--dump')
    policy = digest(config + b'\0' + sys.stdin.buffer.read())
    env = (platform.system(), platform.release(), platform.machine(), os.getenv('TALOS_VERIFY_ENV_ID'))
    print(':'.join((remote[0], key, policy, digest(json.dumps(env).encode()))))


def unique(pairs):
    obj = dict(pairs)
    if len(obj) != len(pairs):
        raise ValueError('duplicate field')
    return obj


def text(value):
    if (not isinstance(value, str) or not value.strip() or not value.isprintable()
            or '<!--' in value or len(value) > 2048):
        raise ValueError('invalid text')
    return value.strip()


def validate(role, allowed, path, output, header):
    with open(path, 'rb') as f:
        raw = f.read(LIMIT + 1)
    if len(raw) > LIMIT:
        raise ValueError('result too large')
    result = json.loads(raw.decode('utf-8'), object_pairs_hook=unique)
    if not isinstance(result, dict) or result.keys() != {'version', 'role', 'dispatch', 'head', 'verdict', 'summary', 'evidence'}:
        raise ValueError('schema')
    if (type(result['version']) is not int or result['version'] != 1 or result['role'] != role
            or result['dispatch'] != os.environ['TALOS_DISPATCH_ID'] or result['head'] != os.environ['TALOS_DISPATCH_SHA']):
        raise ValueError('identity')
    verdict = result['verdict']
    if verdict not in allowed.split() + ['BLOCKED']:
        raise ValueError('verdict')
    summary = text(result['summary'])
    if summary.lower().startswith('ci-pending'):
        raise ValueError('CI belongs to the driver')
    evidence = result['evidence']
    if not isinstance(evidence, list) or not 1 <= len(evidence) <= 128:
        raise ValueError('evidence')
    lines = list(map(text, evidence))
    details = '\n'.join(lines)
    blocker, finding_lines = evidence[0], lines
    if role in ('reviewer', 'security', 'adversarial'):
        sys.path.insert(0, str(HERE))
        sys.dont_write_bytecode = True
        from talos_review import coverage, findings as read_findings, EVIDENCE, FINDING, FORMAT
        # Evidence lines name no finding; QA's evidence is never filtered.
        finding_lines = [line for line in lines if not line.startswith(EVIDENCE)]
        blocker = (finding_lines or lines)[0]
        # The stage's own role profile may not state these lines: say them here.
        if verdict in ('APPROVED', 'CLEAR', 'RESTAMP_PASS') and not coverage(details, result['head']):
            print('talos: approval evidence needs exactly one string:\n' + FORMAT.format(result['head']),
                  file=sys.stderr)
            raise ValueError('missing review coverage')
        if verdict in ('CHANGES', 'FINDINGS'):
            found, unread = read_findings(details.splitlines())
            if unread or not found:
                print('talos: each finding needs one evidence string:\n' + FINDING, file=sys.stderr)
                raise ValueError('unreadable findings')
    body = f'{verdict}: {summary}\n{details}\n'
    if verdict in ('CHANGES', 'FINDINGS'):
        if not header:
            raise ValueError('missing author header')
        body = (f'{header}\n\n**Blocked** — {summary}\n\n{details}\n\nBlocked by: {blocker}\n\n'
                f'<!-- talos:reviewed sha={result["head"]} -->\n')
    # A repeated finding after a new commit means another identical round is
    # unlikely to help. Different specs, policy, environment or roles reset it.
    # Lines that name a head differ every round, so they are no part of it.
    findings = '\n'.join(finding_lines)
    fingerprint = digest((os.environ['TALOS_RESULT_CONTEXT'] + '\n' + verdict + '\n' + findings).encode())
    data = body.encode()
    Path(output).write_bytes(data)
    print(verdict, digest(data), fingerprint)


def main():
    mode, *args = sys.argv[1:]
    if mode == 'identity':
        identity(*args)
    elif mode == 'validate':
        validate(*args)
    else:
        raise ValueError('mode')


if __name__ == '__main__':
    try:
        main()
    except (ValueError, KeyError, TypeError, OSError, RecursionError, subprocess.SubprocessError):
        sys.exit('talos: could not establish result identity or validate judgment')
