#!/usr/bin/env python3
"""A fixture GitHub REST API for the curl stub (and, through it, the gh stub).

usage: gh-rest-fixtures.py METHOD URL PAYLOAD-FILE

Prints three things: the HTTP status on line 1, the next page's URL on line 2
(empty when there is none), and the response body from line 3 on. The curl stub
calls this only when STUB_GH_FIXTURES=1 and its CURL_QUEUE is empty, so a test
that queues responses by hand never sees a fixture.

Every route is built from the STUB_* variables the gh stub has always honoured
(STUB_PR_HEAD_SHA, STUB_PR_LIST, STUB_ISSUE_COMMENTS_JSON, ...), converted from
gh's JSON shape to REST's, so a test that sets one reads the same data through
either transport. A *_RAW variable holds pre-concatenated pages (the shape
`gh api --paginate` prints); the page number in the URL picks one, and a Link
header names the next, as GitHub does.
"""
import json
import os
import re
import sys
from urllib.parse import parse_qs, urlsplit, urlunsplit

method, url, payload_file = sys.argv[1:4]
E = os.environ.get
parts = urlsplit(url)
path = parts.path
query = parse_qs(parts.query)
REPO = E("STUB_REPO", "acme/widget")
R = "/repos/" + REPO


def payload():
    try:
        return json.load(open(payload_file))
    except Exception:
        return {}


def jenv(name, default):
    raw = E(name)
    if not raw:
        return default
    return json.loads(raw)


def docs(raw):
    """Concatenated JSON pages -> a list of pages; text that is not JSON is
    served verbatim, as one page, so a test can hand the client garbage."""
    dec, pos, out = json.JSONDecoder(), 0, []
    try:
        while pos < len(raw):
            while pos < len(raw) and raw[pos].isspace():
                pos += 1
            if pos >= len(raw):
                break
            doc, pos = dec.raw_decode(raw, pos)
            out.append(doc)
    except ValueError:
        reply_raw(200, raw)
    return out


def reply(status, body, nxt=""):
    print(status)
    print(nxt)
    print(json.dumps(body))
    sys.exit(0)


def reply_raw(status, text):
    print(status)
    print("")
    print(text)
    sys.exit(0)


FIX = E("STUB_FIX_DIR")


def fixed(name):
    """STUB_FIX_DIR: per-number files a test drops in -- comments-<n>.json (the
    REST array, or any text to serve verbatim) and the switches fail-comments-<n>,
    fail-post-comment and fail-delete-<n>."""
    return bool(FIX) and os.path.exists(os.path.join(FIX, name))


def paged(pages):
    """Serve page `page` of `pages` with a Link header to the next one."""
    n = int(query.get("page", ["1"])[0])
    nxt = ""
    if n < len(pages):
        q = {k: v[0] for k, v in query.items()}
        q["page"] = str(n + 1)
        nxt = urlunsplit((parts.scheme, parts.netloc, parts.path,
                          "&".join(k + "=" + v for k, v in q.items()), ""))
    reply(200, pages[n - 1] if pages else [], nxt)


def pull_of(p, repo=REPO):
    """gh's `pr list` / `pr view` JSON -> REST's pull object."""
    state = str(p.get("state", "OPEN")).upper()
    cross = p.get("isCrossRepository")
    out = {
        "number": p.get("number", 9),
        "state": "open" if state == "OPEN" else "closed",
        "merged_at": "2026-09-01T00:00:00Z" if state == "MERGED" else None,
        "title": p.get("title", ""),
        "body": p.get("body", ""),
        "html_url": "https://github.com/%s/pull/%s" % (repo, p.get("number", 9)),
        "node_id": "PR_node_%s" % p.get("number", 9),
        "draft": bool(p.get("isDraft", False)),
        "labels": p.get("labels", []),
        "head": {"ref": p.get("headRefName", ""), "sha": p.get("headRefOid", E("STUB_PR_HEAD_SHA", "abc123sha")),
                 "repo": {"full_name": "fork/" + repo.split("/")[1] if cross else repo}},
        "base": {"ref": p.get("baseRefName", E("STUB_PR_BASE_REF_NAME", "main")), "repo": {"full_name": repo}},
    }
    return out


