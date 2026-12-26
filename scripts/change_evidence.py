"""Fetch and render bounded prompt evidence. Only the raw patch is cacheable.

Only admit the provider's exact bytes, witnessed against the pinned local Git
objects. A PR-number read between two equal head observations is not a proof:
the branch could have moved and moved back. The spec, fences, docs selection,
size verdict and all judgments remain live for each render.
"""
from contextlib import contextmanager, suppress
import fcntl
import hashlib
import hmac
import json
import os
from pathlib import Path
import re
import secrets
import stat
import string
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlsplit


VCS = Path(__file__).resolve().with_name('pipeline-vcs.sh')
MAX_BYTES = 1024 * 1024
MISS_WAIT_S = 10
CONTEXT = re.compile(r'([0-9a-f]{40}):spec-[0-9a-f]{16}:[0-9a-f]{64}:[0-9a-f]{64}')


def prompt_cap():
    raw = os.getenv('TALOS_PROMPT_CHANGE_MAX_BYTES', '')
    return (int(raw) if re.fullmatch('[0-9]+', raw) else 0) or 60000


def read_manifest(paths):
    with open(paths, 'rb') as f:
        size = os.fstat(f.fileno()).st_size
        if size > MAX_BYTES:
            return None
        data = f.read(size + 1)
        return data if len(data) == size else None


def header_path(line):
    if line.startswith(b'diff --git a/'):
        rest = line[len(b'diff --git '):]
        half = (len(rest) - 1) // 2
        if rest[half:half + 3] == b' b/' and rest[2:half] == rest[half + 3:]:
            return rest[2:half]
    elif line.startswith(b'+++ b/'):
        return line[6:].rstrip(b'\t')
    elif line.startswith((b'rename to ', b'copy to ')):
        return line.split(b' to ', 1)[1]
    return None


def docs_diff(patch, paths, cap):
    """Only collect selected sections, including CHANGELOG, in patch order.

    The header can name the destination after the diff line (copies, renames).
    Keep a tentative header until the hunk starts; discard it if not selected.
    Bound even a single unterminated line, and never parse continuation chunks
    or diff content as file headers.
    """
    manifest = read_manifest(paths)
    if manifest is None:
        return 'too-large', None
    wanted = set(manifest.split(b'\n'))
    wanted.discard(b'')
    missing = wanted.copy()
    wanted.add(b'CHANGELOG.md')
    data = bytearray()
    start = 0
    header = selected = overflow = False
    beginning = True
    while chunk := patch.readline(65536):
        if beginning:
            if chunk.startswith(b'diff --git '):
                if not selected:
                    del data[start:]
                start = len(data)
                header, selected, overflow = True, False, False
            elif chunk.startswith(b'@@'):
                header = False
            if header:
                if len(chunk) == 65536 and not chunk.endswith(b'\n'):
                    # An ambiguous destination must not select a prefix match.
                    return 'fetch-failed', None
                path = header_path(chunk.rstrip(b'\n'))
                if path in wanted:
                    selected = True
                    missing.discard(path)
        beginning = chunk.endswith(b'\n')
        if header or selected:
            if len(data) + len(chunk) > cap:
                overflow = True
            if overflow:
                if selected:
                    return 'too-large', None
            else:
                data.extend(chunk)
    if not selected:
        del data[start:]
    if missing or not data:
        return 'fetch-failed', None
    return 'ok', data


