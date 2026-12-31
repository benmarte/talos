package settings

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// maxBody is the largest request body, as in v0.29.0.
const maxBody = 1 << 20

// CSRFHeader carries the token of every POST. The form of /profile may send it
// as the field csrf_token instead.
const CSRFHeader = "X-CSRF-Token"

// HandlerOptions is what a server that embeds the handler must supply.
type HandlerOptions struct {
	// Authorized says whether the caller has already authenticated a request.
	// Required.
	Authorized func(r *http.Request) bool
	// Origins are the exact origins the pages are served from, such as
	// "http://127.0.0.1:7410". Only loopback hosts are taken. Required.
	Origins []string
	// CSRFToken returns the token that belongs to the request's own session.
	// Without it every POST is refused, the checks that write nothing included.
	CSRFToken func(r *http.Request) string
	// AllowWrites turns on /save, /profile and /link. The default is read-only.
	AllowWrites bool
	// Away returns the origin of a request that did not come from this
	// machine's own browser, or "". The caller must have checked its Host, its
	// Origin and that an admin is signed in; Authorized and CSRFToken are asked
	// about it like about any other. Without Away only Origins are answered.
	Away func(r *http.Request) string
	// BasePath is where the handler is mounted, such as "/settings"; empty is
	// the root. The handler removes it from a request's path itself.
	BasePath string
}

// Handler serves the settings as JSON: it has no page of its own.
//
//	GET  /schema            the key table
//	GET  /global            the user file's View
//	GET  /project/<slug>    a project's View
//	GET  /json?file=global  a file's text, or ?project=<slug>
//	GET  /picker?q=<text>   the registered projects
//	GET  /unlinked          the config files no project uses
//	POST /json/check        a draft's problems, writing nothing
//	POST /json/move         a key moved from the global draft to a project's
//	POST /save              a save request, or {"saves": [...]}
//	POST /link              {"slug", "file"}: for this process alone
//	POST /profile           a form, project and profile: answers 303
//
// SECURITY: it must sit behind the caller's own authentication. It never signs
// anyone in: it asks Authorized about each request and trusts the answer. It is
// for a listener on this machine, so it refuses a peer that is not loopback, a
// Host that is not one of Origins, and a POST whose Origin is missing or is not
// exactly the one of that Host. A proxy or a tunnel makes every request come from
// loopback, so a request through one is only taken when Away vouches for it.
type Handler struct {
	store   *Store
	options HandlerOptions
	hosts   map[string]string // Host -> its origin
}

// NewHandler checks the options and returns the handler, read-only unless
// AllowWrites is set.
func NewHandler(store *Store, options HandlerOptions) (*Handler, error) {
	switch {
	case store == nil || options.Authorized == nil:
		return nil, errors.New("settings: the handler needs a store and the caller's authentication")
	case options.AllowWrites && options.CSRFToken == nil:
		return nil, errors.New("settings: writes need a CSRF token for each session")
	case len(options.Origins) == 0:
		return nil, errors.New("settings: the handler needs the exact origins it is served from")
	case options.BasePath != "" && (!strings.HasPrefix(options.BasePath, "/") || strings.HasSuffix(options.BasePath, "/") ||
		strings.HasPrefix(options.BasePath, "//")):
		return nil, errors.New("settings: BasePath starts with one slash and does not end in one")
	}
	hosts := map[string]string{}
	for _, origin := range options.Origins {
		parsed, err := url.Parse(origin)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
			origin != parsed.Scheme+"://"+parsed.Host || !loopbackName(parsed.Hostname()) || hosts[parsed.Host] != "" {
			return nil, errors.New("settings: an origin is scheme://host[:port] of a loopback host, each host once")
		}
		hosts[parsed.Host] = origin
	}
	return &Handler{store: store, options: options, hosts: hosts}, nil
}

func loopbackName(host string) bool {
	if host == "localhost" {
		return true
	}
	address, err := netip.ParseAddr(host)
	return err == nil && address.IsLoopback()
}

func localPeer(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	address, err := netip.ParseAddr(host)
	return err == nil && address.Unmap().IsLoopback()
}