def comments_rest():
    """gh-shaped comments (author.login, createdAt) -> REST (user.login, created_at)."""
    out = []
    raw = E("STUB_GH_COMMENTS_RAW")
    if raw:
        pages = docs(raw)
        return pages
    for i, c in enumerate(jenv("STUB_ISSUE_COMMENTS_JSON", None) or jenv("STUB_PR_COMMENTS_JSON", []) or []):
        d = dict(c)
        if "author" in d and "user" not in d:
            d["user"] = d.pop("author")
        if "createdAt" in d and "created_at" not in d:
            d["created_at"] = d.pop("createdAt")
        # A comment with no author was posted by the account Talos runs as: the
        # same identity GET /user answers with, so marker-author trust accepts it.
        d.setdefault("user", {"login": E("STUB_CURRENT_USER", "talos-test-bot")})
        d.setdefault("id", 1000 + i)
        d.setdefault("html_url", "https://github.com/%s/issues/1#issuecomment-%d" % (REPO, d["id"]))
        out.append(d)
    return [out]


def mergeable():
    queue = E("STUB_PR_MERGEABLE_QUEUE")
    if queue and os.path.exists(queue) and os.path.getsize(queue):
        lines = open(queue).read().splitlines()
        value = lines[0]
        open(queue, "w").write("\n".join(lines[1:]) + ("\n" if lines[1:] else ""))
    else:
        value = E("STUB_PR_MERGEABLE", "MERGEABLE")
    return {"MERGEABLE": True, "CONFLICTING": False}.get(value)


def pr_checks(sha=None):
    """STUB_PR_CHECKS rows (name TAB state TAB elapsed TAB url [TAB suite id]) as
    REST check runs. (#1223, opt-in) STUB_CHECKS_BY_SHA_JSON maps a sha to its own
    rows (a sha it does not name keeps STUB_PR_CHECKS)."""
    rows = E("STUB_PR_CHECKS", "test\tpass\t1m2s\thttps://example/checks")
    by_sha = jenv("STUB_CHECKS_BY_SHA_JSON", {})
    if sha is not None and sha in by_sha:
        rows = by_sha[sha]
    runs = []
    for line in rows.splitlines():
        cols = line.split("\t")
        if len(cols) < 2:
            continue
        status, conclusion = {"pass": ("completed", "success"), "fail": ("completed", "failure"),
                              "pending": ("in_progress", None), "skipping": ("completed", "skipped"),
                              "cancel": ("completed", "cancelled")}.get(cols[1], ("completed", cols[1]))
        run = {"name": cols[0], "status": status, "conclusion": conclusion,
               "started_at": "2026-10-01T00:00:00Z", "completed_at": "2026-10-01T00:01:02Z" if conclusion else None}
        if len(cols) > 3:
            run["html_url"] = cols[3]
        if len(cols) > 4 and cols[4].isdigit():   # (#1054) the check suite, which names the workflow run
            run["check_suite"] = {"id": int(cols[4])}
        runs.append(run)
    return runs


if path == "/graphql":
    # The draft-state mutations (ready-pr, draft-pr): STUB_GRAPHQL_FAIL=1 is a
    # GraphQL-level refusal (HTTP 200 carrying "errors").
    if E("STUB_GRAPHQL_FAIL") == "1":
        reply(200, {"errors": [{"message": "Resource not accessible"}], "data": None})
    # enqueue-pr (#932): answered by query content. STUB_GH_MERGE_QUEUE is the
    # base branch's queue: on (default), off (no queue) or queued (the PR is in it).
    gq = str(payload().get("query", ""))
    if "enqueuePullRequest" in gq:
        reply(200, {"data": {"enqueuePullRequest": {"mergeQueueEntry": {"id": "MQE_1", "position": 1}}}})
    if "mergeQueue(" in gq:
        mq = E("STUB_GH_MERGE_QUEUE", "on")
        reply(200, {"data": {"repository": {"mergeQueue": None if mq == "off" else {"id": "MQ_1"}},
                             "node": {"isInMergeQueue": mq == "queued"}}})
    reply(200, {"data": {"result": {"pullRequest": {"isDraft": False}}}})

m = re.fullmatch(r"/repos/([^/]+/[^/]+)(/.*)?", path)
if not m:
    reply(404, {"message": "Not Found"})
repo, rest = m.group(1), m.group(2) or ""

# The evidence branch of `evidence-prune` (#817): evprune.py answers its routes.
if E("STUB_EVPRUNE_WORLD") and re.fullmatch(
        r"/(git/ref/heads/talos-evidence|git/trees(/.*)?|git/commits|git/refs/heads/talos-evidence|pulls/\d+|commits)", rest):
    import subprocess
    _ep = subprocess.run([sys.executable, "-I", os.path.join(os.path.dirname(os.path.abspath(__file__)), "evprune.py"),
                          "github", method, url, payload_file], capture_output=True, text=True).stdout.split("\n", 1)
    print(_ep[0])
    print("")
    print(_ep[1].rstrip("\n"))
    sys.exit(0)

