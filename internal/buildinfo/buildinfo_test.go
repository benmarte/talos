package buildinfo

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

const rev = "525dfdf0a1b2c3d4e5f60718293a4b5c6d7e8f90"

func TestDescribe(t *testing.T) {
	vcs := []debug.BuildSetting{{Key: "vcs.revision", Value: rev}, {Key: "vcs.time", Value: "2026-12-28T10:00:00Z"}, {Key: "vcs.modified", Value: "true"}}
	for _, tc := range []struct {
		name, rel, rev, mod string
		settings            []debug.BuildSetting
		want                string
	}{
		{"nothing known", "", "", "", nil, "Talos Go development build (revision unknown)"},
		{"installer stamp, clean", "", rev, "false", nil, "Talos Go development build 525dfdf0a1b2"},
		{"installer stamp, dirty", "", rev, "true", nil, "Talos Go development build 525dfdf0a1b2+dirty"},
		{"installer stamp wins over Go's", "", rev, "false", vcs, "Talos Go development build 525dfdf0a1b2"},
		{"plain go build in a checkout", "", "", "", vcs, "Talos Go development build 525dfdf0a1b2+dirty (committed 2026-12-28T10:00:00Z)"},
		{"release", "v0.30.0", rev, "false", nil, "Talos v0.30.0 (525dfdf0a1b2)"},
		{"prerelease", "v0.30.0-rc.1", rev, "false", nil, "Talos v0.30.0-rc.1 (525dfdf0a1b2)"},
		{"release without a revision", "v0.30.0", "", "", nil, "Talos v0.30.0"},
		{"malformed release is ignored", "0.30; rm -rf", rev, "false", nil, "Talos Go development build 525dfdf0a1b2"},
		{"malformed revision is ignored", "", "HEAD", "false", nil, "Talos Go development build (revision unknown)"},
		{"short revision is ignored", "", rev[:12], "false", nil, "Talos Go development build (revision unknown)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := describe(tc.rel, tc.rev, tc.mod, tc.settings); got != tc.want {
				t.Errorf("describe = %q, want %q", got, tc.want)
			}
		})
	}
}

// The binary the release script and the installer link prints what they
// stamp: built here with the same flags (CGO off, -trimpath, -buildvcs=false).
func TestStampedBinaryOutput(t *testing.T) {
	if testing.Short() {
		t.Skip("builds cmd/talos")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no Go toolchain")
	}
	const pkg = "github.com/benmarte/talos/internal/buildinfo"
	for _, tc := range []struct{ name, ldflags, want string }{
		{"release", "-X " + pkg + ".release=v9.8.7 -X " + pkg + ".revision=" + rev + " -X " + pkg + ".modified=false", "Talos v9.8.7 (525dfdf0a1b2)\n"},
		{"installer", "-X " + pkg + ".revision=" + rev + " -X " + pkg + ".modified=true", "Talos Go development build 525dfdf0a1b2+dirty\n"},
		{"no stamp", "", "Talos Go development build (revision unknown)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "talos")
			build := exec.Command(gobin, "build", "-trimpath", "-buildvcs=false", "-ldflags", tc.ldflags, "-o", bin, "../../cmd/talos")
			build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOTOOLCHAIN=local", "GOFLAGS=")
			if out, err := build.CombinedOutput(); err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			out, err := exec.Command(bin, "version").Output()
			if err != nil || string(out) != tc.want {
				t.Fatalf("version = %q %v, want %q", out, err, tc.want)
			}
			info, err := exec.Command(gobin, "version", "-m", bin).Output()
			if err != nil || !strings.Contains(string(info), "CGO_ENABLED=0") {
				t.Fatalf("not a no-cgo build: %v\n%s", err, info)
			}
		})
	}
}

func TestReleaseIdentity(t *testing.T) {
	for _, tc := range []struct{ name, rel, rev, mod, want string }{
		{"AC5 clean stamped release", "v0.30.0", rev, "false", "v0.30.0"},
		{"AC5 clean stamped prerelease", "v0.31.0-rc.1", rev, "false", "v0.31.0-rc.1"},
		{"AC5 dirty tree has none", "v0.30.0", rev, "true", ""},
		{"AC5 unknown tree state has none", "v0.30.0", rev, "", ""},
		{"AC5 development build has none", "", rev, "false", ""},
		{"AC5 malformed release has none", "0.30.0", rev, "false", ""},
		{"AC5 injected release has none", "v0.30.0; rm -rf", rev, "false", ""},
		{"AC5 no revision has none", "v0.30.0", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := identity(tc.rel, tc.rev, tc.mod); got != tc.want {
				t.Errorf("identity = %q, want %q", got, tc.want)
			}
		})
	}
}
