"""Read diff-pr for a first-shape prompt, or decline to handle the read (exit 2).

Only admit the provider's exact bytes, witnessed against the pinned local Git
objects. A PR-number read between two equal head observations is not a proof:
the branch could have moved and moved back. The spec, fences, docs selection,
size verdict and all judgments remain live in the caller.
"""
from contextlib import suppress
import hashlib
import hmac
import json
import os
from pathlib import Path
import re
import secrets
import stat
import subprocess
import sys
import tempfile
from urllib.parse import urlsplit


VCS = Path(__file__).resolve().with_name('pipeline-vcs.sh')
MAX_BYTES = 1024 * 1024
CONTEXT = re.compile(r'([0-9a-f]{40}):spec-[0-9a-f]{16}:[0-9a-f]{64}:[0-9a-f]{64}')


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
        with open(paths, 'rb') as f:
            data = f.read(MAX_BYTES + 1)
        if len(data) > MAX_BYTES:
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


def cache(directory, key, identity, limit, data=None):
    """Sixteen direct-mapped slots. A collision, bad MAC or torn read is a miss."""
    if data is not None:
        directory.mkdir(mode=0o700, exist_ok=True)
    dfd = os.open(directory, os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        info = os.fstat(dfd)
        if info.st_uid != os.getuid() or info.st_mode & 0o077:
            return None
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
    finally:
        os.close(dfd)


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
    raw = os.getenv('TALOS_PROMPT_CHANGE_MAX_BYTES', '')
    try:
        cap = int(raw) if re.fullmatch('[0-9]+', raw) else 0
        cap = cap or 60000
        identity = address(pr, review, host, repo, paths, base, head, cap)
    except (OSError, ValueError, KeyError, TypeError, AttributeError, RecursionError):
        return 2
    if not identity:
        return 2
    limit = min(cap, MAX_BYTES)
    try:
        hit = cache(directory, key, identity, limit)
    except OSError:
        hit = None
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


if __name__ == '__main__':
    sys.exit(main(*sys.argv[1:]))
