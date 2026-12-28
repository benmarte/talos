package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/access"
	"github.com/benmarte/talos/internal/edge"
	"github.com/benmarte/talos/internal/settings"
)

// The dashboard has one port. A tunnel or a proxy points at it and leaves the
// Host alone: that name is how the dashboard tells visitors from the person at
// this machine. The separate read-only port of dashboard.remote stays as it was,
// for those who have it, until talos access migrate --finish removes it.

func (t *operator) access() *access.Store { return access.Open(t.root) }

// newcomers adds an account that only the trusted service can sign in for every
// address that has none. They may look at every project, not change: that is what the old port gave.
func newcomers(s *access.State, emails []string, now time.Time) ([]string, error) {
	var made []string
	for _, email := range emails {
		email = strings.ToLower(strings.TrimSpace(email))
		known := false
		for _, u := range s.Users {
			known = known || u.Email == email
		}
		if known {
			continue
		}
		base := accountName(email)
		name := base
		for i := 2; s.Find(name) != nil; i++ {
			name = fmt.Sprintf("%.28s-%d", base, i)
		}
		u, err := s.Add(name, email, access.Viewer, now)
		if err != nil {
			return nil, err
		}
		if err := s.SetProjects(u, true, nil); err != nil {
			return nil, err
		}
		made = append(made, name+" ("+email+", viewer)")
	}
	return made, nil
}

var notInName = regexp.MustCompile(`[^a-z0-9._-]+`)

func accountName(email string) string {
	name, _, _ := strings.Cut(strings.ToLower(email), "@")
	name = strings.TrimLeft(notInName.ReplaceAllString(name, "-"), "._-")
	if len(name) > 32 {
		name = name[:32]
	}
	if name == "" {
		return "person"
	}
	return name
}

// expose saves the address and the trusted service, or says why it cannot.
func expose(s *access.State, host string, trusted access.Trusted, emails []string, now time.Time) ([]string, error) {
	at, err := access.ParseOrigin("https://" + host)
	if err != nil {
		return nil, err
	}
	if s.Config.URL != "" && s.Config.URL != at.URL {
		return nil, fmt.Errorf("the dashboard already has the address %s; change it with talos access url first", s.Config.URL)
	}
	if old := s.Config.Trusted; old != nil && (old.Team != trusted.Team || old.Issuer != trusted.Issuer || old.Audience != trusted.Audience) {
		return nil, errors.New("the dashboard already trusts another sign-in service; talos access trust off removes it")
	}
	s.Config.URL = at.URL
	if s.Config.Trusted == nil {
		s.Config.Trusted = &trusted
	}
	return newcomers(s, emails, now)
}

func (t *operator) told(made []string) {
	for _, one := range made {
		fmt.Fprintln(t.out, "tunnel: new account", one)
	}
}

// repoint moves the one rule that talos tunnel setup wrote from one port of this
// machine to another. Nothing else in the file changes, and a rule without
// Access in front of it is not moved.
func (t *operator) repoint(ctx context.Context, r remote, to int) (host string, err error) {
	unlock, err := t.lock(false)
	if err != nil {
		return "", err
	}
	defer unlock()
	before, err := readOwn(t.configPath(), false, maxBytes)
	if err != nil {
		return "", err
	}
	c, err := parseConfig(before)
	if err != nil {
		return "", err
	}
	if c.host == "" {
		return "", errors.New("config.yml was not written by talos tunnel setup, so change its service yourself")
	}
	moved := r
	moved.Port = to
	if c.ingress(c.host, moved) == "" {
		return c.host, nil // done already
	}
	if why := c.ingress(c.host, r); why != "" {
		return "", errors.New("the tunnel's rule is not as setup wrote it (" + why + "); correct it first")
	}
	after := bytes.Clone(before)
	for _, rule := range c.rules {
		if !strings.EqualFold(rule.fields["hostname"], c.host) {
			continue
		}
		var lines []string
		changed := 0
		for i, line := range c.lines {
			if i >= rule.start && i < rule.end && strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- ")), "service:") {
				next := strings.Replace(line, ":"+strconv.Itoa(r.Port), ":"+strconv.Itoa(to), 1)
				if next != line {
					changed++
				}
				line = next
			}
			lines = append(lines, line)
		}
		if changed != 1 {
			return "", errors.New("the tunnel's rule has another form; change its service yourself")
		}
		after = []byte(strings.Join(lines, ""))
	}
	check, err := parseConfig(after)
	if err != nil || check.ingress(c.host, moved) != "" {
		return "", errors.New("the tunnel's rule could not be moved safely; nothing was changed")
	}
	return c.host, t.apply(ctx, draft{}, before, after)
}

