package config

import (
	"strings"
	"testing"
)

// test-work-video-827.sh AC1: the four verify.walk.* keys have their defaults,
// read the repo file, refuse a max_mb out of range with a warning that names
// the key, and are dropped from the user-level file.
func TestRetiredQ_WalkKeysDefaultsRangeAndRepoOnly(t *testing.T) {
	c := newSandbox(t).load()
	want(t, c, "verify.walk.specs", []any{}, "default")
	want(t, c, "verify.walk.max_mb", int64(50), "default")
	want(t, c, "verify.walk.require_video", false, "default")
	want(t, c, "verify.walk.ui_paths", []any{}, "default")

	s := newSandbox(t)
	s.project(`{"verify":{"walk":{"specs":["a/**/*.spec.ts","b/*.spec.ts"],"max_mb":7,"require_video":true,"ui_paths":["web/**"]}}}`)
	c = s.load()
	want(t, c, "verify.walk.specs", []any{"a/**/*.spec.ts", "b/*.spec.ts"}, "repo")
	want(t, c, "verify.walk.max_mb", int64(7), "repo")
	want(t, c, "verify.walk.require_video", true, "repo")
	want(t, c, "verify.walk.ui_paths", []any{"web/**"}, "repo")

	for _, bad := range []string{"0", "10241", `"abc"`} {
		s := newSandbox(t)
		s.project(`{"verify":{"walk":{"max_mb":` + bad + `}}}`)
		c := s.load()
		if got, _ := c.Get("verify.walk.max_mb"); got != int64(50) {
			t.Errorf("max_mb %s reads %#v, want the default 50", bad, got)
		}
		wantWarnings(t, c, 1, "verify.walk.max_mb must be")
	}

	s = newSandbox(t)
	s.user(`{"verify":{"walk":{"specs":["x/*.spec.ts"],"max_mb":9,"require_video":true,"ui_paths":["web/**"]}}}`)
	c = s.load()
	want(t, c, "verify.walk.specs", []any{}, "default")
	want(t, c, "verify.walk.max_mb", int64(50), "default")
	want(t, c, "verify.walk.require_video", false, "default")
	if got := warningsOf(c); !strings.Contains(got, "verify.walk.specs") {
		t.Errorf("the user-level drop names no key:\n%s", got)
	}
}
