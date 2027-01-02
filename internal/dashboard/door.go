package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/benmarte/talos/internal/access"
	"github.com/benmarte/talos/internal/edge"
)

// The dashboard has one listener on 127.0.0.1. Who somebody is depends on the
// address they used, and never on where the connection comes from: a tunnel or a
// proxy connects from this machine too.
//
//	127.0.0.1:PORT, localhost:PORT   the local operator, who has the key that
//	                                 talos ui prints. Nothing else opens it.
//	the one address of talos access  visitors, viewers and admins, by account.
//	                                 The local key and cookie mean nothing here.
//	any other name                   nobody.

// staleMark is what Cloudflare Access adds to the address after a refusal, also
// when the person signs in afterwards and comes back with it. It says nothing
// about who is asking.
const staleMark = "__cf_access_message=unauthorized"

// relayed lists what proxies and tunnels add. A browser on this machine sends
// none of it, so a request for the local address that has one came from
// elsewhere, through something that rewrote its Host.
func relayed(h http.Header) bool {
	for name := range h {
		switch name {
		case "Forwarded", "Via", "X-Real-Ip", "True-Client-Ip", "X-Client-Ip", "X-Cluster-Client-Ip", "Cdn-Loop":
			return true
		}
		for _, prefix := range []string{"X-Forwarded", "Cf-", "X-Original-", "X-Envoy-", "X-Amzn-", "Fly-", "Tailscale-"} {
			if strings.HasPrefix(name, prefix) {
				return true
			}
		}
	}
	return false
}

type door struct {
	store  *access.Store
	people *access.Service
	secret string // for the form tokens of people whom a proxy signs in

	mu      sync.Mutex
	trusted access.Trusted
	gate    *accessGate
	gateErr error
}

func newDoor(home string) *door {
	store := access.Open(home)
	return &door{store: store, people: access.NewService(store), secret: token()}
}

// visit is what serveAway found out about a request. Handlers that both kinds of
// address share ask it instead of the local cookie.
type visit struct {
	origin *access.Origin
	who    *access.Principal // nil for a visitor
	claim  *signIn           // the proxy's assertion, if that is who vouches
	client string
	state  *access.State
}

type visitKey struct{}

func visitOf(r *http.Request) *visit {
	v, _ := r.Context().Value(visitKey{}).(*visit)
	return v
}

// mark names the sign-in that a page was made for, and is good for nothing else. Another person, role or
// session has another one.
func (v *visit) mark() string {
	if v.who == nil {
		return ""
	}
	sum := sha256.Sum256([]byte("talos page\x00" + v.who.CSRF))
	return hex.EncodeToString(sum[:8])
}

func (v *visit) admin() bool { return v.who != nil && v.who.Role == access.Admin }

// authorized is true for the local operator, and for an admin who came through
// serveAway. Everything that changes something asks it.
func (d *dashboard) authorized(r *http.Request) bool {
	if v := visitOf(r); v != nil {
		return v.admin()
	}
	return d.operator(r)
}

// csrf is the form token that belongs to the request's own session.
func (d *dashboard) csrf(r *http.Request) string {
	if v := visitOf(r); v != nil {
		if !v.admin() {
			return ""
		}
		return v.who.CSRF
	}
	return d.info.CSRF
}

// origin is the only one from which a change may be sent.
func (d *dashboard) origin(r *http.Request) string {
	if v := visitOf(r); v != nil {
		return v.origin.URL
	}
	return "http://" + r.Host
}

func (d *dashboard) local(r *http.Request) bool { return visitOf(r) == nil }

// lease ends an answer that outlives its request.
type lease interface {
	over() bool
	end() <-chan time.Time
}

// sessionLease looks at the account again every second and before every write:
// a sign-out, another role or a disabled account ends the stream.
type sessionLease struct {
	people *access.Service
	who    *access.Principal
	claim  *signIn
}

func (s sessionLease) over() bool            { return !s.people.Same(s.who) || s.claim != nil && s.claim.over() }
func (s sessionLease) end() <-chan time.Time { return time.After(time.Second) }

