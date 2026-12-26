package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommitMessageRespectsVetoAndDeduplicatesTrailer(t *testing.T) {
	dir := configDir(t)
	old := filepath.Join(dir, "commit-msg")
	msg := filepath.Join(dir, "message")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("TALOS_COMMIT_HOOK", old)
	const trailer = "Co-authored-by: Example <42+Example@users.noreply.github.com>"
	t.Setenv("TALOS_COAUTHOR", trailer)
	if err := os.WriteFile(msg, []byte("subject\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("#!/bin/sh\nexit 17\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if code := commitMessage([]string{msg}); code != 17 {
		t.Fatalf("hook veto lost: %d", code)
	}
	if raw, err := os.ReadFile(msg); err != nil || string(raw) != "subject\n" {
		t.Fatal("modified rejected message")
	}
	if err := os.WriteFile(old, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if code := commitMessage([]string{msg}); code != 0 {
			t.Fatal("failed trailer", code)
		}
	}
	if raw, err := os.ReadFile(msg); err != nil || strings.Count(string(raw), trailer) != 1 {
		t.Fatalf("wrong trailer: %s", raw)
	}
}
