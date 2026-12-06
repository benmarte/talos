#!/usr/bin/env python3
"""talos-ui.py -- the shared design system for Talos's two HTML surfaces.

talos-map.py (the project map + the Fleet index) and talos-settings.py (the
settings server) import CSS and small markup/JS helpers from here, so the two
pages cannot drift: one token block, one component set, one palette.

Fully offline: system font stacks only, no external URLs, no webfonts. The map
page keeps its script-free CSP (default-src 'none'), so its theme switch is
CSS-only (:target fragments, which survive the page's meta refresh); the
settings page may run scripts and uses SHARED_JS for a persisted theme toggle,
a toast, and the header profile chip (which drives the page's existing
activate/save checks -- it adds no endpoint and weakens no check).

Palette: the status pair fail/redo is colorblind-validated (deutan and normal
separation), never color-alone -- every state also carries a word.
"""

import re

# The gear icon in one place: talos-map.py puts it in the map page's gear
# dropdown, and talos-settings.py reuses it for the settings link it serves in
# that dropdown's place (#1213).
GEAR_SVG = ('<svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" '
            'stroke-width="1.5" aria-hidden="true">'
            '<circle cx="8" cy="8" r="2.4"/>'
            '<path d="M8 1.5v2M8 12.5v2M1.5 8h2M12.5 8h2M3.4 3.4l1.4 1.4M11.2 11.2l1.4 1.4'
            'M12.6 3.4l-1.4 1.4M4.8 11.2l-1.4 1.4"/></svg>')
# The map page wraps its gear dropdown in these markers so the settings server
# can find and replace exactly that block when it serves the page (#1213).
GEAR_OPEN = "<!--talos:gear-->"
GEAR_CLOSE = "<!--/talos:gear-->"
GEAR_RE = re.compile(r"<!--talos:gear-->.*?<!--/talos:gear-->", re.DOTALL)

FONT = ('--sans:ui-sans-serif,-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;'
        '--mono:ui-monospace,"SF Mono",SFMono-Regular,Menlo,Consolas,monospace')

# Light is the bare :root; dark applies under prefers-color-scheme unless the
# embedder pins light, under an explicit data-theme="dark", and (map only)
# under the #ui-dark fragment target.
TOKENS_LIGHT = (
    "--bg:#f4f4f7;--bg-2:#eceef4;--panel:#ffffff;--panel-2:#f7f8fb;--raised:#eef0f6;"
    "--ink:#171a26;--muted:#5b6070;--faint:#9aa0b0;--line:#e3e5ee;--line-2:#cdd1e0;"
    "--accent:#4f5ff0;--accent-2:#3d4ee0;--accent-ink:#3a49c8;--accent-bg:rgba(79,95,240,.10);"
    "--glow:0 0 0 1px rgba(79,95,240,.35),0 4px 18px -6px rgba(79,95,240,.35);"
    "--done:#188a4e;--done-bg:#e2f4e9;--fail:#b3261e;--fail-bg:#fbe4e2;"
    "--redo:#9a6b00;--redo-bg:#f8eed6;--rail:#c98a00;"
    "--todo:#d4d7e3;--todo-bg:#eceef5;--bar:#c9d2ea;"
    "--env:#7a3fc9;--env-bg:#f0e7fb;--prof:#0d8a7c;--prof-bg:#e0f4f1;"
    "--sh:0 1px 2px rgba(23,26,38,.06);--sh-2:0 10px 30px -12px rgba(23,26,38,.22);"
    "--r:14px;--r-md:9px;--r-sm:6px;" + FONT)

TOKENS_DARK = (
    "--bg:#131311;--bg-2:#12131a;--panel:#1c1c19;--panel-2:#212120;--raised:#20232f;"
    "--ink:#eceae4;--muted:#9b998f;--faint:#6c6a62;--line:#2d2c27;--line-2:#3b3934;"
    "--accent:#8ab0f5;--accent-2:#5f6ef7;--accent-ink:#a9c6f8;--accent-bg:rgba(108,122,255,.14);"
    "--glow:0 0 0 1px rgba(124,140,255,.35),0 4px 24px -6px rgba(95,110,247,.45);"
    "--done:#6cc28f;--done-bg:#1d3326;--fail:#ef7b6d;--fail-bg:#3a1d1a;"
    "--redo:#e8bf4a;--redo-bg:#332a12;--rail:#f0c23c;"
    "--todo:#4a4842;--todo-bg:#262521;--bar:#33415a;"
    "--env:#c3aef0;--env-bg:#2b2340;--prof:#7fd1c8;--prof-bg:#14312e;"
    "--sh:0 1px 2px rgba(0,0,0,.35);--sh-2:0 12px 40px -12px rgba(0,0,0,.65);"
    "color-scheme:dark;" + FONT)

