package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestConfigWarningsByCommand(t *testing.T) {
	configDir(t)
	policy := `{"vcs":{"provider":"file"},"mystery":{"token":"PRIVATE_VALUE"},"agents":{"effort":"PRIVATE VALUE"},"merge":{"auto":false}}`
	if err := os.WriteFile("talos.pipeline.json", []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	const (
		unknown = "pipeline-config: [warn] unknown config key 'mystery.token'"
		effort  = "pipeline-config: agents.effort must be one of low, medium, high, max -- got: <withheld> -- using default"
	)
	for _, tc := range []struct {
		args            string
		unknown, effort int
	}{
		{"config merge.auto", 1, 0},
		{"config get agents.effort", 1, 1},
		{"config --show merge.", 0, 0},
		{"config --has merge.auto", 0, 0},
		{"config validate", 1, 1},
		{"vcs capabilities", 1, 1},
		{"events path", 1, 1},
		{"criteria spec-usable 1", 0, 0},
	} {
		var out, diag bytes.Buffer
		run(t.Context(), strings.Fields(tc.args), &out, &diag)
		if got := strings.Count(diag.String(), unknown); got != tc.unknown {
			t.Errorf("%s: unknown key told %d times, want %d\n%s", tc.args, got, tc.unknown, &diag)
		}
		if got := strings.Count(diag.String(), effort); got != tc.effort {
			t.Errorf("%s: effort told %d times, want %d\n%s", tc.args, got, tc.effort, &diag)
		}
		if strings.Contains(out.String()+diag.String(), "PRIVATE") {
			t.Errorf("%s shows a value", tc.args)
		}
	}
}

func TestUnreadableConfigIsNotDefaults(t *testing.T) {
	configDir(t)
	if err := os.WriteFile("talos.pipeline.json", []byte(`{ "vcs": `), 0o600); err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]string{
		"state":                   "config: unreadable configuration: project\n",
		"config --has merge.auto": "pipeline-config: --has: a config file could not be parsed; cannot tell whether the key is set\n",
	} {
		var out, diag bytes.Buffer
		if code := run(t.Context(), strings.Fields(args), &out, &diag); code == 0 || diag.String() != want {
			t.Errorf("%s: exit %d, %q", args, code, &diag)
		}
	}
}
