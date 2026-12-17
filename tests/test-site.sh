#!/usr/bin/env bash
# Checks the landing page. Claims are compared with main's README.md and
# docs/reference.md, so fetch origin/main first. Needs git, python3 and node.
set -euo pipefail
cd "$(dirname "$0")/.."

python3 -I - <<'PY'
import json, os, re, struct, subprocess, sys
import xml.etree.ElementTree as ET
from html.parser import HTMLParser

REPO = "https://github.com/benmarte/talos"
GTM = "https://www.googletagmanager.com/gtm.js?id=GTM-TLTQZZ27"
VOID = {"area", "br", "hr", "img", "input", "link", "meta", "source", "stop"}

def read(path):
    assert os.path.isfile(path), "the site has no %s yet" % path
    with open(path, encoding="utf-8") as f:
        return f.read()

def main_doc(path):
    return subprocess.check_output(["git", "show", "origin/main:" + path]).decode()

def site_files():
    out = subprocess.check_output(["git", "ls-files", "--cached", "--others", "--exclude-standard"])
    return [p for p in out.decode().splitlines() if not p.startswith(".talos/") and os.path.exists(p)]

class Node:
    def __init__(self, tag, attrs, parent):
        self.tag, self.attrs, self.parent, self.kids = tag, attrs, parent, []
    def walk(self):
        yield self
        for k in self.kids:
            if isinstance(k, Node):
                yield from k.walk()
    def text(self):
        return "".join(k if isinstance(k, str) else k.text() for k in self.kids)

class Tree(HTMLParser):
    def __init__(self, source):
        super().__init__()
        self.root = self.at = Node("root", {}, None)
        self.feed(source)
    def handle_starttag(self, tag, attrs):
        node = Node(tag, {k: v or "" for k, v in attrs}, self.at)
        self.at.kids.append(node)
        if tag not in VOID:
            self.at = node
    def handle_startendtag(self, tag, attrs):
        self.at.kids.append(Node(tag, {k: v or "" for k, v in attrs}, self.at))
    def handle_endtag(self, tag):
        node = self.at
        while node.parent and node.tag != tag:
            node = node.parent
        if node.parent:
            self.at = node.parent
    def handle_data(self, data):
        self.at.kids.append(data)

def squash(s):
    return " ".join(s.split())

def loads(html):
    """Every URL the browser fetches because the page or stylesheet asks for it."""
    urls = []
    for n in Tree(html).root.walk():
        urls += [n.attrs[a] for a in ("src", "poster", "data") if a in n.attrs]
        urls += [p.split()[0] for p in n.attrs.get("srcset", "").split(",") if p.split()]
        if n.tag == "link":
            rel = set(n.attrs.get("rel", "").lower().split())
            if not (rel & {"canonical", "alternate", "sitemap", "author", "license", "help"}):
                urls.append(n.attrs.get("href", ""))
        elif n.tag in ("use", "image") and "href" in n.attrs:
            urls.append(n.attrs.get("href", ""))
        urls += css_loads(n.attrs.get("style", ""))
        if n.tag == "style":
            urls += css_loads(n.text())
    return urls

def css_loads(css):
    return (re.findall(r"url\(\s*['\"]?([^'\")]+)", css)
            + re.findall(r"@import\s+['\"]([^'\"]+)", css))

def all_loads():
    urls = loads(read("index.html"))
    for p in site_files():
        if p.endswith(".css"):
            urls += css_loads(read(p))
    return urls

def remote(url):
    return bool(re.match(r"\s*(https?:)?//", url, re.I))

def slugs(markdown):
    found, seen, fence = set(), {}, False
    for line in markdown.splitlines():
        if line.startswith("```"):
            fence = not fence
        m = None if fence else re.match(r"#{1,6} +(.*)", line)
        if m:
            slug = re.sub(r"[^\w\- ]", "", m.group(1).strip().lower()).replace(" ", "-")
            n = seen.get(slug, 0)
            seen[slug] = n + 1
            found.add(slug if not n else "%s-%d" % (slug, n))
    return found