# The dark block, wrapped for each page's mechanism.
def dark_rules(selector):
    return ":root%s{%s}" % (selector, TOKENS_DARK)

# The light tokens are the bare :root; each page composes its own dark rules
# (the map adds fragment targets, since it has no scripts).
BASE = (
    "\n:root{%s}" % TOKENS_LIGHT +
    "*{box-sizing:border-box}"
    "body{margin:0;background:var(--bg);color:var(--ink);font:13.5px/1.55 var(--sans);padding-left:max(16px,env(safe-area-inset-left,0px));padding-right:max(16px,env(safe-area-inset-right,0px));-webkit-font-smoothing:antialiased}"
    "a{color:var(--accent);text-decoration:none}a:hover{text-decoration:underline}"
    ":focus-visible{outline:2px solid var(--accent);outline-offset:2px;border-radius:var(--r-sm)}"
    "[hidden]{display:none!important}"
    "h1,h2,h3{letter-spacing:-.01em;margin:0}"
    "@media (prefers-reduced-motion:reduce){*{transition:none!important;animation:none!important}}")

COMPONENTS = (
    ".mono{font-family:var(--mono);font-variant-numeric:tabular-nums}"
    ".pill{display:inline-flex;align-items:center;gap:6px;padding:2px 10px;border-radius:999px;font-size:11.5px;font-weight:650;white-space:nowrap;max-width:100%;overflow-wrap:anywhere}"
    ".pill i,.dot{flex:none;width:7px;height:7px;border-radius:50%;background:currentColor}"
    ".pill.done,.v-ok{color:var(--done)}"
    ".livepill{display:inline-flex;align-items:center;gap:7px;padding:3px 12px;border-radius:999px;font-size:12px;font-weight:650;background:var(--done-bg);color:var(--done)}"
    ".livepill i{box-shadow:0 0 8px currentColor;animation:pulse 2.2s ease-in-out infinite}"
    "@keyframes pulse{50%{opacity:.35}}"
    ".chip{display:inline-block;padding:1px 8px;border-radius:var(--r-sm);font:650 10.5px var(--sans);letter-spacing:.03em}"
    ".chip.env{background:var(--env-bg);color:var(--env)}.chip.profile{background:var(--prof-bg);color:var(--prof)}"
    ".chip.project{background:var(--accent-bg);color:var(--accent-ink)}.chip.global{background:var(--todo-bg);color:var(--muted)}"
    ".chip.default{border:1px dashed var(--line-2);color:var(--faint)}"
    ".panel{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);box-shadow:var(--sh)}"
    ".btn{border:1px solid var(--line-2);background:var(--panel-2);color:var(--ink);font:650 12.5px var(--sans);padding:6px 14px;border-radius:var(--r-md);cursor:pointer;transition:box-shadow .15s,border-color .15s}"
    ".btn:hover{border-color:var(--accent);box-shadow:var(--glow)}"
    ".btn.primary{background:var(--accent-2);color:#fff;border-color:transparent}"
    ".btn.mini{padding:3px 10px;font-size:12px}"
    ".btn[disabled]{opacity:.45;cursor:default;box-shadow:none}"
    ".kpis{display:grid;grid-template-columns:repeat(auto-fit,minmax(150px,1fr));gap:12px;margin-bottom:20px}"
    ".kpi{padding:16px 18px;position:relative;overflow:hidden}"
    ".kpi b{display:block;font:650 26px/1.15 var(--mono);font-variant-numeric:tabular-nums;letter-spacing:-.02em}"
    ".kpi span{font-size:11.5px;color:var(--muted);font-weight:600}"
    ".kpi::after{content:\"\";position:absolute;right:-20px;top:-20px;width:90px;height:90px;border-radius:50%;background:radial-gradient(circle,var(--accent-bg),transparent 70%)}"
    ".cards{display:grid;grid-template-columns:repeat(auto-fit,minmax(260px,1fr));gap:12px}"
    ".card{padding:16px 18px;display:flex;flex-direction:column;gap:7px;position:relative;overflow:hidden}"
    ".card h3{font:700 14px var(--mono);display:flex;align-items:center;gap:8px;flex-wrap:wrap}"
    ".card p{margin:0;font-size:12.5px;color:var(--muted)}"
    ".card .foot{display:flex;gap:8px;align-items:center;margin-top:auto;padding-top:8px}"
    ".card.active{border-color:var(--accent);box-shadow:var(--glow)}"
    ".card.active::before{content:\"\";position:absolute;inset:0 0 auto;height:2px;background:linear-gradient(90deg,var(--accent),var(--prof),transparent)}"
    ".section{margin:24px 0 10px;display:flex;align-items:center;gap:12px}"
    ".section h2{font:700 11px var(--sans);letter-spacing:.15em;text-transform:uppercase;color:var(--faint)}"
    ".section .rule{flex:1;height:1px;background:linear-gradient(90deg,var(--line),transparent)}"
    ".section .tag{font:11px var(--mono);color:var(--faint)}"
    "table{width:100%;border-collapse:collapse;font-size:13px}"
    "th{text-align:left;font:700 10.5px var(--sans);text-transform:uppercase;letter-spacing:.12em;color:var(--faint);padding:10px 12px;border-bottom:1px solid var(--line)}"
    "td{padding:10px 12px;border-bottom:1px solid var(--line);vertical-align:top}"
    "tbody tr:last-child td{border-bottom:0}"
    "tbody tr:hover td{background:var(--panel-2)}"
    ".muted{color:var(--muted)}.nw{white-space:nowrap}"
    "td.num,th.num{text-align:right;white-space:nowrap;font-variant-numeric:tabular-nums;font-family:var(--mono)}"
    ".meter{height:6px;border-radius:3px;background:var(--todo-bg);overflow:hidden;margin-bottom:6px}"
    ".meter i{display:block;height:100%;border-radius:3px;background:linear-gradient(90deg,var(--accent-2),var(--prof))}"
    ".tbar{width:110px;height:6px;border-radius:3px;background:var(--todo-bg);overflow:hidden}"
    ".tbar i{display:block;height:100%;border-radius:3px;background:linear-gradient(90deg,var(--accent-2),var(--prof));opacity:.85}"
    # dropdown: <details> on script-free pages, .dd.open on the settings page
    ".dd{position:relative}"
    ".dd-btn{display:inline-flex;align-items:center;gap:9px;border:1px solid var(--line);background:var(--panel);border-radius:var(--r-md);padding:7px 12px;font:650 13px var(--sans);color:var(--ink);cursor:pointer;box-shadow:var(--sh)}"
    ".dd-btn:hover{border-color:var(--accent)}"
    ".dd-btn .caret{width:0;height:0;border:4px solid transparent;border-top-color:var(--muted);margin-top:3px}"
    "details.dd summary{list-style:none}"
    "details.dd summary::-webkit-details-marker{display:none}"
    ".dd-panel,.dd summary+.ddp{position:absolute;top:calc(100% + 6px);left:0;z-index:40;min-width:300px;max-width:min(420px,92vw);background:var(--panel);border:1px solid var(--line-2);border-radius:var(--r);box-shadow:var(--sh-2);padding:8px;display:block}"
    "details.dd:not([open]) .ddp{display:none}"
    ".ddp .hint{font-size:10px;font-weight:700;letter-spacing:.14em;text-transform:uppercase;color:var(--faint);padding:6px 10px 4px}"
    ".ddp a.item,.ddp button.item{display:flex;align-items:center;gap:10px;width:100%;text-align:left;border:0;background:none;color:var(--ink);font:550 13px var(--sans);padding:8px 10px;border-radius:var(--r-md);cursor:pointer;text-decoration:none}"
    ".ddp a.item:hover,.ddp button.item:hover{background:var(--panel-2);text-decoration:none}"
    ".ddp .item.cur{background:var(--accent-bg)}"
    ".ddp .nm{font-family:var(--mono);font-size:12.5px;font-weight:600;min-width:0;white-space:normal;overflow-wrap:anywhere}"
    ".ddp .meta{margin-left:auto;display:flex;gap:7px;align-items:center;font-size:11px;color:var(--faint)}"
    ".ddp .sep{height:1px;background:var(--line);margin:6px 4px}"
    ".ddp .foot{padding:8px 10px 4px;font-size:11.5px;color:var(--faint)}"
    # theme switch: links (map, :target) or buttons (settings, JS)
    ".themes{display:inline-flex;gap:2px;border:1px solid var(--line);border-radius:999px;padding:3px;background:var(--panel)}"
    ".themes a,.themes button{border:0;background:none;color:var(--muted);font:600 11.5px var(--sans);padding:3px 10px;border-radius:999px;cursor:pointer;text-decoration:none}"
    ".themes a:hover,.themes button:hover{color:var(--ink);text-decoration:none}"
    ".themes a:target,.themes button.on{background:var(--accent-bg);color:var(--accent-ink)}"
    # toast (settings only)
    "#toast{position:fixed;bottom:22px;left:50%;transform:translate(-50%,16px);z-index:60;opacity:0;pointer-events:none;background:var(--ink);color:var(--bg);font:600 12.5px var(--sans);padding:10px 18px;border-radius:999px;box-shadow:var(--sh-2);transition:opacity .18s,transform .18s;max-width:88vw}"
    "#toast.show{opacity:1;transform:translate(-50%,0)}")

