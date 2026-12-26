"""Run-only extension of pipeline-config.sh's loader, executed in its namespace.

No settings file or second resolver. Only the driver can change its environment;
children inherit a value, not a pathname in the agent's writable scratch tree.
Keep the original profile graph (including null role overrides) upstream of the
normal profile overlay. Commands and other opaque data only enter the digest.
"""
import hashlib
import json
import stat
import subprocess


def _reject(reason='run-policy-unreadable'):
    print('pipeline-config: reason=%s -- restart the run' % reason, file=sys.stderr)
    sys.exit(3)


def _encode(value):
    return json.dumps(value, separators=(',', ':'), sort_keys=True, allow_nan=False)


def _digest(value):
    return hashlib.sha256(_encode(value).encode()).hexdigest()


def _unique(entries):
    data = dict(entries)
    if len(data) != len(entries):
        _reject()
    return data


def _read_trusted(path):
    # Check the actual open file as well as the symlink and name. A concurrent
    # atomic replacement is not an invitation to use the unchecked version.
    if trust_problem(os.geteuid(), 'config-file', path):
        _reject()
    with os.fdopen(os.open(path, os.O_RDONLY | os.O_NONBLOCK), 'rb') as stream:
        info = os.fstat(stream.fileno())
        if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid()
                or info.st_mode & 0o022 or not os.path.samestat(info, os.stat(path))):
            _reject()
        raw = stream.read()
    return raw, [os.path.realpath(path), info.st_dev, info.st_ino]