def doc_link(href):
    """(file, anchor) for a link to README.md or docs/reference.md on GitHub."""
    m = re.match(re.escape(REPO) + r"(?:/blob/[^/]+/(README\.md|docs/reference\.md))?(?:#(.*))?$", href)
    if not m or not (m.group(1) or m.group(2)):
        return None
    return m.group(1) or "README.md", m.group(2)

def ac1():
    bad = '<img src="https://x.test/a.png"><link href="//x.test/a.css"><link rel="canonical" href="https://x.test/page"><link rel="icon" href="//x.test/favicon.png"><style>@import "http://x.test/b.css";a{background:url(https://x.test/c)}</style>'
    assert len([u for u in loads(bad) if remote(u)]) == 5, "the detector misses a remote load"
    hits = [u for u in all_loads() if remote(u) and u != GTM]
    assert not hits, "loads from another origin: %s" % hits

def ac2():
    root = Tree(read("index.html")).root
    ids = {n.attrs["id"] for n in root.walk() if "id" in n.attrs}
    local = [u for u in all_loads() if not remote(u) and not u.startswith(("data:", "#"))]
    assert any(u.endswith(".css") for u in local) and any(u.endswith(".js") for u in local), "no local CSS and JS"
    links = [n.attrs["href"] for n in root.walk() if n.tag == "a" and "href" in n.attrs]
    local += [h for h in links if not re.match(r"[a-z]+:|#|//", h)]
    missing = [u for u in local if not os.path.isfile(re.split(r"[?#]", u)[0])]
    assert not missing, "missing local files: %s" % missing
    broken = [h for h in links if h.startswith("#") and h[1:] not in ids]
    assert not broken, "broken in-page links: %s" % broken
    heads = {f: slugs(main_doc(f)) for f in ("README.md", "docs/reference.md")}
    assert "nope" not in heads["README.md"] and "status-line" in heads["README.md"], "heading slugs"
    docs = [doc_link(h) for h in links if doc_link(h)]
    assert docs, "no links to README.md or docs/reference.md"
    bad = [(f, a) for f, a in docs if a not in (None, "readme") and a not in heads[f]]
    assert not bad, "no such heading on main: %s" % bad

def names(readme, label):
    line = re.search(r"^- \*\*%s:\*\* (.*)$" % label, readme, re.M).group(1)
    line = re.sub(r"\([^)]*\)", "", line).rstrip(". ")
    out = set()
    for part in re.split(r"[,;]| and | or ", line):
        part = re.sub(r"^(or|and) | natively$| as the stage runner$", "", part.strip()).strip()
        if part:
            key = [k for k in ("plan.md", "command", "agentic CLI") if k in part]
            out.add({"agentic CLI": "any agentic CLI"}.get(key[0], key[0]) if key else part)
    return out

