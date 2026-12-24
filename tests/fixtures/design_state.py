"""Labels with their history for the gh, glab and az stubs (opt-in).

STUB_DESIGN_STATE names a JSON file, {"<issue>": {"seed": [...], "labels": [...],
"events": [...]}}. The stubs read an issue's labels from it, record every label
write as an event of STUB_CURRENT_USER, and serve the events in the shape of the
provider. Without the variable no stub calls this file.

  STUB_DESIGN_KIND         github (default) | gitlab | azure: where the comments are
  STUB_DESIGN_EVENTS_FAIL  down | denied | limited | page2 | garbage: the history read
  STUB_DESIGN_WRITE_FAIL   1: label writes are refused, nothing changes
  STUB_DESIGN_PAGE         events per page (GitHub, GitLab)
  STUB_DESIGN_PAD          this many updates without tags come first (Azure)
  STUB_DESIGN_RACE         a file "<issue> <actor> <add|remove> <label>": applied once,
                           right after the next history read was served

A test drives it as `design_state.py seed|act|labels|events|comment|bodies ...`.
An actor `bot:<x>` is no user account; `<x>+app` acted through a GitHub App.
"""
import json
import os
import re
import sys

E = os.environ.get


def author(key):
    """STUB_ISSUE_AUTHOR as an account object; empty: the provider names nobody."""
    return {key: E('STUB_ISSUE_AUTHOR')} if E('STUB_ISSUE_AUTHOR') else None


def load():
    try:
        with open(E('STUB_DESIGN_STATE', '')) as f:
            return json.load(f)
    except (OSError, ValueError):
        return {}


def issue(n):
    return load().get(str(n)) or {'seed': [], 'labels': [], 'events': []}


def save(n, item):
    state = load()
    state[str(n)] = item
    with open(E('STUB_DESIGN_STATE'), 'w') as f:
        json.dump(state, f)


# ── the comments the stubs keep ──────────────────────────────────────────────
def store(n):
    kind = E('STUB_DESIGN_KIND', 'github')
    if kind == 'gitlab':
        return os.path.join(E('STUB_GITLAB_STATE_DIR'), 'issue_notes_%s' % n)
    if kind == 'azure':
        return os.path.join(E('STUB_AZURE_STATE_DIR'), 'wi_posts')
    return os.path.join(E('STUB_COMMENT_STORE_DIR'), '%s.json' % n) if E('STUB_COMMENT_STORE_DIR') else E('STUB_COMMENT_STORE')


def comments(n):
    try:
        with open(store(n)) as f:
            text = f.read()
    except OSError:
        return []
    if E('STUB_DESIGN_KIND', 'github') == 'github':
        return json.loads(text or '[]')
    return [json.loads(line) for line in text.splitlines() if line.strip()]


def comment(n, author, body):
    """Another account's comment, timed as the stubs time the ones Talos posts."""
    kind, items = E('STUB_DESIGN_KIND', 'github'), comments(n)
    if kind == 'gitlab':
        k = len(items) + 1
        new = {'id': k + 5000, 'body': body, 'system': False, 'author': {'username': author},
               'created_at': '2026-10-16T00:00:%02dZ' % k}
    elif kind == 'azure':
        new = {'text': '<p>%s</p>' % body, 'author': author}
    else:
        new = {'id': max([c['id'] for c in items] + [5000]) + 1, 'user': {'login': author}, 'body': body,
               'created_at': '2026-10-03T00:%02d:00Z' % len(items)}
    if kind == 'github':
        with open(store(n), 'w') as f:
            json.dump(items + [new], f)
    else:
        with open(store(n), 'a') as f:
            f.write(json.dumps(new) + '\n')


def now(n):
    """Just after the last comment and before the next one."""
    kind, items = E('STUB_DESIGN_KIND', 'github'), comments(n)
    if not items:
        return '2026-10-01T00:00:00Z'
    if kind == 'azure':
        return '2026-10-15T00:00:%02d.5Z' % (len(items) - 1)
    at = items[-1]['created_at']
    return at.replace('Z', '.500Z') if kind == 'gitlab' else at[:-3] + '30Z'


