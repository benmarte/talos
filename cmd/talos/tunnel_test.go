package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tunnelHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TALOS_HOME", home)
	t.Setenv("PATH", home)
	for _, k := range []string{"TALOS_RESULT_READONLY", "TALOS_ROLE", "TALOS_RUN_PID", "TALOS_RUN_POLICY", "TALOS_RUN_SEAL", "TALOS_RUN_PROJECT", "TALOS_RUN_BASE_BLOB", "TALOS_RUN_DRAFT", "TALOS_DISPATCH_ID", "TALOS_RESULT_CONTEXT"} {
		t.Setenv(k, "")
	}
	return home
}

func TestTunnelOperatorCLI(t *testing.T) {
	home := tunnelHome(t)
	t.Setenv("TALOS_HOME", filepath.Join(home, "global"))
	check := func(code int, output string, args ...string) {
		t.Helper()
		var buf bytes.Buffer
		if got := runTunnel(t.Context(), args, &buf, &buf); got != code || !strings.Contains(buf.String(), output) {
			t.Fatalf("%q: status=%d, output=%q", args, got, buf.String())
		}
	}
	check(0, "doctor: tunnel skipped (dashboard.remote is not set)\ndoctor: ok\n", "doctor")
	check(3, "", "tunnel", "configured")
	check(1, "dashboard.remote is not set", "tunnel", "verify")
	check(2, "stop reason=usage\n", "doctor", "verify")
	check(2, "usage:", "tunnel", "remove", "extra")
	check(1, "brew install cloudflared", "tunnel", "setup", "dash.example.com", "--team", "acme", "--email", "me@example.com", "--aud", "tag")
	if files, err := os.ReadDir(home); err != nil || len(files) != 0 {
		t.Fatalf("unexpected changes: %v, %v", files, err)
	}
	t.Setenv("TALOS_ROLE", "developer")
	check(1, "operator context required", "tunnel", "remove")
	t.Setenv("TALOS_RESULT_READONLY", "1")
	check(1, "stop reason=result-readonly", "doctor")
}

func TestTunnelDoctorRefusesInvalidOrUnsafeSettings(t *testing.T) {
	home := tunnelHome(t)
	path := filepath.Join(home, "talos.pipeline.json")
	for _, tc := range []struct{ data, want string }{
		{`{"dashboard":{"port":"7411","remote":{"port":7411}}}`, "must differ"},
		{`{"dashboard":{"remote":{},"remote":null}}`, "dashboard must be a mapping"},
		{`{"dashboard":{"remote":{"port":7411,"team":"acme.evil"}}}`, "dashboard.remote.team"},
		{`{"dashboard":{"remote":{"port":7411,"team":"acme","aud":"tag","emails":["x@example.org"],"certs_url":"http://bad.example.com"}}}`, "dashboard.remote.certs_url"},
		{`{}`, "unsafe file"},
	} {
		if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
			t.Fatal(err)
		}
		if tc.want == "unsafe file" {
			if err := os.Chmod(path, 0666); err != nil {
				t.Fatal(err)
			}
		}
		var buf bytes.Buffer
		if got := runTunnel(t.Context(), []string{"doctor"}, &buf, &buf); got != 1 || !strings.Contains(buf.String(), tc.want) || !strings.HasSuffix(buf.String(), "doctor: FAIL\n") || strings.Contains(buf.String(), "verify ") {
			t.Fatalf("%s: status=%d, output=%q", tc.data, got, buf.String())
		}
	}
}
