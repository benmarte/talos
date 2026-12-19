#!/usr/bin/env python3
"""talos-ui.py -- the shared design system for Talos's two HTML surfaces.

talos-map.py (a project's map page) and talos-settings.py (the served
dashboard: the fleet view, the map pages and the settings pages) import CSS and
small markup/JS helpers from here, so the two cannot drift: one token block,
one component set, one palette.

Fully offline: system font stacks only, no external URLs, no webfonts. The map
page keeps its script-free CSP (default-src 'none'), so its theme switch is
CSS-only (:target fragments, which survive the page's meta refresh); the
settings page may run scripts and uses SHARED_JS for a persisted theme toggle
and a toast. Both carry the same header pieces (#1239): the Talos mark and name
(brand_html) and the two-tab control (tabs_html).

Palette: the status pair fail/redo is colorblind-validated (deutan and normal
separation), never color-alone -- every state also carries a word.
"""

import html
import re

# The gear icon in one place: the Settings tab of a project's header carries it,
# on the map page talos-map.py writes and on the served pages (#1237, #1239).
# It is a cog, not a sun: eight teeth as one closed outline plus a hub, so it
# does not read as a theme control next to the theme toggle (#1300).
GEAR_SVG = ('<svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" '
            'stroke-width="1.5" stroke-linejoin="round" aria-hidden="true">'
            '<path d="M15 6.9L15 9.1L12.9 9.4L12.5 10.5L13.7 12.2L12.2 13.7L10.5 12.5L9.4 12.9'
            'L9.1 15L6.9 15L6.6 12.9L5.5 12.5L3.8 13.7L2.3 12.2L3.5 10.5L3.1 9.4L1 9.1L1 6.9'
            'L3.1 6.6L3.5 5.5L2.3 3.8L3.8 2.3L5.5 3.5L6.6 3.1L6.9 1L9.1 1L9.4 3.1L10.5 3.5'
            'L12.2 2.3L13.7 3.8L12.5 5.5L12.9 6.6Z"/>'
            '<circle cx="8" cy="8" r="2.3"/></svg>')

# The Talos mark: the header's brand, on every page of the dashboard (#1239).
MARK_SVG = ('<svg width="36" height="36" viewBox="0 0 36 36" fill="none" aria-hidden="true">'
            '<circle class="mc-spin" cx="18" cy="18" r="16" stroke="currentColor" stroke-opacity=".55" '
            'stroke-dasharray="2 5"/><path d="M18 7L27.5 12.5L27.5 23.5L18 29L8.5 23.5L8.5 12.5Z" '
            'stroke="currentColor" stroke-width="1.5"/><path class="t" d="M13 14.5h10M18 14.5v9" '
            'stroke="currentColor" stroke-width="2" stroke-linecap="round"/></svg>')

# The tab icon: MARK_SVG's hexagon and T, without the dotted ring (lost at
# 16 px), in the accent of each theme. The settings server serves it at
# /favicon.svg; ICON_LINK is in the head of every page it serves.
FAVICON_SVG = ('<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 36 36" fill="none">'
               '<style>*{stroke:#0b667b}@media (prefers-color-scheme:dark){*{stroke:#3de0ff}}</style>'
               '<path d="M18 3L31 10.5L31 25.5L18 33L5 25.5L5 10.5Z" stroke-width="3" stroke-linejoin="round"/>'
               '<path d="M12 13.5h12M18 13.5v11" stroke-width="3.5" stroke-linecap="round"/></svg>\n')
ICON_LINK = '<link rel="icon" type="image/svg+xml" href="/favicon.svg">'

FONT = ('--sans:ui-sans-serif,-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;'
        '--mono:ui-monospace,"SF Mono",SFMono-Regular,Menlo,Consolas,monospace;'
        # The pages load nothing from outside: the canvas's faces when the
        # machine has them, else the nearest system one.
        '--disp:"Space Grotesk","Avenir Next",Avenir,ui-sans-serif,-apple-system,"Segoe UI",Roboto,sans-serif')

# Light is the bare :root; dark applies under prefers-color-scheme unless the
# embedder pins light, under an explicit data-theme="dark", and (map only)
# under the #ui-dark fragment target. Every token used as a text colour is
# 4.5:1 or better on the page, panel and its own pill background in both
# blocks (#1239 AC8; tests/test-dashboard-redesign.sh computes it).
TOKENS_LIGHT = (
    "--bg:#f2f5fa;--bg-2:#eaeff6;--panel:#ffffff;--panel-2:#f6f8fc;--raised:#edf1f8;"
    "--ink:#121826;--muted:#4f5a70;--faint:#5a6579;--line:#d7deea;--line-2:#c2ccdd;"
    "--accent:#0b667b;--accent-2:#0b6f86;--accent-ink:#0b5d70;--accent-bg:#d9eef4;"
    "--glow:0 0 0 1px rgba(11,111,134,.35),0 4px 18px -6px rgba(11,111,134,.35);"
    "--done:#0d6b44;--done-bg:#dcf3e8;--fail:#b3261e;--fail-bg:#fbe4e2;"
    "--redo:#7d5300;--redo-bg:#f8eed6;--rail:#c98a00;"
    "--todo:#ccd4e2;--todo-bg:#e8edf5;--bar:#b9cde0;"
    "--env:#7038bd;--env-bg:#f0e7fb;--prof:#0b6b61;--prof-bg:#e0f4f1;"
    "--sh:0 1px 2px rgba(18,24,38,.06);--sh-2:0 10px 30px -12px rgba(18,24,38,.22);"
    "--r:14px;--r-md:9px;--r-sm:6px;"
    # The Mission Control deck (#1359): its tones, each 4.5:1 or better as a
    # text colour on every surface above, then the surfaces only it draws.
    "--mc-cyan:#0b667b;--mc-violet:#5b45b8;--mc-mint:#0d6b44;--mc-amber:#7d5300;"
    "--mc-pink:#a31b45;--mc-rose:#a51d5c;--mc-blue:#2a56a8;"
    "--mc-grid:rgba(20,30,50,.05);--mc-top:#ffffff;--mc-deep:#f8fafd;--mc-track:#e1e7f0;--mc-off:#ccd5e3;--mc-dash:#93a1b8;"
    "--mc-live:#e0f1f6;--mc-live-line:#9ccfdc;--mc-live-ink:#0b4a5a;"
    "--mc-warm:#fff9ec;--mc-warm-2:#fdf1d7;--mc-warm-line:#e2c88d;--mc-warm-ink:#3b2a08;--mc-warm-muted:#6b5526;"
    "--mc-bar:#a9c8d6;--mc-pass:#1f9d6b;--mc-rail:#d9930f;--mc-failbg:#fbdfe7;--mc-shade:rgba(18,24,38,.3);" + FONT)