# STUB_DESIGN_STATE: labels with their history, see tests/fixtures/design_state.py.
design = None
if E("STUB_DESIGN_STATE"):
    sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "fixtures"))
    sys.dont_write_bytecode = True  # no __pycache__ in the checkout
    import design_state as design

mm = re.fullmatch(r"/issues/(\d+)/events", rest)
if design and method == "GET" and mm:
    fail = E("STUB_DESIGN_EVENTS_FAIL")
    if fail == "down" or (fail == "page2" and query.get("page") == ["2"]):
        reply(502, {"message": "Bad Gateway"})
    if fail == "denied":
        reply(403, {"message": "Resource not accessible by personal access token"})
    if fail == "limited":
        reply(429, {"message": "API rate limit exceeded"})
    if fail == "garbage":
        reply(200, {"message": "moved"})
    paged(design.github_pages(mm.group(1)))
mm = re.fullmatch(r"/issues/(\d+)/labels(?:/(.+))?", rest)
if design and method in ("POST", "DELETE") and mm:
    from urllib.parse import unquote
    gone = [unquote(mm.group(2))] if mm.group(2) else []
    if not design.stage_write(mm.group(1), [] if gone else payload().get("labels", []), gone):
        reply(403, {"message": "Forbidden"})
    reply(200, [{"name": x} for x in design.issue(mm.group(1))["labels"]])