def ac3():
    root = Tree(read("index.html")).root
    nodes = list(root.walk())
    claims = [n for n in nodes if "data-claim" in n.attrs]
    for n in claims:
        assert any(doc_link(k.attrs.get("href", "")) and doc_link(k.attrs["href"])[1] for k in n.walk()), \
            "claim without a docs section link: %r" % squash(n.text())[:60]
    for n in nodes:
        if n.tag in ("h1", "h2", "h3"):
            up = n
            while up and "data-claim" not in up.attrs:
                up = up.parent
            assert up, "heading outside a linked claim: %r" % squash(n.text())
    readme, ref = main_doc("README.md"), main_doc("docs/reference.md")
    listed = lambda kind: {n.attrs["data-item"] for n in nodes if n.attrs.get("data-list") == kind}
    others = re.search(r"^\| other \(([^)]*?),? *\.\.\.\)", ref, re.M).group(1)
    for kind, want in (("tracker", names(readme, "Trackers")), ("sink", names(readme, "Notifications")),
                       ("harness", names(readme, "Harnesses") | {o.strip() for o in others.split(",")})):
        assert listed(kind) == want, "%s list is %s, main says %s" % (kind, sorted(listed(kind)), sorted(want))

    section = ref.split("\n### The status line\n")[1].split("\n### ")[0]
    table = {}
    for harness, shown, how in re.findall(r"^\| ([a-z, ]+) \| (yes|tmux fallback) \| (.*) \|$", section, re.M):
        for h in harness.split(", "):
            table[h] = ("wired" if shown == "yes" else "tmux", how)
    assert len(table) >= 8, "per-harness table not found"
    shown = {n.attrs["data-harness"]: n for n in nodes if "data-harness" in n.attrs}
    assert {h: n.attrs.get("data-line") for h, n in shown.items()} == {h: v[0] for h, v in table.items()}, \
        "status-line harness claims differ from the table: %s" % sorted(shown)
    line = re.search(r"^talos #7 stage: qa .*$", section, re.M).group(0)
    command = re.search(r"`(set -g status-right [^`]*)`", table["codex"][1]).group(1).replace("<TALOS_HOME>", "~/.talos")
    bars = [n for n in nodes if "status-bar" in n.attrs.get("class", "").split()]
    assert len(bars) == 1 and line in squash(bars[0].text()), "want one status-line mockup showing the real line"
    hero = [n for n in nodes if "term-line" in n.attrs.get("class", "").split()]
    assert hero and all(line in squash(n.text()) for n in hero), "the hero status line is not the real line"
    tmux = [n for n in nodes if n.attrs.get("data-fallback") == "tmux"]
    assert len(tmux) == 1, "want one tmux fallback block"
    text = squash(tmux[0].text())
    assert command in text and "bash ~/.talos/scripts/talos-status.sh --line" in text, "tmux and manual commands"
    assert line not in text, "the tmux block shows the line as built in"
    for h, n in shown.items():
        up = n
        while up is not None and up is not tmux[0]:
            up = up.parent
        assert (up is not None) == (table[h][0] == "tmux"), "%s is listed under the wrong status-line group" % h

def css_rules(css, inside=()):
    """(enclosing preludes, declarations) for every rule block."""
    css = re.sub(r"/\*.*?\*/", "", css, flags=re.S)
    i = 0
    while "{" in css[i:]:
        j = css.index("{", i)
        depth, k = 1, j + 1
        while depth:
            depth += {"{": 1, "}": -1}.get(css[k], 0)
            k += 1
        prelude, body = css[i:j].split(";")[-1].strip(), css[j + 1:k - 1]
        if "{" in body:
            yield inside + (prelude,), ""
            yield from css_rules(body, inside + (prelude,))
        else:
            yield inside + (prelude,), body
        i = k

def moving(css):
    out, still = [], []
    for chain, body in css_rules(css):
        animates = chain[-1].startswith("@keyframes") or re.search(
            r"(^|[;\s])(animation[\w-]*|transition[\w-]*|scroll-behavior)\s*:", body)
        if animates:
            ok = any("prefers-reduced-motion" in p and "no-preference" in p for p in chain)
            (out if ok else still).append(chain)
    return out, still

NODE = r"""
const reduce = process.argv[1] === 'reduce', heard = [];
let timers = 0, cleared = 0;
function el() {
  return {addEventListener: (t, f) => heard.push([t, f]), querySelector: el, querySelectorAll: () => [el(), el()],
    getElementById: el, closest: el, classList: {add() {}, remove() {}, toggle() {}, contains: () => false},
    setAttribute() {}, removeAttribute() {}, getAttribute: () => '', scrollTo() {}, contains: () => false,
    getBoundingClientRect: () => ({left: 0}), scrollLeft: 0, clientWidth: 100, offsetLeft: 0};
}
global.document = el(); document.documentElement = el();
global.window = global; window.matchMedia = q => ({matches: q.includes('reduce') === reduce, addEventListener() {}});
global.setInterval = () => ++timers; global.clearInterval = () => cleared++; global.setTimeout = () => 0;
require(require('path').resolve('site.js'));
const paused = ['mouseenter', 'focusin'].every(type => {
  const before = cleared; heard.filter(h => h[0] === type).forEach(h => h[1]({})); return cleared > before;
});
console.log(timers > 0, paused);
"""

