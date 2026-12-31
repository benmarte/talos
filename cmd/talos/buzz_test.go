package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func buzzFixture(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TALOS_HOME", home)
	for _, path := range []string{"maps", "checkout/.git"} {
		if err := os.MkdirAll(filepath.Join(home, path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(map[string]any{"a/b": map[string]string{"root": filepath.Join(home, "checkout"), "file": "project.html"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "maps", "index.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestBuzzRejectsUntrustedArgumentsAndBindings(t *testing.T) {
	home := buzzFixture(t)
	refuse := func(reason string, args ...string) {
		t.Helper()
		var out, diag bytes.Buffer
		if rc := runBuzz(t.Context(), args, &out, &diag); rc != 2 || out.String() != "talos-buzz error="+reason+"\n" || diag.Len() != 0 {
			t.Fatalf("%q: status %d, stdout %q, stderr %q", args, rc, out.String(), diag.String())
		}
	}
	refuse("usage", "run", "a/b")
	refuse("usage", "open-url", "a/b")
	refuse("usage", "refresh", "a/b", "--help")
	refuse("bad-slug", "forget", "a/../b")
	refuse("unknown-slug", "redraw", "a/missing")
	for _, page := range []string{"", "//external.invalid", "/?t=x", "/global#x", "/map/project.html/..", "/map/other.html", "/project/a%2f..", "/project/a%252fb", "/project/a/b%3ft=x"} {
		refuse("bad-page", "open", "a/b", page)
	}
	for _, link := range []string{"file:///etc/passwd", "https://", "https://name@host.invalid", "https://a.invalid\\@b.invalid/", "http://host.invalid/\u2003", "http://host.invalid/\n", "http://host.invalid/" + strings.Repeat("x", 2048)} {
		refuse("bad-url", "open-url", "a/b", link)
	}
	page := filepath.Join(home, "maps", "project.html")
	if err := os.Symlink(filepath.Join(home, "maps", "index.json"), page); err != nil {
		t.Fatal(err)
	}
	refuse("url-not-on-map", "open-url", "a/b", "https://off.invalid/")
	if err := os.Chmod(filepath.Join(home, "checkout"), 0777); err != nil {
		t.Fatal(err)
	}
	refuse("root-invalid", "refresh", "a/b")
	if err := os.Chmod(filepath.Join(home, "maps", "index.json"), 0666); err != nil {
		t.Fatal(err)
	}
	refuse("registry-unreadable", "refresh", "a/b")
	if _, err := os.Lstat(filepath.Join(home, "maps", ".refresh")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refusal touched refresh state: %v", err)
	}
}

func TestBuzzLinksRequireAnExactDrawnTarget(t *testing.T) {
	const link = "https://example.invalid/issue?a=1&b=2"
	page := []byte(`<!doctype html><html><head><style>a{color:red}</style></head><body><a title="x > y" HREF='https://example.invalid/issue?a=1&amp;b=2'>issue</a></body></html>`)
	if !buzzURL(link) || !buzzHref(page, link) || buzzHref(page, "https://example.invalid/issue") {
		t.Fatal("wrong entity or prefix handling")
	}
	for _, fragment := range []string{`<!-- <a href="%s"> -->`, `<script>"<a href='%s'>"</script>`, `<div data-href="%s">`, `<div title='text href="%s"'>`, `<a href="#" href="%s">`, `<textarea><a href="%s"></textarea>`} {
		if buzzHref([]byte(fmt.Sprintf(fragment, link)), link) {
			t.Errorf("accepted %s", fragment)
		}
	}
	if !buzzNeed([]byte(`{"needs":[null,{"url":"`+link+`"}]}`), link) || buzzNeed([]byte(`{"Needs":[{"url":"`+link+`"}],"needs":[{"URL":"`+link+`"}]}`), link) {
		t.Fatal("needs lookup did not use exact fields")
	}
}

func TestBuzzRefreshOwnershipAndWarnings(t *testing.T) {
	home := buzzFixture(t)
	const file = "project.html"
	first, _, reason := buzzAcquire(t.Context(), home, file)
	if first == nil {
		t.Fatal(reason)
	}
	if other, busy, why := buzzAcquire(t.Context(), home, file); other != nil || busy != first.started || why != "" {
		t.Fatalf("claim not busy: %q %q", busy, why)
	}
	lock := first.base + ".lock"
	if err := os.WriteFile(lock, []byte(fmt.Sprintf("%d %s\n", os.Getpid(), time.Now().UTC().Add(-11*time.Minute).Format(time.RFC3339))), 0600); err != nil {
		t.Fatal(err)
	}
	second, _, reason := buzzAcquire(t.Context(), home, file)
	if second == nil {
		t.Fatal(reason)
	}
	first.finish(buzzResult{Reason: "failed"})
	if _, err := os.Stat(lock); err != nil {
		t.Fatal("stale completion removed successor lock")
	}
	if _, err := os.Stat(first.base + ".json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale completion published a record")
	}
	second.finish(buzzClassify("refresh", 0, "map=/maps/project.html\n", "warn reason=merged-unavailable\n"))
	data, err := os.ReadFile(second.base + ".json")
	var result buzzResult
	if err != nil || json.Unmarshal(data, &result) != nil || !result.OK || result.Reason != "ok" || result.Detail != "warn=merged-unavailable" || result.Started != second.started || result.Finished == "" {
		t.Fatalf("refresh result %s: %v", data, err)
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("completed refresh retained lock")
	}
	if err := os.Symlink(second.base+".json", lock); err != nil {
		t.Fatal(err)
	}
	if claim, _, reason := buzzAcquire(t.Context(), home, file); claim != nil || reason != "lock-unavailable" {
		t.Fatal("accepted linked claim")
	}
}

func TestBuzzFailureProtocol(t *testing.T) {
	for _, tc := range []struct{ out, diag, reason string }{
		{"stop reason=state-unavailable\n", "HTTP 403", "auth"},
		{"stop reason=state-unavailable detail=read\n", "no such host", "state-unavailable"},
		{"private output", "connection timed out", "network"},
		{"secret stdout", "first\n\x1b" + strings.Repeat("界", 250) + "\n\n", "failed"},
	} {
		r := buzzClassify("refresh", 1, tc.out, tc.diag)
		if r.OK || r.Reason != tc.reason || len([]rune(r.Detail)) > 200 || strings.ContainsAny(r.Detail, "\r\n\x1b") || strings.Contains(r.Detail, "secret") {
			t.Errorf("bad failure: %+v", r)
		}
	}
	if r := buzzClassify("redraw", 0, "private output\n", ""); r.OK || r.Detail != "no map path" {
		t.Fatalf("missing map: %+v", r)
	}
}
