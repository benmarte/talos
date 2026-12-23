"""Run-only operations loaded into pipeline-config.sh's Python resolver."""
import hashlib
import json
import stat


def _profile_slice(merged):
    # Standalone stages have no pin. Guard all connections reachable from the
    # selected profile, including role loans and the fallback chain.
    agents = merged.get('agents')
    if not isinstance(agents, dict):
        return
    profiles = agents.pop('profiles', {})
    pending = [os.environ.get('TALOS_PROFILE') or agents.get('profile')]
    used = {}
    def references(owner):
        pending.extend(_role_profile_refs(owner.get('roles')).values())
        if isinstance(owner.get('fallback'), list):
            pending.extend(owner['fallback'])
    references(agents)
    while pending:
        name = pending.pop()
        if not isinstance(name, str):
            continue
        name = name.strip()
        if name in profiles and name not in used:
            used[name] = profiles[name]
            references(used[name])
    if used:
        agents['profiles'] = used
    if not agents:
        merged.pop('agents')


def _run_identity():
    return [os.environ['PIPELINE_RUN_ID'], os.environ['TALOS_RUN_PID'],
            os.path.realpath(_git_out('rev-parse', '--show-toplevel') or os.getcwd())]


def _run_invalid():
    sys.stderr.write('pipeline-config: reason=run-settings-invalid\n')
    sys.exit(4)


def _run_trust(user):
    if os.path.lexists(user) and trust_problem(os.geteuid(), 'config-file', user):
        _run_invalid()
    return _checkout_slug(user)


def _settings_only(value):
    # The loader has already dropped secret-shaped strings. Never persist raw
    # credential fields either. Only references are resolved, by the consumer.
    if isinstance(value, list):
        return [_settings_only(v) for v in value]
    if not isinstance(value, dict):
        return value
    out = {}
    for key, v in value.items():
        if re.search(r'(token|secret|password|passwd|webhook|api_?key|bot_key|credentials?|private_?key|authorization)$', key, re.I):
            if not isinstance(v, str) or not v.startswith('env:'):
                continue
        out[key] = _settings_only(v)
    return out


def _pin_run(path, project_path, user_path, global_path):
    slug = _run_trust(global_path)
    project, user, _ = load_layers(project_path, user_path)
    if _LOAD_ERRORS or slug != _run_trust(global_path) or 'secret_shape' not in globals():
        _run_invalid()
    data = json.dumps(dict(identity=_run_identity(), slug=slug, user_path=global_path,
                           user_source=user_path,
                           common=os.path.realpath(_git_out('rev-parse', '--git-common-dir')),
                           layers=_settings_only([project, user, _USER_PROJECT]),
                           project_key=_USER_PROJECT_KEY, active=_PROFILE.get('active', ''))).encode()
    with os.fdopen(os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), 'wb') as f:
        f.write(data)
    print(hashlib.sha256(data).hexdigest())


def _read_run():
    # Verify the bytes we parse, not a filename reopened after the check. The
    # expected digest is inherited from the driver, never read from scratch.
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
            identity[2] = pin['identity'][2]
        if pin['identity'] != identity or pin['slug'] != _run_trust(pin['user_path']):
            _run_invalid()
        return pin
    except (OSError, ValueError, KeyError):
        _run_invalid()
