package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// The harness selects the settings and state paths, never the command text or
// the working directory. The original statusLine object stays private to Talos.
type statusHook struct {
	Options
	slot, settings, backup, legacy string
}

func (o Options) statusHook(slot string) statusHook {
	h := statusHook{Options: o, slot: slot}
	suffix := "-" + slot
	switch slot {
	case "claude":
		h.settings = filepath.Join(o.ClaudeDir, "settings.json")
		suffix = ""
	case "antigravity":
		h.settings = filepath.Join(o.UserHome, ".gemini/antigravity-cli/settings.json")
	case "cursor":
		h.settings = filepath.Join(o.UserHome, ".cursor/cli-config.json")
	}
	h.backup = filepath.Join(o.Home, "statusline-previous"+suffix+".json")
	h.legacy = filepath.Join(o.Home, "statusline-chain"+suffix+".sh")
	return h
}

func statusNotice(w io.Writer, format string, args ...any) {
	fmt.Fprintln(w, strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return '?'
		}
		return r
	}, fmt.Sprintf(format, args...)))
}

// Statuslines is best effort: a malformed or unsafe harness file must not
// prevent another harness from being installed, or undo a successful install.
func (o Options) Statuslines(ctx context.Context) error {
	if o.NoStatusline && !o.Undo {
		fmt.Fprintln(o.Out, "Status line: skipped (--no-statusline); nothing was written.")
		return nil
	}
	if !o.Claude && len(o.Harness) == 0 {
		if o.Undo {
			fmt.Fprintln(o.Out, "nothing to undo")
		}
		return nil
	}
	if !filepath.IsAbs(o.Executable) || strings.ContainsFunc(o.Executable, unicode.IsControl) {
		return errors.New("status line requires an absolute, printable Talos executable")
	}
	for _, slot := range []string{"claude", "antigravity", "cursor", "pi"} {
		if !slices.Contains(o.Harness, slot) && !(slot == "claude" && o.Claude) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		if slot == "pi" {
			err = o.piStatus()
		} else {
			err = o.statusHook(slot).update()
		}
		if err != nil {
			statusNotice(o.Out, "notice: %s statusLine: %v", slot, err)
		}
	}
	if !o.Undo {
		for _, slot := range []string{"codex", "gemini", "opencode", "generic"} {
			if slices.Contains(o.Harness, slot) {
				cmd := shellQuote(o.Executable) + " status --line"
				statusNotice(o.Out, "%s has no command status hook; tmux: set -g status-right %s and set -g status-interval 5 (~/.tmux.conf is not edited); or run %s from your own prompt or footer", slot, shellQuote("#(cd #{q:pane_current_path} && "+cmd+")"), cmd)
			}
		}
	}
	return ctx.Err()
}

// A nil body means absent, not unreadable. Never follow a link or read a
// device/FIFO, and never promote someone else's file to a shell command.
func readStatusFile(path string) ([]byte, os.FileMode, error) {
	err := parentDir(path, false)
	var st os.FileInfo
	if err == nil {
		st, err = os.Lstat(path)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0600, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) || st.Size() > 8<<20 {
		return nil, 0, fmt.Errorf("unsafe or oversized file %s, left unchanged", path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	if current, err := f.Stat(); err != nil || !os.SameFile(st, current) {
		return nil, 0, os.ErrPermission
	}
	b, err := io.ReadAll(io.LimitReader(f, st.Size()+1))
	if err == nil && int64(len(b)) != st.Size() {
		err = fmt.Errorf("%s changed while reading", path)
	}
	return b, st.Mode().Perm(), err
}

type statusJSON = map[string]json.RawMessage

// Decoding straight to a map silently drops duplicate fields. Reject an
// ambiguous object rather than losing unrelated settings or approving a
// different command from the one the harness reads.
func parseStatusObject(raw []byte) (statusJSON, bool) {
	if !utf8.Valid(raw) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return nil, false
	}
	obj := statusJSON{}
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || obj[key] != nil {
			return nil, false
		}
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return nil, false
		}
		obj[key] = value
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return obj, true
}