# The map page's own classes (names kept from the pre-redesign page so the
# data layer and its tests are untouched).
MAP_CSS = (BASE +
    # CSS-only theme override: the fragment survives the page's meta refresh.
    "@media (prefers-color-scheme:dark){:root:not([data-theme=\"light\"]):not(:has(#ui-light:target)){%s;color-scheme:dark}}" % TOKENS_DARK +
    ":root[data-theme=\"dark\"]{%s;color-scheme:dark}" % TOKENS_DARK +
    ":root:has(#ui-dark:target){%s;color-scheme:dark}" % TOKENS_DARK +
    COMPONENTS +
    ".wrap{max-width:1360px;margin:0 auto;padding:20px 16px 48px}"
    "header{display:flex;flex-wrap:wrap;align-items:center;gap:10px 14px;margin-bottom:16px}"
    "h1{font-size:21px;font-family:var(--mono);font-weight:600;overflow-wrap:anywhere}"
    ".pill.live{background:var(--done-bg);color:var(--done)}.pill.idle{background:var(--todo-bg);color:var(--muted)}"
    ".meta{color:var(--muted);font-size:12.5px;margin-left:auto}.note{color:var(--muted)}"
    ".kpi{background:var(--panel);border:1px solid var(--line)}"
    ".kpi.alert b,.kpi.alert span{color:var(--fail)}"
    ".next{background:var(--accent-bg);border:1px solid var(--line);border-left:4px solid var(--accent);border-radius:var(--r);padding:10px 14px;margin-bottom:16px;overflow-wrap:anywhere}"
    ".next b{color:var(--accent-ink)}"
    ".grid{display:grid;grid-template-columns:minmax(0,1fr) 340px;gap:16px;align-items:start}"
    "main,aside{min-width:0}"
    "section{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:14px 16px;margin-bottom:16px}"
    "section.needs{border-color:var(--fail);box-shadow:inset 3px 0 0 var(--fail)}"
    "section h2{font-size:11px;letter-spacing:.15em;color:var(--faint);margin:0 0 10px;display:flex;align-items:center;gap:8px;text-transform:uppercase;font-weight:700}"
    "section.needs h2{color:var(--fail)}"
    "h2 .n{background:var(--todo-bg);color:var(--ink);border-radius:999px;padding:0 8px;font-size:12px;letter-spacing:0}"
    "section.needs h2 .n{background:var(--fail-bg);color:var(--fail)}"
    ".key{display:flex;flex-wrap:wrap;gap:4px 12px;font-size:11.5px;color:var(--muted);margin:-4px 0 10px}"
    ".key i{display:inline-block;width:14px;height:6px;border-radius:3px;margin-right:4px;vertical-align:middle}"
    ".row{display:grid;grid-template-columns:minmax(0,1fr) 340px;gap:6px 18px;padding:10px 0;border-top:1px solid var(--line)}"
    "h2+.row,.key+.row{border-top:0}"
    ".t,.sub,.why,.ask,.do{overflow-wrap:anywhere}"
    ".t{font-weight:600}.t a{font-weight:700;text-decoration:none}"
    ".sub{color:var(--muted);font-size:12.5px;margin-top:2px}"
    ".why{font-size:12.5px;margin-top:4px;opacity:.85}"
    ".ask{margin-top:6px;padding:8px 10px;background:var(--fail-bg);border-radius:var(--r-sm);font-size:13px;white-space:pre-wrap}"
    ".ask b{color:var(--fail)}"
    ".do{margin-top:6px;font-size:12.5px}.do a{font-weight:600}"
    ".tag{display:inline-block;font-size:11px;font-weight:700;padding:1px 7px;border-radius:var(--r-sm);margin-right:6px;vertical-align:1px}"
    ".tag.run{background:var(--accent-bg);color:var(--accent-ink)}.tag.stalled,.tag.stuck{background:var(--fail-bg);color:var(--fail)}"
    ".steps{display:grid;grid-template-columns:repeat(7,minmax(0,1fr));gap:3px;align-self:center;list-style:none;margin:0;padding:0}"
    ".s{margin:0;font-size:9.5px;text-align:center;color:var(--muted);overflow-wrap:anywhere}"
    ".s::before{content:\"\";display:block;height:7px;border-radius:4px;margin-bottom:3px;background:var(--todo)}"
    ".s.d::before{background:var(--done)}.s.r::before{background:var(--accent)}.s.f::before{background:var(--fail)}.s.x::before{background:var(--rail)}"
    ".s.r{color:var(--accent-ink);font-weight:700}.s.f{color:var(--fail);font-weight:700}"
    ".tok{display:flex;align-items:center;gap:8px;justify-content:flex-end}"
    ".tok i{display:block;height:6px;border-radius:3px;background:var(--bar)}"
    ".lanes{list-style:none;margin:0;padding:0}"
    ".lanes li{display:flex;justify-content:space-between;gap:8px;padding:5px 0;border-top:1px solid var(--line);font-size:12.5px}"
    ".lanes li:first-child{border-top:0}"
    ".pri{display:inline-block;font-size:11px;font-weight:700;padding:0 6px;border-radius:var(--r-sm);background:var(--todo-bg)}"
    ".pri.p0{background:var(--fail-bg);color:var(--fail)}.pri.p1{background:var(--redo-bg);color:var(--redo)}"
    "tr.total td{font-weight:600}"
    "details summary{cursor:pointer;color:var(--muted);font-size:12.5px;margin-top:8px}"
    ".feed{list-style:none;margin:0;padding:0}"
    ".feed li{display:grid;grid-template-columns:max-content minmax(0,1fr);gap:8px;padding:5px 0;border-top:1px solid var(--line);font-size:12.5px;overflow-wrap:anywhere}"
    ".feed li:first-child{border-top:0}.feed time{color:var(--muted)}"
    ".v-ok{color:var(--done);font-weight:600}.v-bad{color:var(--fail);font-weight:600}"
    ".tier{display:flex;justify-content:space-between;gap:8px;font-size:12.5px;padding:4px 0}"
    ".tier .here{font-size:11px;color:var(--accent-ink);font-weight:700;margin-left:6px}"
    ".index{padding-left:1.2em}.index li{margin:.15em 0;overflow-wrap:anywhere}"
    # settings command popover
    ".gear-dd .dd-btn{padding:7px 9px}"
    ".gear-dd .ddp{min-width:300px;right:0;left:auto}"
    ".gear-cmd{font-size:12px;margin:4px 0;user-select:all;overflow-wrap:anywhere;color:var(--ink)}"
    # Fleet index cards
    ".fleet{display:grid;grid-template-columns:repeat(auto-fit,minmax(300px,1fr));gap:12px}"
    ".fleet .card{border:1px solid var(--line)}"
    ".fleet .card.needy{border-color:var(--fail);box-shadow:inset 3px 0 0 var(--fail)}"
    ".fleet .need{border-left:3px solid var(--fail);padding:2px 0 2px 10px;margin-top:4px;font-size:12.5px;color:var(--muted)}"
    ".fleet .need b{font-family:var(--mono);font-size:12px;color:var(--fail)}"
    ".fleet .card a.name{font:700 14px var(--mono);color:var(--ink)}"
    ".fleet .card a.name:hover{color:var(--accent)}"
    "@media (max-width:980px){.grid{grid-template-columns:1fr}.row{grid-template-columns:1fr}}"
    "@media (max-width:640px){.kpis{grid-template-columns:repeat(2,minmax(0,1fr))}.meta{margin-left:0;width:100%}.hide-sm{display:none}.wrap{padding:12px 10px 32px}.s{font-size:8.5px}}")