def render(diff_path, spec_path, paths, output, first='SPEC'):
    """All selected bytes or none. Only a re-review can have an empty patch."""
    cap = prompt_cap()
    size = os.stat(diff_path).st_size
    spec_size = os.stat(spec_path).st_size if spec_path else 0
    if (not size and first != 'PREVIOUS') or (spec_path and not spec_size):
        return 'fetch-failed'
    if spec_size + (0 if paths else size) > cap:
        return 'too-large'
    with open(diff_path, 'rb') as f:
        if paths:
            status, diff = docs_diff(f, paths, cap - spec_size)
            if status != 'ok':
                return status
        else:
            diff = f.read(size + 1)
            if len(diff) != size:
                return 'fetch-failed'
    spec = b''
    if spec_path:
        with open(spec_path, 'rb') as f:
            spec = f.read(spec_size + 1)
        if len(spec) != spec_size:
            return 'fetch-failed'
    alphabet = (string.ascii_letters + string.digits).encode()
    token = b''
    while not token or token in spec or token in diff:
        token = bytes(secrets.choice(alphabet) for _ in range(24))
    with open(output, 'wb') as f:
        for name, data in ((first.encode(), spec), (b'DIFF', diff)):
            if data:
                f.write(b'----- BEGIN %s %s -----\n' % (name, token))
                f.write(data)
                if not data.endswith(b'\n'):
                    f.write(b'\n')
                f.write(b'----- END %s %s -----\n' % (name, token))
    return 'ok'


def bounded(command, limit, env=None):
    """Never collect an unbounded snapshot or a second copy of a large diff."""
    with subprocess.Popen(command, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                          stdin=subprocess.DEVNULL, env=env) as proc:
        data = proc.stdout.read(limit + 1)
        if len(data) > limit:
            proc.kill()
            return None
        return data if proc.wait() == 0 else None


def snapshot(pr, provider, repo, base, head):
    raw = bounded(['bash', VCS, 'view-pr', pr], MAX_BYTES)
    if not raw:
        return None
    doc = json.loads(raw)
    if provider in ('github', 'github-api'):
        number, target = doc['number'], doc['baseRefName']
        pair = doc['baseRefOid'], doc['headRefOid']
        project = doc['baseRepo']
        if repo and repo.casefold() != project.casefold():
            return None
    elif provider == 'gitlab':
        # start_sha is the target tip; base_sha is the merge base, NOT the tip.
        refs = doc['diff_refs']
        number, target = doc['number'], doc['target_branch']
        pair = refs['start_sha'], refs['head_sha']
        host = urlsplit(doc['web_url']).hostname
        if (not host or type(doc['target_project_id']) is not int or doc['target_project_id'] <= 0
                or doc.get('sha', head) != head):
            return None
        project = f"{host}/{doc['target_project_id']}"
    else:  # Azure's view-pr preserves the raw repos pr show fields.
        number, target = doc['pullRequestId'], doc['targetRefName']
        pair = doc['lastMergeTargetCommit']['commitId'], doc['lastMergeSourceCommit']['commitId']
        project = doc['repository']['id']
        if repo and repo.split('/')[-1] != doc['repository']['name']:
            return None
    if (type(number) is not int or str(number) != pr or pair != (base, head)
            or not isinstance(target, str) or not target or not isinstance(project, str) or not project):
        return None
    return project, target


def address(pr, review, host, repo, paths, base, head, cap):
    provider = review or host
    if provider not in ('github', 'github-api', 'gitlab', 'azure'):
        return None
    selection = None
    if paths:
        data = read_manifest(paths)
        if data is None:
            return None
        selection = hashlib.sha256(data).hexdigest()
    identity = snapshot(pr, provider, repo, base, head)
    if not identity:
        return None
    # The role profile (part of RESULT_CONTEXT) changes between reviewer and
    # security; it is not diff policy. Never share a rendered prompt or spec.
    inputs = ['diff-pr/v1', provider, host, repo, identity, pr, base, head, cap, selection]
    return hashlib.sha256(json.dumps(inputs).encode()).digest()