func hookCommand(sl statusJSON) string {
	var cmd, kind string
	if raw, ok := sl["type"]; ok && (json.Unmarshal(raw, &kind) != nil || kind != "command") {
		return ""
	}
	if json.Unmarshal(sl["command"], &cmd) != nil || strings.ContainsRune(cmd, 0) {
		return ""
	}
	return cmd
}

// Both commands end with the path of the v0.29.0 wrapper, which neither of them
// opens. The v0.29.0 installer takes a command naming that path for its own
// chain: it leaves the settings and the saved status line as they are, and its
// --statusline-undo restores the user's. Without the path it saves the native
// command over the user's.
func (h statusHook) line() string   { return shellQuote(h.Executable) + " status --line" }
func (h statusHook) direct() string { return h.line() + " " + shellQuote(h.legacy) }
func (h statusHook) chainPrefix() string {
	return shellQuote(h.Executable) + " statusline chain " + h.slot + " "
}
func (h statusHook) chain(id string) string {
	return h.chainPrefix() + id + " " + shellQuote(h.legacy)
}

// chained returns the digest in a chain command, written with or without the
// wrapper's path.
func (h statusHook) chained(cmd string) (id string, ok bool) {
	id, ok = strings.CutPrefix(cmd, h.chainPrefix())
	id = strings.TrimSuffix(id, " "+shellQuote(h.legacy))
	return id, ok && statusDigest(id)
}

func statusDigest(id string) bool {
	return len(id) == 64 && strings.Trim(id, "0123456789abcdef") == ""
}

// Recognize the old installer output for migration only. Never invoke its
// scripts, or follow a wrapper name found elsewhere in the command.
var oldDirect = regexp.MustCompile("^bash (?:[^\\s;|&()<>\"'$`]+|\"[^\"$`]*\"|'(?:[^']|'\"'\"')*') --line$")

const legacyWrapper = "#!/usr/bin/env bash\n# Talos status line chain (#585)"

var chainName = regexp.MustCompile(`statusline-chain(?:-[a-z0-9-]+)?\.sh|statusline\s+chain\b`)

func (h statusHook) classify(cmd string) string {
	switch {
	case cmd == "":
		return "none"
	case cmd == h.direct(), cmd == h.line():
		return "direct"
	case strings.HasPrefix(cmd, h.chainPrefix()):
		if _, ok := h.chained(cmd); ok {
			return "chain"
		}
	case strings.Contains(cmd, filepath.Base(h.legacy)):
		// v0.29.0 quoted paths with shlex.quote. Also recognize the usual
		// hand-edited HOME/TALOS_HOME spellings, but not pipelines or -c.
		word := strings.TrimPrefix(strings.TrimPrefix(cmd, "bash "), "sh ")
		if word == "'"+strings.ReplaceAll(h.legacy, "'", `'"'"'`)+"'" {
			return "legacy"
		}
		if strings.HasPrefix(word, `"`) && strings.HasSuffix(word, `"`) && len(word) >= 2 {
			word = word[1 : len(word)-1]
		}
		for _, prefix := range []string{"$TALOS_HOME", "${TALOS_HOME}", "$HOME", "${HOME}", "~"} {
			if strings.HasPrefix(word, prefix+"/") {
				base := h.UserHome
				if strings.Contains(prefix, "TALOS_HOME") {
					base = h.Home
				}
				word = base + word[len(prefix):]
				break
			}
		}
		if word == h.legacy {
			return "legacy"
		}
	case oldDirect.MatchString(cmd):
		path := strings.Trim(strings.TrimSuffix(strings.TrimPrefix(cmd, "bash "), " --line"), `"'`)
		if filepath.Base(path) == "talos-status.sh" {
			return "direct"
		}
	}
	if chainName.MatchString(cmd) {
		return "reserved"
	}
	return "foreign"
}