# The settings page's own classes (names kept; values re-tokenized). Its theme
# switch is the data-theme attribute, persisted by SHARED_JS.
SETTINGS_CSS = (BASE +
    "@media (prefers-color-scheme:dark){:root:not([data-theme=\"light\"]){%s;color-scheme:dark}}" % TOKENS_DARK +
    ":root[data-theme=\"dark\"]{%s;color-scheme:dark}" % TOKENS_DARK +
    COMPONENTS +
    "body{padding:0}"
    "header{padding:10px 16px;border-bottom:1px solid var(--line);display:flex;gap:14px;align-items:center;flex-wrap:wrap;position:sticky;top:0;background:var(--bg);z-index:30}"
    ".edit,.add{display:inline-flex;gap:4px;align-items:flex-start;margin-top:4px}"
    ".edit input[type=number]{width:8em}"
    ".edit input,.edit textarea,.edit select{font:12.5px var(--mono);padding:4px 8px;border:1px solid var(--line-2);border-radius:var(--r-sm);background:var(--panel-2);color:var(--ink)}"
    ".edit input:focus,.edit textarea:focus{border-color:var(--accent);background:var(--panel)}"
    ".dirty>input,.dirty>textarea,.dirty>select{outline:2px solid var(--rail)}"
    ".invalid>input,.invalid>textarea{outline:2px solid var(--fail)}"
    "#pending{margin:0 16px}"
    ".gate{background:var(--fail);color:#fff;border-radius:var(--r-sm);padding:0 5px;margin-right:4px;font-weight:700}"
    ".error{color:var(--fail)}"
    ".targets button.on{font-weight:700;box-shadow:var(--glow)}"
    ".picker summary{cursor:pointer;display:inline-flex;align-items:center;gap:8px;border:1px solid var(--line);background:var(--panel);border-radius:var(--r-md);padding:7px 12px;font:650 13px var(--sans);box-shadow:var(--sh)}"
    ".drop{position:absolute;background:var(--panel);border:1px solid var(--line-2);border-radius:var(--r);padding:8px;width:460px;max-height:75vh;overflow-y:auto;box-shadow:var(--sh-2);z-index:40}"
    ".drop input{width:100%;box-sizing:border-box}"
    ".drop ul{list-style:none;padding:0;margin:4px 0}"
    ".drop li{padding:4px 0;border-top:1px solid var(--line)}"
    ".foot{display:flex;justify-content:space-between}"
    ".missing{opacity:.55}"
    ".badge{border:1px solid var(--rail);border-radius:999px;padding:0 6px;font-size:12px;color:var(--redo)}"
    ".menu{display:inline-block;margin-left:8px;vertical-align:top}"
    ".menu summary{cursor:pointer}"
    "#filters{display:flex;gap:12px;flex-wrap:wrap}"
    "aside{padding:12px 16px;max-width:360px}"
    ".layout{display:flex;align-items:flex-start;gap:18px}"
    "nav{padding:12px 16px;min-width:170px;position:sticky;top:64px}"
    "nav a{display:flex;justify-content:space-between;gap:12px;padding:5px 9px;border-radius:var(--r-md);color:var(--muted);font-weight:550}"
    "nav a:hover{background:var(--panel);color:var(--ink);text-decoration:none}"
    "main{padding:0 16px 40px;flex:1;overflow-x:auto;min-width:0}"
    "small{display:block;color:var(--faint)}"
    "code{font-family:var(--mono);font-size:.92em;overflow-wrap:anywhere}"
    ".set{font-weight:700}"
    ".inherited{font-style:italic;color:var(--muted)}"
    ".value{display:inline-block;overflow-wrap:anywhere;font-family:var(--mono);font-size:12.5px}"
    ".effective{background:var(--accent-bg);color:var(--accent-ink);border-radius:var(--r-sm);padding:1px 7px;font-weight:650}"
    ".card{border:1px solid var(--line)}"
    ".banner{background:var(--redo-bg);border:1px solid var(--rail);border-radius:var(--r-md);padding:6px 10px;color:var(--redo)}"
    ".switch a{margin-right:10px}"
    ".switch a.on{font-weight:700;color:var(--accent-ink)}"
    ".editor{display:flex;border:1px solid var(--line);border-radius:var(--r);height:60vh;overflow:hidden;background:var(--panel)}"
    ".editor pre,.editor textarea{font:12.5px/1.75 var(--mono);margin:0;padding:10px}"
    ".editor pre{overflow:hidden;text-align:right;min-width:3em;color:var(--faint);background:var(--panel-2);border-right:1px solid var(--line)}"
    ".editor textarea{flex:1;border:0;resize:none;white-space:pre;background:var(--panel);color:var(--ink)}"
    ".warning{color:var(--redo)}.failed{color:var(--fail);font-weight:700}"
    "#problems button,#problems select{margin-left:6px}"
    "#status{margin-left:auto;font-size:12.5px;color:var(--muted)}"
    # header profile chip
    ".profile-chip{display:inline-flex;align-items:center;gap:8px;border:1px solid var(--line);background:var(--panel);border-radius:999px;padding:4px 6px 4px 12px;font:650 12.5px var(--sans);color:var(--muted);box-shadow:var(--sh)}"
    ".profile-chip b{color:var(--prof);font-family:var(--mono)}"
    ".profile-chip select{appearance:none;border:1px solid var(--line-2);background:var(--prof-bg);color:var(--prof);font:650 12px var(--sans);border-radius:999px;padding:4px 24px 4px 10px;cursor:pointer;background-image:linear-gradient(45deg,transparent 50%,currentColor 50%),linear-gradient(135deg,currentColor 50%,transparent 50%);background-position:calc(100% - 12px) 55%,calc(100% - 7px) 55%;background-size:5px 5px;background-repeat:no-repeat}")