def ac4():
    assert moving("a{transition:all 1s}")[1] and moving("@keyframes x{to{opacity:1}}")[1], "the detector misses motion"
    html = read("index.html")
    root = Tree(html).root
    css = "".join(read(p) for p in site_files() if p.endswith(".css"))
    css += "".join(n.text() for n in root.walk() if n.tag == "style")
    animated, still = moving(css)
    assert animated and not still, "motion outside prefers-reduced-motion: no-preference: %s" % still
    assert not re.search(r"<animate|style=\"[^\"]*(animation|transition)", html), "inline motion"
    js = read("site.js")
    added = re.findall(r"innerHTML|outerHTML|insertAdjacent|createElement|createTextNode|document\.write|appendChild|\.animate\(", js)
    assert not added, "script adds content or motion: %s" % added
    slides = [n for n in root.walk() if "slide" in n.attrs.get("class", "").split()]
    images = [k.attrs.get("src") for s in slides for k in s.walk() if k.tag == "img"]
    assert images == ["img/%s.png" % n for n in ("dashboard-fleet", "project-map-browser", "settings-page", "buzz-fleet")], \
        "carousel slides in the HTML: %s" % images
    assert "scroll-snap-type" in css and re.search(r"overflow-x\s*:\s*auto", css), "no scroll without JS"
    run = lambda mode: subprocess.check_output(["node", "-e", NODE, mode]).decode().split()
    assert run("motion") == ["true", "true"], "no auto-advance, or no pause on hover and focus"
    assert run("reduce")[0] == "false", "auto-advances under reduced motion"

def ac5():
    files = site_files()
    scripts = [p for p in files if re.search(r"\.[cm]?js$", p)]
    assert scripts == ["site.js"], "only the site's own script: %s" % scripts
    assert os.path.getsize("site.js") < 20 * 1024, "site.js is 20 KB or more"
    assert not [p for p in files if "node_modules" in p or p.endswith(("package.json", ".min.css", ".woff", ".woff2"))], \
        "third-party files"
    page = {"index.html"} | {u.split("?")[0] for u in all_loads() if os.path.isfile(u.split("?")[0])}
    page |= {p for p in files if p.startswith("img/")}
    weight = sum(os.path.getsize(p) for p in page)
    assert weight < 2 * 1024 * 1024, "page weight is %d bytes" % weight

def png_size(path):
    with open(path, "rb") as f:
        head = f.read(24)
    assert head[:8] == b"\x89PNG\r\n\x1a\n", "%s is not a PNG" % path
    return struct.unpack(">II", head[16:24])

def profile_json():
    root = Tree(read("index.html")).root
    blocks = [n for n in root.walk() if "data-json" in n.attrs]
    assert len(blocks) == 1, "want one highlighted JSON block"
    text = blocks[0].text()
    data = json.loads(text)
    assert text == json.dumps(data, indent=2), "the JSON is not formatted with a 2-space indent"
    plain = [k for k in blocks[0].kids if isinstance(k, str) and k.strip()]
    assert not plain, "JSON text outside a highlight span: %r" % plain[:3]
    def tokens(v):
        if isinstance(v, (dict, list)):
            items = v.items() if isinstance(v, dict) else enumerate(v)
            yield "j-p", "{[" [isinstance(v, list)]
            for i, (k, val) in enumerate(items):
                if i:
                    yield "j-p", ","
                if isinstance(v, dict):
                    yield "j-key", json.dumps(k)
                    yield "j-p", ":"
                yield from tokens(val)
            yield "j-p", "}]" [isinstance(v, list)]
        elif isinstance(v, str):
            yield "j-str", json.dumps(v)
        elif v is None or isinstance(v, bool):
            yield "j-lit", json.dumps(v)
        else:
            yield "j-num", json.dumps(v)
    spans = [(n.attrs.get("class"), n.text()) for n in blocks[0].walk() if n.tag == "span"]
    assert spans == list(tokens(data)), "a JSON token has the wrong highlight class"
    section = main_doc("docs/reference.md").split("\n### Profiles\n")[1].split("\n### ")[0]
    example = re.search(r"```json\n(.*?)```", section, re.S).group(1)
    assert data == json.loads(example), "the profile example differs from docs/reference.md's"