def _git_bytes(*args):
    return subprocess.check_output(['git', '--no-replace-objects', *args],
                                   stdin=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def _tracked_copy(path, raw, identity):
    # #1128: a QA checkout may move HEAD to a commit the guard already
    # knows. Never load that commit's new settings. Only a clean tracked
    # original has a pre-existing Git object we can use after the move.
    tracked = _pin.get('tracked')
    fingerprint = _digest([identity, hashlib.sha256(raw).hexdigest()]) if raw is not None else None
    if _creating:
        if (os.path.basename(path) != 'talos.pipeline.json' or os.path.islink(path)
                or _digest(os.path.realpath(os.path.dirname(path))) != _pin['lane']):
            return raw, fingerprint
    elif not tracked or fingerprint == tracked[2]:
        return raw, fingerprint
    top = os.path.dirname(path)
    head = _git_out('-C', top, '--no-replace-objects', 'rev-parse', '--verify', 'HEAD')
    if _creating and not head:
        return raw, fingerprint
    if not head or (tracked and head == tracked[0]) or os.path.islink(path):
        _reject()
    row = _git_bytes('-C', top, 'ls-tree', head, '--', 'talos.pipeline.json')
    oid = None
    if row.startswith((b'100644 blob ', b'100755 blob ')):
        oid = row.split()[2].decode('ascii')
    if _creating:
        if oid and raw == _git_bytes('cat-file', 'blob', oid):
            _pin['tracked'] = [head, oid, fingerprint]
        return raw, fingerprint
    if row and (not oid or raw != _git_bytes('cat-file', 'blob', oid)):
        _reject()
    if not row and raw is not None:
        _reject()
    return _git_bytes('cat-file', 'blob', tracked[1]), tracked[2]


def _run_parse(path):
    global _project_identity
    if path == _project_source and _blob:
        raw = _git_bytes('cat-file', 'blob', _blob)
        _project_identity = [_blob, hashlib.sha256(raw).hexdigest()]
    elif path == _project_source:
        raw, identity = (None, None) if _pin.get('tracked') and not os.path.lexists(path) else _read_trusted(path)
        raw, _project_identity = _tracked_copy(path, raw, identity)
    else:
        raw, _ = _read_trusted(path)
    obj = json.loads(raw, object_pairs_hook=_unique)
    if not isinstance(obj, dict):
        _reject()
    if path != _project_source:
        projects = obj.get('projects', {})
        if not isinstance(projects, dict) or (projects and not _run_slug):
            _reject('project-binding-unverified')
        if _run_slug in projects and not isinstance(projects[_run_slug], dict):
            _reject()
    return obj


def _run_begin(project, user):
    global _project_source, _project_identity, _run_slug, _binding
    _project_source, _project_identity = project, None
    if _blob and (not re.fullmatch('[0-9a-f]{40}|[0-9a-f]{64}', _blob) or project != 'git:' + _blob):
        _reject()
    if not _table or 'secret_shape' not in globals() or 'trust_problem' not in globals():
        _reject()
    env = os.environ
    run = [env.get(k) for k in ('TALOS_RUN_PID', 'TALOS_RUN_STARTED', 'PIPELINE_RUN_ID')]
    if not all(run) or not run[0].isdigit() or int(run[0]) <= 0:
        _reject()
    os.kill(int(run[0]), 0)
    root = _git_out('rev-parse', '--show-toplevel')
    common = _git_out('rev-parse', '--git-common-dir')
    if not root or not common:
        _reject('project-binding-unverified')
    root, common = os.path.realpath(root), os.path.realpath(common)
    here = _digest(root)
    lane = _pin.get('lane', here)
    if here != _pin.get('checkout', lane) and (root != env.get('TALOS_RUN_STAGE')
                         or os.path.lexists(os.path.join(root, '.talos-lane-home'))):
        _reject('project-binding-lost')
    if not _blob and bool(project) != os.path.lexists(env['TALOS_RUN_PROJECT']):
        _reject()
    home = os.path.realpath(env.get('TALOS_HOME') or os.path.join(env['HOME'], '.talos'))
    personal = os.path.join(home, 'talos.pipeline.json')
    if (bool(user) != os.path.lexists(personal)
            or (user and os.path.realpath(user) != os.path.realpath(personal))):
        _reject()
    if project and not _blob and user and os.path.samefile(project, user):
        _reject()
    # Never infer a projects key from a remote URL or a same-name clone. No
    # registry is needed in a home without per-project configuration. A map
    # may register such a checkout for the first time during this run; that
    # cannot grant the current run a new layer.
    _run_slug = _checkout_slug(personal, root, common)
    if (secret_shape(_run_slug) or secret_shape(_HARNESS[0])
            or (env.get('TALOS_HARNESS') and _HARNESS[1] != 'env')):
        _reject()
    if _pin and not _pin['slug']:
        _run_slug = ''
    _binding = _digest([run, lane, common, os.stat(common).st_ino, home, _run_slug, env.get('PIPELINE_CONFIG'),
                        env.get('TALOS_RUN_PROJECT'), _blob, _HARNESS, _table, _git_out('remote', 'get-url', 'origin'),
                        [env.get(v) for _, _, v in _CFG_TABLE if v != '-']])
    if _creating:
        _pin.update(lane=lane, slug=bool(_run_slug), user=bool(user), authority=_binding, harness=_HARNESS)
    elif _pin['authority'] != _binding or _pin['user'] != bool(user):
        _reject('project-binding-lost')
    if _pin.get('tracked'):
        _project_source = env['TALOS_RUN_PROJECT']
    return _project_source


# Only typed switches, counts, connection identifiers and named policy lists.
# In particular, neither an arbitrary object nor a new config key can enter
# the pin just because its name doesn't look secret.
_ids = {'agents.model', 'agents.restamp_model', 'agents.profile', 'issues.assignee',
        'agents.roles.*.profile', 'agents.roles.*.model', 'agents.roles.*.restamp_model',
        'merge.queue_branch_prefix', 'issues.findings_label'}
_lists = {'agents.fallback', 'agents.roles.*.fallback', 'merge.queue_solo_labels',
          'merge.queue_solo_paths', 'docs.paths', 'notifications.events',
          'merge.forbidden_files', 'merge.forbidden_files_allow'}


def _split_policy(obj, prefix=''):
    settings, live = {}, {}
    for name, value in obj.items():
        if _is_note(name):
            continue
        if not name or '.' in name or not name.isprintable() or secret_shape(name):
            _reject()
        key = prefix + '.' + name if prefix else name
        if prefix == 'agents.profiles':
            key = 'agents'
        elif prefix == 'agents.roles':
            if not re.fullmatch('[a-zA-Z0-9_-]+', name):
                _reject()
            key = 'agents.roles.*'
        typ = _types.get(key)
        if key == 'hooks':
            live[name] = value
        elif isinstance(value, dict):
            if typ in ('bool', 'enum', 'int', 'float') or key in _ids or key in _lists:
                _reject()
            saved, rest = _split_policy(value, key)
            if saved or prefix in ('agents.profiles', 'agents.roles'):
                settings[name] = saved
            if rest:
                live[name] = rest
        elif key in _lists:
            if not isinstance(value, list) or not all(isinstance(x, str) and x.isprintable()
                                                     and not x.startswith('env:') for x in value):
                _reject()
            settings[name] = value
        elif key in _ids or typ in ('bool', 'enum', 'float', 'int') or key in ('agents.max_parallel', 'merge.forbidden_files_replace'):
            if value is not None and not isinstance(value, (bool, int, float)) and not (
                    isinstance(value, str) and not value.startswith('env:')
                    and re.fullmatch(r'[A-Za-z0-9_./:@+ -]*', value)):
                _reject()
            if (typ == 'bool' or key == 'merge.forbidden_files_replace') and str(value).lower() not in ('true', 'false'):
                _reject()
            settings[name] = value
        elif key == 'agents.roles.*' and value is None:
            settings[name] = None
        else:
            live[name] = value
    return settings, live


def _run_merge(merged):
    if _LOAD_ERRORS or _VCS_DROPPED:
        _reject()
    # Reuse the guard's transitive closure on the first read only. On replay
    # even a newly created profile named like a fallback runner is unrelated.
    agents = merged.get('agents', {})
    profiles = agents.get('profiles', {})
    markers = merged.get('markers', {})
    if (not isinstance(markers, dict) or not isinstance(markers.get('verify_authors', True), bool)
            or not isinstance(markers.get('trusted_authors', []), list)
            or not all(isinstance(name, str) and name.strip() for name in markers.get('trusted_authors', []))):
        _reject()
    for group in ('roles', 'merge', 'limits', 'pr', 'vcs'):
        if not isinstance(merged.get(group, {}), dict):
            _reject()
    checks = merged.get('merge', {}).get('required_checks', [])
    if (not isinstance(checks, list)
            or not all(isinstance(c, str) and c.strip() and c.isprintable() for c in checks)):
        _reject()
    if merged.get('pr', {}).get('ready_gate', 'off') not in ('off', 'qa-local'):
        _reject()
    if 'sources' in merged or 'profile' in merged:
        _reject()
    if _creating:
        keep = _connections(agents, profiles)
    else:
        keep = _pin['settings'].get('agents', {}).get('profiles', {})
        if not keep.keys() <= profiles.keys():
            _reject('run-profile-revoked')
    if profiles:
        agents['profiles'] = {n: profiles[n] for n in keep if n in profiles}
    saved, live = _split_policy(merged)
    binding = _digest([_project_identity, live])
    if _creating:
        _pin.update(settings=saved, binding=binding)
    elif binding != _pin['binding']:
        _reject('run-policy-input-changed')
    return _deep_merge(live, _pin['settings'])


def _save_policy(project, user):
    # A local rescue after a project edit must not read or run the changed
    # config. Only the save target and the original file-denial rules are
    # needed. Neither a restore nor a provider write uses this view.
    _run_begin(project, user)
    deny = _pin['settings'].get('merge', {})
    return {'base_branch': _pin['base'], 'merge': {
        k: v for k, v in deny.items() if k in
        ('forbidden_files', 'forbidden_files_allow', 'forbidden_files_replace')}}


def _decisions():
    return [os.environ.get(k) for k in ('TALOS_RUN_DRAFT', 'TALOS_RUN_QUEUE_CI',
                                        'TALOS_RUN_QUEUE_CI_NOTE', 'TALOS_RUN_MODELS')]


def _publish():
    if _creating:
        if (not re.fullmatch(r'[A-Za-z0-9_./+-]+', _resolved_base)
                or secret_shape(_resolved_base)):
            _reject()
        _pin.update(active=_PROFILE.get('active', ''), base=_resolved_base)
    else:
        if 'decisions' in _pin or _decisions()[0] not in ('true', 'false') or _decisions()[1] not in ('pr', 'candidate'):
            _reject()
        for row in os.environ.get('TALOS_RUN_MODELS', '').splitlines():
            _, model = row.split()
            if secret_shape(model) or model.startswith('env:'):
                _reject()
        _pin['decisions'] = _digest(_decisions())
    _emit_policy()


def _move_checkout(destination):
    # The caller validated the old checkout and live settings. Keep the
    # original lane in authority; only the active checkout digest moves.
    target = _git_out('-C', destination, 'rev-parse', '--show-toplevel')
    common = _git_out('-C', destination, 'rev-parse', '--path-format=absolute', '--git-common-dir')
    if not target or not common or not os.path.samefile(common, _git_out('rev-parse', '--git-common-dir')):
        _reject('project-binding-lost')
    _pin['checkout'] = _digest(os.path.realpath(target))
    _emit_policy()


def _emit_policy():
    text = _encode(_pin)
    # Check the complete serialization too, including structural names and
    # environment-derived choices, not just the loader's input leaves.
    if secret_shape(text):
        _reject()
    if len(text) > 65536:
        _reject('run-policy-too-large')
    print(_digest(_pin), text)


# Parser exceptions may include data. Only fixed diagnostics cross the CLI.
sys.excepthook = lambda *_: print('pipeline-config: reason=run-policy-unreadable -- restart the run', file=sys.stderr)
_blob = os.environ.get('TALOS_RUN_BASE_BLOB', '')
_table = os.environ.get('_TALOS_POLICY_TABLE')
_types = {row[0]: row[1] for row in (line.split('\t') for line in (_table or '').splitlines())
          if len(row) == 6 and row[5] == 'any'}
_pin = {}
if not _creating:
    try:
        _pin = json.loads(os.environ['TALOS_RUN_POLICY'], object_pairs_hook=_unique)
    except (KeyError, ValueError):
        _reject()
    if not isinstance(_pin, dict) or not _pin or _digest(_pin) != os.environ.get('TALOS_RUN_SEAL'):
        _reject()
    if _HARNESS[1] != 'env' and _pin['harness'][1] != 'env':
        _HARNESS = _pin['harness']
    if 'decisions' in _pin and _digest(_decisions()) != _pin['decisions']:
        _reject()
