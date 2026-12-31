package provider

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDesignAssetBoundaryAndHTTP(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"github-api"}}`, "PATH=")
	top := c.opts.Dir
	if err := os.Mkdir(filepath.Join(top, "web"), 0700); err != nil {
		t.Fatal(err)
	}
	asset := []byte{0, 1, 255, '\n'}
	if err := os.WriteFile(filepath.Join(top, "web/font.WOFF2"), asset, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("web", filepath.Join(top, "link")); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"link/font.WOFF2", "web/../web/font.WOFF2", "web//font.WOFF2", "web/app.js", ".git/hook.css", "web/.talos/mock.png"} {
		if _, err := c.Do(t.Context(), "design-copy", []string{"7", input}, nil); ExitCode(err) != 1 {
			t.Fatalf("copy %q: %v", input, err)
		}
	}
	for _, input := range []string{"../up.html", `sub\file`, "sub/page", "bad..html", "---."} {
		if _, err := c.Do(t.Context(), "design-write", []string{"7", input}, asset); ExitCode(err) != 1 {
			t.Fatalf("write %q: %v", input, err)
		}
	}
	if _, err := os.Stat(filepath.Join(top, designDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused inputs created design directory: %v", err)
	}
	out, err := c.Do(t.Context(), "design-copy", []string{"7", "./web/font.WOFF2"}, nil)
	if err != nil || string(out) != ".talos/design/web/font.WOFF2\n" {
		t.Fatalf("copy: %q %v", out, err)
	}
	out, err = c.Do(t.Context(), "design-write", []string{"7", "-.my mock.html"}, []byte("<p>hi</p>"))
	if err != nil || string(out) != ".talos/design/my-mock.html\n" {
		t.Fatalf("write: %q %v", out, err)
	}
	dir := filepath.Join(top, designDir)
	if err := os.Symlink(top, filepath.Join(dir, "outside")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("my-mock.html", filepath.Join(dir, "alias.html")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(top, "talos.pipeline.json"), filepath.Join(dir, "linked.html")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alias.html", "linked.html"} {
		if _, err := c.Do(t.Context(), "design-write", []string{"7", name}, asset); ExitCode(err) != 1 {
			t.Fatalf("wrote through %s: %v", name, err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	handler := designHandler(root)
	for _, req := range []struct {
		method, url string
		status      int
		body        string
	}{
		{"GET", "/my-mock.html", 200, "<p>hi</p>"},
		{"GET", "/web/font.WOFF2", 200, string(asset)},
		{"HEAD", "/web/font.WOFF2", 200, ""},
		{"GET", "/outside/talos.pipeline.json", 404, ""},
		{"GET", "/%2e%2e/web/font.WOFF2", 404, ""},
		{"GET", "/alias.html", 404, ""},
		{"GET", "/linked.html", 404, ""},
		{"POST", "/my-mock.html", 405, ""},
	} {
		r := httptest.NewRecorder()
		handler.ServeHTTP(r, httptest.NewRequest(req.method, req.url, nil))
		if r.Code != req.status || r.Code == http.StatusOK && r.Body.String() != req.body {
			t.Errorf("%s %s: %d %q", req.method, req.url, r.Code, r.Body.String())
		}
	}
}

func TestDesignPreviewNoEffects(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"file"}}`, "PATH=")
	if err := os.WriteFile(filepath.Join(c.opts.Dir, "app.css"), []byte("body{}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"design-write", "7", "mock.html"}, {"design-copy", "7", "app.css"}, {"design-kit"},
		{"design-serve", "1024"}, {"draft-append", "spec", "--body-file", "-"},
	} {
		out, err := c.Do(t.Context(), args[0], append(args[1:], "--dry-run"), []byte{})
		if err != nil || !bytes.HasPrefix(out, []byte("[dry-run] ")) {
			t.Fatalf("preview %v: %q %v", args, out, err)
		}
	}
	for _, args := range [][]string{{"1023"}, {"65536"}, {"+1024"}, {"010024"}, {"1234", "--bind", "0.0.0.0"}, {"1234", "--directory", "/"}} {
		if _, err := c.Do(t.Context(), "design-serve", append(args, "--dry-run"), nil); ExitCode(err) != 1 {
			t.Fatalf("invalid port or extra words accepted: %v %v", args, err)
		}
	}
	if _, err := os.Stat(filepath.Join(c.opts.Dir, ".talos")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preview wrote state: %v", err)
	}
}

func TestDesignKitUsesBundledPageAndCachedScript(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"file"}}`, "PATH=")
	dir := filepath.Join(c.opts.Dir, designDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, mermaidFile), []byte("cached"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := c.Do(t.Context(), "design-kit", nil, nil)
	if err != nil || string(out) != ".talos/design\n" {
		t.Fatalf("cached kit: %q %v", out, err)
	}
	page, err := os.ReadFile(filepath.Join(dir, "render.html"))
	if err != nil || !bytes.Contains(page, []byte(`src="mermaid.min.js"`)) || !bytes.Contains(page, []byte("startOnLoad: false")) {
		t.Fatalf("missing local Mermaid renderer: %v", err)
	}
}

func TestDraftRawAppendAndSafety(t *testing.T) {
	c := client(t, `{"vcs":{"provider":"file"}}`, "PATH=")
	args := []string{"spec-1", "--body-file", "-"}
	if _, err := c.Do(t.Context(), "draft-append", args[:2], nil); ExitCode(err) != 2 {
		t.Fatalf("usage: %v", err)
	}
	if _, err := c.Do(t.Context(), "draft-append", args, nil); ExitCode(err) != 1 {
		t.Fatalf("closed input: %v", err)
	}
	for _, part := range []struct{ input, total string }{{"", "0"}, {"é\n", "3"}, {"\x00x", "5"}} {
		out, err := c.Do(t.Context(), "draft-append", args, []byte(part.input))
		if err != nil || string(out) != "path=.talos/drafts/spec-1.md bytes="+part.total+"\n" {
			t.Fatalf("append: %q %v", out, err)
		}
	}
	dir := filepath.Join(c.opts.Dir, ".talos/drafts")
	if err := os.Symlink("spec-1.md", filepath.Join(dir, "alias.md")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alias", "UPPER", "foo_bar", "x.md", "../escape"} {
		args[0] = name
		if _, err := c.Do(t.Context(), "draft-append", args, []byte("extra")); ExitCode(err) != 1 || !strings.Contains(err.Error(), "nothing written") {
			t.Fatalf("draft name %q: %v", name, err)
		}
	}
	got, err := os.ReadFile(filepath.Join(dir, "spec-1.md"))
	if err != nil || string(got) != "é\n\x00x" {
		t.Fatalf("unexpected draft: %q %v", got, err)
	}
}
