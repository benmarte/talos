package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/benmarte/talos/internal/access"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/projectmap"
)

const accessPassword = "only for this test 42"

// accessFixture is a home of its own with one registered project.
func accessFixture(t *testing.T) (talos func(want int, stdin string, args ...string) string, store *access.Store, root string) {
	t.Helper()
	dir := configDir(t)
	for _, name := range []string{"TALOS_ROLE", "TALOS_RUN_ID"} {
		t.Setenv(name, "")
	}
	root = filepath.Join(dir, "widget")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	root, _ = filepath.EvalSymlinks(root)
	for _, args := range [][]string{{"init", "-q", "--template=", "-b", "main"}, {"remote", "add", "origin", "https://github.com/acme/widget.git"}} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	cfg, err := config.Load(t.Context(), root, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projectmap.Publish(t.Context(), root, os.Environ(), cfg, false); err != nil {
		t.Fatal(err)
	}
	return func(want int, stdin string, args ...string) string {
		t.Helper()
		var out, diag bytes.Buffer
		if code := runAccess(t.Context(), args, strings.NewReader(stdin), &out, &diag); code != want {
			t.Fatalf("access %q: exit %d, want %d: %s%s", args, code, want, out.String(), diag.String())
		}
		return out.String() + diag.String()
	}, access.Open(os.Getenv("TALOS_HOME")), root
}

func TestAccessCommand(t *testing.T) {
	talos, store, root := accessFixture(t)
	state := func() *access.State {
		t.Helper()
		s, err := store.State()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	talos(2, "")
	talos(2, "", "nonsense")
	if out := talos(0, "", "status"); !strings.Contains(out, "address: none") {
		t.Error(out)
	}
	// Nothing opens before the first admin is there.
	talos(1, "", "url", "https://talos.example.test")
	talos(1, "", "public", "on")
	talos(1, "short\n", "setup", "https://talos.example.test", "--admin", "ann", "--password-stdin")
	talos(1, accessPassword+"\n", "setup", "http://talos.example.test", "--admin", "ann", "--password-stdin")
	talos(1, accessPassword+"\n", "setup", "https://203.0.113.5", "--admin", "ann", "--password-stdin")
	talos(1, accessPassword+"\n", "setup", "https://talos.example.test", "--password-stdin")
	if s := state(); s.Config.URL != "" || len(s.Users) != 0 {
		t.Fatal("a refused setup left something behind")
	}
	out := talos(0, accessPassword+"\n", "setup", "https://talos.example.test", "--admin", "Ann", "--password-stdin")
	if strings.Contains(out, accessPassword) || !strings.Contains(out, "Nothing is public") {
		t.Error(out)
	}
	if s := state(); s.Config.URL != "https://talos.example.test" || s.Config.Public.Enabled || s.Find("ann").Role != access.Admin || !s.Find("ann").Ready() {
		t.Error("setup")
	}
	talos(1, accessPassword+"\n", "setup", "https://talos.example.test", "--admin", "ann", "--password-stdin")

	// A viewer needs a choice of projects.
	talos(1, "", "add", "rosa")
	talos(1, "", "add", "rosa", "--projects", "no/such")
	out = talos(0, "", "add", "rosa", "--projects", "acme/widget")
	code := regexp.MustCompile(`[A-Z2-9]{5}(-[A-Z2-9]{5}){3}`).FindString(out)
	if code == "" || !strings.Contains(out, "/enroll#") {
		t.Fatal(out)
	}
	u := state().Find("rosa")
	if u.Every || !u.Sees("acme/widget", root) || u.Sees("acme/widget", "/elsewhere") {
		t.Errorf("%+v", u)
	}
	people := access.NewService(store)
	talos(0, "", "projects", "rosa", "all")
	if _, err := people.Enroll("rosa", code, accessPassword, "", ""); err == nil {
		t.Error("the link outlived a change of what it was for")
	}
	talos(1, "", "projects", "ann", "all")
	talos(1, "", "projects", "rosa", "")
	out = talos(0, "", "reset", "rosa")
	if _, err := people.Enroll("rosa", regexp.MustCompile(`[A-Z2-9]{5}(-[A-Z2-9]{5}){3}`).FindString(out), accessPassword, "", ""); err != nil {
		t.Error("the new link does not work:", err)
	}
	for _, args := range [][]string{{"disable", "ann"}, {"remove", "ann"}, {"role", "ann", "viewer"}} {
		if out := talos(1, "", args...); !strings.Contains(out, "last admin") {
			t.Errorf("%q: %s", args, out)
		}
	}
	// The recovery of the last admin is on this machine.
	if out := talos(0, "", "reset", "ann"); !strings.Contains(out, "/enroll#") {
		t.Error(out)
	}

	// Public: both steps, and the stages only on request.
	talos(0, "", "public", "on")
	if s := state(); !s.Config.Public.Enabled || len(s.Config.Public.Projects) != 0 {
		t.Error("public on shares a project")
	}
	talos(1, "", "public", "allow", "no/such")
	talos(0, "", "public", "allow", "acme/widget", "--name", "Widget")
	if a := state().Approve("acme/widget"); a == nil || a.Stages || a.Label() != "Widget" || a.Root != root {
		t.Errorf("%+v", a)
	}
	talos(0, "", "public", "allow", "acme/widget", "--stages")
	if a := state().Approve("acme/widget"); a == nil || !a.Stages {
		t.Errorf("%+v", a)
	}
	talos(0, "", "public", "deny", "acme/widget")
	if state().Approve("acme/widget") != nil {
		t.Error("deny")
	}
	out = talos(0, "", "status")
	for _, no := range []string{"pbkdf2", accessPassword, code} {
		if strings.Contains(out, no) {
			t.Errorf("status shows %q", no)
		}
	}
	talos(0, "", "url", "off")
	if s := state(); s.Config.URL != "" || s.Config.Public.Enabled || len(s.Sessions) != 0 || len(s.Users) != 2 {
		t.Error("url off")
	}
	// An agent of a run gets nowhere.
	t.Setenv("TALOS_ROLE", "developer")
	talos(1, "", "add", "eve", "--role", "admin")
	talos(1, "", "status")
}

func TestAccessPasswordPrompt(t *testing.T) {
	talos, store, _ := accessFixture(t)
	old := askPassword
	t.Cleanup(func() { askPassword = old })
	answers := []string{accessPassword, "something else 43"}
	askPassword = func(_ context.Context, _ io.Writer, _ string) (string, error) {
		one := answers[0]
		answers = answers[1:]
		return one, nil
	}
	talos(1, "", "setup", "https://talos.example.test", "--admin", "ann")
	if _, err := os.Lstat(store.Dir()); err == nil {
		t.Error("a mistyped password made files")
	}
	answers = []string{accessPassword, accessPassword}
	talos(0, "", "setup", "https://talos.example.test", "--admin", "ann")
}

// Whoever has an account, and how they sign in, is in the access folder and
// nowhere else: not in what any other command prints, and in no file it writes.
func TestSignInStateIsInNoOutput(t *testing.T) {
	talos, store, root := accessFixture(t)
	const who = "zzcanaryperson"
	talos(0, accessPassword+"\n", "setup", "https://zzcanaryhost.example.test", "--admin", who, "--password-stdin")
	talos(0, "", "add", who+"2", "--projects", "acme/widget", "--email", who+"@example.test")
	raw, err := os.ReadFile(filepath.Join(store.Dir(), "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	secrets := append(regexp.MustCompile(`"(?:id|hash|password)": "([^"]+)"`).FindAllString(string(raw), -1), "zzcanary")
	if len(secrets) < 5 {
		t.Fatal("too few markers", len(secrets))
	}
	for i := range secrets {
		if m := regexp.MustCompile(`: "([^"]+)"$`).FindStringSubmatch(secrets[i]); m != nil {
			secrets[i] = m[1]
		}
	}
	clean := func(where, text string) {
		t.Helper()
		for _, one := range secrets {
			if strings.Contains(text, one) {
				t.Errorf("%s has sign-in state", where)
			}
		}
	}
	t.Chdir(root)
	for _, args := range [][]string{{"config", "show"}, {"config", "show", "--origin-only"}, {"config", "--dump"}, {"config", "validate"}, {"env"}, {"status"}, {"status", "--line"}, {"doctor"}, {"tunnel", "status"}, {"map"}, {"map", "--refresh"}, {"agents"}, {"events"}, {"summary"}, {"cost"}, {"scoreboard"}, {"queue"}, {"state"}, {"run", "--list"}, {"--help"}} {
		var out, diag bytes.Buffer
		run(t.Context(), args, &out, &diag)
		clean(strings.Join(args, " "), out.String()+diag.String())
	}
	filepath.WalkDir(filepath.Dir(root), func(path string, e os.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			raw, _ := os.ReadFile(path)
			clean(path, string(raw))
		}
		return nil
	})
	filepath.WalkDir(os.Getenv("TALOS_HOME"), func(path string, e os.DirEntry, err error) error {
		if err == nil && e.IsDir() && path == store.Dir() {
			return filepath.SkipDir
		}
		if err == nil && e.Type().IsRegular() {
			raw, _ := os.ReadFile(path)
			clean(path, string(raw))
		}
		return nil
	})
}
