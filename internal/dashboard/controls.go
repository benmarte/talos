package dashboard

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strings"

	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/settings"
)

// Never expose control.Record directly: it contains the checkout, log path,
// user and process identifiers, none of which are needed for a stop request.
type runCard struct {
	ID     string `json:"id"`
	Repo   string `json:"repo"`
	Issue  int    `json:"issue"`
	Stage  string `json:"stage"`
	Seen   string `json:"seen"`
	Status string `json:"status"`
}

func (d *dashboard) visibleRuns(w http.ResponseWriter) {
	cards := []runCard{}
	for _, r := range d.runs.List("", true) {
		if !r.Live() || !laneName.MatchString(r.Stage) || len(r.Slug) > 512 || !(laneName.MatchString(r.Slug) || laneSlug.MatchString(r.Slug)) {
			continue
		}
		cards = append(cards, runCard{r.ID, r.Slug, r.Issue, r.Stage, r.Seen(), r.Status})
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(cards)
}

func (d *dashboard) allowControl(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(405)
		return false
	}
	csrf := r.Header.Values(settings.CSRFHeader)
	if !d.info.Writable || !d.authorized(r) || r.Header.Get("Origin") != "http://"+r.Host ||
		r.URL.RawQuery != "" || r.URL.ForceQuery || len(csrf) != 1 || d.info.CSRF == "" || subtle.ConstantTimeCompare([]byte(csrf[0]), []byte(d.info.CSRF)) != 1 {
		w.WriteHeader(403)
		return false
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		w.WriteHeader(403)
		return false
	}
	if !strings.EqualFold(r.Header.Get("Content-Type"), "application/json") {
		w.WriteHeader(415)
		return false
	}
	return true
}

func (d *dashboard) stopLane(w http.ResponseWriter, r *http.Request) {
	if !d.allowControl(w, r) {
		return
	}
	var action struct {
		ID   string `json:"id"`
		Seen string `json:"seen"`
		Mode string `json:"mode"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if dec.Decode(&action) != nil || dec.Decode(new(any)) != io.EOF || action.Seen == "" || !runID.MatchString(action.ID) || (action.Mode != "graceful" && action.Mode != "now") {
		w.WriteHeader(400)
		return
	}
	err := d.runs.Stop(action.ID, control.StopOptions{Seen: action.Seen, Now: action.Mode == "now"})
	switch {
	case err == nil:
		w.WriteHeader(202)
	case errors.Is(err, fs.ErrPermission):
		w.WriteHeader(403)
	case errors.Is(err, control.ErrFinished), errors.Is(err, control.ErrInvalid), errors.Is(err, fs.ErrNotExist):
		w.WriteHeader(409)
	default:
		w.WriteHeader(503)
	}
}