def theme_links():
    """Map header theme switch: plain links, CSS :target, survives meta refresh."""
    return ('<span class="themes" aria-label="Theme">'
            '<a href="#ui-auto">Auto</a><a id="ui-light" href="#ui-light">Light</a>'
            '<a id="ui-dark" href="#ui-dark">Dark</a></span>')


def theme_toggle():
    """Settings header theme switch: buttons persisted by SHARED_JS."""
    return ('<span class="themes" id="ui-themes" role="group" aria-label="Theme">'
            '<button data-t="">Auto</button><button data-t="light">Light</button>'
            '<button data-t="dark">Dark</button></span>')


# Served on the map page and the settings page (whose CSP allows same-origin
# scripts). It persists the theme and mirrors #status into a toast. The header
# profile chip lives here too, but its two targets (#1147, #1209) stage a draft
# entry, which is the settings page's own script (talos_settings_js.py) to do:
# the change handler is there, so the chip runs the same checks and the same
# /save as the Profiles card, with no endpoint of its own.
SHARED_JS = """
(function(){
  var KEY="talos-ui-theme",root=document.documentElement;
  function set(t){
    if(t)root.setAttribute("data-theme",t);else root.removeAttribute("data-theme");
    document.querySelectorAll("#ui-themes button").forEach(function(b){b.classList.toggle("on",b.dataset.t===t);});
    try{localStorage.setItem(KEY,t);}catch(e){}
  }
  document.querySelectorAll("#ui-themes button").forEach(function(b){
    b.addEventListener("click",function(){set(b.dataset.t);});});
  var saved="";try{saved=localStorage.getItem(KEY)||"";}catch(e){}
  set(saved);
  var toastT;
  window.uiToast=function(html){
    var t=document.getElementById("toast");
    if(!t){t=document.createElement("div");t.id="toast";t.setAttribute("role","status");document.body.appendChild(t);}
    t.innerHTML=html;t.classList.add("show");clearTimeout(toastT);
    toastT=setTimeout(function(){t.classList.remove("show");},3200);
  };
})();
"""
