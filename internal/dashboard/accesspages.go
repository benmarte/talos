package dashboard

import (
	"fmt"
	"html"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/access"
	"github.com/benmarte/talos/internal/mission"
	"github.com/benmarte/talos/internal/projectmap"
	"github.com/benmarte/talos/internal/webui"
)

const accessStyle = `<link rel="stylesheet" href="/access.css">`

const themeMark = `data-piece="theme"`

// awayPage adds what only the configured address has: who is signed in, with the
// way out, or the way in. The rest of a page is the one that this machine shows.
func awayPage(body string, v *visit) string {
	control := `<a class="btn primary px-signin" href="/signin">Sign in</a>`
	if v.who != nil {
		control = `<details class="mc-menu tx-menu tx-who"><summary aria-label="Your account, ` + html.EscapeString(v.who.Name) + `, ` + roleWord(v.who.Role) + `"><span class="tx-main"><b>` + html.EscapeString(v.who.Name) + `</b><small class="` + string(v.who.Role) + `">` + roleWord(v.who.Role) +
			`</small></span><span class="tx-face">` + html.EscapeString(initials(v.who.Name)) + `</span></summary><div class="mc-pop"><a class="btn" href="/account">Your account</a>` + `<form method="post" action="/signout"><input type="hidden" name="csrf_token" value="` + v.who.CSRF + `"><button class="btn">Sign out</button></form></div></details>`
	}
	if i := strings.Index(body, themeMark); i >= 0 {
		if at := strings.LastIndexByte(body[:i], '<'); at >= 0 {
			body = body[:at] + control + body[at:]
		}
	}
	head := accessStyle
	if v.who != nil {
		head += `<script src="/session.js" defer></script>`
		body = strings.Replace(body, "<body", `<body data-as="`+v.mark()+`"`, 1)
	}
	body = strings.Replace(body, "</head>", head+"</head>", 1)
	// The chooser would open on the machine's own screen.
	return strings.Replace(body, `<button type="button" class="btn" id="browse-btn">Choose folder…</button>`, "", 1)
}

// awayFleet says on the Fleet page what the person's role is good for.
func awayFleet(body string, v *visit) string {
	word := "Viewer: can read everything here, with no controls or settings."
	if v.admin() {
		word = "Admin: the same view, plus Stop, settings, users and project visibility."
	} else {
		body = strings.Replace(body, " registered, newest first.", " you can see, newest first.", 1)
	}
	at := strings.LastIndex(body, "</main>")
	return body[:at] + `<p class="tx-hint" data-part="role">` + word + `</p>` + body[at:]
}

func roleWord(r access.Role) string {
	if r == access.Admin {
		return "Admin"
	}
	return "Viewer"
}

func (d *dashboard) accessDocument(w http.ResponseWriter, r *http.Request, title, tabs, scripts, body string) {
	css := accessStyle
	if !d.local(r) {
		css = "" // awayPage adds it
	}
	page := `<!doctype html><html lang="en" data-parts="mission-control"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>` + html.EscapeString(title) +
		`</title><link rel="icon" type="image/svg+xml" href="/favicon.svg"><link rel="stylesheet" href="/style.css">` + css + `<script src="/ui.js" defer></script><script src="/menus.js" defer></script>` + scripts +
		`</head><body><header class="top" data-part="header">` + webui.Mark(webui.Brand, "brand") + tabs + `<span id="status" role="status"></span>` + webui.Mark(webui.ThemeToggle, "theme") + `</header>` + body + `</body></html>`
	v := visitOf(r)
	if v != nil && v.who != nil && !(d.info.Writable && v.admin()) {
		// document gives the token of changes to admins alone. Here everybody
		// changes something of their own.
		page = strings.Replace(page, "<body", `<body data-csrf="`+v.who.CSRF+`"`, 1)
	}
	d.document(w, r, page, v != nil && !v.admin(), "")
}

const accessScript = `<script src="/access.js" defer></script>`