// trustedConfig checks a trusted section with the code of dashboard.remote.
func trustedConfig(t *access.Trusted) (*remoteConfig, error) {
	if t.Team != "" {
		if t.Issuer != "" || t.AssertionHeader != "" {
			return nil, errors.New("trusted sign-in is either Cloudflare Access (team) or another issuer, not both")
		}
		if !accessTeam.MatchString(t.Team) {
			return nil, errors.New("trusted.team must be the Access team name")
		}
		if t.Audience == "" || strings.TrimSpace(t.Audience) != t.Audience {
			return nil, errors.New("trusted.aud must be the Access application's AUD tag")
		}
		cfg := &remoteConfig{issuer: "https://" + t.Team + ".cloudflareaccess.com", audience: t.Audience}
		source := t.CertsURL
		if source == "" {
			source = cfg.issuer + "/cdn-cgi/access/certs"
		}
		var err error
		cfg.certs, err = edge.KeySource(source)
		return cfg, err
	}
	fields := map[string]any{"port": edge.RemotePort, "issuer": t.Issuer, "aud": t.Audience, "emails": []string{"account@example.invalid"},
		"certs_url": t.CertsURL, "assertion_header": t.AssertionHeader}
	raw, _ := json.Marshal(fields)
	var section edge.Object
	if err := json.Unmarshal(raw, &section); err != nil {
		return nil, err
	}
	c, err := edge.Parse(section, 0)
	if err != nil {
		return nil, errors.New(strings.ReplaceAll(err.Error(), "dashboard.remote", "trusted"))
	}
	return &remoteConfig{issuer: c.Issuer, audience: c.Audience, certs: c.Keys, edge: c}, nil
}

// CheckTrusted says what is wrong with a trusted section, for the command.
func CheckTrusted(t *access.Trusted) error {
	_, err := trustedConfig(t)
	return err
}

// gateFor keeps one gate, with its fetched keys, until the section changes.
func (o *door) gateFor(t *access.Trusted) (*accessGate, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.gate == nil && o.gateErr == nil || o.trusted != *t {
		o.trusted, o.gate = *t, nil
		var cfg *remoteConfig
		if cfg, o.gateErr = trustedConfig(t); o.gateErr == nil {
			o.gate = newAccessGate(cfg)
		}
	}
	return o.gate, o.gateErr
}

func cookieFor(o *access.Origin) string {
	if o.Secure {
		return "__Host-talos_session" // browsers keep it to this host, over https
	}
	return "talos_session"
}

