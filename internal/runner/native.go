package runner

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// Availability checks the same account and model pins as Run, without reading a
// prompt, asking a gateway or taking a slot for the lifetime of a dispatch.
func (r *Runner) Availability(req Request, common string) (*ProviderWait, error) {
	dir, err := filepath.Abs(req.Dir)
	if err != nil {
		return nil, err
	}
	primary, err := r.Config.Primary(req.Role, req.Restamp)
	if err != nil {
		return nil, err
	}
	s := stage{r: r, req: req, primary: primary, dir: dir, env: req.Env}
	if s.env == nil {
		s.env = os.Environ()
	}
	s.chain, _ = r.Config.Fallbacks(req.Role, primary)
	if req.Parallel != nil {
		if why := s.parallelRefusal(); why != "" {
			return nil, refusal(ExitIneligible, "parallel-ineligible", "detail=%s", why)
		}
	}
	if common != "" {
		s.marks.Path = filepath.Join(filepath.Dir(common), ".talos", "providers.json")
	}
	_, wait, err := r.Providers.Availability(s.marks, s.candidates())
	return wait, err
}

// PinGuard starts protecting the request before a driver-owned QA command or
// hook runs. Run retains this same baseline through the final attempt. All
// paths must be absolute when the caller pins them before Run.
func (req *Request) PinGuard() {
	req.baseline = make([]string, len(req.GuardFiles))
	for i, file := range req.GuardFiles {
		req.baseline[i] = fileSum(file)
	}
}

// ChangedFile reports the first change that is not a proven checkout.
func (req *Request) ChangedFile() string {
	for i, file := range req.GuardFiles {
		if i >= len(req.baseline) || fileSum(file) != req.baseline[i] &&
			(req.GuardAllows == nil || !req.GuardAllows(file)) {
			return file
		}
	}
	return ""
}

// Native stages have an asset directory, not an install of pipeline scripts.
// Keep the normal role and user permissions, replacing only the generated
// install rules. Never broaden an explicit --allowedTools or a parallel judge.
func (s *stage) nativePermissions(argv []string, c Connection) []string {
	if s.req.Parallel != nil || hasFlag(c.Args, "--allowedTools", "--allowed-tools", "--dangerously-skip-permissions", "--allow-dangerously-skip-permissions") {
		return argv
	}
	start := slices.Index(argv, "--allowedTools")
	if start == -1 {
		return argv
	}
	if s.r.Install != "" {
		scripts := filepath.Join(s.r.Install, "scripts")
		templates := filepath.Join(s.r.Install, "templates")
		for i := 1; i < start; i++ {
			if argv[i-1] == "--add-dir" && argv[i] == scripts {
				argv[i] = templates
			}
		}
		for i := start + 1; i < len(argv); i++ {
			if argv[i] == "Edit(/"+scripts+"/**)" || argv[i] == "Write(/"+scripts+"/**)" {
				argv[i] = strings.Replace(argv[i], scripts, templates, 1)
			}
		}
	}
	program := s.req.NativeProgram
	if !safePath.MatchString(program) || s.req.Role == "scorer" || s.req.Role == "retro" {
		return argv
	}
	verbs := []string{"config get", "vcs", "criteria"}
	if s.req.Role == "developer" || s.req.Role == "docs" {
		verbs = append(verbs, "worktree")
	}
	if s.req.Role == "developer" || s.req.Role == "qa" || s.req.Role == "validator" {
		verbs = append(verbs, "verify")
	}
	rules := make([]string, len(verbs))
	for i, verb := range verbs {
		rules[i] = "Bash(" + program + " " + verb + ":*)"
	}
	return slices.Insert(argv, start+1, rules...)
}

// The journal is writable by a child. An absent, replaced, oversized or
// malformed journal is not proof of no writes. Never follow a link or publish
// arbitrary child output as a verb in a failure diagnostic.
func journalVerbs(path string, original os.FileInfo) ([]string, error) {
	const limit = 64 << 10
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(info, original) || !info.Mode().IsRegular() || info.Size() > limit || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, errors.New("invalid write journal")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(raw) > limit {
		return nil, errors.New("unreadable write journal")
	}
	verbs := lines(string(raw))
	for _, verb := range verbs {
		if len(verb) > 80 || !roleName.MatchString(verb) {
			return nil, errors.New("invalid write verb")
		}
	}
	return verbs, nil
}