def teams():
    root = Tree(read("index.html")).root
    sec = [n for n in root.walk() if n.attrs.get("id") == "teams"]
    assert len(sec) == 1, "no teams section"
    ref = main_doc("docs/reference.md")
    codes = [squash(n.text()) for n in sec[0].walk() if n.tag == "code"]
    for c in codes + [squash(n.text()) for n in sec[0].walk() if n.tag == "small" and n.text().startswith("talos.sh")]:
        m = re.match(r"([a-z_]+\.[a-z_]+): (\S+)$", c)
        if m:
            rows = [r for r in ref.splitlines() if r.startswith("| `%s` |" % m.group(1))]
            assert any("`%s`" % m.group(2) in r for r in rows), "config value not in its table row: %s" % c
            continue
        if re.fullmatch(r"[a-z_]+\.[a-z_]+", c):
            assert any(r.startswith("| `%s` |" % c) for r in ref.splitlines()), "unknown config key: %s" % c
            continue
        m = re.match(r"talos\.sh ([a-z-]+)", c)
        assert m and ("talos.sh %s" % m.group(1)) in ref, "unknown command in the teams section: %s" % c
    summary = [n for n in sec[0].walk() if "data-summary" in n.attrs]
    assert len(summary) == 1, "no state summary mockup"
    lines = summary[0].text().splitlines()
    assert [l.split(":")[0] for l in lines] == ["where=in flight", "where=waiting", "where=next", "where=theirs",
                                                 "where=unassigned"], "summary lines out of order"
    for l in lines:
        assert "`%s: " % l.split(":")[0] in ref, "summary line not in main's docs: %s" % l
    assert re.fullmatch(r"where=theirs: (#\d+ \(@[a-z]+\), )*#\d+ \(@[a-z]+\)", lines[3]), "theirs line format"

