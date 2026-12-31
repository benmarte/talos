// Package tunnel manages and checks the Cloudflare Tunnel to the dashboard's one
// port, and to the older read-only listener where somebody still has that. It does not start services or change Access policies, and
// it only checks, never writes, the settings of another secure edge.
package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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

const usage = `usage: talos tunnel setup <hostname> --team <T> --aud <A> --email <E> [--email ...]
       talos tunnel verify | remove | configured
       talos doctor

setup points the tunnel at the dashboard's one port (dashboard.port, default
7410) and gives the dashboard that address. Cloudflare Access signs people in, and
without its signed word nobody gets in. Every --email becomes an account that may
look and change nothing; talos access role NAME admin changes that. Somebody who
still has the separate read-only port (dashboard.remote) moves with talos access
migrate: setup does not replace it. verify and doctor check both.`

var (
	hostname = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z]{2,63}$`)
	teamName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	audTag   = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	address  = regexp.MustCompile(`^[a-zA-Z0-9.!#$%&'*+/=?^_` + "`" + `{|}~-]+@[a-zA-Z0-9.-]+$`)
	// Other spellings of an address, such as 0x7f.1, that a resolver may accept.
	numericHost = regexp.MustCompile(`^[0-9][0-9a-fx.]*$`)
	identifier  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	token       = regexp.MustCompile(`^[a-f0-9]{16,128}$`)
)

type remote struct {
	Port   int      `json:"port"`
	Team   string   `json:"team"`
	Aud    string   `json:"aud"`
	Emails []string `json:"emails"`
}

func (r remote) validate(local int) error {
	switch {
	case r.Port < 1024 || r.Port > 65535:
		return errors.New("dashboard.remote.port must be an integer 1024-65535")
	case r.Port == local:
		return edge.SamePort(local)
	case !teamName.MatchString(r.Team):
		return errors.New("dashboard.remote.team must be the Access team name")
	case !audTag.MatchString(r.Aud):
		return errors.New("dashboard.remote.aud must be the Access application's AUD tag")
	case len(r.Emails) == 0:
		return errors.New("dashboard.remote.emails must be a non-empty list of addresses")
	}
	for _, email := range r.Emails {
		if !address.MatchString(email) {
			return errors.New("dashboard.remote.emails must contain email addresses")
		}
	}
	return nil
}

// Exact key names, and no ambiguous duplicate, before deciding where a request
// should go. The dashboard reads the same section with the same code.
type object = edge.Object

func dashboardConfig(data []byte) (object, int, error) {
	dashboard, err := edge.Dashboard(data)
	if err != nil {
		return nil, 0, err
	}
	local, err := edge.Port(dashboard)
	if err != nil {
		return nil, 0, err
	}
	return dashboard, local, nil
}

// secureEdge returns the settings of an edge that is not Cloudflare Access, or
// nil. Setup and remove never own such a section, not even a broken one.
func secureEdge(dashboard object, local int) (*edge.Config, bool, error) {
	var m object
	if !dashboard.Has("remote") || json.Unmarshal(dashboard["remote"], &m) != nil || !edge.IsEdge(m) {
		return nil, false, nil
	}
	c, err := edge.Parse(m, local)
	return c, true, err
}

func readRemote(raw []byte, local int) (remote, error) {
	var m object
	var r remote
	if json.Unmarshal(raw, &m) != nil {
		return r, errors.New("dashboard.remote must be a mapping")
	}
	// Missing and mistyped fields both fail validation under their own name.
	json.Unmarshal(m["port"], &r.Port)
	json.Unmarshal(m["team"], &r.Team)
	json.Unmarshal(m["aud"], &r.Aud)
	if json.Unmarshal(m["emails"], &r.Emails) != nil {
		r.Emails = nil
	}
	if err := r.validate(local); err != nil {
		return r, err
	}
	if raw, ok := m["certs_url"]; ok {
		var value string
		if json.Unmarshal(raw, &value) != nil {
			return r, errors.New("dashboard.remote.certs_url must be an https:// or file:// URL")
		}
		if _, err := edge.KeySource(value); err != nil {
			return r, err
		}
	}
	return r, nil
}