TOKENS_DARK = (
    "--bg:#05070c;--bg-2:#080c14;--panel:#0a0f18;--panel-2:#0d1420;--raised:#111a28;"
    "--ink:#e8edf5;--muted:#9aa6ba;--faint:#8a96aa;--line:#172031;--line-2:#22304a;"
    "--accent:#3de0ff;--accent-2:#3de0ff;--accent-ink:#8fecff;--accent-bg:#13233a;"
    "--glow:0 0 0 1px rgba(61,224,255,.35),0 4px 24px -6px rgba(61,224,255,.35);"
    "--done:#3df5a6;--done-bg:#0b2a22;--fail:#ef7b6d;--fail-bg:#3a1d1a;"
    "--redo:#ffb547;--redo-bg:#1f1a0c;--rail:#ffb547;"
    "--todo:#2a3447;--todo-bg:#151c29;--bar:#2a3a55;"
    "--env:#c3aef0;--env-bg:#2b2340;--prof:#7fd1c8;--prof-bg:#14312e;"
    "--sh:0 1px 2px rgba(0,0,0,.35);--sh-2:0 12px 40px -12px rgba(0,0,0,.65);"
    "--mc-cyan:#3de0ff;--mc-violet:#a99bff;--mc-mint:#3df5a6;--mc-amber:#ffb547;"
    "--mc-pink:#ff5c8a;--mc-rose:#ff7ab6;--mc-blue:#7fb2ff;"
    "--mc-grid:#ffffff07;--mc-top:#070a11;--mc-deep:#070b12;--mc-track:#121a27;--mc-off:#1e2738;--mc-dash:#3a475c;"
    "--mc-live:#0e2a33;--mc-live-line:#1b4650;--mc-live-ink:#dffaff;"
    "--mc-warm:#120e07;--mc-warm-2:#1f1a0c;--mc-warm-line:#5a4114;--mc-warm-ink:#f4e6cc;--mc-warm-muted:#b8a88c;"
    "--mc-bar:#2a3a55;--mc-pass:#2bc78e;--mc-rail:#ffb547;--mc-failbg:#3a1020;--mc-shade:rgba(0,0,0,.8);"
    "color-scheme:dark;" + FONT)

# The dark block, wrapped for each page's mechanism.
def dark_rules(selector):
    return ":root%s{%s}" % (selector, TOKENS_DARK)

# The light tokens are the bare :root; each page composes its own dark rules
# (the map adds fragment targets, since it has no scripts).
BASE = (
    "\n:root{%s}" % TOKENS_LIGHT +
    "*{box-sizing:border-box}"
    "body{margin:0;background:var(--bg);color:var(--ink);font:1rem/1.55 var(--sans);padding-left:max(16px,env(safe-area-inset-left,0px));padding-right:max(16px,env(safe-area-inset-right,0px));-webkit-font-smoothing:antialiased}"
    "a{color:var(--accent);text-decoration:none}a:hover{text-decoration:underline}"
    ":focus-visible{outline:2px solid var(--accent);outline-offset:2px;border-radius:var(--r-sm)}"
    "[hidden]{display:none!important}"
    "h1,h2,h3{letter-spacing:-.01em;margin:0}"
    "@media (prefers-reduced-motion:reduce){*{transition:none!important;animation:none!important}}")