func (d *dashboard) signInPage(w http.ResponseWriter, r *http.Request, v *visit) {
	if r.URL.Path == "/signin" && v.who != nil {
		w.Header().Set("Location", "/")
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	const enroll = `<main class="tx-gate"><section class="tx-card"><h1>Set your password</h1><p class="tx-lead">Use the one-time code that you were given. It works once and for a day.</p>
<form class="tx-form" id="tx-enroll"><label>Name<input name="name" autocomplete="username" autocapitalize="none" spellcheck="false" required></label>
<label>One-time code<input class="tx-code" name="code" autocomplete="off" autocapitalize="characters" spellcheck="false" required></label>
<label>New password<input type="password" name="password" autocomplete="new-password" minlength="12" maxlength="256" required></label>
<label>The same password again<input type="password" name="again" autocomplete="new-password" minlength="12" maxlength="256" required></label>
<p class="tx-hint">At least 12 characters. A few unrelated words work well.</p><p class="tx-error" role="alert"></p><button class="btn primary">Save and sign in</button></form>
<noscript><p class="tx-error">This page needs JavaScript.</p></noscript></section></main>`
	const signin = `<main class="tx-gate"><section class="tx-card" id="tx-signin"><h1>Sign in to Talos</h1>
<div class="tx-form" data-first><button type="button" class="btn primary" id="tx-passkey" data-passkey hidden>Use a passkey</button><div class="tx-or" data-passkey hidden>or</div></div>
<form class="tx-form" id="tx-password" data-first><label>Name<input name="name" autocomplete="username" autocapitalize="none" spellcheck="false" required></label>
<label>Password<input type="password" name="password" autocomplete="current-password" maxlength="256" required></label><button class="btn">Sign in</button></form>
<form class="tx-form" id="tx-code" hidden><p class="tx-lead">Enter the six digits of your authenticator app, or one of your recovery codes.</p>
<label>Code<input class="tx-code" name="code" inputmode="text" autocomplete="one-time-code" autocapitalize="characters" spellcheck="false" required></label><button class="btn primary">Continue</button></form>
<p class="tx-error" role="alert"></p><p class="tx-hint">Accounts are made by the owner of this dashboard. If you have a one-time code, <a href="/enroll">set your password</a>.</p>
<noscript><p class="tx-error">Signing in needs JavaScript.</p></noscript></section></main>`
	title, body := "Sign in · Talos", signin
	if r.URL.Path == "/enroll" {
		title, body = "Set your password · Talos", enroll
	}
	d.accessDocument(w, r, title, "", accessScript, body)
}

func awayTabs(v *visit, active string) string {
	tabs := []webui.Tab{{Label: "Fleet", Href: "/"}, {Label: "Run history", Href: "/history"}}
	if v == nil || v.admin() {
		tabs = append(tabs, webui.Tab{Label: "Users & access", Href: "/access", Active: active == "access"}, webui.Tab{Label: "Global settings", Href: "/global"})
	}
	if v != nil {
		tabs = append(tabs, webui.Tab{Label: "Your account", Href: "/account", Active: active == "account"})
	}
	return webui.Mark(webui.Tabs(tabs...), "tabs")
}

func shortDate(t time.Time) string { return t.UTC().Format("2 Jan 2006, 15:04") + " UTC" }

func (d *dashboard) accountPage(w http.ResponseWriter, r *http.Request, v *visit) {
	esc := html.EscapeString
	var me *access.User
	for i := range v.state.Users {
		if v.state.Users[i].ID == v.who.ID {
			me = &v.state.Users[i]
		}
	}
	if me == nil {
		refuse(w, http.StatusNotFound)
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<main class="tx-page" id="tx-account"><h1>Your account</h1><section class="tx-panel"><div class="tx-row"><div class="tx-main"><b>%s</b><small>%s · signed in with %s</small></div></div>`, esc(me.Name), roleWord(me.Role), esc(v.who.Method))
	if me.Role == access.Admin {
		b.WriteString(`<p class="tx-hint">As an admin you can change every setting and stop work. Signing in again is needed after 12 hours, or 2 hours without use.</p>`)
	} else {
		b.WriteString(`<p class="tx-hint">As a viewer you can read the projects that an admin opened to you, and their logs. You cannot change anything.</p>`)
	}
	b.WriteString(`</section>`)

	word := "Change it here. Every other browser is signed out."
	if me.Password == "" {
		word = "You have no password yet. With one you can sign in here directly."
	}
	b.WriteString(`<section class="tx-panel"><h2>Password</h2><p class="tx-hint">` + word + `</p><form class="tx-form" id="tx-new-password"><input type="text" name="username" value="` + esc(me.Name) + `" autocomplete="username" hidden><div class="tx-line"><label>New password<input type="password" name="password" autocomplete="new-password" minlength="12" maxlength="256" required></label><label>The same password again<input type="password" name="again" autocomplete="new-password" minlength="12" maxlength="256" required></label><button class="btn">Change password</button></div><p class="tx-error" role="alert"></p></form></section>`)

	b.WriteString(`<section class="tx-panel"><h2>Passkeys</h2><p class="tx-hint">Sign in with your fingerprint, your face or a security key instead of the password and the code.</p><ul class="tx-list">`)
	for _, key := range me.Passkeys {
		used := "not used yet"
		if !key.Used.IsZero() {
			used = "last used " + shortDate(key.Used)
		}
		fmt.Fprintf(&b, `<li class="tx-row"><div class="tx-main"><b>%s</b><small>added %s · %s</small></div><button type="button" class="btn mini" data-act="passkey-drop" data-id="%s">Remove</button></li>`, esc(key.Name), shortDate(key.Created), used, esc(key.ID))
	}
	b.WriteString(`</ul><div class="tx-do"><button type="button" class="btn" data-act="passkey-new">Add a passkey</button></div><p class="tx-error" role="alert"></p></section>`)

	b.WriteString(`<section class="tx-panel"><h2>Authenticator app</h2>`)
	if me.TOTP != nil {
		fmt.Fprintf(&b, `<p><span class="tx-tag on">On</span></p><p class="tx-hint">Your password asks for a code. %d of 10 recovery codes are left.</p><div class="tx-do"><button type="button" class="btn" data-act="totp-off">Turn off</button></div><p class="tx-error" role="alert"></p>`, len(me.TOTP.Recovery))
	} else {
		b.WriteString(`<p class="tx-hint">Ask for a six-digit code after the password.</p><div class="tx-do"><button type="button" class="btn" data-act="totp-new">Set up</button></div><p class="tx-error" role="alert"></p>
<form class="tx-form" id="tx-totp" hidden><p>Add this key to your authenticator app. On a phone, <a data-link href="#">open the app with it</a>.</p><code class="tx-key" data-secret></code><label>The code that the app shows now<input class="tx-code" name="code" inputmode="numeric" autocomplete="one-time-code" maxlength="7" required></label><p class="tx-error" role="alert"></p><div class="tx-do"><button class="btn primary">Turn on</button></div></form>
<div id="tx-codes" hidden><p><b>Keep these recovery codes somewhere safe.</b> Each one replaces a code once. They are not shown again.</p><ul class="tx-codes"></ul><p><a class="btn" href="/account">I have saved them</a></p></div>`)
	}
	b.WriteString(`</section><section class="tx-panel"><h2>Where you are signed in</h2><ul class="tx-list">`)
	others := 0
	for i := len(v.state.Sessions) - 1; i >= 0; i-- {
		one := v.state.Sessions[i]
		if one.User != me.ID || one.Epoch != me.Epoch {
			continue
		}
		tag := ""
		if v.who.Session(&one) {
			tag = `<span class="tx-tag on">This browser</span>`
		} else {
			others++
		}
		fmt.Fprintf(&b, `<li class="tx-row"><div class="tx-main"><b>%s</b><small>since %s · with %s</small></div>%s</li>`, esc(one.Device), shortDate(one.Created), esc(one.Method), tag)
	}
	if v.claim != nil {
		b.WriteString(`<li class="tx-row"><div class="tx-main"><b>Trusted sign-in</b><small>The service in front of this dashboard signed you in. Sign out there as well.</small></div></li>`)
	}
	b.WriteString(`</ul>`)
	if others > 0 {
		b.WriteString(`<div class="tx-do"><button type="button" class="btn" data-act="signout-others">Sign out the others</button></div>`)
	}
	b.WriteString(`<p class="tx-error" role="alert"></p></section></main>`)
	d.accessDocument(w, r, "Your account · Talos", awayTabs(v, "account"), accessScript, b.String())
}

// initials are the two letters in the round mark of an account.
func initials(name string) string {
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '.' || r == '-' || r == '_' })
	switch {
	case len(parts) > 1:
		return strings.ToUpper(parts[0][:1] + parts[len(parts)-1][:1])
	case len(parts) == 1:
		return strings.ToUpper(parts[0][:min(2, len(parts[0]))])
	}
	return "?"
}

// peopleTab adds the way to Users & access beside the global settings, on every
// page that has them. A dashboard without an address of its own has no accounts.
func peopleTab(body string) string {
	at := strings.Index(body, `<a class="tab" data-tab="global"`)
	if at < 0 || strings.Contains(body, `data-tab="users"`) {
		return body
	}
	const tab = `<a class="tab" data-tab="users" href="/access">Users &amp; access</a>`
	return body[:at] + tab + body[at:]
}

// peoplePanel stands first in the global settings.
const peoplePanel = `<section class="tx-panel tx-link" data-part="people"><div class="tx-main"><h2>Users &amp; access</h2><p class="tx-hint">Who can sign in, what they see, and what everybody may see without signing in. This is kept apart from the settings below, and is in no settings file.</p></div><a class="btn" href="/access">Open Users &amp; access</a></section>`

// signInWays are the ways in that an account has set up, and how good they are:
// "on" for a passkey or a code app, "warn" for a password alone or none.
func signInWays(u *access.User, state *access.State) (ways []string, class string) {
	class = "on"
	if len(u.Passkeys) > 0 {
		ways = append(ways, "Passkey")
	}
	if u.Password != "" && u.TOTP != nil {
		ways = append(ways, "Code app")
	}
	if len(ways) == 0 {
		switch {
		case u.Password != "":
			ways, class = append(ways, "Password only"), "warn"
		case state.Config.Trusted != nil && u.Email != "":
			ways, class = append(ways, "Trusted sign-in"), ""
		default:
			ways, class = append(ways, "Not set up"), "warn"
		}
	}
	return ways, class
}

func (d *dashboard) personRow(b *strings.Builder, u *access.User, state *access.State, me string, names []string, entries map[string]mission.Entry) {
	esc := html.EscapeString
	now := d.now()
	var last time.Time
	open := 0
	for _, one := range state.Sessions {
		if one.User == u.ID && one.Epoch == u.Epoch {
			open++
			if one.Seen.After(last) {
				last = one.Seen
			}
		}
	}
	note := ""
	switch {
	case u.ID == me:
		note = "You"
	case u.Disabled:
		note = "Disabled"
	case open > 0 && now.Sub(last) < 15*time.Minute:
		note = "Active now"
	case open > 0:
		note = "Last active " + shortDate(last)
	case u.Open(now):
		note = "Invited, link open until " + shortDate(u.Invite.Expires)
	case u.Invite != nil:
		note = "Link expired or out of date"
	case u.Ready():
		note = "Not signed in"
	case state.Config.Trusted != nil && u.Email != "":
		note = "Signs in with " + trustedName(state.Config.Trusted)
	default:
		note = "Needs a link"
	}
	if u.Email != "" {
		note += " · " + u.Email
	}

	ways, class := signInWays(u, state)

	option := func(r access.Role) string {
		chosen := ""
		if u.Role == r {
			chosen = " selected"
		}
		return `<option value="` + string(r) + `"` + chosen + `>` + roleWord(r) + `</option>`
	}
	projects := "All"
	if u.Role != access.Admin {
		word := fmt.Sprintf("All %d", len(entries))
		if !u.Every {
			var given []string
			for _, slug := range names {
				if u.Sees(slug, entries[slug].Root) {
					given = append(given, slug)
				}
			}
			switch len(given) {
			case 0:
				word = "None"
			case 1:
				word = given[0]
			default:
				word = fmt.Sprintf("%d of %d", len(given), len(entries))
			}
		}
		projects = `<details class="mc-menu tx-menu"><summary aria-label="Projects of ` + esc(u.Name) + `">` + esc(word) + `</summary><form class="mc-pop tx-choose" data-form="projects" data-id="` + u.ID + `">` +
			chooseProjects(names, func(slug string) bool { return u.Every || u.Sees(slug, entries[slug].Root) }, u.Every) +
			`<p>They have to sign in again. A link that was not used yet stops working.</p><button class="btn primary">Save</button></form></details>`
	}
	button := func(act, word string) string {
		return `<button type="button" class="btn" data-act="` + act + `" data-id="` + u.ID + `" data-name="` + esc(u.Name) + `">` + word + `</button>`
	}
	more := ""
	if !(u.Role == access.Admin && u.Ready()) && !u.Disabled {
		word := "New link"
		if u.Ready() {
			word = "New password link"
		}
		more += button("code", word)
	}
	if open > 0 {
		more += button("signout", "Sign out everywhere")
	}
	if u.Disabled {
		more += button("enable", "Enable")
	} else {
		more += button("disable", "Disable")
	}
	more += button("remove", "Delete")
	mail := `<form class="tx-form" data-form="email" data-id="` + u.ID + `"><label>Email, for trusted sign-in<input name="email" type="email" autocomplete="off" value="` + esc(u.Email) + `"></label><button class="btn">Save email</button></form>`
	fmt.Fprintf(b, `<tr data-user="%s"><th scope="row"><span class="tx-face" aria-hidden="true">%s</span><span class="tx-main"><b>%s</b><small>%s</small></span></th><td data-head="Role"><select data-act="role" data-id="%s" data-was="%s" aria-label="Role of %s">%s%s</select></td><td data-head="Projects">%s</td><td data-head="Sign-in"><span class="tx-way %s">%s</span></td><td class="tx-more"><details class="mc-menu tx-menu"><summary aria-label="More for %s">⋯</summary><div class="mc-pop">%s%s</div></details></td></tr>`,
		esc(u.Name), esc(initials(u.Name)), esc(u.Name), esc(note), u.ID, u.Role, esc(u.Name), option(access.Viewer), option(access.Admin), projects, class, strings.Join(ways, ", "), esc(u.Name), more, mail)
}

func chooseProjects(names []string, chosen func(string) bool, every bool) string {
	var b strings.Builder
	all := ""
	if every {
		all = " checked"
	}
	b.WriteString(`<fieldset class="tx-pick"><legend class="mc-sr">Projects</legend><label><input type="checkbox" name="all"` + all + `> <b>All projects, later ones too</b></label>`)
	for _, slug := range names {
		on := ""
		if chosen(slug) {
			on = " checked"
		}
		b.WriteString(`<label><input type="checkbox" name="project" value="` + html.EscapeString(slug) + `"` + on + `> ` + html.EscapeString(slug) + `</label>`)
	}
	return b.String() + `</fieldset>`
}

func (d *dashboard) accessPage(w http.ResponseWriter, r *http.Request) {
	esc := html.EscapeString
	v := visitOf(r)
	const title = "Users &amp; access"
	state, err := d.door.store.State()
	var b strings.Builder
	b.WriteString(`<main class="tx-page wide" id="tx-people"><h1>` + title + `</h1>`)
	switch {
	case err != nil:
		// Only the local operator gets here: nobody else is let in meanwhile.
		b.WriteString(`<section class="tx-panel"><h2>The access files cannot be used</h2><p>` + esc(err.Error()) + `</p><p class="tx-hint">Until that is corrected, the dashboard answers on this machine only. <code>talos access status</code> says the same.</p></section></main>`)
		d.accessDocument(w, r, "Users & access · Talos", awayTabs(v, "access"), "", b.String())
		return
	case state.Config.URL == "":
		b.WriteString(`<section class="tx-panel"><h2>Only this machine</h2><p>The dashboard has no address of its own, so only this computer opens it.</p><p>To reach it from elsewhere, run this in a terminal here. It asks for the first admin's password:</p><code class="tx-key">talos access setup https://talos.example.com --admin NAME</code><p class="tx-hint">Nothing becomes public by that. You choose the public projects afterwards, on this page.</p></section></main>`)
		d.accessDocument(w, r, "Users & access · Talos", awayTabs(v, "access"), "", b.String())
		return
	}
	entries, _ := projectmap.MissionEntries(d.runs.Home)
	names := make([]string, 0, len(entries))
	for slug := range entries {
		if projectName(slug) {
			names = append(names, slug)
		}
	}
	slices.Sort(names)

	b.WriteString(`<p class="tx-error" id="tx-problem" role="alert"></p><div class="tx-two"><section class="tx-panel" data-part="people"><div class="tx-head"><h2>People</h2><button type="button" class="btn" data-act="add" aria-expanded="false" aria-controls="tx-add">Add user</button></div>`)
	b.WriteString(`<div id="tx-new-code" class="tx-panel deep" hidden><p>Send this link to <b data-name></b>, by a way that only they read. It works once, for a day, for the role and projects chosen now. It is not shown again, and nobody gets an email.</p><code class="tx-key" data-link></code><div class="tx-do"><button type="button" class="btn primary" data-act="copy">Copy link</button><a class="btn" href="/access">Done</a></div></div>`)
	b.WriteString(`<form class="tx-form tx-panel deep" id="tx-add" hidden><div class="tx-line"><label>Name<input name="name" autocomplete="off" autocapitalize="none" spellcheck="false" maxlength="32" placeholder="sam.lee" required></label><label>Role<select name="role"><option value="viewer">Viewer: sees projects and logs</option><option value="admin">Admin: changes everything</option></select></label><label>Email, for trusted sign-in (optional)<input name="email" type="email" autocomplete="off"></label></div><div data-viewer>` +
		chooseProjects(names, func(string) bool { return false }, false) + `</div><div class="tx-do"><button class="btn primary">Make the link</button></div></form>`)
	b.WriteString(`<table class="tx-people"><thead><tr><th>Person</th><th>Role</th><th>Projects</th><th>Sign-in</th><th><span class="mc-sr">More</span></th></tr></thead><tbody>`)
	me := ""
	if v != nil {
		me = v.who.ID
	}
	for i := range state.Users {
		d.personRow(&b, &state.Users[i], state, me, names, entries)
	}
	if len(state.Users) == 0 {
		b.WriteString(`<tr><td colspan="5" class="tx-hint">Nobody has an account yet.</td></tr>`)
	}
	b.WriteString(`</tbody></table><p class="tx-hint">No self sign-up. Only admins add people. An admin who loses the password or the second factor is helped on the machine: <code>talos access reset NAME</code>.</p></section>`)

	// What everybody sees.
	on := ""
	if state.Config.Public.Enabled {
		on = " checked"
	}
	b.WriteString(`<section class="tx-panel" data-part="visibility"><div class="tx-head"><h2>Project visibility</h2><a class="btn" href="/access/preview">Preview</a></div><p class="tx-hint">Who can see it without signing in</p><label class="tx-switch"><input type="checkbox" data-act="public"` + on + `><span class="tx-main"><b>Public page</b><small>` +
		map[bool]string{true: "On. Everybody with the address sees the shared projects.", false: "Off. Nobody sees anything without signing in, whatever is chosen below."}[state.Config.Public.Enabled] + `</small></span></label><ul class="tx-list">`)
	shared := map[string]access.Approved{}
	rows := slices.Clone(names)
	for _, a := range state.Config.Public.Projects {
		shared[a.Slug] = a
		if _, there := entries[a.Slug]; !there {
			rows = append(rows, a.Slug)
		}
	}
	for _, slug := range rows {
		a, public := shared[slug]
		entry, there := entries[slug]
		level, note := Private, ""
		if public {
			level = Summary
			if a.Stages {
				level = Stages
			}
			switch {
			case !there:
				note = "Not in the project list any more, so not shown"
			case entry.Root != a.Root:
				note = "Shared from another folder, so not shown. Make it private, then share it again"
			}
		}
		options := ""
		for _, one := range [][2]string{{Private, "Private"}, {Summary, "Public summary"}, {Stages, "Public with stages"}} {
			chosen := ""
			if one[0] == level {
				chosen = " selected"
			}
			options += `<option value="` + one[0] + `"` + chosen + `>` + one[1] + `</option>`
		}
		dot := ""
		if public && note == "" {
			dot = " on"
		}
		if note != "" {
			note = `<small>` + note + `</small>`
		}
		fmt.Fprintf(&b, `<li class="tx-row"><i class="tx-dot%s" aria-hidden="true"></i><div class="tx-main"><b>%s</b>%s</div><select data-act="project" data-slug="%s" data-was="%s" data-label="%s" aria-label="Who can see %s">%s</select>`, dot, esc(slug), note, esc(slug), level, esc(a.Name), esc(slug), options)
		if public {
			fmt.Fprintf(&b, `<form class="tx-name" data-form="name" data-slug="%s" data-level="%s"><input name="label" aria-label="Public name of %s" placeholder="Public name (optional)" maxlength="80" value="%s"><button class="btn">Save name</button></form>`, esc(slug), level, esc(slug), esc(a.Name))
		}
		b.WriteString(`</li>`)
	}
	if len(rows) == 0 {
		b.WriteString(`<li class="tx-hint">No project is registered yet.</li>`)
	}
	b.WriteString(`</ul><p class="tx-hint">A public summary shows the name, Working or Idle, and the merges. Stages adds how many changes are in progress and how far they are. New projects start private.</p></section></div>`)

	b.WriteString(`<section class="tx-panel"><h2>How people get here</h2><p>` + esc(state.Config.URL) + `</p>`)
	switch t := state.Config.Trusted; {
	case t == nil:
		b.WriteString(`<p class="tx-hint">People sign in on this dashboard. No other service vouches for them.</p>`)
	case t.Only:
		b.WriteString(`<p class="tx-hint">Every request needs the signed word of ` + esc(trustedName(t)) + `. Without it nobody gets in, and the public page does not open either.</p>`)
	default:
		b.WriteString(`<p class="tx-hint">` + esc(trustedName(t)) + ` can sign people in by their email. Everybody else signs in here.</p>`)
	}
	b.WriteString(`<p class="tx-hint">The address and the trusted service are changed with <code>talos access</code> on the machine. Accounts, sessions and this page's choices are private files there. No export, project file or saved page has them.</p></section></main>`)
	d.accessDocument(w, r, "Users & access · Talos", awayTabs(v, "access"), accessScript+`<script src="/people.js" defer></script>`, b.String())
}

func trustedName(t *access.Trusted) string {
	if t.Team != "" {
		return "Cloudflare Access (" + t.Team + ")"
	}
	return t.Issuer
}
