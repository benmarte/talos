package dashboard

import (
	"crypto/subtle"
	"io"
	"net/http"
	"strings"
	"time"
)

func (d *dashboard) now() time.Time { return time.Now() }

// exposed says that the owner has given the dashboard an address of its own.
func (d *dashboard) exposed() bool {
	state, err := d.door.store.State()
	return err != nil || state.Config.URL != ""
}

// unknown refuses an address that the dashboard does not have.
func (d *dashboard) unknown(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method != http.MethodGet && (r.Method != http.MethodHead || strings.HasPrefix(r.URL.Path, "/api/")):
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
	case r.ContentLength != 0 || len(r.TransferEncoding) != 0:
		w.WriteHeader(http.StatusBadRequest)
	case r.URL.RawQuery != "" || r.URL.ForceQuery || !d.authorized(r):
		d.refuseLocal(w, r)
	default:
		refuse(w, http.StatusNotFound)
	}
}

// refuseLocal refuses a browser on this machine that does not have the key. For a
// page that somebody opened it says how to get in. It is the same for every
// address, right or wrong, and says nothing about what is behind it.
func (d *dashboard) refuseLocal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || strings.HasPrefix(r.URL.Path, "/api/") || !strings.Contains(r.Header.Get("Accept"), "text/html") {
		refuse(w, http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.WriteHeader(http.StatusForbidden)
	io.WriteString(w, guidance)
}

const guidance = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Open Talos from its command</title><style>
:root{color-scheme:light dark}body{margin:0;min-height:100vh;display:grid;place-items:center;font:1rem/1.55 ui-sans-serif,-apple-system,"Segoe UI",Roboto,sans-serif;background:Canvas;color:CanvasText}
main{max-width:34rem;padding:24px}h1{font-size:1.4rem;margin:0 0 12px}p{margin:0 0 12px}code{display:inline-block;padding:6px 12px;border:1px solid GrayText;border-radius:8px;font:600 1rem ui-monospace,Menlo,Consolas,monospace;user-select:all}
</style></head><body><main><h1>This page needs its private link</h1>
<p>The address alone does not open the dashboard. On the computer where Talos runs, open a terminal and run:</p>
<p><code>talos ui</code></p>
<p>It opens the dashboard in your browser with a private link. Keep that link to yourself: whoever has it controls the dashboard.</p>
<p>If this came up in a bookmark or an old tab, the dashboard was restarted. The same command gives you a new link.</p>
</main></body></html>
`

func (d *dashboard) setLocalCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: d.session, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}

// keyPage answers the private link once the dashboard also has an address of its
// own. A proxy that rewrites the Host makes a request from outside look like one
// from here, and a GET does not say which address the browser shows. So the page
// asks for the cookie with a POST, whose Origin the browser writes itself.
func (d *dashboard) keyPage(w http.ResponseWriter) {
	nonce := token()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; connect-src 'self'; script-src 'nonce-"+nonce+"'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	io.WriteString(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Talos</title></head><body><p id="say">Opening the dashboard…</p><noscript>The dashboard needs JavaScript to open with this link.</noscript><script nonce="`+nonce+`">
(async () => {
  const key = new URLSearchParams(location.search).get("t");
  history.replaceState(null, "", location.pathname);
  try {
    const answer = await fetch("/local", { method: "POST", headers: { "X-Talos-Token": key } });
    if (answer.ok) { location.replace(location.pathname); return; }
  } catch (error) {}
  document.getElementById("say").textContent = "This link only works in a browser on the computer where Talos runs.";
})();
</script></body></html>`)
}

func (d *dashboard) localKey(w http.ResponseWriter, r *http.Request) {
	keys := r.Header.Values("X-Talos-Token")
	sites := r.Header.Values("Sec-Fetch-Site")
	if r.Method != http.MethodPost || r.ContentLength > 0 || r.URL.RawQuery != "" || r.Header.Get("Origin") != "http://"+r.Host ||
		len(sites) > 1 || len(sites) == 1 && sites[0] != "same-origin" ||
		len(keys) != 1 || d.bootstrap == "" || subtle.ConstantTimeCompare([]byte(keys[0]), []byte(d.bootstrap)) != 1 {
		refuse(w, http.StatusForbidden)
		return
	}
	d.setLocalCookie(w)
	w.WriteHeader(http.StatusNoContent)
}