def verified(data, base, head):
    # No fetch, worktree diff, external diff driver, text conversion or local
    # substitute history. A different format or missing object just costs a miss.
    env = dict(os.environ, GIT_ALLOW_PROTOCOL='', GIT_NO_LAZY_FETCH='1', GIT_NO_REPLACE_OBJECTS='1',
               GIT_GRAFT_FILE=os.devnull, GIT_TERMINAL_PROMPT='0')
    cmd = ['git', '-c', 'core.commitGraph=false', 'diff', '--no-ext-diff', '--no-textconv', '--no-color']
    # GitHub can use longer object abbreviations than the local Git default.
    index = re.search(rb'(?m)^index ([a-f0-9]{4,40})\.\.[a-f0-9]{4,40}(?: |$)', data)
    if index:
        cmd.append('--abbrev=' + str(len(index[1])))
    return bounded([*cmd, base + '...' + head, '--'], len(data), env) == data


@contextmanager
def private(directory):
    dfd = os.open(directory, os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        info = os.fstat(dfd)
        if info.st_uid != os.getuid() or info.st_mode & 0o077:
            raise PermissionError('directory is not private')
        yield dfd
    finally:
        os.close(dfd)


@contextmanager
def single_miss(directory, identity):
    """Yield whether another process was already fetching this key.

    The first miss holds the lock exclusively until its entry is stored. Later
    ones wait for a shared lock, so if there is no entry they all fetch at once
    rather than in turn. The lock only saves work: on a timeout or any error the
    caller fetches as usual. The kernel drops it when its holder exits.
    """
    fd, mode = None, fcntl.LOCK_EX
    try:
        with suppress(OSError):
            with private(directory.parent) as dfd:
                # Race only on mkdir, never on creation/open of a lock file.
                # A directory descriptor also cannot alias a FIFO or device.
                name = f'{directory.name}.{identity.hex()}.lock'
                with suppress(FileExistsError):
                    os.mkdir(name, mode=0o700, dir_fd=dfd)
                fd = os.open(name, os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=dfd)
            deadline = time.monotonic() + MISS_WAIT_S
            while True:
                try:
                    fcntl.flock(fd, mode | fcntl.LOCK_NB)
                    break
                except BlockingIOError:
                    mode = fcntl.LOCK_SH
                    if time.monotonic() >= deadline:
                        break
                    time.sleep(0.05)
        yield mode == fcntl.LOCK_SH
    finally:
        if fd is not None:
            os.close(fd)


def cache(directory, key, identity, limit, data=None):
    """Sixteen direct-mapped slots. A collision, bad MAC or torn read is a miss."""
    if data is not None:
        directory.mkdir(mode=0o700, exist_ok=True)
    with private(directory) as dfd:
        slot = identity.hex()[0]
        mac = hmac.new(key, identity, 'sha256')
        if data is None:
            fd = os.open(slot, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=dfd)
            with os.fdopen(fd, 'rb') as f:
                info = os.fstat(fd)
                if not stat.S_ISREG(info.st_mode) or not mac.digest_size < info.st_size <= limit + mac.digest_size:
                    return None
                signature = f.read(mac.digest_size)
                payload = f.read(limit + 1)
            mac.update(payload)
            if len(payload) <= limit and hmac.compare_digest(signature, mac.digest()):
                return payload
            return None
        mac.update(data)
        temp = '.' + secrets.token_hex(12)
        fd = os.open(temp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600, dir_fd=dfd)
        try:
            with os.fdopen(fd, 'wb') as f:
                f.write(mac.digest())
                f.write(data)
            os.replace(temp, slot, src_dir_fd=dfd, dst_dir_fd=dfd)
        except OSError:
            os.unlink(temp, dir_fd=dfd)
            raise


def main(pr, review, host, repo, paths, output):
    # The run passes this only to the prompt, never to Git or a provider.
    secret = os.environ.pop('TALOS_CHANGE_KEY', '')
    directory = Path(os.environ.pop('TALOS_CHANGE_CACHE', ''))
    context = CONTEXT.fullmatch(os.getenv('TALOS_RESULT_CONTEXT', ''))
    head = os.getenv('TALOS_DISPATCH_SHA', '')
    if (not context or not re.fullmatch('[0-9a-f]{40}', head) or not directory.is_absolute()
            or not re.fullmatch('[0-9a-f]{64}', secret) or not re.fullmatch('[1-9][0-9]*', pr)):
        return 2
    key, base = bytes.fromhex(secret), context[1]
    if '0' * 40 in (base, head):
        return 2
    os.environ.pop('TALOS_PASS_CACHE', None)
    try:
        cap = prompt_cap()
    except ValueError:
        return 2

    def observe():
        with suppress(OSError, ValueError, KeyError, TypeError, AttributeError, RecursionError):
            return address(pr, review, host, repo, paths, base, head, cap)

    def lookup():
        with suppress(OSError):
            return cache(directory, key, identity, limit)

    identity = observe()
    if not identity:
        return 2
    limit = min(cap, MAX_BYTES)
    hit = lookup()
    if hit is not None:
        return deliver(pr, output, directory, key, identity, limit, base, head, hit)
    with single_miss(directory, identity) as waited:
        hit = lookup()
        # The snapshot predates the wait: a hit needs a fresh one.
        if waited and hit is not None and observe() != identity:
            return 2
        return deliver(pr, output, directory, key, identity, limit, base, head, hit)


def deliver(pr, output, directory, key, identity, limit, base, head, hit):
    # No caller-visible file on a failed read. On success the caller always
    # sees the complete original diff, including when it cannot be cached.
    try:
        with tempfile.TemporaryDirectory(dir=Path(output).parent) as scratch:
            patch = Path(scratch) / 'diff'
            with patch.open('w+b') as f:
                if hit is not None:
                    f.write(hit)
                elif subprocess.call(['bash', VCS, 'diff-pr', pr], stdout=f, stdin=subprocess.DEVNULL):
                    return 1
                f.flush()
                os.replace(patch, output)
                if hit is None and 0 < os.fstat(f.fileno()).st_size <= limit:
                    with suppress(OSError):  # A cache failure cannot undo a good read.
                        f.seek(0)
                        data = f.read(limit + 1)
                        if 0 < len(data) <= limit and verified(data, base, head):
                            cache(directory, key, identity, limit, data)
    except OSError:
        return 1
    return 0


def previous(digest):
    """On demand, expose only the exact comment trusted during the render."""
    for item in json.load(sys.stdin)['comments']:
        body = item.get('body')
        if isinstance(body, str):
            data = body.encode('utf-8', 'replace')
            if hashlib.sha256(data).hexdigest() == digest:
                sys.stdout.buffer.write(data)
                return 0
    return 1


def fetch(pr, review, host, repo, paths, output):
    # A declined snapshot (exit 2) is the only case that needs a live read.
    # Preserve the caller's provider pass cache on that path, not on a hit.
    pass_cache = os.getenv('TALOS_PASS_CACHE')
    rc = main(pr, review, host, repo, paths, output)
    if rc == 2:
        if pass_cache is not None:
            os.environ['TALOS_PASS_CACHE'] = pass_cache
        with open(output, 'wb') as f:
            rc = subprocess.call(['bash', VCS, 'diff-pr', pr], stdout=f, stdin=subprocess.DEVNULL)
    if rc:
        return 1
    # The spec cannot bring an already oversized patch back under budget.
    # Docs, in contrast, may need only a tiny subset of a large patch.
    if not paths and os.stat(output).st_size > prompt_cap():
        print('too-large')
    return 0


if __name__ == '__main__':
    if sys.argv[1] == 'render':
        print(render(*sys.argv[2:]))
    elif sys.argv[1] == 'previous':
        sys.exit(previous(sys.argv[2]))
    elif sys.argv[1] == 'paths':
        data = read_manifest(sys.argv[2])
        if data is None or len(data) > prompt_cap():
            sys.exit(1)
        sys.stdout.buffer.write(data.rstrip(b'\n'))
    elif sys.argv[1] == 'fetch':
        sys.exit(fetch(*sys.argv[2:]))
    else:
        sys.exit(main(*sys.argv[1:]))