const oldSection = "old-remote.json"

const migrateUsage = `usage: talos access migrate [--url https://NAME]   prepare the one port; the old one goes on
       talos access migrate --switch            point the tunnel at the one port
       talos access migrate --finish            close the old port
       talos access migrate --back              undo, at any step`

// Migrate moves a dashboard.remote to the one port in steps. After every step,
// and between them, whoever could not read the pages before still cannot.
func Migrate(ctx context.Context, args []string, home, root string, stdout, stderr io.Writer) int {
	t := newOperator(home, root, stdout, stderr)
	step, address := "prepare", ""
	switch {
	case len(args) == 0:
	case len(args) == 2 && args[0] == "--url":
		address = args[1]
	case len(args) == 1 && (args[0] == "--switch" || args[0] == "--finish" || args[0] == "--back"):
		step = args[0][2:]
	default:
		fmt.Fprintln(stderr, migrateUsage)
		return 2
	}
	if err := t.migrate(ctx, step, address); err != nil {
		fmt.Fprintln(stderr, "access:", err)
		return 1
	}
	return 0
}

func (t *operator) migrate(ctx context.Context, step, address string) error {
	for _, dir := range []string{t.root, t.home} {
		if err := safeDir(dir); err != nil {
			return err
		}
	}
	data, err := readOwn(t.userPath(), false, maxBytes)
	if err != nil {
		return err
	}
	dashboard, local, err := dashboardConfig(data)
	if err != nil {
		return err
	}
	if local == 0 {
		local = edge.EditorPort
	}
	section := dashboard["remote"]
	saved := filepath.Join(t.access().Dir(), oldSection)
	if !dashboard.Has("remote") {
		if step != "back" {
			return errors.New("there is no dashboard.remote to migrate: nothing to do")
		}
		if section, err = readOwn(saved, true, maxBytes); err != nil || section == nil {
			return errors.New("there is no earlier dashboard.remote to go back to")
		}
	}
	// Both kinds end up with the same few facts.
	var r remote
	var trusted access.Trusted
	probe := object{"remote": section}
	secure, isEdge, err := secureEdge(probe, local)
	if err != nil {
		return err
	}
	if isEdge {
		r = remote{Port: secure.Port, Emails: secure.Emails}
		trusted = access.Trusted{Only: true, Issuer: secure.Issuer, Audience: secure.Audience, CertsURL: secure.Keys.String(), AssertionHeader: secure.Header}
	} else {
		if r, err = readRemote(section, local); err != nil {
			return err
		}
		trusted = access.Trusted{Only: true, Team: r.Team, Audience: strings.TrimSpace(r.Aud)}
		var m object
		if json.Unmarshal(section, &m) == nil {
			json.Unmarshal(m["certs_url"], &trusted.CertsURL)
		}
	}
	raw, err := readOwn(t.configPath(), false, maxBytes)
	if err != nil {
		return err
	}
	var c config
	if raw != nil {
		if c, err = parseConfig(raw); err != nil && !isEdge {
			return err
		}
	}
	owned := c.host != "" && !isEdge
	state, err := t.access().State()
	if err != nil {
		return err
	}

	switch step {
	case "prepare":
		host := ""
		if address != "" {
			at, err := access.ParseOrigin(address)
			if err != nil {
				return err
			}
			if !at.Secure {
				return errors.New("a tunnel or proxy needs an https address")
			}
			host = at.Host
		} else if host = c.publicHost(r); host == "" {
			return errors.New("which address do people use? Repeat with --url https://NAME")
		}
		var made []string
		if err := t.access().Update(func(s *access.State) (err error) {
			made, err = expose(s, host, trusted, r.Emails, time.Now())
			return err
		}); err != nil {
			return err
		}
		t.told(made)
		fmt.Fprintf(t.out, "access: prepared. The dashboard now also knows https://%s on port %d, and lets nobody in there without the signed word of the service in front of it.\n", host, local)
		fmt.Fprintf(t.out, "Nothing has changed for visitors: port %d answers as before, and the tunnel still points there.\nNext:\n", r.Port)
		if owned {
			fmt.Fprintf(t.out, "  talos access migrate --switch      point the tunnel at port %d\n", local)
		} else {
			fmt.Fprintf(t.out, "  point your proxy at http://127.0.0.1:%d instead of :%d, and let it pass the Host on unchanged\n", local, r.Port)
		}
		fmt.Fprintln(t.out, "  restart the tunnel or proxy, then talos tunnel verify\n  talos access migrate --finish      close the old port\n  talos access migrate --back        undo, at any step")
	case "switch":
		if state.Config.URL == "" || state.Config.Trusted == nil {
			return errors.New("run talos access migrate first")
		}
		if !owned {
			return fmt.Errorf("this tunnel or proxy was not set up by Talos: point it at http://127.0.0.1:%d yourself", local)
		}
		if state.Config.URL != "https://"+strings.ToLower(c.host) {
			return fmt.Errorf("the tunnel serves https://%s, but the dashboard's address is %s", c.host, state.Config.URL)
		}
		if live, _, _ := t.live(); live != 0 && live != local {
			return fmt.Errorf("the dashboard runs on port %d now, not on %d; restart it with talos ui --stop and talos ui first", live, local)
		}
		host, err := t.repoint(ctx, r, local)
		if err != nil {
			return err
		}
		fmt.Fprintf(t.out, "access: https://%s now goes to port %d in %s. Restart cloudflared to use it, then run talos tunnel verify.\nThe old port still answers as before. talos access migrate --back undoes this.\n", host, local, t.configPath())
	case "finish":
		if state.Config.URL == "" || state.Config.Trusted == nil {
			return errors.New("run talos access migrate first")
		}
		if owned {
			one := r
			one.Port = local
			if why := c.ingress(c.host, one); why != "" {
				return errors.New("the tunnel does not use the one port yet (" + why + "): run talos access migrate --switch first")
			}
		}
		if err := t.keep(saved, section); err != nil {
			return err
		}
		d, err := t.prepare(ctx, data, settings.Change{Op: "clear", Key: "dashboard.remote"})
		if err != nil {
			return err
		}
		if err := t.apply(ctx, d, nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(t.out, "access: removed dashboard.remote from %s and kept a copy for --back. Restart the dashboard (%s) and port %d closes.\n", t.userPath(), restart(), r.Port)
	case "back":
		if owned {
			one := r
			one.Port = local
			if c.ingress(c.host, r) != "" {
				if _, err := t.repoint(ctx, one, r.Port); err != nil {
					return err
				}
				fmt.Fprintf(t.out, "access: the tunnel points at port %d again. Restart cloudflared.\n", r.Port)
			}
		}
		if !dashboard.Has("remote") {
			d, err := t.prepare(ctx, data, settings.Change{Op: "set", Key: "dashboard.remote", Value: json.RawMessage(section)})
			if err != nil {
				return err
			}
			if err := t.apply(ctx, d, nil, nil); err != nil {
				return err
			}
			fmt.Fprintf(t.out, "access: dashboard.remote is back in %s. Restart the dashboard (%s) and port %d opens, signed in as before.\n", t.userPath(), restart(), r.Port)
		}
		if err := t.access().Update(func(s *access.State) error { s.Close(); return nil }); err != nil {
			return err
		}
		os.Remove(saved)
		fmt.Fprintln(t.out, "access: the one port answers this machine only again. The accounts are kept; talos access remove deletes one.")
		if !owned {
			fmt.Fprintf(t.out, "Point your proxy at http://127.0.0.1:%d again.\n", r.Port)
		}
	}
	return nil
}

func (t *operator) keep(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".old-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// ask sends one request to the dashboard on this machine as the tunnel would,
// under the public name and with nothing that signs anybody in.
func (t *operator) ask(ctx context.Context, method string, port int, host, path string) (int, http.Header) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+strconv.Itoa(port)+path, nil)
	if err != nil {
		return 0, nil
	}
	req.Host = host
	req.Header.Set("Accept", "text/html")
	resp, err := t.http.RoundTrip(req)
	if err != nil {
		return 0, nil
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header
}

// verifyOne checks the one port: that the public name lets nobody change or read
// anything private without signing in, that the local key works here and only
// here, and that the tunnel passes the name on.
func (t *operator) verifyOne(ctx context.Context, state *access.State, local int) int {
	status := 0
	report := t.reporter(&status)
	at, err := access.ParseOrigin(state.Config.URL)
	if err != nil {
		report("address", "not-valid")
		return status
	}
	trusted := state.Config.Trusted
	live, _, _ := t.live()
	port := local
	if live != 0 {
		port = live
	}
	private := func(code int, h http.Header) string {
		switch {
		case code == 0:
			return "not-listening"
		case code == 401 || code == 403:
			return ""
		case code == 303 && strings.HasPrefix(h.Get("Location"), "/signin"):
			return ""
		}
		return "unexpected-" + strconv.Itoa(code)
	}
	report("one-port-read", private(t.ask(ctx, "GET", port, at.Host, "/api/maps")))
	report("one-port-write", private(t.ask(ctx, "POST", port, at.Host, "/save")))
	code, h := t.ask(ctx, "GET", port, at.Host, "/")
	front := private(code, h)
	if state.Config.Public.Enabled && (trusted == nil || !trusted.Only) && code == 200 {
		front = ""
	}
	report("one-port-front", front)
	code, _ = t.ask(ctx, "GET", port, "somewhere.else.invalid", "/")
	other := ""
	if code != 403 {
		other = "unexpected-" + strconv.Itoa(code)
	}
	report("one-port-other-name", other)
	page := t.page(ctx, 0)
	if page == "" && live != local {
		page = "port-" + strconv.Itoa(live) + "-not-" + strconv.Itoa(local)
	}
	if page != "" {
		page += ": restart the dashboard service (" + restart() + ")"
	}
	report("page", page)

	raw, err := readOwn(t.configPath(), false, maxBytes)
	if raw == nil && err == nil {
		fmt.Fprintln(t.out, "verify proxy skipped (no cloudflared config here; check yourself that your proxy uses https, keeps the Host and points at 127.0.0.1:"+strconv.Itoa(local)+")")
		return status
	}
	var c config
	if err == nil {
		c, err = parseConfig(raw)
	}
	if err != nil {
		report("ingress", "unreadable")
		return status
	}
	report("ingress", c.oneIngress(at.Host, local, trusted))
	if trusted != nil && trusted.Team != "" && trusted.Only {
		report("public", t.public(ctx, at.Host, trusted.Team))
	} else {
		code, h := t.probe(ctx, "GET", "https://"+at.Host+"/api/maps", nil)
		if why := private(code, h); code == 0 {
			report("public", "unreachable")
		} else {
			report("public", why)
		}
	}
	report("connected", t.connected(ctx, c.id))
	return status
}

// oneIngress says what is wrong with the rule for the dashboard's name.
func (c config) oneIngress(host string, local int, trusted *access.Trusted) string {
	for _, rule := range c.rules {
		u, err := url.Parse(rule.fields["service"])
		if err != nil || u.Port() != strconv.Itoa(local) {
			continue
		}
		// With another Host the dashboard would take visitors for this machine,
		// refuse them for want of the key, and never show the sign-in.
		if rule.fields["originRequest.httpHostHeader"] != "" {
			return "host-rewritten"
		}
	}
	r := remote{Port: local}
	if trusted != nil && trusted.Team != "" && trusted.Only {
		r.Team, r.Aud = trusted.Team, trusted.Audience
		return strings.Replace(c.ingress(host, r), "service-not-remote-port", "service-not-dashboard-port", 1)
	}
	for _, rule := range c.rules {
		if strings.EqualFold(rule.fields["hostname"], host) {
			if !r.serves(rule.fields["service"]) {
				return "service-not-dashboard-port"
			}
			return ""
		}
	}
	return "no-rule"
}
