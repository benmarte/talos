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

func (h statusHook) direct() string { return shellQuote(h.Executable) + " status --line" }
func (h statusHook) chainPrefix() string {
	return shellQuote(h.Executable) + " statusline chain " + h.slot + " "
}

// Recognize the old installer output for migration only. Never invoke its
// scripts, or follow a wrapper name found elsewhere in the command.
var oldDirect = regexp.MustCompile("^bash (?:[^\\s;|&()<>\"'$`]+|\"[^\"$`]*\"|'(?:[^']|'\"'\"')*') --line$")
var chainName = regexp.MustCompile(`statusline-chain(?:-[a-z0-9-]+)?\.sh|statusline\s+chain\b`)

func (h statusHook) classify(cmd string) string {
	switch {
	case cmd == "":
		return "none"
	case cmd == h.direct():
		return "direct"
	case strings.HasPrefix(cmd, h.chainPrefix()):
		id := strings.TrimPrefix(cmd, h.chainPrefix())
		if len(id) == 64 && strings.Trim(id, "0123456789abcdef") == "" {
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

func (h statusHook) update() error {
	raw, mode, err := readStatusFile(h.settings)
	if err != nil {
		return err
	}
	doc, sl := statusJSON{}, statusJSON{}
	var ok bool
	if raw != nil {
		if doc, ok = parseStatusObject(raw); !ok {
			return fmt.Errorf("%s is not an unambiguous JSON object, left unchanged", h.settings)
		}
	}
	old := doc["statusLine"]
	if old != nil {
		sl, _ = parseStatusObject(old)
	}
	cmd := hookCommand(sl)
	if old != nil && cmd == "" {
		return fmt.Errorf("%s has a statusLine without a usable command, left unchanged", h.settings)
	}
	kind := h.classify(cmd)
	if kind == "reserved" {
		return errors.New("not the Talos wrapper for this installation; left unchanged")
	}
	if kind == "legacy" || kind == "foreign" && !h.Undo {
		wrapper, _, err := readStatusFile(h.legacy)
		if err != nil {
			return err
		}
		if wrapper != nil && !bytes.HasPrefix(wrapper, []byte("#!/usr/bin/env bash\n# Talos status line chain (#585)")) {
			return fmt.Errorf("%s is not a Talos wrapper; left unchanged", h.legacy)
		}
	}
	var backup []byte
	if kind == "chain" || kind == "legacy" || kind == "foreign" && !h.Undo {
		var perm os.FileMode
		backup, perm, err = readStatusFile(h.backup)
		if err != nil {
			return err
		}
		if backup != nil && perm&0077 != 0 {
			return fmt.Errorf("%s must be private", h.backup)
		}
		if kind == "chain" && backup != nil && cmd != h.chainPrefix()+digest(backup) {
			return fmt.Errorf("backup %s has changed; left unchanged", h.backup)
		}
	}
	if h.Undo {
		if kind == "none" || kind == "foreign" {
			statusNotice(h.Out, "%s: nothing to undo", h.settings)
			return nil
		}
		err = h.restore(doc, mode, cmd, backup)
	} else {
		err = h.wire(doc, mode, sl, kind, cmd, backup)
	}
	if err != nil {
		return err
	}
	if kind == "legacy" {
		if err := os.Remove(h.legacy); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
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

func (h statusHook) wire(doc statusJSON, mode os.FileMode, sl statusJSON, kind, cmd string, backup []byte) error {
	old := doc["statusLine"]
	next := h.direct()
	switch kind {
	case "foreign":
		if backup != nil && !bytes.Equal(backup, old) {
			return fmt.Errorf("existing backup %s left unchanged; undo its chain first", h.backup)
		}
		next = h.chainPrefix() + digest(old)
	case "chain", "legacy":
		if h.original(backup) == "" {
			return fmt.Errorf("backup %s is missing or not usable; left unchanged", h.backup)
		}
		next = h.chainPrefix() + digest(backup)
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