func (t *operator) run(ctx context.Context, args []string) int {
	var action string
	if len(args) == 1 && args[0] == "doctor" {
		action = "doctor"
	} else if len(args) >= 2 && args[0] == "tunnel" {
		switch args[1] {
		case "setup":
			action = "setup"
		case "configured", "verify", "remove":
			if len(args) == 2 {
				action = args[1]
			}
		}
	}
	if action == "" {
		fmt.Fprintln(t.errOut, usage)
		return 2
	}
	status, err := t.execute(ctx, action, args[1:])
	if err != nil {
		fmt.Fprintln(t.errOut, "tunnel:", err)
		status = 1
	}
	if action == "doctor" {
		if status == 0 {
			fmt.Fprintln(t.out, "doctor: ok")
		} else {
			fmt.Fprintln(t.out, "doctor: FAIL")
		}
	}
	return status
}

func (t *operator) execute(ctx context.Context, action string, args []string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 1, err
	}
	if err := safeDir(t.root); err != nil {
		return 1, err
	}
	data, err := readOwn(t.userPath(), false, maxBytes)
	if err != nil {
		return 1, err
	}
	dashboard, local, err := dashboardConfig(data)
	if err != nil {
		return 1, err
	}
	unset := local == 0
	if unset {
		local = edge.EditorPort
	}
	secure, isEdge, edgeErr := secureEdge(dashboard, local)
	state, stateErr := t.access().State()
	if action == "setup" || action == "remove" {
		if isEdge && action == "setup" {
			return 1, fmt.Errorf("dashboard.remote in %s belongs to another secure edge (issuer, assertion_header); setup does not replace it. Nothing was changed. Delete that section yourself to move to Cloudflare", t.userPath())
		}
		if err := safeDir(t.home); err != nil {
			return 1, err
		}
		if err := safeDir(t.cfDir()); err != nil {
			return 1, err
		}
		if action == "setup" {
			if dashboard.Has("remote") {
				return 1, fmt.Errorf("dashboard.remote in %s opens the older second port; setup does not replace it. Nothing was changed. talos access migrate moves it to the one port, step by step", t.userPath())
			}
			return t.setup(ctx, args[1:], data, local, unset)
		}
		if isEdge {
			fmt.Fprintf(t.out, "tunnel: left dashboard.remote in %s: it belongs to another secure edge, not to talos tunnel setup\n", t.userPath())
		}
		return 0, t.remove(ctx, data, dashboard.Has("remote") && !isEdge)
	}
	if stateErr != nil {
		return 1, stateErr
	}
	if state.Config.URL != "" {
		if action == "configured" {
			return 0, nil
		}
		if err := safeDir(t.home); err != nil {
			return 1, err
		}
		status := t.verifyOne(ctx, state, local)
		if dashboard.Has("remote") {
			fmt.Fprintln(t.out, "verify old-port still open (talos access migrate --finish closes it)")
			r, err := readRemote(dashboard["remote"], local)
			if isEdge && edgeErr == nil {
				r, err = remote{Port: secure.Port}, nil
			}
			if err != nil {
				return 1, err
			}
			old := t.reporter(&status)
			t.oldListener(ctx, r.Port, old)
		}
		return status, nil
	}
	if !dashboard.Has("remote") {
		switch action {
		case "configured":
			return 3, nil
		case "doctor":
			fmt.Fprintln(t.out, "doctor: tunnel skipped (dashboard.remote is not set)")
			return 0, nil
		default:
			return 1, fmt.Errorf("dashboard.remote is not set in %s (talos tunnel setup sets it)", t.userPath())
		}
	}
	if isEdge {
		if edgeErr != nil || action == "configured" {
			return 0, edgeErr
		}
		if err := safeDir(t.home); err != nil {
			return 1, err
		}
		return t.verifyEdge(ctx, secure, local), nil
	}
	r, err := readRemote(dashboard["remote"], local)
	if err != nil || action == "configured" {
		return 0, err
	}
	if err := safeDir(t.home); err != nil {
		return 1, err
	}
	return t.verify(ctx, r, local), nil
}