func (o *door) setCookie(w http.ResponseWriter, at *access.Origin, value string, life time.Duration) {
	c := &http.Cookie{Name: cookieFor(at), Value: value, Path: "/", HttpOnly: true, Secure: at.Secure, SameSite: http.SameSiteLaxMode, MaxAge: int(life / time.Second)}
	if value == "" {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

// away returns the configured address if the request was sent to it, or nil.
func (o *door) away(r *http.Request) (*access.Origin, *access.State) {
	state, err := o.store.State()
	if err != nil || state.Config.URL == "" {
		return nil, nil
	}
	at, err := access.ParseOrigin(state.Config.URL)
	if err != nil || !strings.EqualFold(r.Host, at.Host) {
		return nil, nil
	}
	return at, state
}

func (o *door) client(r *http.Request, name string) string {
	if name == "" {
		return ""
	}
	values := r.Header.Values(name)
	if len(values) != 1 {
		return ""
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(values[0]))
	if err != nil {
		return ""
	}
	if ip = ip.Unmap(); ip.Is6() { // one household has a whole /64
		if p, err := ip.WithZone("").Prefix(64); err == nil {
			return p.String()
		}
	}
	return ip.String()
}

// identify answers who is asking. With a trusted proxy that must vouch for
// everybody, refuse is true without its word.
func (o *door) identify(r *http.Request, v *visit, touch bool) (refuse bool) {
	var session *access.Principal
	if cookies := r.CookiesNamed(cookieFor(v.origin)); len(cookies) == 1 {
		p, err := o.people.Resolve(cookies[0].Value, touch)
		if err != nil {
			return true
		}
		session = p
	}
	t := v.state.Config.Trusted
	if t == nil {
		v.who = session
		return false
	}
	gate, err := o.gateFor(t)
	if err != nil {
		return true // half a configuration lets nobody in
	}
	claim := gate.signIn(r.Context(), gate.credentials(r.Header))
	if claim == nil {
		if t.Only {
			return true
		}
		v.who = session
		return false
	}
	vouched, err := o.people.Vouched(claim.email, o.secret)
	if err != nil || vouched == nil && t.Only {
		return true
	}
	switch {
	case vouched == nil:
		v.who = session
	case session != nil && session.ID == vouched.ID:
		// The same person signed in here as well. Their session can be proved
		// again, and the proxy's word still has to hold.
		v.who, v.claim = session, claim
	case session != nil && !t.Only:
		v.who = session
	default:
		v.who, v.claim = vouched, claim
	}
	return false
}

// serveAway is the only way in for a request to the configured address. Every
// decision about who may do what is here and in the table of routes.
func (d *dashboard) serveAway(w http.ResponseWriter, r *http.Request, at *access.Origin, state *access.State) {
	h := w.Header()
	if at.Secure {
		h.Set("Strict-Transport-Security", "max-age=15552000")
	}
	// Keys of a trusted issuer may have to be fetched first.
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(accessTimeout + 2*writeTimeout))
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		h.Set("Allow", "GET, POST")
		refuse(w, http.StatusMethodNotAllowed)
		return
	}
	// A header of the proxy can only take away. Nothing is granted for one.
	for _, proto := range r.Header.Values("X-Forwarded-Proto") {
		if at.Secure && !strings.EqualFold(strings.TrimSpace(proto), "https") {
			refuse(w, http.StatusForbidden)
			return
		}
	}
	origins, sites := r.Header.Values("Origin"), r.Header.Values("Sec-Fetch-Site")
	post := r.Method == http.MethodPost
	if len(origins) > 1 || len(origins) == 1 && origins[0] != at.URL || post && (len(origins) != 1 || len(sites) > 1 || len(sites) == 1 && sites[0] != "same-origin") ||
		len(r.Header.Values("X-Talos-Token")) != 0 {
		refuse(w, http.StatusForbidden)
		return
	}
	if !post && (r.ContentLength != 0 || len(r.TransferEncoding) != 0) {
		refuse(w, http.StatusBadRequest)
		return
	}
	rt := findRoute(r.URL.Path)
	v := &visit{origin: at, state: state, client: d.door.client(r, state.Config.ClientHeader)}
	if d.door.identify(r, v, rt != nil && !rt.quiet) {
		refuse(w, http.StatusForbidden)
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), visitKey{}, v))
	if !post && r.URL.Path == "/" && r.URL.RawQuery == staleMark && !r.URL.ForceQuery && v.who != nil {
		// Signed in, whatever the mark says: on to the address without it.
		h.Set("Location", "/")
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	open := rt != nil && !rt.local || rt != nil && !rt.away
	fits := open && rt.fits(r)
	switch {
	case fits && rt.who == everyone:
	case v.who == nil:
		if !fits || rt.who != visitors || !d.publicVisit(r) {
			// One answer for everything else: what exists and what does not, what
			// is private and what was public yesterday.
			d.signInFirst(w, r)
			return
		}
	case !open || rt.who == nobody || rt.who == operator:
		refuse(w, http.StatusNotFound)
		return
	case rt.who == admins && !v.admin():
		refuse(w, http.StatusForbidden)
		return
	case !fits:
		if rt.post != post {
			refuse(w, http.StatusMethodNotAllowed)
		} else {
			refuse(w, http.StatusForbidden)
		}
		return
	}
	if post && !rt.form {
		if r.Header.Get("Content-Type") != "application/json" {
			answerProblem(w, http.StatusUnsupportedMediaType, "bad-request", "expected JSON")
			return
		}
		if rt.who != everyone && !sameToken(r.Header.Values("X-CSRF-Token"), v.who.CSRF) {
			answerProblem(w, http.StatusForbidden, "stale", "this page is out of date; reload it")
			return
		}
	}
	d.serveRoute(w, r, rt, v)
}

