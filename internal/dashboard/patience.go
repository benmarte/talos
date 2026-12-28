package dashboard

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// A page reads project folders. One that does not answer (a network drive that is
// gone, a macOS question about access to a folder that nobody has answered) holds
// a read in the kernel, where no deadline of this program reaches it. So a page is
// drawn aside, and the person gets an answer in time either way. What is held up
// stays behind until the folder answers; how many of those there can be is limited,
// for each kind of reader on its own, so that visitors cannot keep others out.

const maxHeld = 48

// pageLimit is how long somebody waits for a page. Tests shorten it.
var pageLimit = 25 * time.Second

type patience struct {
	mu   sync.Mutex
	held map[string]int
}

func (p *patience) enter(kind string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held == nil {
		p.held = map[string]int{}
	}
	if p.held[kind] >= maxHeld {
		return false
	}
	p.held[kind]++
	return true
}

func (p *patience) leave(kind string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.held[kind]--
}

// draws is true for what may read a project's folder and is one answer. A stream
// is none: it sends nothing while a read is held up, and looks at the sign-in
// again before it sends anything afterwards.
func draws(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	path := r.URL.Path
	if _, asset := assets[path]; asset {
		return false
	}
	switch path {
	case "/alive", "/session", "/signin", "/enroll", "/account", "/history", "/history.js", "/history.css", "/api/events", "/api/fleet":
		return false
	}
	return !strings.HasPrefix(path, "/api/events/")
}

// aside is an answer that is kept until it is whole.
type aside struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *aside) Header() http.Header { return a.header }
func (a *aside) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}
func (a *aside) Write(b []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(b)
}

// inTime answers with what serve says, or says after pageLimit that it is held up.
func (d *dashboard) inTime(kind string, w http.ResponseWriter, r *http.Request, serve http.HandlerFunc) {
	http.NewResponseController(w).SetWriteDeadline(time.Now().Add(pageLimit + writeTimeout))
	if !d.waiting.enter(kind) {
		heldUp(w, r, kind)
		return
	}
	type outcome struct {
		page   *aside
		panics any
	}
	done := make(chan outcome, 1)
	header := w.Header().Clone()
	go func() {
		out := outcome{page: &aside{header: header}}
		defer func() {
			out.panics = recover()
			d.waiting.leave(kind)
			done <- out
		}()
		serve(out.page, r)
	}()
	timer := time.NewTimer(pageLimit)
	defer timer.Stop()
	select {
	case out := <-done:
		if out.panics != nil {
			panic(out.panics) // for net/http, as if serve had run here
		}
		h := w.Header()
		clear(h)
		for name, values := range out.page.header {
			h[name] = values
		}
		if out.page.status != 0 {
			w.WriteHeader(out.page.status)
		}
		w.Write(out.page.body.Bytes())
	case <-timer.C:
		heldUp(w, r, kind)
	}
}

const heldPage = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Talos is waiting</title><style>
:root{color-scheme:light dark}body{margin:0;min-height:100vh;display:grid;place-items:center;font:1rem/1.55 ui-sans-serif,-apple-system,"Segoe UI",Roboto,sans-serif;background:Canvas;color:CanvasText}main{max-width:34rem;padding:24px}h1{font-size:1.4rem;margin:0 0 12px}p{margin:0 0 12px}
</style></head><body><main><h1>This page takes too long</h1>`

// heldUp says so. Where to look is for the person at the machine alone.
func heldUp(w http.ResponseWriter, r *http.Request, kind string) {
	h := w.Header()
	clear(h)
	privacy(h)
	h.Set("Retry-After", "15")
	if !strings.Contains(r.Header.Get("Accept"), "text/html") {
		refuse(w, http.StatusServiceUnavailable)
		return
	}
	words := `<p>The machine that it comes from does not answer in time. Try again in a moment.</p>`
	if kind == "operator" {
		words = `<p>Talos is running, but something that this page reads does not answer: most likely the folder of a project.</p>
<p>On a Mac, look for a question of macOS about access to a folder, and in System Settings under Privacy &amp; Security, Files and Folders. Look too at a network or external drive that is not connected. Then load the page again.</p>`
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.WriteHeader(http.StatusServiceUnavailable)
	io.WriteString(w, heldPage+words+`</main></body></html>`)
}

// reader names the kind of reader for the limit. It decides nothing else.
func (d *dashboard) reader(r *http.Request) string {
	if r.Host == d.host || r.Host == d.localhost {
		if d.operator(r) && !relayed(r.Header) {
			return "operator"
		}
		return "stranger"
	}
	if at, _ := d.door.away(r); at != nil {
		if cookies := r.CookiesNamed(cookieFor(at)); len(cookies) == 1 {
			if who, err := d.door.people.Resolve(cookies[0].Value, false); err == nil && who != nil {
				return "account"
			}
		}
	}
	return "visitor"
}