func setupArgs(args []string) (string, remote, bool) {
	var host string
	var r remote
	for len(args) > 0 {
		key := args[0]
		args = args[1:]
		if !strings.HasPrefix(key, "-") {
			if host != "" {
				return "", r, false
			}
			host = key
			continue
		}
		if len(args) == 0 {
			return "", r, false
		}
		value := args[0]
		args = args[1:]
		switch key {
		case "--team":
			r.Team = value
		case "--aud":
			r.Aud = value
		case "--email":
			r.Emails = append(r.Emails, value)
		case "--port":
			r.Port = -1 // there is no second port any more: setup says so
		default:
			return "", r, false
		}
	}
	return host, r, host != "" && r.Team != "" && len(r.Emails) != 0
}

func validHost(host string) bool    { return len(host) <= 253 && hostname.MatchString(host) }
func tunnelName(host string) string { first, _, _ := strings.Cut(host, "."); return "talos-" + first }

func (t *operator) setup(ctx context.Context, args []string, data []byte, local int, needsPort bool) (int, error) {
	host, r, ok := setupArgs(args)
	if !ok {
		fmt.Fprintln(t.errOut, usage)
		return 2, nil
	}
	if !validHost(host) {
		return 1, errors.New("expected a fully qualified hostname")
	}
	bin, err := t.binary()
	if err != nil {
		fmt.Fprintln(t.out, "tunnel: cloudflared is not on PATH; install it, then run setup again:\n  brew install cloudflared            (macOS, Homebrew)\n  sudo apt-get install cloudflared    (Debian/Ubuntu, after adding https://pkg.cloudflare.com)")
		return 1, nil
	}
	if r.Aud == "" {
		fmt.Fprintf(t.out, "tunnel: no --aud: create the Access application first. Nothing was written.\n  1. Cloudflare dashboard: Zero Trust > Access > Applications > Add an application > Self-hosted.\n  2. Application domain: %s. Add an Allow policy for your --email addresses.\n  3. Save, then copy the Application Audience (AUD) Tag from Overview.\n  4. Repeat setup with --aud <AUD tag>. Your team is <team> in <team>.cloudflareaccess.com.\n", host)
		return 2, nil
	}
	if r.Port != 0 {
		return 1, errors.New("--port is gone: the dashboard has one port, dashboard.port in the user file, and the tunnel uses that")
	}
	r.Port = local
	if err := r.validate(0); err != nil {
		return 1, err
	}
	// The dashboard may be running on a port given on its command line.
	if live, _, _ := t.live(); live != 0 && live != local {
		return 1, fmt.Errorf("the dashboard is running on port %d now, not on %d; restart it without --port, or set dashboard.port", live, local)
	}
	trusted := access.Trusted{Only: true, Team: r.Team, Audience: r.Aud}
	state, err := t.access().State()
	if err != nil {
		return 1, err
	}
	// Try it on a copy first, so that a refusal comes before any effect.
	if _, err := expose(state.Copy(), strings.ToLower(host), trusted, r.Emails, time.Now()); err != nil {
		return 1, err
	}
	var d draft
	if needsPort {
		// Say the port in the file, so that the tunnel's rule and the dashboard
		// cannot drift apart.
		if d, err = t.prepare(ctx, data, settings.Change{Op: "set", Key: "dashboard.port", Value: json.RawMessage(strconv.Itoa(edge.EditorPort))}); err != nil {
			return 1, err
		}
	}
	unlock, err := t.lock(true)
	if err != nil {
		return 1, err
	}
	defer unlock()
	before, err := readOwn(t.configPath(), false, maxBytes)
	if err != nil {
		return 1, err
	}
	cert := filepath.Join(t.cfDir(), "cert.pem")
	present, err := credential(cert)
	if err != nil {
		return 1, err
	}
	if !present {
		if _, err := t.cloud(ctx, bin, "login"); err != nil {
			return 1, err
		}
		if found, err := credential(cert); err != nil || !found {
			return 1, errors.New("no private cert.pem after login")
		}
	}
	name := tunnelName(host)
	id, err := t.tunnelID(ctx, bin, name)
	if err != nil {
		return 1, err
	}
	if id == "" {
		if _, err := t.cloud(ctx, bin, "create", name); err != nil {
			return 1, err
		}
		id, err = t.tunnelID(ctx, bin, name)
		if err != nil {
			return 1, err
		}
		if id == "" {
			return 1, errors.New("tunnel not listed after create")
		}
	}
	creds := filepath.Join(t.cfDir(), id+".json")
	found, err := credential(creds)
	if err != nil {
		return 1, err
	}
	if !found {
		return 1, errors.New("no local credentials file for this tunnel; restore it before routing DNS")
	}
	if _, err := t.cloud(ctx, bin, "route", "dns", name, host); err != nil {
		return 1, err
	}
	after := renderConfig(name, host, id, creds, r)
	var made []string
	if err := t.apply(ctx, d, before, after); err != nil {
		return 1, err
	}
	if err := t.access().Update(func(s *access.State) (err error) {
		made, err = expose(s, strings.ToLower(host), trusted, r.Emails, time.Now())
		return err
	}); err != nil {
		return 1, errors.Join(err, t.replace(after, before))
	}
	t.told(made)
	fmt.Fprintf(t.out, "tunnel: wrote %s (tunnel %s, %s to 127.0.0.1:%d behind Access) and gave the dashboard that address\n", t.configPath(), name, host, r.Port)
	t.serviceInstructions(bin, r.Port)
	return 0, nil
}