type route struct {
	kind   string // the one content type a POST may have
	writes bool
}

const (
	jsonBody = "application/json"
	formBody = "application/x-www-form-urlencoded"
)

var posts = map[string]route{
	"/json/check": {jsonBody, false},
	"/json/move":  {jsonBody, false},
	"/save":       {jsonBody, true},
	"/link":       {jsonBody, true},
	"/profile":    {formBody, true},
}

// ServeHTTP answers one request. Every access check comes before any config
// file is read.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if problem := recover(); problem != nil {
			if problem == http.ErrAbortHandler {
				panic(problem)
			}
			failed(w) // no detail: a message may echo a value
		}
	}()
	header := w.Header()
	header.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Cache-Control", "no-store")

	origin, known := h.hosts[r.Host]
	if !known && h.options.Away != nil {
		origin = h.options.Away(r)
		known = origin != ""
	}
	if !known || !localPeer(r) || !h.options.Authorized(r) {
		plainText(w, http.StatusForbidden, "forbidden\n")
		return
	}
	path, ok := strings.CutPrefix(r.URL.Path, h.options.BasePath)
	if !ok || !strings.HasPrefix(path, "/") {
		plainText(w, http.StatusNotFound, "not found\n")
		return
	}
	if post, ok := posts[path]; ok {
		if r.Method != http.MethodPost {
			header.Set("Allow", http.MethodPost)
			plainText(w, http.StatusMethodNotAllowed, "method not allowed\n")
			return
		}
		h.post(w, r, path, origin, post)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		header.Set("Allow", "GET, HEAD")
		plainText(w, http.StatusMethodNotAllowed, "method not allowed\n")
		return
	}
	h.get(w, r, path)
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request, path string) {
	query := r.URL.Query()
	var body any
	var err error
	slug, isProject := strings.CutPrefix(path, "/project/")
	switch {
	case path == "/schema":
		body = map[string]any{"keys": h.store.schema.Keys()}
	case path == "/global":
		body, err = h.store.View(r.Context(), "")
	case isProject && slug != "":
		body, err = h.store.View(r.Context(), slug)
	case path == "/json":
		slug = ""
		if query.Has("project") {
			if slug = query.Get("project"); slug == "" {
				plainText(w, http.StatusNotFound, "not found\n")
				return
			}
		} else if query.Get("file") != "global" && h.store.own != nil {
			slug = h.store.own.Slug
		}
		body, err = h.store.Raw(slug)
	case path == "/picker":
		list := h.store.Picker(query.Get("q"))
		for i := range list.Projects {
			if list.Projects[i].URL != "" {
				list.Projects[i].URL = h.options.BasePath + list.Projects[i].URL
			}
		}
		body = list
	case path == "/unlinked":
		var files []string
		files, err = h.store.Unlinked()
		body = map[string]any{"files": files}
	default:
		plainText(w, http.StatusNotFound, "not found\n")
		return
	}
	answer(w, body, err)
}

func (h *Handler) post(w http.ResponseWriter, r *http.Request, path, origin string, post route) {
	if (post.writes && !h.options.AllowWrites) || h.options.CSRFToken == nil {
		answer(w, nil, refuse(http.StatusForbidden, "read-only", "these settings are read-only here"))
		return
	}
	// A browser names the site a request came from; other clients may not.
	origins, site := r.Header.Values("Origin"), r.Header.Values("Sec-Fetch-Site")
	if len(origins) != 1 || origins[0] != origin || len(site) > 1 || (len(site) == 1 && site[0] != "same-origin") {
		plainText(w, http.StatusForbidden, "forbidden\n")
		return
	}
	if r.URL.RawQuery != "" {
		plainText(w, http.StatusNotFound, "not found\n")
		return
	}
	kind, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	charset := strings.ToLower(params["charset"])
	if err != nil || kind != post.kind || (charset != "" && charset != "utf-8") || r.Header.Get("Content-Encoding") != "" {
		plainText(w, http.StatusUnsupportedMediaType, "unsupported media type\n")
		return
	}
	sent := r.Header.Values(CSRFHeader)
	if path != "/profile" && !h.tokenFits(r, sent) {
		plainText(w, http.StatusForbidden, "forbidden\n")
		return
	}
	if r.ContentLength > maxBody {
		plainText(w, http.StatusRequestEntityTooLarge, "body too large\n")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			plainText(w, http.StatusRequestEntityTooLarge, "body too large\n")
			return
		}
		plainText(w, http.StatusBadRequest, "the body could not be read\n")
		return
	}

	var body any
	switch path {
	case "/save":
		body, err = h.store.saveBody(r.Context(), raw)
	case "/json/check":
		body, err = h.store.checkBody(r.Context(), raw)
	case "/json/move":
		body, err = h.store.moveBody(raw)
	case "/link":
		body, err = h.link(raw)
	case "/profile":
		h.profile(w, r, raw, sent)
		return
	}
	answer(w, body, err)
}