func (h statusHook) original(raw []byte) string {
	if sl, ok := parseStatusObject(raw); ok {
		if cmd := hookCommand(sl); h.classify(cmd) == "foreign" {
			return cmd
		}
	}
	return ""
}

// ownCommand is a saved command that is Talos's own, never the user's: a
// v0.29.0 installer that ran over native saved it as the original.
func (h statusHook) ownCommand(raw []byte) (kind string) {
	if sl, ok := parseStatusObject(raw); ok {
		if kind = h.classify(hookCommand(sl)); kind == "direct" || kind == "chain" {
			return kind
		}
	}
	return ""
}

// removeWrapper deletes only the wrapper that a v0.29.0 installer generated.
func (h statusHook) removeWrapper() error {
	if raw, _, err := readStatusFile(h.legacy); err != nil || !bytes.HasPrefix(raw, []byte(legacyWrapper)) {
		return nil
	}
	return os.Remove(h.legacy)
}

// statusState is what update read and checked before writing anything.
type statusState struct {
	doc, sl   statusJSON
	mode      os.FileMode
	cmd, kind string
	backup    []byte
	original  string // user command the chain will run
	own       string // Talos command a legacy wrapper saved instead
}

// inspect checks the settings, wrapper and saved command before a write.
// Migration also uses this plan to decide what still depends on the scripts.
func (h statusHook) inspect(doc statusJSON, mode os.FileMode) (statusState, error) {
	var s statusState
	sl := statusJSON{}
	old := doc["statusLine"]
	if old != nil {
		sl, _ = parseStatusObject(old)
	}
	cmd := hookCommand(sl)
	if old != nil && cmd == "" {
		return s, fmt.Errorf("%s has a statusLine without a usable command, left unchanged", h.settings)
	}
	kind := h.classify(cmd)
	if kind == "reserved" {
		return s, errors.New("not the Talos wrapper for this installation; left unchanged")
	}
	if kind == "legacy" || kind == "foreign" && !h.Undo {
		wrapper, _, err := readStatusFile(h.legacy)
		if err != nil {
			return s, err
		}
		if wrapper != nil && !bytes.HasPrefix(wrapper, []byte(legacyWrapper)) {
			return s, fmt.Errorf("%s is not a Talos wrapper; left unchanged", h.legacy)
		}
	}
	s = statusState{doc: doc, sl: sl, mode: mode, cmd: cmd, kind: kind}
	if kind == "chain" || kind == "legacy" || kind == "foreign" && !h.Undo {
		backup, perm, err := readStatusFile(h.backup)
		if err != nil {
			return s, err
		}
		if backup != nil && perm&0077 != 0 {
			return s, fmt.Errorf("%s must be private", h.backup)
		}
		if id, _ := h.chained(cmd); kind == "chain" && backup != nil && id != digest(backup) {
			return s, fmt.Errorf("backup %s has changed; left unchanged", h.backup)
		}
		s.backup = backup
		if !h.Undo && kind != "foreign" {
			s.original = h.original(backup)
			if kind == "legacy" && s.original == "" {
				s.own = h.ownCommand(backup)
			}
			if s.original == "" && s.own == "" {
				return s, fmt.Errorf("backup %s is missing or not usable; left unchanged", h.backup)
			}
		}
	}
	return s, nil
}

func (h statusHook) update() error {
	raw, mode, err := readStatusFile(h.settings)
	if err != nil {
		return err
	}
	doc := statusJSON{}
	if raw != nil {
		var ok bool
		if doc, ok = parseStatusObject(raw); !ok {
			return fmt.Errorf("%s is not an unambiguous JSON object, left unchanged", h.settings)
		}
	}
	s, err := h.inspect(doc, mode)
	if err != nil {
		return err
	}
	return h.apply(s)
}