func (t *operator) tunnelID(ctx context.Context, bin, name string) (string, error) {
	raw, err := t.cloud(ctx, bin, "list", "--output", "json")
	var tunnels []struct{ ID, Name string }
	if err != nil || json.Unmarshal(raw, &tunnels) != nil || tunnels == nil {
		return "", errors.New("cloudflared tunnel list failed")
	}
	var id string
	for _, entry := range tunnels {
		if entry.Name == "" || !identifier.MatchString(entry.ID) {
			return "", errors.New("invalid tunnel list")
		}
		if entry.Name != name {
			continue
		}
		if id != "" {
			return "", errors.New("ambiguous tunnel name")
		}
		id = entry.ID
	}
	return id, nil
}

const header = "# talos.sh tunnel setup: "

func renderConfig(name, host, id, creds string, r remote) []byte {
	path, _ := json.Marshal(creds)
	return fmt.Appendf(nil, header+`%s %s
tunnel: %s
credentials-file: %s
ingress:
  - hostname: %s
    service: http://127.0.0.1:%d
    originRequest:
      access:
        required: true
        teamName: %s
        audTag:
          - %s
  - service: http_status:404
`, name, host, id, path, host, r.Port, r.Team, r.Aud)
}

// Recognize the block form written by setup. Track the complete key path, not
// merely strings that happen to occur somewhere in the same rule. Unsupported
// YAML (aliases, flow maps, duplicate keys) cannot attest an Access policy.
type rule struct {
	start, end int
	fields     map[string]string
}

type config struct {
	lines          []string
	rules          []rule
	name, host, id string
}

func scalar(s string) string {
	if len(s) >= 2 && s[0] == s[len(s)-1] && (s[0] == '\'' || s[0] == '"') {
		return s[1 : len(s)-1]
	}
	return s
}