// tokenFits compares in constant time. An empty token of the caller's fits
// nothing.
func (h *Handler) tokenFits(r *http.Request, sent []string) bool {
	want := h.options.CSRFToken(r)
	if want == "" || len(sent) != 1 {
		return false
	}
	a, b := sha256.Sum256([]byte(want)), sha256.Sum256([]byte(sent[0]))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

func (h *Handler) link(raw []byte) (any, error) {
	value, err := parseStrict(string(raw))
	if err != nil {
		return nil, refuse(http.StatusBadRequest, "bad-request", "the request needs a slug and a file")
	}
	slug, okSlug := dig(value, []string{"slug"}).(string)
	file, okFile := dig(value, []string{"file"}).(string)
	if !okSlug || !okFile {
		return nil, refuse(http.StatusBadRequest, "bad-request", "the request needs a slug and a file")
	}
	if err := h.store.Link(slug, file); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "url": h.options.BasePath + "/project/" + escapePath(slug)}, nil
}

// profile is the header control's form post: 303 to the project, or the
// refusal as plain text.
func (h *Handler) profile(w http.ResponseWriter, r *http.Request, raw []byte, sent []string) {
	form, err := url.ParseQuery(string(raw))
	if len(sent) == 0 && err == nil {
		sent = form["csrf_token"]
	}
	if !h.tokenFits(r, sent) {
		plainText(w, http.StatusForbidden, "forbidden\n")
		return
	}
	if err != nil {
		plainText(w, http.StatusBadRequest, "not a form request\n")
		return
	}
	slug := form.Get("project")
	if err := h.store.SwitchProfile(r.Context(), slug, strings.TrimSpace(form.Get("profile"))); err != nil {
		var refused *Refused
		if !errors.As(err, &refused) {
			failed(w)
			return
		}
		var text strings.Builder
		for _, one := range refused.Errors {
			text.WriteString(one.Message + "\n")
		}
		plainText(w, refused.Status, text.String())
		return
	}
	w.Header().Set("Location", h.options.BasePath+"/project/"+escapePath(slug))
	plainText(w, http.StatusSeeOther, "")
}

// ── answers ──────────────────────────────────────────────────────────────────

func plainText(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text)
}

type refusal struct {
	OK       bool    `json:"ok"`
	Reason   string  `json:"reason"`
	Errors   []Entry `json:"errors"`
	Warnings []Entry `json:"warnings"`
}

func failed(w http.ResponseWriter) {
	writeJSON(w, http.StatusInternalServerError, refusal{Reason: "failed", Warnings: []Entry{},
		Errors: []Entry{{Message: "the request failed"}}})
}

func answer(w http.ResponseWriter, body any, err error) {
	if err == nil {
		writeJSON(w, http.StatusOK, body)
		return
	}
	var refused *Refused
	if !errors.As(err, &refused) {
		failed(w)
		return
	}
	writeJSON(w, refused.Status, refusal{Reason: refused.Reason,
		Errors: append([]Entry{}, refused.Errors...), Warnings: append([]Entry{}, refused.Warnings...)})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(body); err != nil {
		status = http.StatusInternalServerError
		out.Reset()
		out.WriteString(`{"ok":false,"reason":"failed","errors":[{"key":null,"message":"the answer could not be written"}],"warnings":[]}` + "\n")
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(out.Bytes())
}
