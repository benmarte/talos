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
    details = '\n'.join(map(text, evidence))
    body = f'{verdict}: {summary}\n{details}\n'
    if verdict in ('CHANGES', 'FINDINGS'):
        if not header:
            raise ValueError('missing author header')
        # The optional recovery directive describes the review, not a
        # defect. It cannot replace a finding or reset a repeated failure.
        findings = [row for row in details.split('\n') if row != 'Fix: code']
        if not findings:
            raise ValueError('missing finding')
        body = (f'{header}\n\n**Blocked** — {summary}\n\n{details}\n\nBlocked by: {findings[0]}\n\n'
                f'<!-- talos:reviewed sha={result["head"]} -->\n')
        details = '\n'.join(findings)
    # A repeated finding after a new commit means another identical round is
    # unlikely to help. Different specs, policy, environment or roles reset it.
    fingerprint = digest((os.environ['TALOS_RESULT_CONTEXT'] + '\n' + verdict + '\n' + details).encode())
    data = body.encode()
    Path(output).write_bytes(data)
    print(verdict, digest(data), fingerprint)


def captures():
    folder = Path('.talos/qa-shots')
    if folder.resolve() != Path.cwd() / folder:
        raise ValueError('unsafe screenshot directory')
    return {p.name for p in folder.glob('*.png')}


def built(snapshot, issue, pr, output):
    """Only publish new browser captures for this UI judgment, never checkout files."""
    vcs = ('bash', HERE / 'pipeline-vcs.sh')
    doc = json.loads(command(*vcs, 'view-issue', issue, '--spec', '--brief'))
    spec = (doc.get('comments') or [doc])[-1]['body']
    if not re.search(r'^## Design\s+kind: ui\s*$', spec, re.M):
        return
    images = []
    widths = set()
    for name in sorted(captures().difference(json.loads(Path(snapshot).read_text()))):
        path = Path('.talos/qa-shots') / name
        if not re.fullmatch(r'[a-zA-Z0-9_.-]+\.png', name) or path.is_symlink() or not path.is_file():
            continue
        with path.open('rb') as f:
            header = f.read(24)
        width = int.from_bytes(header[16:20], 'big')
        if header[:16] == b'\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR' and width in (390, 1280):
            widths.add(width)
            images.append(path)
    if len(widths) != 2 or command(*vcs, 'pr-head', pr).decode().strip() != os.environ['TALOS_DISPATCH_SHA']:
        raise ValueError('missing or stale captures')
    command(*vcs, 'attach-design', issue, '--built', '--pr', pr, *images)
    url = doc.get('design_url')
    if isinstance(url, str) and re.fullmatch(r'https://[^\s<>]+', url):
        with open(output, 'a') as f:
            f.write(f'\nBuilt comparison: {url}\n')


def main():
    mode, *args = sys.argv[1:]
    if mode == 'identity':
        identity(*args)
    elif mode == 'captures':
        Path(args[0]).write_text(json.dumps(sorted(captures())))
    elif mode == 'built':
        built(*args)
    elif mode == 'validate':
        validate(*args)
    else:
        raise ValueError('mode')


if __name__ == '__main__':
    try:
        main()
    except (ValueError, KeyError, TypeError, OSError, RecursionError, subprocess.SubprocessError):
        sys.exit('talos: could not establish result identity or validate judgment')