def seo():
    root = Tree(read("index.html")).root
    nodes = list(root.walk())
    meta, links = {}, []
    for n in nodes:
        if n.tag == "meta":
            key = n.attrs.get("property") or n.attrs.get("name")
            if key:
                meta[key] = n.attrs.get("content", "")
        elif n.tag == "link":
            links.append(n)
    canonical = "https://benmarte.github.io/talos/"
    title = " ".join(squash(n.text()) for n in nodes if n.tag == "title").strip()
    desc = meta.get("description", "")
    assert 20 <= len(title) <= 70, "title length is %d" % len(title)
    assert 50 <= len(desc) <= 170, "description length is %d" % len(desc)
    assert meta.get("robots") == "index, follow", "robots meta"
    assert any(n.attrs.get("name") == "theme-color" for n in nodes if n.tag == "meta"), "theme-color"
    assert meta.get("og:type") == "website" and meta.get("og:site_name") == "Talos", "og basics"
    assert meta.get("og:title") == title, "og:title must match title"
    assert meta.get("og:description") == desc, "og:description must match description"
    assert meta.get("og:url") == canonical, "og:url"
    assert meta.get("og:image") == canonical + "img/og-card.png", "og:image"
    assert meta.get("og:image:width") == "1200" and meta.get("og:image:height") == "630", "og:image size tags"
    assert meta.get("og:image:type") == "image/png" and meta.get("og:image:alt"), "og:image details"
    assert meta.get("twitter:card") == "summary_large_image", "twitter card"
    assert meta.get("twitter:title") == title and meta.get("twitter:description") == desc, "twitter text"
    assert meta.get("twitter:image") == canonical + "img/og-card.png" and meta.get("twitter:image:alt"), "twitter image"
    rels = {}
    for n in links:
        rels.setdefault(n.attrs.get("rel", ""), []).append(n.attrs.get("href", ""))
    assert rels.get("canonical") == [canonical], "canonical link: %s" % rels.get("canonical")
    assert "favicon.svg" in rels.get("icon", []), "svg favicon link"
    assert "favicon-32x32.png" in rels.get("icon", []) and "favicon-16x16.png" in rels.get("icon", []), "png favicon links"
    assert "favicon.ico" in rels.get("icon", []), "ico favicon link"
    assert rels.get("apple-touch-icon") == ["apple-touch-icon.png"], "apple touch icon link"
    assert rels.get("manifest") == ["site.webmanifest"], "manifest link"
    for p, size in (("favicon-16x16.png", (16, 16)), ("favicon-32x32.png", (32, 32)),
                    ("apple-touch-icon.png", (180, 180)), ("img/icon-192.png", (192, 192)),
                    ("img/icon-512.png", (512, 512)), ("img/og-card.png", (1200, 630))):
        assert os.path.isfile(p), "missing %s" % p
        assert png_size(p) == size, "%s is %s, want %s" % (p, png_size(p), size)
    with open("favicon.ico", "rb") as f:
        ico = f.read(6)
    assert ico == b"\x00\x00\x01\x00\x03\x00", "favicon.ico is not a 3-image ICO"
    manifest = json.loads(read("site.webmanifest"))
    assert manifest.get("start_url") == canonical, "manifest start_url"
    icons = {(i.get("src"), i.get("sizes")) for i in manifest.get("icons", [])}
    assert ("img/icon-192.png", "192x192") in icons and ("img/icon-512.png", "512x512") in icons, "manifest icons"
    robots = read("robots.txt")
    assert "User-agent: *" in robots and "Allow: /" in robots, "robots.txt"
    assert "Sitemap: " + canonical + "sitemap.xml" in robots, "robots sitemap"
    tree = ET.fromstring(read("sitemap.xml"))
    locs = [e.text for e in tree.findall("sm:url/sm:loc", {"sm": "http://www.sitemaps.org/schemas/sitemap/0.9"})]
    assert locs == [canonical], "sitemap locs: %s" % locs
    types = set()
    for n in nodes:
        if n.tag == "script" and n.attrs.get("type") == "application/ld+json":
            block = json.loads(n.text())
            for item in block.get("@graph", [block]):
                types.add(item.get("@type"))
                if item.get("@type") in ("WebSite", "SoftwareApplication"):
                    assert item.get("url") == canonical, "JSON-LD url"
    assert {"WebSite", "SoftwareApplication"} <= types, "JSON-LD types: %s" % sorted(types)

def analytics():
    root = Tree(read("index.html")).root
    head = next((n for n in root.walk() if n.tag == "head"), None)
    assert head is not None, "no head"
    scripts = [n for n in head.walk() if n.tag == "script"]
    tags = [n for n in scripts if n.attrs.get("src") == GTM]
    assert len(tags) == 1 and "async" in tags[0].attrs, "Google tag script (async) missing from head"
    text = re.sub(r"\s+", " ", "".join(n.text() for n in scripts))
    for needle in ("window.dataLayer = window.dataLayer || []",
                   "function gtag(){dataLayer.push(arguments);}",
                   "gtag('js', new Date());"):
        assert needle in text, "Google tag init missing %r" % needle

def decls(body):
    return {k.lower(): squash(v).lower() for k, v in re.findall(r"([\w-]+)\s*:\s*([^;]+)", body)}

def rule(css, sel):
    """Declarations of the top-level rules that name selector sel."""
    out = {}
    for chain, body in css_rules(css):
        if len(chain) == 1 and sel in [squash(s) for s in chain[0].split(",")]:
            out.update(decls(body))
    return out

