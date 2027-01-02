package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/router"
)

// briefReserve is the time kept for writing the developer brief after the stage's
// own context is gone: a private file write, no VCS call.
const briefReserve = 5 * time.Second

// parseSpecIdentity names the spec of a view-issue --spec document the way
// checkedSpec reads it: the last comment, else the issue body.
func parseSpecIdentity(doc []byte) (lanes.SpecID, bool) {
	var data struct {
		Body     string
		Comments []*struct {
			ID   json.Number `json:"id"`
			Body string
		}
	}
	if json.Unmarshal(doc, &data) != nil {
		return lanes.SpecID{}, false
	}
	id, body := "body", data.Body
	for _, row := range data.Comments {
		if row == nil {
			return lanes.SpecID{}, false
		}
		id, body = row.ID.String(), row.Body
	}
	if strings.TrimSpace(body) == "" || id == "" {
		return lanes.SpecID{}, false
	}
	sum := sha256.Sum256([]byte(body))
	return lanes.SpecID{Comment: id, Hash: hex.EncodeToString(sum[:])}, true
}

func (e *Engine) specIdentity(ctx context.Context, issue int) (lanes.SpecID, bool) {
	doc, err := e.Gate.Do(ctx, "view-issue", []string{strconv.Itoa(issue), "--spec"}, nil)
	if err != nil {
		return lanes.SpecID{}, false
	}
	return parseSpecIdentity(doc)
}

// wipIdentity says what became of the stage's unfinished work. Only a save that
// the driver made names a ref; everything else says why there is none.
func (x *Execution) wipIdentity() lanes.WIPID {
	switch {
	case x.saved.State == lanes.SaveUnsupported || len(x.saved.Skipped) > 0:
		return lanes.WIPID{Status: lanes.WIPPartial}
	case x.unsaved:
		return lanes.WIPID{Status: lanes.WIPUnsaved}
	case x.saved.State == lanes.SaveDone && objectID.MatchString(x.saved.Commit):
		return lanes.WIPID{Status: lanes.WIPSaved, Ref: x.saved.Ref, Commit: x.saved.Commit}
	}
	return lanes.WIPID{Status: lanes.WIPClean}
}

// writeBrief leaves the developer brief of a stage that ended. It runs on a
// context of its own, bounded by briefReserve, so a cancelled stage still writes
// it, and it makes no VCS call. A brief that is rejected leaves the previous one.
// Turns are the runner's own count, never a count of attempts.
func (x *Execution) writeBrief(ctx context.Context, warn func(string), base string, spec lanes.SpecID, at lanes.BriefPosition, stageErr error) {
	if x.work == nil || x.Request.Role != router.StageDeveloper {
		return
	}
	if base == "" || spec.Hash == "" {
		decisionWarning(warn, "warn reason=brief-unwritten why=no-spec-identity issue="+strconv.Itoa(x.Request.Issue))
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), briefReserve)
	defer cancel()
	in := lanes.BriefInput{Position: at, Base: base, Spec: spec, WIP: x.wipIdentity()}
	if reason, limited := turnLimitReason(x.Result); limited {
		in.Stop = "turn-limit " + turnLimitFacts(reason)
	} else if stageErr != nil || x.Result.ExitCode != 0 {
		in.Stop = "failed rc=" + strconv.Itoa(x.Result.ExitCode)
	}
	if err := x.work.WriteBrief(ctx, x.Request.Issue, in); err != nil {
		decisionWarning(warn, "warn reason=brief-unwritten why=rejected issue="+strconv.Itoa(x.Request.Issue))
		decisionWarning(warn, "warn reason=brief-detail msg="+driverLine(err.Error()))
	}
}

// BriefText is the brief of the issue that fits this run, as plain lines, or "".
// A brief that is missing, stale or of another spec, base or version says nothing.
func (e *Engine) BriefText(ctx context.Context, work *lanes.Repo, issue int) string {
	if _, why := work.ReadBrief(ctx, issue, lanes.BriefNow{}); why != "" {
		return ""
	}
	spec, ok := e.specIdentity(ctx, issue)
	if !ok {
		return ""
	}
	h, why := work.ReadBrief(ctx, issue, lanes.BriefNow{Base: e.Base, Spec: &spec})
	if why != "" {
		return ""
	}
	return strings.Join(h.BriefLines(), "\n")
}