func (h statusHook) apply(s statusState) error {
	var err error
	kind := s.kind
	if h.Undo {
		if kind == "none" || kind == "foreign" {
			statusNotice(h.Out, "%s: nothing to undo", h.settings)
			return nil
		}
		err = h.restore(s.doc, s.mode, s.cmd, s.backup)
	} else {
		err = h.wire(s)
	}
	if err != nil {
		return err
	}
	if kind == "legacy" {
		if err := os.Remove(h.legacy); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else if h.Undo {
		return h.removeWrapper()
	}
	return nil
}

func (h statusHook) restore(doc statusJSON, mode os.FileMode, cmd string, backup []byte) error {
	if h.original(backup) != "" {
		doc["statusLine"] = backup
	} else {
		delete(doc, "statusLine")
	}
	if err := writeStatusSettings(h.settings, doc, mode); err != nil {
		return err
	}
	if doc["statusLine"] == nil {
		statusNotice(h.Out, "removed: the statusLine key (it ran: %s)", cmd)
	} else {
		statusNotice(h.Out, "restored: the original statusLine (it ran: %s)", cmd)
	}
	if backup != nil {
		return os.Remove(h.backup)
	}
	return nil
}

func (h statusHook) wire(s statusState) error {
	doc, sl, mode, cmd, kind, backup := s.doc, s.sl, s.mode, s.cmd, s.kind, s.backup
	old := doc["statusLine"]
	next, own := h.direct(), s.own
	switch kind {
	case "foreign":
		if backup != nil && !bytes.Equal(backup, old) {
			return fmt.Errorf("existing backup %s left unchanged; undo its chain first", h.backup)
		}
		next = h.chain(digest(old))
	case "chain", "legacy":
		if s.original != "" {
			next = h.chain(digest(backup))
		}
	}
	if cmd == next && (h.slot != "antigravity" || string(sl["stack_with_default"]) == "true") {
		statusNotice(h.Out, "skip (already wired): %s statusLine", h.settings)
		return nil
	}
	sl["command"], _ = json.Marshal(next)
	sl["type"] = json.RawMessage(`"command"`)
	if h.slot == "antigravity" {
		sl["stack_with_default"] = json.RawMessage("true")
	}
	value, err := json.Marshal(sl)
	if err != nil {
		return err
	}
	doc["statusLine"] = value
	if kind == "foreign" && backup == nil {
		if err := writeFile(h.backup, old, 0600, false); err != nil {
			return err
		}
		// No-overwrite publication can also mean an overlapping installer won.
		// Never point a hook at another installation's saved command.
		saved, perm, err := readStatusFile(h.backup)
		if err != nil {
			return err
		}
		if perm&0077 != 0 || !bytes.Equal(saved, old) {
			return fmt.Errorf("conflicting backup %s; settings not changed", h.backup)
		}
	}
	// On failure keep the original. A retry can safely reuse an identical
	// backup, and deleting it here could break a concurrent successful wire.
	if err := writeStatusSettings(h.settings, doc, mode); err != nil {
		return err
	}
	if own == "chain" {
		statusNotice(h.Out, "notice: %s held a Talos command in place of your own status line, which an earlier v0.29.0 install over native Talos replaced; if you had one, set it again in %s and repeat this install", h.backup, h.settings)
	}
	if own != "" {
		if err := os.Remove(h.backup); err != nil {
			return err
		}
	}
	if next == h.direct() {
		statusNotice(h.Out, "installed: %s statusLine -> %s", h.settings, next)
	} else {
		statusNotice(h.Out, "chained: %s statusLine; original saved to %s; undo: %s install --global --harness %s --statusline-undo", h.settings, h.backup, shellQuote(h.Executable), h.slot)
	}
	return nil
}

func writeStatusSettings(path string, doc statusJSON, mode os.FileMode) error {
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, append(data, '\n'), mode, true)
}