# ── reads ────────────────────────────────────────────────────────────────────
if method == "GET":
    if rest == "" and E("STUB_EVIDENCE_FAIL") == "repo":   # attach-files (#811): the repository read fails
        reply(500, {"message": "Server Error"})
    if rest == "":
        reply(200, {"full_name": repo, "default_branch": "main", "owner": {"login": repo.split("/")[0]},
                    "html_url": "https://github.com/" + repo})
    # attach-files (#776): the evidence branch and its files live in
    # STUB_EVIDENCE_DIR (<dir>/branch exists once the branch does; each committed
    # payload is <dir>/files/<path with / as __>).
    EVID = E("STUB_EVIDENCE_DIR")
    mm = re.fullmatch(r"/git/ref/heads/(.+)", rest)
    if mm and EVID and E("STUB_EVIDENCE_FAIL") == "head" and mm.group(1) == "main":   # (#811) the default branch's head read fails
        reply(500, {"message": "Server Error"})
    if mm and EVID:
        if mm.group(1) == "main" or (mm.group(1) == "talos-evidence" and os.path.exists(os.path.join(EVID, "branch"))):
            reply(200, {"ref": "refs/heads/" + mm.group(1), "object": {"sha": "m" * 40, "type": "commit"}})
        reply(404, {"message": "Not Found"})
    mm = re.fullmatch(r"/contents/(.+)", rest)
    if mm and EVID:
        if os.path.exists(os.path.join(EVID, "files", mm.group(1).replace("/", "__"))):
            reply(200, {"path": mm.group(1), "sha": "f" * 40})
        reply(404, {"message": "Not Found"})
    mm = re.fullmatch(r"/pulls/(\d+)", rest)
    if mm and E("STUB_GH_API_FAIL") == "pr":
        reply(502, {"message": "Bad Gateway"})
    if mm and "STUB_GH_PR_RAW" in os.environ:
        reply_raw(200, E("STUB_GH_PR_RAW"))   # the PR body, verbatim (garbage included)
    if mm:
        n = int(mm.group(1))
        state = E("STUB_PR_STATE", "OPEN")
        pr = pull_of({"number": int(E("STUB_PR_NUMBER", str(n))), "state": state,
                      "title": E("STUB_PR_TITLE", "fix: guard null session"),
                      "body": E("STUB_PR_BODY", "Closes #42"),
                      "headRefName": E("STUB_PR_HEAD_REF_NAME", "pr-branch"),
                      "labels": jenv("STUB_PR_LABELS_JSON", []),
                      "isDraft": E("STUB_PR_DRAFT") == "true"}, repo)
        pr["mergeable"] = mergeable()
        reply(200, pr)
    if rest == "/pulls":
        if E("STUB_GH_API_FAIL") == "prs":
            reply(502, {"message": "Bad Gateway"})
        if E("STUB_GH_PRS_RAW"):
            paged(docs(E("STUB_GH_PRS_RAW")))
        listed = jenv("STUB_PR_LIST", None)
        if listed is None:
            listed = [{"number": 9, "state": "OPEN", "title": "fix: guard null session",
                       "headRefName": "fix/issue-42-guard", "body": "Closes #42"}]
        paged([[pull_of(p, repo) for p in listed]])
    mm = re.fullmatch(r"/pulls/(\d+)/files", rest)
    if mm:
        if E("STUB_GH_API_FAIL") == "pr-files":
            reply(500, {"message": "Server Error"})
        if E("STUB_GH_PR_FILES_RAW"):
            paged(docs(E("STUB_GH_PR_FILES_RAW")))
        files = E("STUB_PR_FILES", "src/auth.js\ntests/auth.test.js").splitlines()
        paged([[{"filename": f, "additions": 0, "deletions": 0} for f in files if f]])
    if rest == "/issues":
        if E("STUB_GH_API_FAIL") == "issues":
            reply(500, {"message": "Server Error"})
        if E("STUB_GH_ISSUES_RAW"):
            paged(docs(E("STUB_GH_ISSUES_RAW")))
        listed = jenv("STUB_ISSUE_LIST", None)
        if listed is None:
            listed = [{"number": 3, "title": "Fix login bug", "labels": [{"name": "pipeline:dev"}], "body": "Body text"}]
        paged([listed])
    mm = re.fullmatch(r"/issues/(\d+)", rest)
    if mm:
        # The single issue's assignees are the ones the same stub serves on the
        # open-issue listing (#1208: a scoped collect reads the issue itself, and
        # the claim filter reads its assignees off that read, so the listing and
        # the single read must agree). STUB_ISSUE_ASSIGNEES_JSON overrides.
        _n, _as = int(mm.group(1)), jenv("STUB_ISSUE_ASSIGNEES_JSON", None)
        if _as is None:
            _as = []
            _listed = jenv("STUB_ISSUE_LIST", None)
            for _it in (_listed if isinstance(_listed, list) else [_listed] if isinstance(_listed, dict) else []):
                if isinstance(_it, dict) and _it.get("number") == _n:
                    _as = _it.get("assignees") or []
                    break
        reply(200, {"number": _n, "state": E("STUB_ISSUE_STATE", "OPEN").lower(),
                    "title": E("STUB_ISSUE_TITLE", "Fix login crash"),
                    "body": E("STUB_EPIC_BODY") or E("STUB_ISSUE_BODY", "stub body"),
                    "labels": [{"name": x} for x in design.issue(_n)["labels"]] if design else jenv("STUB_ISSUE_LABELS_JSON", []),
                    "assignees": _as,
                    **({"user": design.author("login")} if design else {}),
                    "html_url": "https://github.com/%s/issues/%s" % (repo, mm.group(1))})
    mm = re.fullmatch(r"/issues/(\d+)/comments", rest)
    if mm and FIX:
        if fixed("fail-comments-" + mm.group(1)):
            reply(502, {"message": "Bad Gateway"})
        if fixed("comments-%s.json" % mm.group(1)):
            reply_raw(200, open(os.path.join(FIX, "comments-%s.json" % mm.group(1))).read())
        reply(200, [])
    if re.fullmatch(r"/issues/\d+/comments", rest):
        if E("STUB_GH_API_FAIL") == "comments":
            reply(500, {"message": "Server Error"})
        paged(comments_rest())
    mm = re.fullmatch(r"/issues/(\d+)/labels", rest)
    if mm:
        reply(200, jenv("STUB_PR_LABELS_JSON", None) or jenv("STUB_ISSUE_LABELS_JSON", []))
    # ref-checks-required (#928): the commit a sha or branch names.
    # STUB_GH_COMMIT_SHA is its sha (unset: 404, as before); STUB_GH_COMMIT_RAW
    # the body verbatim; STUB_GH_API_FAIL=commit fails the read.
    if re.fullmatch(r"/commits/[^/]+", rest):
        if E("STUB_GH_API_FAIL") == "commit":
            reply(502, {"message": "Bad Gateway"})
        if "STUB_GH_COMMIT_RAW" in os.environ:
            reply_raw(200, E("STUB_GH_COMMIT_RAW"))
        if E("STUB_GH_COMMIT_SHA"):
            reply(200, {"sha": E("STUB_GH_COMMIT_SHA")})
        reply(404, {"message": "Not Found"})
    mm = re.fullmatch(r"/commits/([^/]+)/check-runs", rest)
    if mm:
        if E("STUB_GH_API_FAIL") == "check-runs":   # (#928) the check-run read fails
            reply(502, {"message": "Bad Gateway"})
        runs = pr_checks(mm.group(1))
        paged([{"total_count": len(runs), "check_runs": runs}])
    if re.fullmatch(r"/commits/[^/]+/status", rest):
        reply(200, {"state": "success", "statuses": []})
    if rest == "/actions/runs" and E("STUB_GH_API_FAIL") == "runs":
        reply(500, {"message": "Server Error"})
    if rest == "/actions/runs" and "STUB_GH_RUNS_RAW" in os.environ:
        paged(docs(E("STUB_GH_RUNS_RAW")))   # pre-concatenated pages, as for the other *_RAW
    if rest == "/actions/runs":
        paged([{"total_count": 2, "workflow_runs": [{"id": 111, "conclusion": "failure"},
                                                      {"id": 112, "conclusion": "success"}]}])
    reply(404, {"message": "Not Found"})

