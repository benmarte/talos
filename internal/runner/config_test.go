package runner

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/benmarte/talos/internal/config"
)

func connectionConfig(t *testing.T, global, project string, env ...string) *config.Config {
	t.Helper()
	repo, home := t.TempDir(), t.TempDir()
	for dir, body := range map[string]string{repo: project, home: global} {
		if body != "" {
			if err := os.WriteFile(filepath.Join(dir, "talos.pipeline.json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if strings.Contains(global, `"projects"`) { // the registry says which section is this checkout's
		if err := errors.Join(exec.Command("git", "init", "-q", "--template=", repo).Run(), os.Mkdir(filepath.Join(home, "maps"), 0o700),
			os.WriteFile(filepath.Join(home, "maps", "index.json"), []byte(`{"o/r":{"root":"`+repo+`"}}`), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	path := repo // no program is found there
	if strings.Contains(global, `"projects"`) {
		path = os.Getenv("PATH")
	}
	env = append(env, "HOME="+home, "TALOS_HOME="+home, "PATH="+path, "TALOS_HARNESS=codex", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	c, err := config.Load(t.Context(), repo, env)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestResolveConfigBorrowedRole(t *testing.T) {
	c := connectionConfig(t, `{"agents":{
		"runner":"custom", "runner_cmd":"base", "model":"base-model", "effort":"medium",
		"capture_usage":true, "stage_timeout_s":120, "claude_api_credits":true,
		"roles":{"reviewer":{"restamp_model":"quick", "effort":"high"}},
		"profiles":{
			"native":{"mode":"native", "fallback":["active"]},
			"active":{"runner_cmd":"active", "runner_args":["--active"], "context_window":32000,
				"capture_usage":false, "roles":{"reviewer":{"profile":"remote", "stage_timeout_s":0}}},
			"remote":{"runner_cmd":"remote", "claude_api_credits":false, "stage_timeout_s":600,
				"runner_args":["--settings", "a b\n--other", "$(literal)"],
				"model_from":"http://localhost/v1/models", "model_match":"^remote",
				"roles":{"reviewer":{"model":"remote-model", "effort":"max", "restamp_model":"wrong"}}}
		}
	}}`, `{"agents":{"profile":"remote", "roles":{"reviewer":{"restamp_effort":"low"}}}}`, "TALOS_PROFILE=native")
	cfg, err := ResolveConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Profile != "active" || cfg.Agents.CaptureUsage == nil || *cfg.Agents.CaptureUsage {
		t.Fatalf("wrong selected profile or usage policy: %q", cfg.Profile)
	}
	primary, err := cfg.Primary("reviewer", false)
	if err != nil {
		t.Fatal(err)
	}
	if primary.Account() != "profile:remote:custom" || primary.Command != "remote" || primary.Model != "remote-model" ||
		primary.Effort != "high" || primary.credits || primary.ContextWindow != 0 || primary.Timeout != 0 ||
		primary.modelFrom != "http://localhost/v1/models" || primary.modelMatch != "^remote" ||
		!slices.Equal(primary.Args, []string{"--settings", "a b\n--other", "$(literal)"}) {
		t.Fatalf("borrowed connection: %+v", primary)
	}
	stamp, err := cfg.Primary("reviewer", true)
	if err != nil || stamp.Model != "quick" || stamp.restampEffort != "low" || stamp.Account() != primary.Account() {
		t.Fatalf("role restamp: %+v, %v", stamp, err)
	}
	other, err := cfg.Primary("developer", false)
	if err != nil || other.Account() != "profile:active:custom" || other.Command != "active" || other.Timeout != 2*time.Minute ||
		other.ContextWindow != 32000 || !other.credits || !slices.Equal(other.Args, []string{"--active"}) {
		t.Fatalf("active connection: %+v, %v", other, err)
	}
}

func TestResolveConfigRestampAndFallbackOrder(t *testing.T) {
	c := connectionConfig(t, "", `{"agents":{
		"runner":"codex", "model":"global", "effort":"low", "stage_timeout_s":0,
		"runner_args":"--settings\nfile with spaces\n\n--verbose", "fallback":["gemini"],
		"roles":{"qa":{"model":"regular", "effort":"max", "restamp_effort":"invalid",
			"stage_timeout_s":30, "fallback":["custom", "pi", "codex", "claude"]}},
		"profiles":{"pi":{"runner":"custom", "runner_cmd":"alternative", "roles":{"qa":{"stage_timeout_s":"90"}}}}
	}}`)
	cfg, err := ResolveConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	stamp, err := cfg.Primary("qa", true)
	if err != nil || stamp.Model != "global" || stamp.restampEffort != "low" || stamp.Timeout != 0 ||
		!slices.Equal(stamp.Args, []string{"--settings", "file with spaces", "--verbose"}) {
		t.Fatalf("global restamp chain: %+v, %v", stamp, err)
	}
	chain, _ := cfg.Fallbacks("qa", stamp)
	if len(chain) != 3 || chain[0].Account() != "bare:custom" || len(chain[0].Args) != 0 ||
		chain[1].Account() != "profile:pi:custom" || chain[1].Command != "alternative" ||
		chain[1].Model != "regular" || chain[1].Timeout != 90*time.Second || chain[2].Account() != "bare:claude" {
		t.Fatalf("role fallback chain: %+v", chain)
	}
}

func TestResolveConfigUnusableRoleDoesNotSwitchAccounts(t *testing.T) {
	c := connectionConfig(t, "", `{"agents":{
		"runner":"custom", "runner_cmd":"primary", "roles":{"qa":{"profile":"other"}},
		"profiles":{"other":{"runner_cmd":""}}, "fallback":["other"]
	}}`)
	cfg, err := ResolveConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	var refused *Error
	_, err = cfg.Primary("qa", false)
	if !errors.As(err, &refused) || refused.Code != ExitIneligible || refused.Reason != "role-profile-unusable" {
		t.Fatalf("unusable borrowed account: %v", err)
	}
	primary, err := cfg.Primary("developer", false)
	if err != nil {
		t.Fatal(err)
	}
	chain, _ := cfg.Fallbacks("developer", primary)
	if len(chain) != 1 || chain[0].Skip != "runner-custom-has-no-runner_cmd" || chain[0].Command != "" {
		t.Fatalf("unusable fallback: %+v", chain)
	}
}

func TestResolveConfigRefusesInvalidArgumentWithoutEchoingIt(t *testing.T) {
	c := connectionConfig(t, "", `{"agents":{"runner_args":["--settings", "private\u0000value"]}}`)
	if _, err := ResolveConfig(c); err == nil || !strings.Contains(err.Error(), "runner_args") || strings.Contains(err.Error(), "private") {
		t.Fatalf("invalid argument diagnostic: %v", err)
	}
}