COMPONENTS = (
    ".mono{font-family:var(--mono);font-variant-numeric:tabular-nums}"
    ".pill{display:inline-flex;align-items:center;gap:6px;padding:2px 10px;border-radius:999px;font-size:0.8125rem;font-weight:650;white-space:nowrap;max-width:100%;overflow-wrap:anywhere}"
    ".pill i,.dot{flex:none;width:7px;height:7px;border-radius:50%;background:currentColor}"
    ".pill.done,.v-ok{color:var(--done)}"
    ".livepill{display:inline-flex;align-items:center;gap:7px;padding:3px 12px;border-radius:999px;font-size:0.8125rem;font-weight:650;background:var(--done-bg);color:var(--done)}"
    ".livepill i{box-shadow:0 0 8px currentColor;animation:pulse 2.2s ease-in-out infinite}"
    "@keyframes pulse{50%{opacity:.35}}"
    ".chip{display:inline-block;padding:1px 8px;border-radius:var(--r-sm);font:650 0.8125rem var(--sans);letter-spacing:.03em}"
    ".chip.env{background:var(--env-bg);color:var(--env)}.chip.profile{background:var(--prof-bg);color:var(--prof)}"
    ".chip.project{background:var(--accent-bg);color:var(--accent-ink)}.chip.global{background:var(--todo-bg);color:var(--muted)}"
    ".chip.default{border:1px dashed var(--line-2);color:var(--faint)}"
    ".panel{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);box-shadow:var(--sh)}"
    ".btn{border:1px solid var(--line-2);background:var(--panel-2);color:var(--ink);font:650 0.875rem var(--sans);padding:6px 14px;border-radius:var(--r-md);cursor:pointer;transition:box-shadow .15s,border-color .15s}"
    ".btn:hover{border-color:var(--accent);box-shadow:var(--glow)}"
    ".btn.primary{background:var(--mc-cyan);color:var(--bg);border-color:transparent}"
    ".btn.mini{padding:3px 10px;font-size:0.8125rem}"
    ".btn[disabled]{opacity:.45;cursor:default;box-shadow:none}"
    ".kpis{display:grid;grid-template-columns:repeat(auto-fit,minmax(150px,1fr));gap:12px;margin-bottom:20px}"
    ".kpi{padding:16px 18px;position:relative;overflow:hidden}"
    ".kpi b{display:block;font:650 2rem/1.15 var(--mono);font-variant-numeric:tabular-nums;letter-spacing:-.02em}"
    ".kpi span{font-size:0.8125rem;color:var(--muted);font-weight:600}"
    ".kpi::after{content:\"\";position:absolute;right:-20px;top:-20px;width:90px;height:90px;border-radius:50%;background:radial-gradient(circle,var(--accent-bg),transparent 70%)}"
    ".cards{display:grid;grid-template-columns:repeat(auto-fit,minmax(260px,1fr));gap:12px}"
    ".card{padding:16px 18px;display:flex;flex-direction:column;gap:7px;position:relative;overflow:hidden}"
    ".card h3{font:700 1.125rem var(--mono);display:flex;align-items:center;gap:8px;flex-wrap:wrap}"
    ".card p{margin:0;font-size:0.875rem;color:var(--muted)}"
    ".card .foot{display:flex;gap:8px;align-items:center;margin-top:auto;padding-top:8px}"
    ".card.active{border-color:var(--accent);box-shadow:var(--glow)}"
    ".card.active::before{content:\"\";position:absolute;inset:0 0 auto;height:2px;background:linear-gradient(90deg,var(--accent),var(--prof),transparent)}"
    ".section{margin:24px 0 10px;display:flex;align-items:center;gap:12px}"
    ".section h2{font:700 0.8125rem var(--sans);letter-spacing:.15em;text-transform:uppercase;color:var(--faint)}"
    ".section .rule{flex:1;height:1px;background:linear-gradient(90deg,var(--line),transparent)}"
    ".section .tag{font:0.8125rem var(--mono);color:var(--faint)}"
    "table{width:100%;border-collapse:collapse;font-size:0.9375rem}"
    "th{text-align:left;font:700 0.8125rem var(--sans);text-transform:uppercase;letter-spacing:.12em;color:var(--faint);padding:10px 12px;border-bottom:1px solid var(--line)}"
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
    ".dd-btn{display:inline-flex;align-items:center;gap:9px;border:1px solid var(--line);background:var(--panel);border-radius:var(--r-md);padding:7px 12px;font:650 0.9375rem var(--sans);color:var(--ink);cursor:pointer;box-shadow:var(--sh)}"
    ".dd-btn:hover{border-color:var(--accent)}"
    ".dd-btn .caret{width:0;height:0;border:4px solid transparent;border-top-color:var(--muted);margin-top:3px}"
    "details.dd summary{list-style:none}"
    "details.dd summary::-webkit-details-marker{display:none}"
    ".dd-panel,.dd summary+.ddp{position:absolute;top:calc(100% + 6px);left:0;z-index:40;min-width:300px;max-width:min(420px,92vw);background:var(--panel);border:1px solid var(--line-2);border-radius:var(--r);box-shadow:var(--sh-2);padding:8px;display:block}"
    "details.dd:not([open]) .ddp{display:none}"
    ".ddp .hint{font-size:0.8125rem;font-weight:700;letter-spacing:.14em;text-transform:uppercase;color:var(--faint);padding:6px 10px 4px}"
    ".ddp a.item,.ddp button.item{display:flex;align-items:center;gap:10px;width:100%;text-align:left;border:0;background:none;color:var(--ink);font:550 0.9375rem var(--sans);padding:8px 10px;border-radius:var(--r-md);cursor:pointer;text-decoration:none}"
    ".ddp a.item:hover,.ddp button.item:hover{background:var(--panel-2);text-decoration:none}"
    ".ddp .item.cur{background:var(--accent-bg)}"
    ".ddp .nm{font-family:var(--mono);font-size:0.875rem;font-weight:600;min-width:0;white-space:normal;overflow-wrap:anywhere}"
    ".ddp .meta{margin-left:auto;display:flex;gap:7px;align-items:center;font-size:0.8125rem;color:var(--faint)}"
    ".ddp .sep{height:1px;background:var(--line);margin:6px 4px}"
    ".ddp .foot{padding:8px 10px 4px;font-size:0.8125rem;color:var(--faint)}"
    # the header's profile control (#1339): one plain form per profile
    ".profile-dd .ddp form{margin:0}"
    ".profile-dd .ddp .item[aria-current=true]{background:var(--accent-bg)}"
    ".profile-dd .ddp .hint{color:var(--redo)}"
    ".profile-dd.disabled .dd-btn{opacity:.6;cursor:default}"
    # theme switch: links (map, :target) or buttons (settings, JS)
    ".themes{display:inline-flex;gap:2px;border:1px solid var(--line);border-radius:999px;padding:3px;background:var(--panel)}"
    ".themes a,.themes button{border:0;background:none;color:var(--muted);font:600 0.8125rem var(--sans);padding:3px 10px;border-radius:999px;cursor:pointer;text-decoration:none}"
    ".themes a:hover,.themes button:hover{color:var(--ink);text-decoration:none}"
    ".themes a:target,.themes button.on{background:var(--accent-bg);color:var(--accent-ink)}"
    # the shared header (#1239): the mark and name, and the two-tab control
    ".brand{display:inline-flex;align-items:center;gap:7px;font:700 1.125rem var(--sans);color:var(--ink);letter-spacing:-.01em}"
    ".brand:hover{text-decoration:none}.brand svg{color:var(--accent)}"
    ".tabs{display:inline-flex;gap:2px;border:1px solid var(--line);border-radius:var(--r-md);padding:3px;background:var(--panel)}"
    ".tabs .tab{display:inline-flex;align-items:center;gap:6px;padding:4px 12px;border-radius:var(--r-sm);color:var(--muted);font:600 0.875rem var(--sans);white-space:nowrap}"
    ".tabs .tab:hover{color:var(--ink);text-decoration:none}"
    ".tabs .tab[aria-current=page]{background:var(--accent-bg);color:var(--accent-ink)}"
    ".tabs span.tab{color:var(--faint);font-weight:500}"
    # toast (settings only)
    "#toast{position:fixed;bottom:22px;left:50%;transform:translate(-50%,16px);z-index:60;opacity:0;pointer-events:none;background:var(--ink);color:var(--bg);font:600 0.875rem var(--sans);padding:10px 18px;border-radius:999px;box-shadow:var(--sh-2);transition:opacity .18s,transform .18s;max-width:88vw}"
    "#toast.show{opacity:1;transform:translate(-50%,0)}"
    # Touch targets (#1308): every link and button on the dashboard gets a
    # 44px hit area on coarse pointers (the Apple HIG / Material minimum).
    # Touch-only, so the pointer:fine layout is untouched; 2.75rem = 44px at
    # the 1rem root. min-height is ignored on non-replaced inline boxes, so
    # the links that are not already flex or grid items get a box here; the
    # rules that give a control its own display have higher specificity and
    # keep it. A flex .btn starts its label at the left, so it is centred
    # (the full-width profile-card buttons); other buttons keep their own
    # display and only need the min-height.
    "@media (pointer:coarse){"
    ".btn,.tabs .tab,.themes a,.themes button,button,summary,.brand,nav.side a,"
    ".ddp a,.drop a,.foot a,#needs-list a,.switch a,td a,th a,.t a,.do a,"
    ".lanes li a,.feed li a,.sub a,h3.name a{min-height:2.75rem}"
    ".btn,.themes a,.ddp a,.drop a,.foot a,.switch a,td a,th a,.t a,.do a,"
    ".lanes li a,.feed li a,.sub a,h3.name a{display:inline-flex;align-items:center}"
    ".btn{justify-content:center}"
    "}")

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
    "h1{font-size:1.5rem;font-family:var(--mono);font-weight:600;overflow-wrap:anywhere}"
    ".pill.live{background:var(--done-bg);color:var(--done)}.pill.idle{background:var(--todo-bg);color:var(--muted)}"
    ".meta,header [data-piece=\"meta\"]{color:var(--muted);font-size:0.875rem;margin-left:auto}.note{color:var(--muted)}"
    ".kpi{background:var(--panel);border:1px solid var(--line)}"
    ".kpi.alert b,.kpi.alert span{color:var(--fail)}"
    ".next{background:var(--accent-bg);border:1px solid var(--line);border-left:4px solid var(--accent);border-radius:var(--r);padding:10px 14px;margin-bottom:16px;overflow-wrap:anywhere}"
    ".next b{color:var(--accent-ink)}"
    ".grid{display:grid;grid-template-columns:minmax(0,1fr) 340px;gap:16px;align-items:start}"
    "main,aside{min-width:0}"
    "section{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:14px 16px;margin-bottom:16px}"
    "section.needs{border-color:var(--fail);box-shadow:inset 3px 0 0 var(--fail)}"
    "section h2{font-size:0.8125rem;letter-spacing:.15em;color:var(--faint);margin:0 0 10px;display:flex;align-items:center;gap:8px;text-transform:uppercase;font-weight:700}"
    "section.needs h2{color:var(--fail)}"
    "h2 .n{background:var(--todo-bg);color:var(--ink);border-radius:999px;padding:0 8px;font-size:0.8125rem;letter-spacing:0}"
    "section.needs h2 .n{background:var(--fail-bg);color:var(--fail)}"
    ".key{display:flex;flex-wrap:wrap;gap:4px 12px;font-size:0.8125rem;color:var(--muted);margin:-4px 0 10px}"
    ".key i{display:inline-block;width:14px;height:6px;border-radius:3px;margin-right:4px;vertical-align:middle}"
    ".row{display:grid;grid-template-columns:minmax(0,1fr) 340px;gap:6px 18px;padding:10px 0;border-top:1px solid var(--line)}"
    "h2+.row,.key+.row{border-top:0}"
    ".t,.sub,.why,.ask,.do{overflow-wrap:anywhere}"
    ".t{font-weight:600}.t a{font-weight:700;text-decoration:none}"
    ".sub{color:var(--muted);font-size:0.875rem;margin-top:2px}"
    ".why{font-size:0.875rem;margin-top:4px;opacity:.85}"
    ".ask{margin-top:6px;padding:8px 10px;background:var(--fail-bg);border-radius:var(--r-sm);font-size:0.9375rem;white-space:pre-wrap}"
    ".ask b{color:var(--fail)}"
    ".do{margin-top:6px;font-size:0.875rem}.do a{font-weight:600}"
    ".tag{display:inline-block;font-size:0.8125rem;font-weight:700;padding:1px 7px;border-radius:var(--r-sm);margin-right:6px;vertical-align:1px}"
    ".tag.run{background:var(--accent-bg);color:var(--accent-ink)}.tag.stalled,.tag.stuck{background:var(--fail-bg);color:var(--fail)}"
    ".steps{display:grid;grid-template-columns:repeat(7,minmax(0,1fr));gap:3px;align-self:center;list-style:none;margin:0;padding:0}"
    ".s{margin:0;font-size:0.8125rem;text-align:center;color:var(--muted);overflow-wrap:anywhere}"
    ".s::before{content:\"\";display:block;height:7px;border-radius:4px;margin-bottom:3px;background:var(--todo)}"
    ".s.d::before{background:var(--done)}.s.r::before{background:var(--accent)}.s.f::before{background:var(--fail)}.s.x::before{background:var(--rail)}"
    ".s.r{color:var(--accent-ink);font-weight:700}.s.f{color:var(--fail);font-weight:700}"
    ".tok{display:flex;align-items:center;gap:8px;justify-content:flex-end}"
    ".tok i{display:block;height:6px;border-radius:3px;background:var(--bar)}"
    ".lanes{list-style:none;margin:0;padding:0}"
    ".lanes li{display:flex;justify-content:space-between;gap:8px;padding:5px 0;border-top:1px solid var(--line);font-size:0.875rem}"
    ".lanes li:first-child{border-top:0}"
    ".pri{display:inline-block;font-size:0.8125rem;font-weight:700;padding:0 6px;border-radius:var(--r-sm);background:var(--todo-bg)}"
    ".pri.p0{background:var(--fail-bg);color:var(--fail)}.pri.p1{background:var(--redo-bg);color:var(--redo)}"
    "tr.total td{font-weight:600}"
    "details summary{cursor:pointer;color:var(--muted);font-size:0.875rem;margin-top:8px}"
    ".feed{list-style:none;margin:0;padding:0}"
    ".feed li{display:grid;grid-template-columns:max-content minmax(0,1fr);gap:8px;padding:5px 0;border-top:1px solid var(--line);font-size:0.875rem;overflow-wrap:anywhere}"
    ".feed li:first-child{border-top:0}.feed time{color:var(--muted)}"
    ".v-ok{color:var(--done);font-weight:600}.v-bad{color:var(--fail);font-weight:600}"
    ".tier{display:flex;justify-content:space-between;gap:8px;font-size:0.875rem;padding:4px 0}"
    ".tier .here{font-size:0.8125rem;color:var(--accent-ink);font-weight:700;margin-left:6px}"
    ".index{padding-left:1.2em}.index li{margin:.15em 0;overflow-wrap:anywhere}"
    # the header's settings link: a plain link, since the page runs no script
    ".brand{margin-right:4px}"
    "@media (max-width:980px){.grid{grid-template-columns:1fr}.row{grid-template-columns:1fr}}"
    "@media (max-width:640px){.kpis{grid-template-columns:repeat(2,minmax(0,1fr))}.meta{margin-left:0;width:100%}header [data-piece=\"meta\"]{margin-left:0}.hide-sm{display:none}.wrap{padding:12px 10px 32px}.s{font-size:0.8125rem}}")

