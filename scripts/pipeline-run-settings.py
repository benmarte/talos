"""Run-only operations loaded into pipeline-config.sh's Python resolver."""
import hashlib
import json
import stat
from urllib.parse import urlsplit


def _profile_slice(merged):
    agents = merged.get('agents')
    if not isinstance(agents, dict):
        return
    profiles = agents.pop('profiles', {}) or {}
    selected = (os.environ.get('TALOS_PROFILE') or '').strip() or agents.get('profile')
    pending = [selected]
    used = {}

    def fallbacks(owner):
        if isinstance(owner.get('fallback'), list):
            pending.extend(owner['fallback'])

    def references(owner):
        fallbacks(owner)
        roles = owner.get('roles')
        pending.extend(_role_profile_refs(roles).values())
        if isinstance(roles, dict):
            for role in roles.values():
                if isinstance(role, dict):
                    fallbacks(role)

    # Only inherited role entries and fallback lists that survive the
    # selected profile's overlay are dependencies of this stage.
    if not isinstance(selected, str) or selected.strip() not in profiles:
        references(agents)
    while pending:
        name = pending.pop()
        if not isinstance(name, str):
            continue
        name = name.strip()
        if name not in profiles or name in used:
            continue
        profile = used[name] = profiles[name]
        if not isinstance(selected, str) or name != selected.strip():
            references(profile)
            continue
        effective = dict(agents, **profile)
        if isinstance(profile.get('roles'), dict) and isinstance(agents.get('roles'), dict):
            effective['roles'] = _deep_merge(agents['roles'], profile['roles'])
            for role, value in profile['roles'].items():
                if value is None:
                    effective['roles'].pop(role, None)
        references(effective)
    if used:
        agents['profiles'] = used
    if not agents:
        merged.pop('agents')


def _run_invalid():
    sys.stderr.write('pipeline-config: reason=run-settings-invalid\n')
    sys.exit(4)


def _run_identity():
    top = _git_out('rev-parse', '--show-toplevel')
    if not top:
        _run_invalid()
    return [os.environ['PIPELINE_RUN_ID'], os.environ['TALOS_RUN_PID'], os.path.realpath(top)]


def _run_trust(user, root):
    if os.path.lexists(user) and trust_problem(os.geteuid(), 'config-file', user):
        _run_invalid()
    return _checkout_slug(user, root)


# Reject inline credentials, never erase an override and expose a lower
# layer. A profile name is an identifier, not a setting named e.g. 'token'.
_CREDENTIAL = re.compile(r'(?:^|[-_])(?:token|secret|password|passwd|webhook|api[-_]?key|bot_key|credentials?|private[-_]?key|authorization)$', re.I)
_INLINE = re.compile(r'(?:api[-_]?key|auth[-_]?token|access[-_]?token|authorization|password|secret|--token|--key)\b["\x27\s:=]', re.I)


def _check_settings(value, path=()):
    if isinstance(value, dict):
        for key, item in value.items():
            if path[-1:] not in (('profiles',), ('roles',)) and _CREDENTIAL.search(key):
                if item not in ('', None) and not (isinstance(item, str) and re.fullmatch(r'env:[A-Za-z_][A-Za-z0-9_]*', item)):
                    _run_invalid()
            _check_settings(item, path + (key,))
    elif isinstance(value, list):
        for item in value:
            _check_settings(item, path)
    elif isinstance(value, str):
        if 'runner_args' in path or 'runner_cmd' in path:
            if _INLINE.search(value + ' '):
                _run_invalid()
        if '://' in value:
            for url in re.findall(r'https?://[^\s"\x27]+', value, re.I):
                try:
                    parsed = urlsplit(url)
                except ValueError:
                    _run_invalid()
                if parsed.username is not None or (parsed.query or parsed.fragment) and (
                        path[-1] in ('model_from', 'org_url') or _INLINE.search(parsed.query)):
                    _run_invalid()


def _models(merged):
    import runpy
    models = {}
    agents = merged.get('agents') or {}
    reachable = {'agents': dict(agents)}
    _profile_slice(reachable)
    names = set(reachable.get('agents', {}).get('profiles', {}))
    names.add(_PROFILE.get('requested', ''))
    token = None
    for connection in [agents] + [v for k, v in _PROFILE.get('resolved', {}).items() if k in names]:
        url = connection.get('model_from')
        if not url:
            continue
        roles = connection.get('roles') or {}
        if connection.get('model') not in (None, '', 'auto') and not any(
                isinstance(role, dict) and role.get('model') == 'auto'
                for role in roles.values()):
            continue
        pattern = connection.get('model_match') or ''
        if not isinstance(pattern, str):
            _run_invalid()
        key = url + '\n' + pattern
        if key not in models:
            if token is None:
                token = sys.stdin.read().strip()
                fetch = runpy.run_path(os.path.join(os.path.dirname(_AGENT_SH), 'pipeline-model-fetch.py'))['fetch']
            answer = fetch(url, pattern, token)
            if not answer.startswith('ok ') or secret_shape(answer[3:]):
                _run_invalid()
            models[key] = answer
    return models


