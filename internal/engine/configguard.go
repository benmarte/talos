package engine

import (
	"context"
	"path/filepath"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/projectmap"
)

// userGuard holds a hand dispatch to what its checkout resolved from the
// user-level file before the stage. The file's bytes are not enough: the map
// registry picks the section of it that applies here, and the file's mode
// decides whether any of it is read. A sealed run has its seal instead, which
// binds the same three things.
type userGuard struct {
	e       *Engine
	source  string // the user-level file, as the loader names it
	project []byte // the project layer as it was, so that only this file counts
	own     string // the name this checkout registers itself under, or ""
	before  config.GuardView
}

func (e *Engine) newUserGuard(ctx context.Context, source string) (*userGuard, error) {
	g := &userGuard{e: e, source: source}
	var err error
	if g.project, err = config.ProjectLayer(ctx, e.Dir, e.Env); err != nil {
		return nil, err
	}
	if g.before, err = config.ReadGuard(ctx, e.Dir, e.Env, g.project, source); err != nil {
		return nil, err
	}
	if g.before.Slug == "" {
		if p, err := projectmap.Resolve(ctx, e.Dir, e.Env, e.Config); err == nil {
			g.own = p.Slug()
		}
	}
	return g, nil
}

// now is the view after the stage. A map redraw replaces the registry whenever
// a stage ends somewhere, so one read that fails, or finds no entry where there
// was one, is taken again twice before it counts.
func (g *userGuard) now(ctx context.Context) (config.GuardView, error) {
	ctx = context.WithoutCancel(ctx)
	for wait := 200 * time.Millisecond; ; wait *= 2 {
		view, err := config.ReadGuard(ctx, g.e.Dir, g.e.Env, g.project, g.source)
		if err == nil && (view.State != "noslug" || g.before.Slug == "") || wait > 400*time.Millisecond {
			return view, err
		}
		time.Sleep(wait)
	}
}

// allows accepts an edit of the file that leaves this checkout's view as it was:
// one in the section of another project. A file that is not trusted, or a
// checkout without an entry, has no section to tell from the others.
func (g *userGuard) allows(ctx context.Context) bool {
	now, err := g.now(ctx)
	return err == nil && g.before.State == "ok" && now == g.before
}

// changed reports a file whose bytes may be the same and that no longer gives
// this checkout the same settings.
func (g *userGuard) changed(ctx context.Context) bool {
	now, err := g.now(ctx)
	switch {
	case err != nil || now.State == "untrusted":
		return true
	case now.Slug == g.before.Slug || now.Slug == "":
		// v0.29.0 lets a lost entry pass with a note. Here it counts as soon
		// as a setting went with it, a spending limit for one.
		return now.Settings != g.before.Settings
	case g.before.Slug == "":
		// Talos itself lists a checkout that was not in the registry yet.
		return now.Slug != g.own && now.Settings != g.before.Settings
	}
	return true // repointed, even at an entry with the same settings
}

// guardFile is source as the runner's list of guarded files has it.
func (e *Engine) guardFile(source string) string {
	if source == "" || filepath.IsAbs(source) {
		return source
	}
	return filepath.Join(e.Dir, source)
}