# The live pages' "not updating" line (#1415): fixed, so it moves nothing. Apart
# from COMPONENTS so the saved map page, which runs no script, stays as it was.
LIVE_CSS = ".live-lost{position:fixed;left:12px;bottom:12px;z-index:60;max-width:calc(100vw - 24px);margin:0;padding:8px 14px;border-radius:var(--r-md);background:var(--redo-bg);border:1px solid var(--rail);color:var(--redo);font:600 0.875rem var(--sans)}"

# The served pages' own classes: the fleet view, the settings pages and their
# shared header (#1239). Their theme switch is the data-theme attribute,
# persisted by SHARED_JS. The side menu is never sticky (the header is), and it
# stacks above the page on a narrow screen.
SETTINGS_CSS = (BASE +
    "@media (prefers-color-scheme:dark){:root:not([data-theme=\"light\"]){%s;color-scheme:dark}}" % TOKENS_DARK +
    ":root[data-theme=\"dark\"]{%s;color-scheme:dark}" % TOKENS_DARK +
    COMPONENTS +
    LIVE_CSS +
    "body{padding:0}"
    "header.top{padding:10px 16px;border-bottom:1px solid var(--line);display:flex;gap:10px 14px;align-items:center;flex-wrap:wrap;position:sticky;top:0;background:var(--bg);z-index:30}"
    "#status{margin-left:auto;font-size:0.875rem;color:var(--muted);min-width:0;overflow-wrap:anywhere}"
    ".saves-to{display:inline-flex;align-items:center;gap:8px;font:600 0.8125rem var(--sans);color:var(--muted);white-space:nowrap}"
    ".saves-to select{border:1px solid var(--line-2);background:var(--panel);color:var(--ink);font:600 0.8125rem var(--sans);border-radius:var(--r-md);padding:5px 8px;max-width:60vw}"
    # edit controls
    ".edit,.add{display:inline-flex;gap:4px;align-items:flex-start;margin-top:4px;max-width:100%}"
    ".edit input[type=number]{width:8em}"
    ".edit input,.edit textarea,.edit select{font:0.875rem var(--mono);padding:4px 8px;border:1px solid var(--line-2);border-radius:var(--r-sm);background:var(--panel-2);color:var(--ink);min-width:0}"
    ".edit input:focus,.edit textarea:focus{border-color:var(--accent);background:var(--panel)}"
    ".dirty>input,.dirty>textarea,.dirty>select{outline:2px solid var(--rail)}"
    ".invalid>input,.invalid>textarea{outline:2px solid var(--fail)}"
    ".edit .clear{border:1px solid var(--line-2);background:var(--panel);color:var(--muted);border-radius:var(--r-sm);cursor:pointer}"
    # the On switch: a real checkbox, drawn as a switch
    ".edit.switch{margin:0}"
    "input[role=switch]{appearance:none;-webkit-appearance:none;width:32px;height:18px;border-radius:999px;background:var(--todo);border:0;padding:0;position:relative;cursor:pointer;vertical-align:middle;transition:background .15s}"
    "input[role=switch]::before{content:\"\";position:absolute;top:3px;left:3px;width:12px;height:12px;border-radius:50%;background:#fff;transition:left .15s}"
    "input[role=switch]:checked{background:#4f5ff0}input[role=switch]:checked::before{left:17px}"
    "input[role=switch]:indeterminate{background:var(--line-2)}input[role=switch]:disabled{opacity:.55;cursor:default}"
    "#pending{margin:0 16px}"
    ".gate{background:var(--fail-bg);color:var(--fail);border-radius:var(--r-sm);padding:0 5px;margin-right:4px;font-weight:700}"
    ".error{color:var(--fail)}"
    ".targets button.on{font-weight:700;box-shadow:var(--glow)}"
    # the project switcher
    ".picker{position:relative}"
    ".picker summary{cursor:pointer;display:inline-flex;align-items:center;gap:8px;border:1px solid var(--line);background:var(--panel);border-radius:var(--r-md);padding:6px 12px;font:650 0.9375rem var(--sans);box-shadow:var(--sh);list-style:none;max-width:70vw}"
    ".picker summary::-webkit-details-marker{display:none}"
    ".picker summary b{font-family:var(--mono);overflow-wrap:anywhere}"
    ".picker summary small{display:none}"
    ".picker summary .caret{width:0;height:0;border-left:4px solid transparent;border-right:4px solid transparent;border-top:5px solid var(--muted)}"
    ".picker[open] summary .caret{transform:rotate(180deg)}"
    ".drop{position:absolute;background:var(--panel);border:1px solid var(--line-2);border-radius:var(--r);padding:8px;width:min(460px,92vw);max-height:75vh;overflow-y:auto;box-shadow:var(--sh-2);z-index:40;margin-top:6px}"
    ".drop a.all{display:block;padding:7px 9px;border-radius:var(--r-md);font-weight:650;margin-bottom:6px;background:var(--accent-bg);color:var(--accent-ink)}"
    ".drop input{width:100%;box-sizing:border-box}"
    ".drop ul{list-style:none;padding:0;margin:4px 0}"
    ".drop li{padding:4px 0;border-top:1px solid var(--line)}"
    ".foot{display:flex;justify-content:space-between;gap:8px;flex-wrap:wrap}"
    ".missing{opacity:.55}"
    ".badge{border:1px solid var(--rail);border-radius:999px;padding:0 6px;font-size:0.8125rem;color:var(--redo)}"
    ".menu{display:inline-block;margin-left:8px;vertical-align:top}"
    ".menu summary{cursor:pointer}"
    # the page layout: the side menu beside the main column, stacked on a phone
    ".layout{display:flex;align-items:flex-start;gap:18px}"
    "nav.side{padding:14px 8px 14px 16px;width:220px;flex:none;display:flex;flex-direction:column;gap:1px}"
    "nav.side a{display:flex;justify-content:space-between;gap:12px;padding:7px 10px;border-radius:var(--r-md);color:var(--ink);font-weight:600;font-size:1.125rem}"
    "nav.side a span+span{color:var(--faint);font:500 0.8125rem var(--mono)}"
    "nav.side a:hover{background:var(--panel);text-decoration:none}"
    "nav.side .rule{height:1px;background:var(--line);margin:8px 6px}"
    # the settings main column reads a step larger than the rest of the UI
    "main{padding:14px 16px 110px;flex:1;min-width:0;overflow-x:auto;font-size:1rem;line-height:1.6}"
    "main table{font-size:0.9375rem}"
    # every section of a settings page: title, one muted line, content
    ".sintro{margin:0 0 16px;color:var(--muted);font-size:1rem;max-width:80ch}"
    ".bhead+.sintro{margin-top:8px}"
    ".choice{margin:0 0 16px;color:var(--muted);font-size:1rem}"
    ".choice label{font-weight:650;color:var(--ink)}"
    "aside{padding:12px 16px;max-width:360px}"
    "small{display:block;color:var(--faint)}"
    "code{font-family:var(--mono);font-size:.92em;overflow-wrap:anywhere}"
    ".set{font-weight:700}"
    ".inherited{font-style:italic;color:var(--muted)}"
    ".value{display:inline-block;overflow-wrap:anywhere;font-family:var(--mono);font-size:0.9375rem}"
    ".effective{background:var(--accent-bg);color:var(--accent-ink);border-radius:var(--r-sm);padding:1px 7px;font-weight:650}"
    ".card{border:1px solid var(--line);background:var(--panel);border-radius:var(--r)}"
    ".banner{background:var(--redo-bg);border:1px solid var(--rail);border-radius:var(--r-md);padding:6px 10px;color:var(--redo);margin:8px 16px}"
    ".switch a{margin-right:10px}"
    ".switch a.on{font-weight:700;color:var(--accent-ink)}"
    # pills
    ".pill.soft{background:var(--todo-bg);color:var(--muted)}"
    ".pill.accent{background:var(--accent-bg);color:var(--accent-ink)}"
    ".pill.green{background:var(--done-bg);color:var(--done)}"
    ".pill.grey{background:var(--todo-bg);color:var(--muted)}"
    ".pill.amber{background:var(--redo-bg);color:var(--redo)}"
    ".dim{color:var(--muted);font-style:italic}"
    # groups and blocks of a settings page. A group is the recessed panel the
    # cards sit in: the page tint, a hairline, no shadow -- the cards carry the
    # elevation, so they read as raised surfaces against it (#1239 redesign).
    ".group{margin:0 0 32px;padding:22px 24px;background:var(--bg-2);border-color:var(--line);box-shadow:none}"
    ".group>h2{font:700 1.5rem var(--sans);margin:0 0 2px;letter-spacing:-.015em}"
    ".group h3{font:700 1.125rem var(--sans);margin:18px 0 8px}"
    # a group's block titles: small caps labels with a fading rule, so the
    # blocks read as sections rather than one long list (the only uppercase
    # small text on the page: labels inside cards are sentence case)
    ".group>h3,.group .bhead h3{display:flex;align-items:center;gap:12px;font:700 0.8125rem var(--sans);letter-spacing:.14em;text-transform:uppercase;color:var(--muted);margin:32px 0 10px}"
    ".group>h3::after{content:\"\";flex:1;height:1px;background:linear-gradient(90deg,var(--line-2),transparent)}"
    ".group .bhead{margin:32px 0 0}.group .bhead h3{margin:0 auto 0 0}"
    ".group h4{font:700 0.8125rem var(--mono);color:var(--muted);margin:14px 0 6px}"
    ".bhead{display:flex;align-items:center;gap:10px;flex-wrap:wrap}"
    ".bhead h3{margin-right:auto}"
    ".tablebox{overflow-x:auto;border:1px solid var(--line);border-radius:var(--r);background:var(--panel);max-width:100%}"
    ".tablebox table{min-width:560px}"
    # the summary card
    ".summary{padding:22px 24px;margin-bottom:32px;border-color:var(--line-2);box-shadow:var(--sh-2);background:radial-gradient(120% 140% at 0 0,var(--accent-bg),transparent 55%),var(--panel)}"
    ".summary .title{font:700 0.8125rem var(--sans);letter-spacing:.14em;text-transform:uppercase;color:var(--muted)}"
    ".summary h2{font:700 1.75rem/1.2 var(--sans);margin:6px 0 6px;letter-spacing:-.02em;overflow-wrap:anywhere}"
    ".summary h2::first-letter{text-transform:uppercase}"
    ".summary p{margin:0 0 16px;color:var(--muted);font-size:0.9375rem;max-width:900px;overflow-wrap:anywhere}"
    ".summary .where{font-weight:650;color:var(--ink)}"
    # the sentence as rows: one per runner and model, its stages as chips
    ".runs{display:flex;flex-direction:column;gap:8px;margin:0 0 18px}"
    ".run{display:grid;grid-template-columns:minmax(150px,230px) minmax(0,1fr);gap:14px;align-items:center;padding:12px 16px;border:1px solid var(--line-2);border-radius:var(--r-md);background:var(--raised);box-shadow:var(--sh)}"
    ".run.main{border-left:3px solid var(--accent)}"
    ".runon{min-width:0}.runon b{display:block;font:700 1.125rem/1.3 var(--mono);overflow-wrap:break-word}"
    ".runon em{font:500 0.8125rem var(--sans);font-style:normal;color:var(--muted)}"
    ".runs ul,.proles ul{list-style:none;margin:0;padding:0;display:flex;flex-wrap:wrap;gap:6px}"
    ".runs li{padding:4px 12px;border-radius:999px;background:var(--panel);border:1px solid var(--line-2);font:600 0.9375rem var(--sans)}"
    ".runs li.off{background:none;border-style:dashed;color:var(--muted);text-decoration:line-through}"
    ".minitiles{display:flex;flex-wrap:wrap;gap:10px}"
    ".minitile{border:1px solid var(--line-2);border-radius:var(--r-md);padding:10px 14px;background:var(--raised);box-shadow:var(--sh);min-width:130px}"
    ".minitile b{display:block;font:650 1.25rem var(--mono);overflow-wrap:anywhere}"
    ".minitile small{font-size:0.9375rem;color:var(--muted)}"
    # profile cards: every profile a raised card on the recessed group panel --
    # the row filled, equal heights, the action pinned to the bottom, a lift on
    # hover. Inherited values sit muted and italic with a chip naming their
    # source; a chip on a set value names the file that set a merged profile.
    ".pcards{display:grid;grid-template-columns:repeat(auto-fit,minmax(250px,1fr));gap:16px;align-items:stretch}"
    ".pcard{position:relative;overflow:hidden;min-width:0;display:flex;flex-direction:column;gap:14px;padding:20px;background:var(--panel);border:1px solid var(--line-2);border-radius:var(--r);box-shadow:var(--sh-2);transition:border-color .15s,box-shadow .15s,transform .15s}"
    ".pcard:hover{transform:translateY(-1px);border-color:var(--accent);box-shadow:var(--sh-2),0 0 0 3px var(--accent-bg)}"
    ".pcard.active{border-color:var(--accent);box-shadow:var(--glow),var(--sh-2)}"
    ".pcard.active::before{content:\"\";position:absolute;inset:0 0 auto;height:3px;background:linear-gradient(90deg,var(--accent),var(--prof),transparent)}"
    ".pcard.chosen{border-color:var(--rail);box-shadow:0 0 0 1px var(--rail),var(--sh-2)}"
    ".pcard .phead{display:flex;flex-wrap:wrap;gap:6px;align-items:center}"
    ".pcard .phead h3{font:700 1.25rem var(--mono);margin:0 auto 0 0;letter-spacing:-.01em;text-transform:none;color:var(--ink)}"
    ".pmodel small,.proles small{font:650 0.9375rem var(--sans);letter-spacing:0;text-transform:none;color:var(--muted);margin-bottom:4px}"
    ".pmodel b{display:block;font:650 1.5rem/1.3 var(--mono);overflow-wrap:break-word;color:var(--ink)}"
    ".pcard dl{display:grid;grid-template-columns:max-content minmax(0,1fr);gap:7px 16px;margin:0;font-size:1rem;padding:14px 0;border-top:1px solid var(--line);border-bottom:1px solid var(--line)}"
    ".pcard dt{color:var(--muted);font-size:0.9375rem}.pcard dd{margin:0;font-family:var(--mono);overflow-wrap:break-word}"
    ".pcard dd .chip{margin-left:8px;vertical-align:1px}"
    # the New profile card (#1339): a form in the last card of the grid
    ".newpcard .np{display:flex;flex-direction:column;gap:4px;font:600 0.8125rem var(--sans);color:var(--muted)}"
    ".newpcard .np input,.newpcard .np select{font:0.875rem var(--mono);padding:5px 8px;border:1px solid var(--line-2);border-radius:var(--r-sm);background:var(--panel-2);color:var(--ink);min-width:0}"
    ".newpcard .to{font-size:0.8125rem;color:var(--faint);margin:0;overflow-wrap:anywhere}"
    ".pcard.pending{border-style:dashed;box-shadow:none}"
    ".proles p{margin:0;font-size:1rem}"
    ".proles li{display:inline-flex;align-items:baseline;gap:5px;padding:3px 11px;border-radius:999px;background:var(--raised);border:1px solid var(--line);font:600 0.9375rem var(--sans)}"
    ".proles li.own{background:var(--accent-bg);color:var(--accent-ink)}"
    ".proles li i{font:500 0.8125rem var(--mono);font-style:normal}"
    ".pfoot{margin-top:auto;display:flex;flex-direction:column;gap:6px}"
    ".pfoot p{margin:0;display:flex;flex-wrap:wrap;gap:6px}"
    ".pfoot>.btn{width:100%;padding:8px 12px}"
    ".btn.inuse[disabled]{opacity:1;background:var(--done-bg);color:var(--done);border-color:transparent}"
    # the Stages table
    # the row label is a <th>: undo the column-header look (uppercase, spaced, faint)
    "table.stages th:first-child{width:32%}"
    "table.stages tr:first-child th:nth-child(2){width:76px}"
    "table.stages th,table.stages td{padding:14px 16px;vertical-align:middle}"
    "table.stages th[scope=row]{text-align:left;text-transform:none;letter-spacing:normal;font:400 0.9375rem/1.4 var(--sans);color:var(--ink)}"
    "table.stages th[scope=row] a{font:650 1.125rem var(--sans);color:var(--ink)}"
    "table.stages .desc{font-size:0.8125rem;color:var(--muted);margin-top:2px;min-width:180px}"
    "table.stages td{white-space:nowrap}"
    "table.stages tr:has(input[role=switch]:not(:checked)) th[scope=row] a{color:var(--muted);text-decoration:line-through}"
    ".cellv{border:0;background:none;padding:0;cursor:pointer;color:inherit;font:inherit;text-align:left}"
    ".cellv:hover .value{text-decoration:underline dotted}"
    ".value.pill{background:var(--raised);border:1px solid var(--line);color:var(--ink);font:600 0.8125rem var(--mono);padding:3px 10px}"
    "table.stages .value.dim{font:italic 0.8125rem var(--sans);color:var(--muted)}"
    ".src{font-size:0.8125rem;color:var(--muted);margin-top:4px}"
    # the source line says how the value got there; the words are CSS so the
    # DOM text stays exactly what brief() returns
    ".src.src-inh::before{content:\"inherited from \"}"
    ".src.src-set::before{content:\"set in \"}"
    ".layers{font-size:0.8125rem;color:var(--muted);white-space:normal}"
    # the agent-wide cards
    ".kvcards{display:grid;grid-template-columns:repeat(auto-fit,minmax(240px,1fr));gap:14px;margin-top:14px}"
    ".kv{padding:18px 20px;display:flex;flex-direction:column;gap:6px;align-items:flex-start;background:var(--panel);border:1px solid var(--line-2);border-radius:var(--r);box-shadow:var(--sh-2);min-width:0}"
    ".kv>b{font:650 1.125rem var(--sans)}"
    ".kv small{color:var(--muted)}"
    # the floating save bar: only while the draft holds a change
    "#savebar{position:fixed;left:50%;bottom:18px;transform:translateX(-50%);z-index:50;display:flex;align-items:center;gap:10px;flex-wrap:wrap;background:var(--panel);border:1px solid var(--line-2);border-radius:var(--r);padding:8px 10px 8px 16px;box-shadow:var(--sh-2);width:max-content;max-width:calc(100vw - 24px)}"
    "#savebar[hidden]{display:none}"
    "#savebar-text{font:600 0.875rem var(--sans);overflow-wrap:anywhere;min-width:0}"
    # the fleet view: stat tiles, two-column cards, the Needs-you column
    ".tiles{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:12px;margin:14px 0 18px}"
    ".tile{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:14px 16px;min-width:0}"
    ".tile span{font-size:0.8125rem;color:var(--muted);font-weight:600}"
    ".tile b{display:block;font:650 2rem/1.2 var(--mono);letter-spacing:-.02em}"
    ".tile.amber{border-color:var(--rail)}.tile.amber b{color:var(--redo)}"
    ".fleet-wrap{display:grid;grid-template-columns:minmax(0,1fr) 320px;gap:16px;align-items:start}"
    ".fleet{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:12px}"
    ".fcard{padding:14px 16px;display:flex;flex-direction:column;gap:8px;min-width:0}"
    ".fcard .fhead{display:flex;align-items:flex-start;gap:8px}.fcard .fhead>div{flex:1;min-width:0}"
    ".fcard .owner{font-size:0.8125rem;color:var(--muted)}"
    ".fcard h3.name{font:700 1.125rem var(--mono);overflow-wrap:anywhere}"
    ".fcard .now{margin:0;font-size:0.875rem;color:var(--muted);overflow-wrap:anywhere}"
    ".nums{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:6px}"
    ".nums span{display:block;font-size:0.8125rem;color:var(--muted)}"
    ".nums .v{font:650 1.125rem var(--mono)}.nums .amber .v{color:var(--redo)}"
    ".fcard .pills{display:flex;flex-wrap:wrap;gap:6px;margin:0}"
    ".fcard .foot{display:flex;align-items:center;gap:8px;margin-top:auto}"
    ".needs-col{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:12px 14px;max-width:none}"
    ".needs-col h2{font:700 0.9375rem var(--sans);margin:0 0 6px}"
    "#needs-list{list-style:none;margin:0;padding:0}"
    "#needs-list li{border-top:1px solid var(--line);padding:7px 0}#needs-list li:first-child{border-top:0}"
    "#needs-list a{display:block;color:var(--ink)}#needs-list a:hover{text-decoration:none}"
    "#needs-list .head{font:650 0.8125rem var(--mono);color:var(--accent-ink)}"
    "#needs-list .date{font-size:0.8125rem;color:var(--muted);margin-left:6px}"
    "#needs-list .title{display:block;font-size:0.875rem;overflow-wrap:anywhere}"
    "#needs-all{margin:8px 0 0;font-size:0.8125rem;color:var(--muted)}"
    # the fleet's Add a project form and Config files block: cards, never wider than the screen
    "#add,#unlinked{margin-top:18px;padding:14px 16px;max-width:none}"
    "#add h2,#unlinked h2{font:700 0.9375rem var(--sans);margin:0}"
    "#add .addrow{display:flex;flex-wrap:wrap;gap:8px;align-items:center}"
    "#add input,#unlinked select{font:0.875rem var(--mono);padding:6px 10px;border:1px solid var(--line-2);border-radius:var(--r-md);background:var(--panel-2);color:var(--ink);min-width:0;max-width:100%}"
    "#add input{flex:1 1 220px;width:100%;max-width:560px}"
    "#add small,#unlinked small{color:var(--muted)}#add .error{margin:0;font-size:0.875rem;color:var(--fail)}#add .error:empty{display:none}"
    # the add card's folder browser and its checkout suggestions (#1298): rows
    # of one column, wrapping, so a long path never pushes the page sideways
    "#suggest,#browse{margin-top:12px}"
    "#suggest h3{font:650 0.8125rem var(--sans);margin:0 0 4px;color:var(--muted)}"
    "#suggestions,#folder-list{list-style:none;margin:0;padding:0;max-height:18rem;overflow-y:auto}"
    "#suggestions li,#folder-list li{display:flex;flex-wrap:wrap;align-items:center;gap:8px;border-top:1px solid var(--line);padding:6px 0;min-width:0}"
    "#suggestions li:first-child,#folder-list li:first-child{border-top:0}"
    "#suggestions code,#folder-list code{flex:1 1 12rem;min-width:0;font:0.8125rem var(--mono);overflow-wrap:anywhere}"
    "#suggestions .tags,#folder-list .tags{font-size:0.8125rem;color:var(--muted)}"
    "#browse .brow{display:flex;flex-wrap:wrap;align-items:center;gap:8px;margin:0 0 6px}"
    "#browse .brow code{flex:1 1 10rem;min-width:0;font:0.8125rem var(--mono);overflow-wrap:anywhere;color:var(--muted)}"
    "#browse .note{margin:6px 0 0;font-size:0.8125rem;color:var(--fail)}#browse .note:empty{display:none}"
    "#unlinked ul{list-style:none;margin:0;padding:0}"
    "#unlinked li{border-top:1px solid var(--line);padding:8px 0;overflow-wrap:anywhere}#unlinked li:first-child{border-top:0}"
    "#unlinked li code{display:block}#unlinked .menu{margin:6px 0 0}#unlinked .menu select{margin-right:6px}"
    ".editor{display:flex;border:1px solid var(--line);border-radius:var(--r);height:60vh;overflow:hidden;background:var(--panel)}"
    ".editor pre,.editor textarea{font:0.875rem/1.75 var(--mono);margin:0;padding:10px}"
    ".editor pre{overflow:hidden;text-align:right;min-width:3em;color:var(--faint);background:var(--panel-2);border-right:1px solid var(--line)}"
    ".editor textarea{flex:1;border:0;resize:none;white-space:pre;background:var(--panel);color:var(--ink)}"
    ".warning{color:var(--redo)}.failed{color:var(--fail);font-weight:700}"
    "#problems button,#problems select{margin-left:6px}"
    "@media (max-width:980px){.fleet-wrap{grid-template-columns:1fr}}"
    "@media (max-width:760px){.layout{flex-direction:column;gap:0}"
    "nav.side{width:100%;flex-direction:row;flex-wrap:wrap;gap:4px;padding:10px 12px 0}"
    "nav.side .rule{display:none}main{width:100%;padding:10px 12px 120px}"
    ".group,.summary{padding:16px 14px}.run{grid-template-columns:minmax(0,1fr);gap:8px}"
    ".fleet{grid-template-columns:1fr}.tiles{grid-template-columns:repeat(2,minmax(0,1fr))}"
    "#status{margin-left:0;width:100%;order:9}}"
    # narrow phones: profile cards go full width, and each stage row becomes a
    # stacked block -- stage name, then label/value pairs. Same table markup,
    # labels come from the data-col attribute.
    "@media (max-width:600px){.pcards{grid-template-columns:1fr}"
    "table.stages{min-width:0}"
    "table.stages tr{display:block;border:1px solid var(--line-2);border-radius:var(--r-md);"
    "background:var(--panel);box-shadow:var(--sh);margin-bottom:12px;padding:4px 14px}"
    "table.stages tr:first-child{display:none}"
    "table.stages th,table.stages td{display:block;border-bottom:0;padding:8px 0}"
    "table.stages td[data-col]::before{content:attr(data-col);display:block;"
    "font:700 0.8125rem var(--sans);letter-spacing:.1em;text-transform:uppercase;"
    "color:var(--faint);margin-bottom:3px}"
    "table.stages td[data-col=on]{display:flex;align-items:center;gap:10px}"
    "table.stages .desc{min-width:0}}")


