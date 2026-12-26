package dashboard

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/lanes"
	"github.com/benmarte/talos/internal/settings"
)

//go:embed settings.html
var settingsHTML []byte

// Options binds a local dashboard to the invocation's checkout and user home.
// A read-only server never accepts settings changes, including profile swaps.
type Options struct {
	Dir          string
	Env          []string
	AllowWrites  bool
	OpenURL      func(string)
	SettingsPage bool
	Managed      bool // CLI singleton; embedded servers never publish credentials.
	Service      bool
}

type sessionInfo struct {
	CSRF     string `json:"csrf"`
	Writable bool   `json:"writable"`
	Project  string `json:"project"`
	Managed  bool   `json:"managed"`
}

func (d *dashboard) authorized(r *http.Request) bool {
	cookies := r.CookiesNamed(cookieName)
	return len(cookies) == 1 && d.session != "" && subtle.ConstantTimeCompare([]byte(cookies[0].Value), []byte(d.session)) == 1
}

func (d *dashboard) initSettings(ctx context.Context, opt Options) error {
	dir, err := filepath.Abs(opt.Dir)
	if err != nil {
		return err
	}
	env := lanes.GitEnv(opt.Env)
	vars := make(map[string]string, len(env))
	for _, item := range env {
		key, value, _ := strings.Cut(item, "=")
		vars[key] = value
	}
	home := vars["TALOS_HOME"]
	if home == "" && vars["HOME"] != "" {
		home = filepath.Join(vars["HOME"], ".talos")
	}
	if !filepath.IsAbs(home) {
		return errors.New("settings require an absolute TALOS_HOME or HOME")
	}
	if opt.AllowWrites {
		for _, key := range []string{"TALOS_RUN_POLICY", "TALOS_RUN_SEAL", "TALOS_RUN_PROJECT", "TALOS_RUN_BASE_BLOB", "TALOS_RUN_DRAFT", "TALOS_RUN_PID", "TALOS_DISPATCH_ID"} {
			if _, present := vars[key]; present {
				return errors.New("cannot enable dashboard writes inside a run")
			}
		}
		if vars["TALOS_RESULT_READONLY"] == "1" {
			return errors.New("reason=result-readonly")
		}
	}
	d.runs.Home = home
	global := filepath.Join(home, "talos.pipeline.json")
	// A registry binding takes precedence. Never use a remote URL or arbitrary
	// directory basename as the name of a projects.<slug> override.
	var slug string
	if cfg, err := config.Load(ctx, dir, env); err == nil {
		if repo, _ := cfg.Text("vcs.repo"); laneSlug.MatchString(repo) && filepath.IsLocal(repo) && filepath.Clean(repo) == repo {
			slug = repo
		}
	}
	project, _ := settings.FindProject(global, dir, slug, vars["PIPELINE_CONFIG"])
	if project != nil {
		d.info.Project = project.Slug
		slug = project.Slug
	}
	d.fleet.configure(dir, vars, slug)
	// Re-resolve after every save. In particular the original checkout's
	// PIPELINE_CONFIG must never leak into a different project's view.
	env = slices.DeleteFunc(env, func(v string) bool {
		return strings.HasPrefix(v, "PIPELINE_CONFIG=") || strings.HasPrefix(v, "PIPELINE_REPO=")
	})
	env = slices.Clip(env)
	effective := func(ctx context.Context, p *settings.Project) (settings.Lookup, error) {
		var current *config.Config
		var err error
		if p == nil {
			current, err = config.LoadGlobal(ctx, dir, env)
		} else {
			selected := env
			if p.Pointed || filepath.Join(p.Root, "talos.pipeline.json") != p.Path {
				selected = append(env, "PIPELINE_CONFIG="+p.Path)
			}
			current, err = config.Load(ctx, p.Root, selected)
		}
		if err != nil {
			return nil, err
		}
		if len(current.LoadErrors()) != 0 {
			return nil, errors.New("invalid settings layer")
		}
		return current.Get, nil
	}
	store, err := settings.New(settings.Options{GlobalPath: global, Project: project, Schema: talos.SettingsSchema(),
		Getenv: func(key string) string { return vars[key] }, Effective: effective})
	if err != nil {
		return err
	}
	d.projects = projectAccess{store: store, env: env}
	d.info.CSRF, d.info.Writable = token(), opt.AllowWrites
	d.info.Managed = opt.Managed
	d.settings, err = settings.NewHandler(store, settings.HandlerOptions{
		Authorized: d.authorized, BasePath: "/api/settings", AllowWrites: opt.AllowWrites,
		Origins:   []string{"http://" + d.host, "http://" + d.localhost},
		CSRFToken: func(*http.Request) string { return d.info.CSRF },
	})
	return err
}
