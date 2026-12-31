package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/landing"
)

// envResumeFile names the run's resume record for the stage guard.
const envResumeFile = "TALOS_RUN_RESUME_FILE"

// resumeRecord is what `run --resume <id>` needs to go on with an ended run in
// a new process under the settings it was sealed with (#1712). It is written in
// the run's private control directory and guarded during stages like the
// personal settings: whoever can change it could change those just as well.
type resumeRecord struct {
	Issue                       int
	Dir                         string // the checkout the run was pinned in
	Lane                        bool   // whether that checkout was a claimed lane
	Policy, Seal                string
	PID, Started, RunID         string
	Blob, Project               string
	Draft, QueueCI, Note, Model string
}

// saveResume records a run of one issue that a later process may go on with.
// A queue run has no issue of its own to resume, and a run without control has
// no private place for the record.
func (p *runProcess) saveResume(e *Engine) {
	if p.opt.Issue <= 0 || p.driver.ResumeFile() == "" {
		return
	}
	r := resumeRecord{Issue: p.opt.Issue, Dir: e.Dir, Lane: p.lane != nil,
		Policy: envValue(e.Env, "TALOS_RUN_POLICY"), Seal: envValue(e.Env, "TALOS_RUN_SEAL"),
		PID: envValue(e.Env, "TALOS_RUN_PID"), Started: envValue(e.Env, "TALOS_RUN_STARTED"), RunID: envValue(e.Env, "PIPELINE_RUN_ID"),
		Blob: envValue(e.Env, "TALOS_RUN_BASE_BLOB"), Project: envValue(e.Env, "TALOS_RUN_PROJECT"),
		Draft: envValue(e.Env, "TALOS_RUN_DRAFT"), QueueCI: envValue(e.Env, "TALOS_RUN_QUEUE_CI"),
		Note: envValue(e.Env, "TALOS_RUN_QUEUE_CI_NOTE"), Model: envValue(e.Env, "TALOS_RUN_MODELS")}
	if r.Policy == "" || r.Seal == "" {
		return
	}
	text, err := json.Marshal(r)
	if err == nil {
		err = p.driver.SaveResume(string(text) + "\n")
	}
	if err != nil {
		p.warn("warn reason=resume-unrecorded")
		return
	}
	e.Env = append(e.Env, envResumeFile+"="+p.driver.ResumeFile())
}

// loadResume reads the ended run to go on with. It must be of this home, not
// live, and of the issue asked for; its lane is claimed again, any other
// checkout must be this one.
func (p *runProcess) loadResume(e *Engine, root string) string {
	store := control.Store{Home: filepath.Dir(e.Config.Sources().SecretsPath)}
	rec, text, err := store.Resume(p.opt.Resume)
	if err != nil {
		if rec.Live() {
			return "run-resume-live"
		}
		return "run-resume-unusable"
	}
	var r resumeRecord
	if json.Unmarshal([]byte(text), &r) != nil || r.Issue <= 0 || r.Issue != rec.Issue || r.Dir == "" ||
		p.opt.Issue != 0 && p.opt.Issue != r.Issue || r.Policy == "" {
		return "run-resume-unusable"
	}
	p.opt.Issue = r.Issue
	switch {
	case r.Lane && (p.opt.Lane == "" || p.opt.Lane == "auto"):
		p.opt.Lane = r.Dir
	case r.Lane:
		if !samePath(p.opt.Lane, r.Dir) {
			return "run-resume-elsewhere"
		}
	case p.opt.Lane != "" || !samePath(root, r.Dir):
		return "run-resume-elsewhere"
	}
	p.resume = &r
	return ""
}

func samePath(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// resumeSeal rebinds the ended run's sealed policy to this process. The base
// blob or project file, the decisions and the settings are the run's own, not
// what they would be now; config.ResumeRun refuses any place or live input that
// is not the same.
func (p *runProcess) resumeSeal(ctx context.Context, initial *Engine, state string) (*Engine, string, string) {
	r, dir := p.resume, initial.Dir
	if !samePath(dir, r.Dir) {
		return nil, "", "run-resume-elsewhere"
	}
	env := initial.Env
	if r.Blob != "" {
		env = append(env, "TALOS_RUN_BASE_BLOB="+r.Blob)
	} else {
		env = append(env, "TALOS_RUN_PROJECT="+r.Project)
	}
	pid := strconv.Itoa(os.Getpid())
	env = append(env, "TALOS_RUN_PID="+pid, "TALOS_RUN_STARTED="+p.since.UTC().Format(time.RFC3339),
		"TALOS_ADMISSION_STOP="+strconv.FormatInt(p.since.UnixNano(), 10)+" "+filepath.Join(state, "run.stop"))
	if envValue(env, "PIPELINE_RUN_ID") == "" {
		env = append(env, "PIPELINE_RUN_ID="+pid+"-"+p.since.UTC().Format("20060102T150405Z"))
	}
	env = append(env, "TALOS_RUN_DRAFT="+r.Draft, "TALOS_RUN_QUEUE_CI="+r.QueueCI,
		"TALOS_RUN_QUEUE_CI_NOTE="+r.Note, "TALOS_RUN_MODELS="+r.Model)
	sealed, err := config.ResumeRun(ctx, dir, env, config.RunPolicy{Policy: r.Policy, Seal: r.Seal}, [3]string{r.PID, r.Started, r.RunID})
	if err != nil {
		var failed *config.Error
		if errors.As(err, &failed) && failed.Reason == "run-resume-elsewhere" {
			return nil, "", "run-resume-elsewhere"
		}
		policyNote(err, p.warn)
		return nil, "", "run-resume-unusable"
	}
	env = append(env, sealed.Env()...)
	if err := config.CheckRun(ctx, dir, env); err != nil {
		policyNote(err, p.warn)
		return nil, "", "run-resume-unusable"
	}
	remote, _ := (landing.GitCLI{Dir: dir, Env: env}).OriginURL(ctx)
	p.warn("note resumed=" + p.opt.Resume + " settings=pinned")
	e, reason := p.discover(ctx, dir, env, p.warn)
	return e, remote, reason
}