# ── labels ───────────────────────────────────────────────────────────────────
def change(n, actor, add, remove):
    """As the providers do, a write that changes nothing leaves no event."""
    item = issue(n)
    for action, names in (('add', add), ('remove', remove)):
        for name in names:
            if name and (name in item['labels']) != (action == 'add'):
                (item['labels'].append if action == 'add' else item['labels'].remove)(name)
                item['events'].append({'actor': actor, 'action': action, 'label': name, 'at': now(n)})
    save(n, item)


def stage_write(n, add, remove):
    if E('STUB_DESIGN_WRITE_FAIL') == '1':
        return False
    change(n, E('STUB_CURRENT_USER', ''), add, remove)
    return True


def race():
    path = E('STUB_DESIGN_RACE')
    if path and os.path.exists(path):
        with open(path) as f:
            n, actor, action, label = f.read().split()
        os.remove(path)
        change(n, actor, *(([label], []) if action == 'add' else ([], [label])))


def split(rows):
    size = int(E('STUB_DESIGN_PAGE') or '100')
    return [rows[i:i + size] for i in range(0, len(rows), size)] or [[]]


# ── the history, per provider ────────────────────────────────────────────────
def github_pages(n):
    rows = [{'id': 1, 'event': 'closed', 'actor': None, 'created_at': '2026-10-01T00:00:00Z'}]
    for e in issue(n)['events']:
        login = e['actor'].replace('bot:', '').replace('+app', '')
        rows.append({'id': len(rows) + 1, 'event': 'labeled' if e['action'] == 'add' else 'unlabeled',
                     'actor': {'login': login, 'type': 'Bot' if e['actor'].startswith('bot:') else 'User'},
                     'label': {'name': e['label'], 'color': 'ededed'}, 'created_at': e['at'],
                     'performed_via_github_app': {'slug': 'x'} if e['actor'].endswith('+app') else None})
    pages = split(rows)
    race()
    return pages


def gitlab_pages(n):
    # The first event is of a label that was deleted since.
    rows = [{'id': 1, 'user': {'username': 'x'}, 'created_at': '2026-10-01T00:00:00Z', 'label': None, 'action': 'add'}]
    for e in issue(n)['events']:
        rows.append({'id': len(rows) + 1, 'user': {'username': e['actor']}, 'created_at': e['at'],
                     'resource_type': 'Issue', 'label': {'name': e['label']}, 'action': e['action']})
    pages = split(rows)
    race()
    return pages


def azure_updates(n):
    item = issue(n)
    rows = [{'id': i + 1, 'revisedBy': {'uniqueName': 'x'}, 'fields': {'System.ChangedDate': {'newValue': '2026-10-01T00:00:00Z'}}}
            for i in range(int(E('STUB_DESIGN_PAD') or '1'))]
    tags = list(item['seed'])
    for e in item['events']:
        old = '; '.join(sorted(tags))
        (tags.append if e['action'] == 'add' else tags.remove)(e['label'])
        rows.append({'id': len(rows) + 1, 'revisedBy': {'displayName': 'X', 'uniqueName': e['actor']},
                     'revisedDate': '9999-01-01T00:00:00Z',
                     'fields': {'System.Tags': dict({'newValue': '; '.join(sorted(tags))}, **({'oldValue': old} if old else {})),
                                'System.ChangedDate': {'newValue': e['at']}}})
    race()
    return rows


def refuse(text):
    print('ERROR: ' + text, file=sys.stderr)
    sys.exit(1)


CLI_FAIL = {'down': '502 Bad Gateway', 'denied': '403 Forbidden', 'limited': '429 Too Many Requests'}