def _pin_run(path, project_path, user_path, global_path, defaults, candidate=''):
    global _PIN_SLUG
    identity = _run_identity()
    common = _git_out('rev-parse', '--git-common-dir')
    if not common or not defaults or 'secret_shape' not in globals():
        _run_invalid()
    common = os.path.realpath(common)
    root = os.path.dirname(common) if os.path.basename(common) == '.git' else identity[2]
    slug = _run_trust(global_path, root)
    # A registered project owns its overrides even after a remote rename.
    # A conflicting candidate cannot publish over it or select a new layer.
    _PIN_SLUG = slug or candidate
    project, user, merged = load_layers(project_path, user_path)
    if _LOAD_ERRORS or _VCS_DROPPED or slug != _run_trust(global_path, root):
        _run_invalid()
    layers = [project, user, _USER_PROJECT]
    _check_settings(layers)
    # Resolve implicit approval and merge switches now, not from a possibly
    # different installation after the next merge and exec.
    for row in defaults.splitlines():
        cols = row.split('\t')
        if len(cols) != 6 or not cols[0].startswith(('roles.', 'merge.', 'pr.')) or not cols[2] or '*' in cols[0]:
            continue
        section, key = cols[0].split('.', 1)
        if isinstance(merged.get(section, {}), dict) and merged.get(section, {}).get(key) is None:
            if user.get(section) is None:
                user[section] = {}
            if not isinstance(user[section], dict):
                _run_invalid()
            user[section][key] = cols[2] == 'true' if cols[1] == 'bool' else cols[2]
    base = os.environ.get('TALOS_RUN_BASE_CONFIG')
    base_hash = _file_hash(base) if base else None
    publish = False
    if candidate and str((merged.get('map') or {}).get('enabled', True)).lower() != 'false':
        if not re.fullmatch(r'[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)+', candidate):
            _run_invalid()
        import subprocess
        result = subprocess.run([sys.executable, '-I', os.path.join(os.path.dirname(_AGENT_SH), 'talos-map.py'),
                                 '--register', candidate, '--root', root, '--home', os.path.dirname(global_path)],
                                stdin=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        publish = result.returncode == 0
        if publish:
            slug = candidate
        if _run_trust(global_path, root) != slug:
            _run_invalid()
    data = json.dumps(dict(identity=identity, root=root, slug=slug, user_path=global_path,
                           user_source=user_path, common=common, layers=layers, base=base,
                           publish=publish, base_hash=base_hash, models=_models(merged), project_key=_USER_PROJECT_KEY,
                           active=_PROFILE.get('active', ''), requested=_PROFILE.get('requested', ''))).encode()
    with os.fdopen(os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), 'wb') as f:
        f.write(data)
    print(hashlib.sha256(data).hexdigest())


def _file_hash(path):
    with open(path, 'rb') as stream:
        return hashlib.sha256(stream.read()).hexdigest()


def _read_run():
    try:
        fd = os.open(os.environ['TALOS_RUN_SETTINGS'], os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, 'rb') as f:
            info = os.fstat(fd)
            if not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o077:
                _run_invalid()
            data = f.read()
        if hashlib.sha256(data).hexdigest() != os.environ['TALOS_RUN_DIGEST']:
            _run_invalid()
        pin = json.loads(data)
        identity = _run_identity()
        stage = os.environ.get('TALOS_STAGE_CHECKOUT')
        if stage and identity[2] == os.path.realpath(stage) and identity[2] != pin['identity'][2]:
            common = _git_out('rev-parse', '--git-common-dir')
            if not common or os.path.realpath(common) != pin['common']:
                _run_invalid()
            # A manually started driver has a PID record but no lane claim.
            # Neither kind of driver checkout is available for a stage loan.
            key = hashlib.sha1(os.fsencode(identity[2])).hexdigest()[:12]
            record = os.path.join(pin['common'], 'talos', 'runs', key + '.pid')
            if os.path.lexists(record) or os.path.lexists(os.path.join(identity[2], '.talos-lane-claim')):
                _run_invalid()
            identity[2] = pin['identity'][2]
        if pin['identity'] != identity or pin['slug'] != _run_trust(pin['user_path'], pin['root']):
            _run_invalid()
        if pin['base'] and (pin['base'] != os.environ.get('PIPELINE_CONFIG') or
                            os.path.islink(pin['base']) or _file_hash(pin['base']) != pin['base_hash']):
            _run_invalid()
        return pin
    except (OSError, ValueError, KeyError):
        _run_invalid()