func parseConfig(data []byte) (config, error) {
	c := config{lines: strings.SplitAfter(string(data), "\n")}
	bad := errors.New("unrecognized cloudflared config.yml")
	var ingress, seen bool
	var cur *rule
	var parents []string
	base := -1
	for i, line := range c.lines {
		line = strings.TrimRight(line, " \r\n")
		if strings.HasPrefix(line, header) {
			parts := strings.Fields(strings.TrimPrefix(line, header))
			if i != 0 || len(parts) != 2 || !validHost(parts[1]) || parts[0] != tunnelName(parts[1]) {
				return c, bad
			}
			c.name, c.host = parts[0], parts[1]
		}
		text := strings.TrimLeft(line, " ")
		indent := len(line) - len(text)
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		if strings.ContainsRune(text, '\t') {
			return c, bad
		}
		text, _, _ = strings.Cut(text, " #")
		text = strings.TrimSpace(text)
		item := strings.HasPrefix(text, "- ")
		if indent == 0 && !item {
			if cur != nil {
				cur.end = i
				cur = nil
			}
			ingress = text == "ingress:"
			if strings.HasPrefix(text, "ingress:") {
				if seen || !ingress {
					return c, bad
				}
				seen = true
			}
			if value, ok := strings.CutPrefix(text, "tunnel:"); ok {
				if c.id != "" {
					return c, bad
				}
				c.id = scalar(strings.TrimSpace(value))
				if !identifier.MatchString(c.id) {
					return c, bad
				}
			}
			continue
		}
		if !ingress {
			continue
		}
		if item && (base == -1 || indent == base) {
			if cur != nil {
				cur.end = i
			}
			base = indent
			c.rules = append(c.rules, rule{start: i, end: len(c.lines), fields: map[string]string{}})
			cur = &c.rules[len(c.rules)-1]
			parents = parents[:0]
			text = strings.TrimSpace(text[2:])
			indent += 2
			item = false
		}
		if cur == nil || indent < base+2 || (indent-base)%2 != 0 {
			return c, bad
		}
		depth := (indent - base - 2) / 2
		if depth > len(parents) {
			return c, bad
		}
		parents = parents[:depth]
		if item {
			// A nested list under a different parent is not evidence that
			// Access protects this route, even if it has an identical AUD.
			if strings.Join(parents, ".") == "originRequest.access.audTag" {
				cur.fields["aud"] += " " + scalar(strings.TrimSpace(text[2:]))
			} else if len(parents) == 0 || parents[0] == "originRequest" {
				return c, bad
			}
			continue
		}
		key, value, ok := strings.Cut(text, ":")
		if !ok || !identifier.MatchString(key) || key == "aud" {
			return c, bad
		}
		path := strings.Join(append(parents, key), ".")
		if _, exists := cur.fields[path]; exists {
			return c, bad
		}
		value = strings.TrimSpace(value)
		cur.fields[path] = scalar(value)
		if value == "" {
			parents = append(parents, key)
		}
	}
	return c, nil
}

func (r remote) serves(service string) bool {
	port := strconv.Itoa(r.Port)
	return service == "http://127.0.0.1:"+port || service == "http://localhost:"+port
}

func (c config) publicHost(r remote) string {
	if c.host != "" {
		return c.host
	}
	for _, rule := range c.rules {
		f := rule.fields
		if validHost(f["hostname"]) && r.serves(f["service"]) {
			return f["hostname"]
		}
	}
	return ""
}

// editorRule reports a rule, for any hostname, that hands requests to the
// editor's port on this machine. Access in front of it would not make it safe.
func (c config) editorRule(ports ...int) bool {
	for _, rule := range c.rules {
		u, err := url.Parse(rule.fields["service"])
		if err != nil || u.Host == "" {
			continue
		}
		host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		ip := net.ParseIP(host)
		local := host == "" || host == "localhost" || strings.HasPrefix(host, "localhost.") || strings.HasSuffix(host, ".localhost") ||
			ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) || ip == nil && numericHost.MatchString(host)
		if !local {
			continue
		}
		for _, port := range ports {
			if port != 0 && u.Port() == strconv.Itoa(port) {
				return true
			}
		}
	}
	return false
}