# ── writes ───────────────────────────────────────────────────────────────────
body = payload()
mm = re.fullmatch(r"/issues/(\d+)/comments", rest)
if method == "POST" and mm:
    if fixed("fail-post-comment"):
        reply(403, {"message": "Forbidden"})
    cid = E("STUB_COMMENT_ID", "100")
    reply(201, {"id": int(cid), "body": body.get("body", ""),
                "html_url": "https://github.com/%s/issues/%s#issuecomment-%s" % (repo, mm.group(1), cid)})
EVID = E("STUB_EVIDENCE_DIR")
if method == "POST" and rest == "/git/refs" and EVID and E("STUB_EVIDENCE_FAIL") == "branch":   # (#811) the branch cannot be created
    reply(422, {"message": "Reference update failed"})
if method == "POST" and rest == "/git/refs" and EVID:
    open(os.path.join(EVID, "branch"), "w").write(json.dumps(body))
    reply(201, {"ref": body.get("ref", ""), "object": {"sha": body.get("sha", "")}})
mm = re.fullmatch(r"/contents/(.+)", rest)
if method == "PUT" and mm and EVID:
    if E("STUB_EVIDENCE_PUT_FAIL") and E("STUB_EVIDENCE_PUT_FAIL") in mm.group(1):
        # STUB_EVIDENCE_PUT_STATUS / _MESSAGE choose the refusal (#811); 500 "Server Error" by default.
        reply(int(E("STUB_EVIDENCE_PUT_STATUS", "500")), {"message": E("STUB_EVIDENCE_PUT_MESSAGE", "Server Error")})
    os.makedirs(os.path.join(EVID, "files"), exist_ok=True)
    open(os.path.join(EVID, "files", mm.group(1).replace("/", "__")), "w").write(json.dumps(body))
    reply(201, {"content": {"path": mm.group(1), "sha": "f" * 40}})
if method == "POST" and rest == "/issues":
    n = E("STUB_NEW_ISSUE_NUMBER", "42")
    # STUB_ISSUE_COUNTER_FILE (#1127): a per-call counter; the file holds the next
    # number. STUB_CREATE_ISSUE_FAIL_AT=<n> refuses the create that would be <n>.
    counter = E("STUB_ISSUE_COUNTER_FILE")
    if counter:
        n = open(counter).read().strip()
        if n == E("STUB_CREATE_ISSUE_FAIL_AT"):
            reply(422, {"message": "Validation Failed"})
        open(counter, "w").write("%d\n" % (int(n) + 1))
    reply(201, {"number": int(n), "html_url": "https://github.com/%s/issues/%s" % (repo, n)})
# STUB_CLOSE_ISSUE_FAIL=<n> (#1127): the state write of issue <n> is refused.
mm = re.fullmatch(r"/issues/(\d+)", rest)
if method == "PATCH" and mm and E("STUB_CLOSE_ISSUE_FAIL") == mm.group(1):
    reply(403, {"message": "Forbidden"})
if method == "POST" and rest == "/pulls":
    n = E("STUB_NEW_PR_NUMBER", "9")
    reply(201, {"number": int(n), "html_url": "https://github.com/%s/pull/%s" % (repo, n)})
if method == "PUT" and re.fullmatch(r"/pulls/\d+/update-branch", rest):
    if E("STUB_UPDATE_BRANCH_FAIL") == "1":
        reply(409, {"message": "Head branch was modified out of order"})
    reply(202, {"message": "Updating pull request branch"})
if method == "PUT" and re.fullmatch(r"/pulls/\d+/merge", rest):
    reply(200, {"merged": True, "message": "Pull Request successfully merged"})
if method == "DELETE":
    mm = re.fullmatch(r"/issues/(\d+)/labels/.+", rest)
    if mm and fixed("fail-delete-" + mm.group(1)):
        reply(403, {"message": "Forbidden"})
    reply(204, {})
reply(200, {})