def link_attrs(url):
    """The extra attributes for an `<a href=url>` (#1410): an http(s) address
    leaves Talos, so it opens in a new tab with the opener reference dropped.
    The pages link to their own pages only by relative address, and those and
    fragments keep this tab. Every page-rendering script writes an external
    anchor through here, so the guard test can demand it."""
    if not re.match(r"https?://", str(url or ""), re.I):
        return ""
    return ' target="_blank" rel="noopener noreferrer"'


def since(text, moment, form, live):
    """`text`, how long ago `moment` was, marked on a live page (#1415) so
    /live.js counts it on; `form` names how it is written (its FORMS). Its own
    element name, so no rule for a span reaches it."""
    if not live or moment is None:
        return text
    return '<talos-since data-since="%d" data-form="%s">%s</talos-since>' % (moment.timestamp(), form, text)


def theme_links():
    """Map header theme switch: plain links, CSS :target, survives meta refresh."""
    return ('<span class="themes" aria-label="Theme">'
            '<a id="ui-auto" href="#ui-auto">Auto</a><a id="ui-light" href="#ui-light">Light</a>'
            '<a id="ui-dark" href="#ui-dark">Dark</a></span>')


def theme_toggle():
    """Settings header theme switch: buttons persisted by SHARED_JS."""
    return ('<span class="themes" id="ui-themes" role="group" aria-label="Theme">'
            '<button data-t="">Auto</button><button data-t="light">Light</button>'
            '<button data-t="dark">Dark</button></span>')


