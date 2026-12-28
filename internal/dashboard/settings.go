package dashboard

import (
	"context"
	"crypto/subtle"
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
	// Warn gets the reason why this checkout could not be added to the list.
	Warn func(error)

	repair string // the page of a checkout that no list and no readable file names
}

type sessionInfo struct {
	CSRF     string `json:"csrf"`
	Writable bool   `json:"writable"`
	Project  string `json:"project"`
	Managed  bool   `json:"managed"`
}

// operator is true for a browser on this machine that had the key.
func (d *dashboard) operator(r *http.Request) bool {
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
		if err := opt.operator(); err != nil {
			return err
		}
	}
	d.runs.Home = home
	d.door = newDoor(home)
	global := filepath.Join(home, "talos.pipeline.json")
	// A registry binding takes precedence. Never use a remote URL or arbitrary
	// directory basename as the name of a projects.<slug> override.
	var slug string
	cfg, broken := checkoutConfig(ctx, dir, env)
	if cfg != nil {
		if repo, _ := cfg.Text("vcs.repo"); laneSlug.MatchString(repo) && filepath.IsLocal(repo) && filepath.Clean(repo) == repo {
			slug = repo
		}
	}
	project, _ := settings.FindProject(global, dir, slug, vars["PIPELINE_CONFIG"])
	if project == nil && broken != nil && opt.AllowWrites {
		// The file that would name this checkout is the one to repair, so the
		// editor opens it under a name from the remote, which chooses no other
		// file and no section of the user file (settings.Project.Guessed).
		project = unlistedProject(ctx, global, dir, vars["PIPELINE_CONFIG"], env)
	}
	if project != nil && project.Guessed {
		d.info.Project, d.unlisted = project.Slug, project
	} else if project != nil {
		d.info.Project = project.Slug
		slug = project.Slug
	}
	d.fleet.configure(dir, vars, slug)
	// Re-resolve after every save. In particular the original checkout's
	// PIPELINE_CONFIG must never leak into a different project's view.
	env = slices.Clip(slices.DeleteFunc(env, func(v string) bool { return strings.HasPrefix(v, "PIPELINE_CONFIG=") }))
	other := make([]string, 0, len(env))
	for _, v := range env {
		key, _, _ := strings.Cut(v, "=")
		if !config.CheckoutVariable(key) {
			other = append(other, v)
		}
	}
	other = slices.Clip(other)
	effective := func(ctx context.Context, p *settings.Project) (settings.Lookup, error) {
		var current *config.Config
		var err error
		if p == nil {
			current, err = config.LoadGlobal(ctx, dir, other)
		} else {
			selected := other
			if project != nil && project.Slug == p.Slug && project.Root == p.Root {
				selected = env
			}
			if p.Pointed || filepath.Join(p.Root, "talos.pipeline.json") != p.Path {
				selected = append(selected, "PIPELINE_CONFIG="+p.Path)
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
	d.projects = projectAccess{store: store, dir: dir, env: env, other: other}
	if project != nil {
		d.projects.root = project.Root
	}
	d.info.CSRF, d.info.Writable = token(), opt.AllowWrites
	d.info.Managed = opt.Managed
	handler := settings.HandlerOptions{
		Authorized: d.authorized, AllowWrites: opt.AllowWrites,
		Origins:   []string{"http://" + d.host, "http://" + d.localhost},
		CSRFToken: d.csrf,
		Away: func(r *http.Request) string {
			if v := visitOf(r); v != nil && v.admin() {
				return v.origin.URL
			}
			return ""
		},
	}
	d.editor, err = settings.NewHandler(store, handler)
	if err != nil {
		return err
	}
	handler.BasePath, handler.Away = "/api/settings", nil
	d.settings, err = settings.NewHandler(store, handler)
	return err
}