// serveRoute runs after every check of serveAway.
func (d *dashboard) serveRoute(w http.ResponseWriter, r *http.Request, rt *route, v *visit) {
	path := r.URL.Path
	remote := !v.admin() || !d.info.Writable
	switch {
	case rt.who == admins && !d.info.Writable:
		refuse(w, http.StatusNotFound) // talos ui --edit=false has no controls for anybody
	case path == "/session":
		answerJSON(w, map[string]string{"as": v.mark()})
	case historyRoute(path):
		d.serveHistory(w, r)
	case d.memberRoute(w, r, v):
	case d.peopleRoute(w, r):
	case v.who == nil || strings.HasPrefix(path, "/p/"):
		d.publicRoute(w, r)
	case path == "/shutdown":
		d.shutdown(w, r)
	case path == "/save", path == "/link", path == "/profile", path == "/json/check", path == "/json/move":
		d.editor.ServeHTTP(w, r)
	case path == "/stop-lane":
		d.stopLane(w, r)
	case path == "/release/dismiss":
		d.dismissRelease(w, r)
	case path == "/add", path == "/forget", strings.HasPrefix(path, "/api/projects/"):
		d.changeProjects(w, r)
	case path == "/api/projects", path == "/api/maps":
		d.listProjects(w, r)
	case path == "/api/runs":
		d.visibleRuns(w)
	case path == "/api/session":
		d.aboutSession(w, r)
	case path == "/picker":
		d.searchPicker(w, r)
	case rt.who == admins && !strings.HasSuffix(path, ".js"):
		d.editorPage(w, r)
	case path == "/api/events", path == "/api/fleet", strings.HasPrefix(path, "/api/events/"):
		d.awayStream(w, r, v, remote)
	case d.publicPage(w, r, remote):
	case strings.HasPrefix(path, "/maps/"):
		d.projectPage(w, r, strings.TrimPrefix(path, "/maps/"), remote)
	default:
		refuse(w, http.StatusNotFound)
	}
}

func (d *dashboard) awayStream(w http.ResponseWriter, r *http.Request, v *visit, plain bool) {
	path := d.logPath
	if r.URL.Path == "/api/events" && !d.seesProject(r, d.info.Project) {
		refuse(w, http.StatusNotFound)
		return
	}
	if slug, ok := strings.CutPrefix(r.URL.Path, "/api/events/"); ok {
		if !d.seesProject(r, slug) {
			refuse(w, http.StatusNotFound)
			return
		}
		var err error
		if path, err = d.projectLog(r.Context(), slug); err != nil {
			refuse(w, http.StatusNotFound)
			return
		}
	}
	d.streamFrom(w, r, path, sessionLease{d.door.people, v.who, v.claim}, plain)
}

// signInFirst answers everybody without an account the same, whatever they asked.
func (d *dashboard) signInFirst(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !strings.Contains(r.Header.Get("Accept"), "text/html") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, "sign in first\n")
		return
	}
	target := "/signin"
	if path := r.URL.EscapedPath(); path != "/" && len(path) < 512 && strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "//") {
		target += "?next=" + url.QueryEscape(path)
	}
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusSeeOther)
}

// answerProblem has the shape of every refusal of the editor, for the pages' scripts.
func answerProblem(w http.ResponseWriter, status int, reason, message string) {
	projectProblem(w, status, reason, message)
}

func answerError(w http.ResponseWriter, err error) {
	var slow *access.Throttled
	var problem access.Problem
	switch {
	case errors.As(err, &slow):
		w.Header().Set("Retry-After", strconv.Itoa(int(slow.Retry/time.Second)+1))
		answerProblem(w, http.StatusTooManyRequests, "wait", slow.Error())
	case errors.As(err, &problem):
		answerProblem(w, http.StatusUnprocessableEntity, "invalid", problem.Error())
	case errors.Is(err, access.ErrDenied):
		answerProblem(w, http.StatusUnauthorized, "denied", err.Error())
	case errors.Is(err, access.ErrUnproved):
		answerProblem(w, http.StatusForbidden, "confirm", err.Error())
	case errors.Is(err, access.ErrBusy):
		w.Header().Set("Retry-After", "2")
		answerProblem(w, http.StatusServiceUnavailable, "busy", err.Error())
	default:
		// The reason can name a file of this machine. It is for talos access.
		answerProblem(w, http.StatusServiceUnavailable, "unavailable", "this could not be saved; talos access status on the machine says why")
	}
}

func answerJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(body)
}

func readJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(into) != nil || dec.Decode(new(any)) != io.EOF {
		answerProblem(w, http.StatusBadRequest, "bad-request", "the request is not what this address takes")
		return false
	}
	return true
}
