// Package buildinfo names the build a talos binary came from.
package buildinfo

import (
	"regexp"
	"runtime/debug"
)

// Stamped at link time with -ldflags -X by install.sh (revision, modified) and
// scripts/release-macos.sh (release, revision, modified), which build with
// -buildvcs=false so the build never depends on a VCS tool. Values that do not
// have the expected form are ignored, never printed.
var (
	release  string // vMAJOR.MINOR.PATCH[-pre] of a signed release build
	revision string // the full commit hash the binary was built from
	modified string // "true" when that checkout had uncommitted changes, else "false"
)

var (
	releaseForm  = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`)
	revisionForm = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// Version is what `talos version` prints. A release build names its release
// and commit; any other build says it is a development build and names its
// commit (with +dirty for uncommitted changes), so it is never mistaken for a
// release or for another build. No release number is compiled in by default.
func Version() string {
	var settings []debug.BuildSetting
	if info, ok := debug.ReadBuildInfo(); ok {
		settings = info.Settings
	}
	return describe(release, revision, modified, settings)
}

// Release is the release this binary was built as, or "" when it cannot be
// compared with one: only a stamped vMAJOR.MINOR.PATCH[-pre] build of a clean
// tree has an identity. A development, dirty, malformed or unknown build has
// none, so nothing ever calls it outdated on a guess.
func Release() string { return identity(release, revision, modified) }

func identity(rel, rev, mod string) string {
	if releaseForm.MatchString(rel) && revisionForm.MatchString(rev) && mod == "false" {
		return rel
	}
	return ""
}

func describe(rel, rev, mod string, settings []debug.BuildSetting) string {
	at := ""
	if !revisionForm.MatchString(rev) {
		// No stamp: what Go recorded itself, for a plain `go build` in a checkout.
		rev, mod = "", ""
		for _, s := range settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.time":
				at = s.Value
			case "vcs.modified":
				mod = s.Value
			}
		}
		if !revisionForm.MatchString(rev) {
			rev = ""
		}
	}
	id := ""
	if rev != "" {
		id = rev[:12]
		if mod == "true" {
			id += "+dirty"
		}
	}
	if releaseForm.MatchString(rel) {
		if id == "" {
			return "Talos " + rel
		}
		return "Talos " + rel + " (" + id + ")"
	}
	switch {
	case id == "":
		return "Talos Go development build (revision unknown)"
	case at != "":
		return "Talos Go development build " + id + " (committed " + at + ")"
	}
	return "Talos Go development build " + id
}