func (c config) ingress(host string, r remote) string {
	var mine map[string]string
	for _, rule := range c.rules {
		f := rule.fields
		if host != "" && strings.EqualFold(f["hostname"], host) {
			if mine != nil || f["path"] != "" {
				return "no-rule"
			}
			mine = f
		} else if mine == nil && !validHost(f["hostname"]) {
			return "no-rule"
		}
	}
	const prefix = "originRequest.access."
	switch {
	case mine == nil:
		return "no-rule"
	case mine[prefix+"required"] != "true":
		return "access-not-required"
	case mine[prefix+"teamName"] != r.Team:
		return "team-mismatch"
	case mine["aud"] != " "+r.Aud && mine[prefix+"audTag"] != "["+r.Aud+"]":
		return "aud-mismatch"
	case !r.serves(mine["service"]):
		return "service-not-remote-port"
	}
	last := c.rules[len(c.rules)-1].fields
	if len(last) != 1 || last["service"] != "http_status:404" {
		return "no-catch-all"
	}
	return ""
}

func (t *operator) remove(ctx context.Context, data []byte, configured bool) error {
	var d draft
	var err error
	if configured {
		d, err = t.prepare(ctx, data, settings.Change{Op: "clear", Key: "dashboard.remote"})
		if err != nil {
			return err
		}
	}
	unlock, err := t.lock(false)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if unlock != nil {
		defer unlock()
	}
	before, err := readOwn(t.configPath(), false, maxBytes)
	if err != nil {
		return err
	}
	c, err := parseConfig(before)
	if err != nil {
		return err
	}
	// Only a setup marker owns a tunnel. A hand-written matching origin is
	// useful to verify but never authorizes deletion of a provider resource.
	var after []byte
	if c.name != "" {
		if c.id == "" {
			return errors.New("refusing to remove a tunnel with no id")
		}
		for _, rule := range c.rules {
			if strings.EqualFold(rule.fields["hostname"], c.host) {
				clear(c.lines[rule.start:rule.end])
			}
		}
		after = []byte(strings.Join(c.lines, ""))
	} else {
		before = nil
		fmt.Fprintln(t.out, "tunnel: no rule of talos tunnel setup in", t.configPath())
	}
	if err := t.apply(ctx, d, before, after); err != nil {
		return err
	}
	if configured {
		fmt.Fprintln(t.out, "tunnel: removed dashboard.remote from", t.userPath())
	}
	if state, err := t.access().State(); err != nil {
		return err
	} else if c.name != "" && state.Config.URL == "https://"+strings.ToLower(c.host) {
		if err := t.access().Update(func(s *access.State) error { s.Close(); return nil }); err != nil {
			return err
		}
		fmt.Fprintln(t.out, "tunnel: the dashboard answers this machine only again; the accounts are kept")
	}
	host := c.host
	if host == "" {
		host = "of the tunnel"
	}
	defer fmt.Fprintf(t.out, "Left to delete by hand:\n  the DNS record %s (Cloudflare dashboard > DNS)\n  the Access application (Zero Trust > Access > Applications)\n  the cloudflared service: sudo cloudflared service uninstall (macOS: cloudflared service uninstall)\n  then restart talos ui so the remote port closes\n", host)
	if c.name == "" {
		return nil
	}
	bin, err := t.binary()
	if err != nil {
		return errors.New("cloudflared is not on PATH: install it, then run talos tunnel remove again")
	}
	if _, err := credential(filepath.Join(t.cfDir(), "cert.pem")); err != nil {
		return err
	}
	id, err := t.tunnelID(ctx, bin, c.name)
	if err != nil {
		return err
	}
	if id != "" {
		if id != c.id {
			return errors.New("refusing to remove a different tunnel with the same name")
		}
		if _, err := t.cloud(ctx, bin, "delete", id); err != nil {
			if remaining, listErr := t.tunnelID(ctx, bin, c.name); listErr != nil || remaining != "" {
				return errors.New("cloudflared tunnel delete failed: stop the cloudflared service, then run talos tunnel remove again")
			}
		}
		fmt.Fprintln(t.out, "tunnel: deleted tunnel", c.name)
	} else {
		fmt.Fprintln(t.out, "tunnel: tunnel", c.name, "is already deleted")
	}
	return t.replace(after, []byte(strings.Join(c.lines[1:], "")))
}