def brand_html():
    """The header's Talos mark and name, linking the fleet view `/` (#1239)."""
    return '<a class="brand" href="/" title="All projects">%sTalos</a>' % MARK_SVG


def tabs_html(tabs):
    """The header's two-tab control (#1239). tabs: (key, label, href, current,
    icon) tuples; the current tab carries aria-current="page", and a tab with
    no href (a project the registry gives no map page) is shown, not linked."""
    out = []
    for key, label, href, current, icon in tabs:
        mark = ' aria-current="page"' if current else ""
        if href:
            out.append('<a class="tab" data-tab="%s" href="%s"%s%s>%s%s</a>'
                       % (key, html.escape(href, quote=True), link_attrs(href), mark,
                          icon, html.escape(label)))
        else:
            out.append('<span class="tab" data-tab="%s"%s>%s%s</span>' % (key, mark, icon, html.escape(label)))
    return '<nav class="tabs" aria-label="Pages">%s</nav>' % "".join(out)


# Served on the settings pages (whose CSP allows same-origin scripts). It
# persists the theme and mirrors #status into a toast. The "Saves to" picker
# (#1239) stages through the settings page's own script (talos_settings_js.py),
# so it runs the same checks and the same /save as every field, with no
# endpoint of its own.
# Every dropdown is a <details> popup; a click anywhere outside an open one
# closes it, and so does a click on a data-menu-close button inside it (#1585). Folds (Show more, Earlier fleet layout) are <details> too but not
# dropdowns, so they are not in MENUS. The settings server serves this at
# /menus.js for every page it serves; the Buzz plugin applies the same MENUS
# inside its map frame, whose static page runs no script (buzz-plugin/plugin.js).
MENU_JS = """
(function(){
  var MENUS="details.dd,details.picker,details.menu,details.mc-menu";
  document.addEventListener("click",function(ev){
    var close=ev.target.closest&&ev.target.closest("[data-menu-close]");
    document.querySelectorAll(MENUS).forEach(function(d){
      if(d.open&&(!d.contains(ev.target)||close))d.open=false;
    });
  });
})();
"""
MENU_SCRIPT = '<script src="/menus.js" defer></script>'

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
