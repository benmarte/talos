package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func credentialSandbox(t *testing.T, text string) {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	for _, name := range []string{"GH_HOST", "TALOS_ROLE", "TALOS_RUN_PID", "TALOS_DISPATCH_ID", "TALOS_RESULT_READONLY", "TALOS_GITHUB_APP_FLOW", "GH_TOKEN", "GITHUB_TOKEN", "PIPELINE_REPO"} {
		t.Setenv(name, "")
	}
	t.Setenv("HOME", dir)
	t.Setenv("TALOS_HOME", filepath.Join(dir, "home"))
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("PIPELINE_CONFIG", filepath.Join(dir, "talos.pipeline.json"))
	if err := os.WriteFile("talos.pipeline.json", []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestGitCredentialOnlyAnswersItsProvider(t *testing.T) {
	credentialSandbox(t, `{"vcs":{"provider":"gitlab","token_command":"touch called; echo fixture-value"}}`)
	const input = "protocol=https\nhost=gitlab.com\n\n"
	for _, tc := range []struct{ op, data string }{
		{"store", input}, {"erase", input}, {"capability", input}, {"get", "protocol=http\nhost=gitlab.com\n\n"},
		{"get", "protocol=https\nhost=gitlab.com.example\n\n"}, {"get", "host=elsewhere\n" + input},
		{"get", "protocol=https\nurl=https://elsewhere\nhost=gitlab.com\n\n"},
	} {
		var out, diag bytes.Buffer
		code := runCredentials(t.Context(), []string{"git-credential", tc.op}, strings.NewReader(tc.data), &out, &diag)
		if code != 0 || out.Len() != 0 || diag.Len() != 0 {
			t.Fatalf("unexpected helper answer for %s", tc.op)
		}
	}
	if _, err := os.Stat("called"); !os.IsNotExist(err) {
		t.Fatal("credential command ran for unrelated request")
	}
	var out, diag bytes.Buffer
	code := runCredentials(t.Context(), []string{"git-credential", "get"}, strings.NewReader(input), &out, &diag)
	if code != 0 || out.String() != "username=x-access-token\npassword=fixture-value\n" || diag.Len() != 0 {
		t.Fatalf("Git did not receive its scoped credential: %d %s", code, diag.String())
	}
}

func TestGitCredentialFailureRedacted(t *testing.T) {
	credentialSandbox(t, `{"vcs":{"token_command":"echo private; echo private >&2; exit 9"}}`)
	t.Setenv("GH_TOKEN", "operator")
	var out, diag bytes.Buffer
	code := runCredentials(t.Context(), []string{"git-credential", "get"}, strings.NewReader("protocol=https\nhost=github.com\n\n"), &out, &diag)
	if code != 1 || out.Len() != 0 || diag.String() != "talos: git-credential: reason=token-command-failed\n" {
		t.Fatal("failed command leaked output or fell back to an operator login")
	}
}

func TestGitHubAppOperatorBoundaries(t *testing.T) {
	credentialSandbox(t, `{"vcs":{"provider":"gitlab"}}`)
	for _, verb := range []string{"create", "protect", "doctor", "token"} {
		var out, diag bytes.Buffer
		code := runCredentials(t.Context(), []string{"github-app", verb}, strings.NewReader("yes\n"), &out, &diag)
		if code != 2 || out.Len() != 0 || !strings.Contains(diag.String(), "gitlab") {
			t.Fatal("non-GitHub provider was not refused")
		}
	}
	if err := os.WriteFile("talos.pipeline.json", []byte(`{"vcs":{"repo":"acme/widget"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"token"}, {"token", "--repo", "../widget"}, {"protect", "--all", "--repo", "acme/widget"}, {"create", "--name", "--yes"}, {"doctor", "--yes"}} {
		var out, diag bytes.Buffer
		code := runCredentials(t.Context(), append([]string{"github-app"}, args...), strings.NewReader("yes\n"), &out, &diag)
		if code != 2 || out.Len() != 0 {
			t.Fatalf("unsafe invocation accepted: %v", args)
		}
	}
	t.Setenv("TALOS_DISPATCH_ID", "stage")
	var out, diag bytes.Buffer
	if code := runCredentials(t.Context(), []string{"github-app", "protect", "--yes"}, strings.NewReader(""), &out, &diag); code != 2 || out.Len() != 0 {
		t.Fatal("a stage could act as operator")
	}
}