def panel_sels(prelude):
    """Selectors in prelude whose subject is .panel or .switch-panels."""
    return [squash(s) for s in prelude.split(",")
            if re.search(r"\.(switch-panels|panel)(?![\w-])", re.split(r"[\s>+~]+", s.strip())[-1])]

def hides(d):
    return d.get("visibility") == "hidden" or d.get("display") == "none"

def one_cell(d):
    return re.sub(r"\s", "", d.get("grid-area", "")) == "1/1" or (d.get("grid-row") == "1" and d.get("grid-column") == "1")

def ac6():
    root = Tree(read("index.html")).root
    cls = lambda n, c: c in n.attrs.get("class", "").split()
    box = [n for n in root.walk() if n.attrs.get("id") == "switch"]
    assert len(box) == 1, "no #switch"
    wraps = [n for n in box[0].walk() if cls(n, "switch-panels")]
    assert len(wraps) == 1, "want one .switch-panels inside #switch, found %d" % len(wraps)
    held = [k.attrs.get("id") for k in wraps[0].kids if isinstance(k, Node) and cls(k, "panel")]
    every = [n.attrs.get("id") for n in root.walk() if cls(n, "panel")]
    assert held == every == ["p-llm", "p-harness", "p-tracker"], "panels held %s of %s" % (held, every)
    css = read("site.css")
    assert not one_cell({"grid-area": "2/1"}), "the cell detector"
    assert rule(css, ".js .switch-panels").get("display") == "grid", ".js .switch-panels is not a grid"
    assert one_cell(rule(css, ".js .panel")), ".js .panel is not placed in grid cell 1/1"
    gone = [s for chain, body in css_rules(css) for s in panel_sels(chain[-1])
            if s.startswith(".js ") and decls(body).get("display") == "none"]
    assert not gone, "a .js .panel rule still sets display:none: %s" % gone

def ac7():
    css = read("site.css")
    assert not hides({"opacity": "0"}), "the hiding detector"
    off, on = rule(css, ".js .panel"), rule(css, ".js .panel.active")
    assert hides(off), "an inactive panel is not hidden by visibility or display: %s" % off
    back = on.get("visibility") == "visible" if off.get("visibility") == "hidden" else on.get("display", "none") != "none"
    assert back and not hides(on), "the active panel is not shown again: %s" % on

def unscoped(css):
    layout = r"(^|;)\s*(display\s*:\s*(none|grid)|visibility\s*:\s*hidden|grid-[\w-]+\s*:|position\s*:\s*absolute)"
    return [s for chain, body in css_rules(css) if re.search(layout, body)
            for s in panel_sels(chain[-1]) if not s.startswith(".js ")]

def ac8():
    assert unscoped(".panel{display:none}") and not unscoped(".js .panel{display:none}"), "the scope detector"
    bad = unscoped(read("site.css"))
    assert not bad, "panel layout rules outside .js: %s" % bad

failed = 0
for label, check in (("AC1 loads nothing from another origin except the Google tag", ac1),
                     ("AC2 local files and doc anchors exist", ac2),
                     ("AC3 claims link to docs and lists match main", ac3),
                     ("AC4 motion is opt-in and content is in the HTML", ac4),
                     ("AC5 no third-party library and under 2 MB", ac5),
                     ("SEO metadata, icons and share card", seo),
                     ("Profile example is formatted, highlighted JSON from main", profile_json),
                     ("Teams section uses commands, keys and output from main", teams),
                     ("Google tag is in head", analytics),
                     ("AC6 switch panels share one grid cell", ac6),
                     ("AC7 inactive switch panels are hidden from tab order and readers", ac7),
                     ("AC8 panel stacking is scoped under .js so the no-JS page shows every panel", ac8)):
    try:
        check()
        print("ok   " + label)
    except Exception as e:
        failed += 1
        print("FAIL %s: %s" % (label, e))
sys.exit(1 if failed else 0)
PY