func (t *operator) connected(ctx context.Context, id string) string {
	if id == "" {
		return "no-tunnel"
	}
	bin, err := t.binary()
	if err != nil {
		return "unreadable"
	}
	for _, file := range []string{"cert.pem", id + ".json"} {
		if _, err := credential(filepath.Join(t.cfDir(), file)); err != nil {
			return "unreadable"
		}
	}
	data, err := t.cloud(ctx, bin, "info", "--output", "json", id)
	var info object
	if err != nil || json.Unmarshal(data, &info) != nil {
		return "unreadable"
	}
	if !info.Has("conns") {
		return "not-connected"
	}
	var conns []object
	if json.Unmarshal(info["conns"], &conns) != nil {
		return "unreadable"
	}
	if len(conns) == 0 {
		return "not-connected"
	}
	return ""
}

// One hop only. No redirects, inherited proxy or credentials from another
// check. Never surface a transport error: it may contain the bootstrap URL.
func (t *operator) probe(ctx context.Context, method, target string, session *http.Cookie) (int, http.Header) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return 0, nil
	}
	if session != nil {
		req.AddCookie(session)
	}
	resp, err := t.http.RoundTrip(req)
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	if session != nil && resp.StatusCode == 200 {
		n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, maxBytes+1))
		if err != nil || n == 0 || n > maxBytes {
			return 0, nil
		}
	}
	return resp.StatusCode, resp.Header
}

func (t *operator) public(ctx context.Context, host, team string) string {
	if host == "" {
		return "no-hostname"
	}
	code, h := t.probe(ctx, "GET", "https://"+host+"/", nil)
	switch code {
	case 0:
		return "unreachable"
	case 403:
		return ""
	case 200:
		return "public-without-login"
	case 301, 302, 307, 308:
		u, err := url.Parse(h.Get("Location"))
		if len(h.Values("Location")) == 1 && err == nil && u.Scheme == "https" && u.User == nil && strings.EqualFold(u.Host, team+".cloudflareaccess.com") {
			return ""
		}
	}
	if code >= 300 && code < 400 {
		return "redirect-not-access"
	}
	return "unexpected-" + strconv.Itoa(code)
}

// live reads the running dashboard's private record: its port, the port of its
// read-only listener (0 when closed) and its bootstrap credential.
func (t *operator) live() (port, remotePort int, bootstrap string) {
	data, err := readOwn(filepath.Join(t.root, "ui.json"), true, 4096)
	var m object
	var pid int
	if err != nil || json.Unmarshal(data, &m) != nil || json.Unmarshal(m["pid"], &pid) != nil || pid <= 0 || pid > 1<<31-1 ||
		json.Unmarshal(m["port"], &port) != nil || port < 1 || port > 65535 ||
		json.Unmarshal(m["token"], &bootstrap) != nil || !token.MatchString(bootstrap) || !t.alive(pid) {
		return 0, 0, ""
	}
	json.Unmarshal(m["remote_port"], &remotePort)
	return port, remotePort, bootstrap
}

