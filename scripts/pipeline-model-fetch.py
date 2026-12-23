"""Resolve a gateway model. The optional bearer token arrives only on stdin."""
import json
import re
import sys
import urllib.error
import urllib.request


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def fetch(url, pattern, token):
    try:
        rx = re.compile(pattern) if pattern else None
    except re.error:
        return 'err bad-match'
    if not re.match(r'https?://', url, re.I):
        return 'err unreachable'
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect)
    try:
        req = urllib.request.Request(url, headers={'Accept': 'application/json'})
        if token:
            req.add_header('Authorization', 'Bearer ' + token)
        with opener.open(req, timeout=5) as resp:
            if not 200 <= resp.getcode() < 300:
                return 'err http-%d' % resp.getcode()
            body = resp.read(1048577)
    except urllib.error.HTTPError as error:
        return 'err http-%d' % error.code
    except (OSError, ValueError, urllib.error.URLError):
        return 'err unreachable'
    try:
        data = json.loads(body.decode('utf-8'))['data']
        if len(body) > 1048576 or not isinstance(data, list):
            return 'err bad-json'
    except (KeyError, ValueError, TypeError, RecursionError):
        return 'err bad-json'
    found = False
    for row in data:
        model = row.get('id') if isinstance(row, dict) else None
        if isinstance(model, str) and model and not re.search(r'[\s\x00-\x1f\x7f-\x9f]', model):
            found = True
            if not rx or rx.search(model):
                return 'ok ' + model
    return 'err no-match' if found else 'err empty'


if __name__ == '__main__':
    print(fetch(sys.argv[1], sys.argv[2], sys.stdin.read().strip()))