def main(mode, *a):
    fail = E('STUB_DESIGN_EVENTS_FAIL', '')
    if mode == 'seed':
        save(a[0], {'seed': list(a[1:]), 'labels': list(a[1:]), 'events': []})
    elif mode == 'act':  # <issue> <actor> <add|remove> <label>
        change(a[0], a[1], *(([a[3]], []) if a[2] == 'add' else ([], [a[3]])))
    elif mode == 'snapshot':  # a label nobody is on record for
        item = issue(a[0])
        item['labels'].append(a[1])
        save(a[0], item)
    elif mode == 'labels':
        print(','.join(sorted(issue(a[0])['labels'])))
    elif mode == 'events':
        for e in issue(a[0])['events']:
            print(e['actor'], e['action'], e['label'])
    elif mode == 'comment':  # <issue> <author>, the text on stdin
        comment(a[0], a[1], sys.stdin.read().rstrip('\n'))
    elif mode == 'bodies':
        for c in comments(a[0]):
            print(c.get('body') or c.get('text'))
    # ── glab ──
    elif mode == 'gl-view':
        print(json.dumps({'id': 9000, 'iid': int(a[0]), 'title': E('STUB_ISSUE_TITLE', 'Login'), 'state': 'opened',
                          'description': E('STUB_ISSUE_BODY', ''), 'labels': issue(a[0])['labels'], 'assignees': [],
                          'author': author('username'),
                          'web_url': 'https://gitlab.com/acme/widget/-/issues/' + a[0]}))
    elif mode == 'gl-update':  # <issue> [--label <csv>]... [--unlabel <csv>]...
        got = {'--label': [], '--unlabel': []}
        for flag, value in zip(a[1:], a[2:]):
            if flag in got:
                got[flag] += value.split(',')
        if not stage_write(a[0], got['--label'], got['--unlabel']):
            refuse('403 Forbidden')
    elif mode == 'gl-events':
        if fail in CLI_FAIL:
            refuse(CLI_FAIL[fail])
        if fail == 'garbage':
            print('{"message": "moved"}')
            return
        for i, page in enumerate(gitlab_pages(a[0])):
            if i and fail == 'page2':
                refuse('502 Bad Gateway')
            print(json.dumps(page))
    # ── az ──
    elif mode == 'az-tags':
        print('; '.join(issue(a[0])['labels']))
    elif mode == 'az-show':
        body, by = E('STUB_ISSUE_BODY', ''), E('STUB_ISSUE_AUTHOR', '')
        print(json.dumps({'id': int(a[0]), 'fields': {
            'System.Title': E('STUB_ISSUE_TITLE', 'Login'), 'System.State': 'New',
            # An old API answers `Name <account>` as one string.
            'System.CreatedBy': by if '<' in by else author('uniqueName'),
            'System.Description': body if body.startswith('<') else '<p>%s</p>' % body,'System.Tags': '; '.join(issue(a[0])['labels'])}}))
    elif mode == 'az-patch':  # <the call> <json-patch file>
        n = re.search(r'/workitems/(\d+)', a[0]).group(1)
        with open(a[1]) as f:
            new = [t.strip() for t in json.load(f)[0]['value'].split(';') if t.strip()]
        old = issue(n)['labels']
        if not stage_write(n, [t for t in new if t not in old], [t for t in old if t not in new]):
            refuse("TF401027: You need the Work Item 'Edit' permission.")
        print('{}')
    elif mode == 'az-updates':  # <the call>
        n = re.search(r'/workItems/(\d+)/updates', a[0]).group(1)
        top, skip = (int(re.search(r'\$%s=(\d+)' % k, a[0]).group(1)) for k in ('top', 'skip'))
        if fail in CLI_FAIL or (fail == 'page2' and skip):
            refuse(CLI_FAIL.get(fail, '502 Bad Gateway'))
        if fail == 'garbage':
            print('{"message": "moved"}')
            return
        rows = azure_updates(n)[skip:skip + top]
        print(json.dumps({'count': len(rows), 'value': rows}, indent=2))
    else:
        sys.exit('design_state.py: unknown mode ' + mode)


if __name__ == '__main__':
    main(*sys.argv[1:])