func (t *operator) page(ctx context.Context, remotePort int) string {
	port, open, bootstrap := t.live()
	if port == 0 || port == remotePort {
		return "not-running"
	}
	// Whatever answers on that port is not this dashboard's listener. 0 is the
	// one port alone.
	if remotePort != 0 && open != remotePort {
		return "remote-port-not-open"
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	base := "http://127.0.0.1:" + strconv.Itoa(port) + "/"
	code, h := t.probe(ctx, "GET", base+"?t="+bootstrap, nil)
	if code == 200 {
		// With an address of its own the dashboard asks for the key again, in a
		// request that only a page on this machine can send.
		code, h = t.unlock(ctx, base, bootstrap)
	}
	if code == http.StatusNoContent || code == http.StatusSeeOther && len(h.Values("Location")) == 1 && h.Get("Location") == "/" {
		resp := http.Response{Header: h}
		cookies := resp.Cookies()
		if len(cookies) == 1 && cookies[0].Name == "talos_settings" && token.MatchString(cookies[0].Value) {
			code, _ = t.probe(ctx, "GET", base, cookies[0])
			if code == 200 {
				return ""
			}
		}
	}
	if code == 0 {
		return "no-answer"
	}
	return "unexpected-" + strconv.Itoa(code)
}

func (t *operator) reporter(status *int) func(check, failure string) {
	return func(check, failure string) {
		if failure == "" {
			fmt.Fprintln(t.out, "verify", check, "ok")
			return
		}
		*status = 1
		fmt.Fprintln(t.out, "verify", check, "FAIL", failure)
	}
}

func (t *operator) unlock(ctx context.Context, base, bootstrap string) (int, http.Header) {
	req, err := http.NewRequestWithContext(ctx, "POST", base+"local", nil)
	if err != nil {
		return 0, nil
	}
	req.Header.Set("Origin", strings.TrimSuffix(base, "/"))
	req.Header.Set("X-Talos-Token", bootstrap)
	resp, err := t.http.RoundTrip(req)
	if err != nil {
		return 0, nil
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header
}

// listener checks from this machine that the read-only port refuses a request
// without an assertion, takes no write, and that the editor itself still works.
func (t *operator) listener(ctx context.Context, port int, report func(string, string)) {
	t.oldListener(ctx, port, report)
	page := t.page(ctx, port)
	if page != "" {
		page += ": restart the dashboard service (" + restart() + ")"
	}
	report("page", page)
}

func (t *operator) oldListener(ctx context.Context, port int, report func(string, string)) {
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	code, _ := t.probe(ctx, "GET", base+"/", nil)
	switch {
	case code == 0:
		report("remote-jwt", "not-listening")
	case code == 403:
		report("remote-jwt", "")
	case code/100 == 2:
		report("remote-jwt", "served-without-jwt")
	default:
		report("remote-jwt", "unexpected-"+strconv.Itoa(code))
	}
	code, _ = t.probe(ctx, "POST", base+"/save", nil)
	switch {
	case code == 0:
		report("remote-write", "not-listening")
	case code/100 == 2:
		report("remote-write", "write-accepted")
	default:
		report("remote-write", "")
	}
}

// Talos does not know the proxy of a provider-neutral edge, so it checks its own
// side only: the key file, the listener, and any cloudflared rule on this machine.
func (t *operator) verifyEdge(ctx context.Context, c *edge.Config, local int) int {
	status := 0
	report := t.reporter(&status)
	if c.Keys.Scheme == "file" {
		failure := ""
		if data, err := edge.ReadKeys(c.Keys.Path); err != nil || !json.Valid(data) {
			failure = "unreadable: it must be a JSON key set that only you can open (chmod 600)"
		}
		report("keys", failure)
	}
	t.listener(ctx, c.Port, report)
	if data, err := readOwn(t.configPath(), false, maxBytes); err == nil && data != nil {
		live, _, _ := t.live()
		if parsed, err := parseConfig(data); err == nil && parsed.editorRule(local, live) {
			report("ingress", "editor-exposed")
		}
	}
	fmt.Fprintln(t.out, "verify proxy skipped (check yourself that your proxy signs people in, sends the token in "+c.Header+" and drops that header from visitors)")
	return status
}

func (t *operator) verify(ctx context.Context, r remote, local int) int {
	status := 0
	report := t.reporter(&status)
	var c config
	var data []byte
	err := safeDir(t.cfDir())
	if err == nil {
		data, err = readOwn(t.configPath(), false, maxBytes)
	}
	if err == nil {
		c, err = parseConfig(data)
	}
	host := ""
	if err == nil {
		host = c.publicHost(r)
	}
	report("public", t.public(ctx, host, r.Team))
	t.listener(ctx, r.Port, report)
	if err != nil {
		report("ingress", "unreadable")
		report("connected", "unreadable")
	} else {
		if data == nil {
			report("ingress", "no-config")
		} else if live, _, _ := t.live(); c.editorRule(local, live) {
			report("ingress", "editor-exposed")
		} else {
			report("ingress", c.ingress(host, r))
		}
		report("connected", t.connected(ctx, c.id))
	}
	return status
}
