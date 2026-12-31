package install

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// What v0.29.0 wrote for its login services, reproduced only to prove that a
// unit is exactly one of them: each parser extracts the variable values, renders
// the v0.29.0 text again from them and accepts the file only when the bytes are
// identical. Any edit, by hand or by another program, fails that test, and the
// file is then reported instead of changed.

// plistEscape is the escaping of both v0.29.0 writers: sed in
// talos-ui-service.sh and Python's plistlib in talos_quality_service.py.
var plistEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
var plistUnescape = strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">")

var plistValue = regexp.MustCompile(`<(string|integer)>([^<]*)</(?:string|integer)>`)

// plistValues lists the <string> and <integer> values of a plist in order.
func plistValues(data []byte) (strs []string, ints []int, ok bool) {
	if !utf8.Valid(data) {
		return nil, nil, false
	}
	for _, m := range plistValue.FindAllSubmatch(data, -1) {
		if string(m[1]) == "string" {
			strs = append(strs, plistUnescape.Replace(string(m[2])))
			continue
		}
		n, err := strconv.Atoi(string(m[2]))
		if err != nil {
			return nil, nil, false
		}
		ints = append(ints, n)
	}
	return strs, ints, true
}

// legacyDashboardPlist is talos-ui-service.sh's _plist heredoc.
func legacyDashboardPlist(cmd, path, home string) []byte {
	log := plistEscape.Replace(home + "/logs/ui.log")
	return fmt.Appendf(nil, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>ui</string>
    <string>--no-open</string>
    <string>--service</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>%s</string>
    <key>TALOS_HOME</key>
    <string>%s</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key>
    <false/>
  </dict>
  <key>Umask</key>
  <integer>63</integer>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, DashboardLabel, plistEscape.Replace(cmd), plistEscape.Replace(path), plistEscape.Replace(home), log, log)
}

// systemdWord is one double-quoted systemd word as v0.29.0 wrote it (_sdq in
// talos-ui-service.sh, _word in talos_quality_service.py): backslash and
// quote escaped, % doubled; an ExecStart word also doubles $.
func systemdWord(value string, exec bool) string {
	value = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%").Replace(value)
	if exec {
		value = strings.ReplaceAll(value, "$", "$$")
	}
	return `"` + value + `"`
}

// systemdUnword reverses systemdWord. The caller renders the word again and
// compares, so input that systemdWord cannot produce is rejected there.
func systemdUnword(word string, exec bool) (string, bool) {
	if len(word) < 2 || word[0] != '"' || word[len(word)-1] != '"' {
		return "", false
	}
	var b strings.Builder
	in := word[1 : len(word)-1]
	for i := 0; i < len(in); i++ {
		switch c := in[i]; {
		case c == '\\' && i+1 < len(in):
			i++
			b.WriteByte(in[i])
		case c == '%' && i+1 < len(in) && in[i+1] == '%', exec && c == '$' && i+1 < len(in) && in[i+1] == '$':
			i++
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	value := b.String()
	return value, systemdWord(value, exec) == word
}

// legacyDashboardUnit is talos-ui-service.sh's _sdunit heredoc.
func legacyDashboardUnit(cmd, path, home string) []byte {
	log := strings.ReplaceAll(home+"/logs/ui.log", "%", "%%")
	return fmt.Appendf(nil, `[Unit]
Description=Talos dashboard (talos.sh ui)

[Service]
Type=simple
Environment=%s
Environment=%s
ExecStart=%s ui --no-open --service
Restart=on-failure
UMask=0077
StandardOutput=append:%s
StandardError=append:%s

[Install]
WantedBy=default.target
`, systemdWord("PATH="+path, false), systemdWord("TALOS_HOME="+home, false), systemdWord(cmd, true), log, log)
}

// parseLegacyDashboard returns the program, PATH and TALOS_HOME of a dashboard
// unit that v0.29.0 wrote, unchanged.
func parseLegacyDashboard(launchd bool, data []byte) (cmd, path, home string, ok bool) {
	if launchd {
		strs, _, valid := plistValues(data)
		if !valid || len(strs) != 9 {
			return "", "", "", false
		}
		cmd, path, home = strs[1], strs[5], strs[6]
		return cmd, path, home, bytes.Equal(data, legacyDashboardPlist(cmd, path, home))
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) != 16 {
		return "", "", "", false
	}
	pathWord, _ := strings.CutPrefix(lines[5], "Environment=")
	homeWord, _ := strings.CutPrefix(lines[6], "Environment=")
	cmdWord, _ := strings.CutPrefix(lines[7], "ExecStart=")
	cmdWord, _ = strings.CutSuffix(cmdWord, " ui --no-open --service")
	pathValue, ok1 := systemdUnword(pathWord, false)
	homeValue, ok2 := systemdUnword(homeWord, false)
	cmd, ok3 := systemdUnword(cmdWord, true)
	path, ok4 := strings.CutPrefix(pathValue, "PATH=")
	home, ok5 := strings.CutPrefix(homeValue, "TALOS_HOME=")
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
		return "", "", "", false
	}
	return cmd, path, home, bytes.Equal(data, legacyDashboardUnit(cmd, path, home))
}

// qualityPlist is a quality wakeup plist in the layout of Python's plistlib
// (sorted keys, tab indent), as talos_quality_service.py wrote it.
type qualityPlist struct {
	path, home, label, root string
	args                    []string
	hour, minute            int
}

func (q qualityPlist) render() []byte {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
`)
	fmt.Fprintf(&b, "\t\t<string>%s</string>\n\t\t<key>TALOS_HOME</key>\n\t\t<string>%s</string>\n\t</dict>\n", plistEscape.Replace(q.path), plistEscape.Replace(q.home))
	fmt.Fprintf(&b, "\t<key>Label</key>\n\t<string>%s</string>\n\t<key>ProgramArguments</key>\n\t<array>\n", plistEscape.Replace(q.label))
	for _, arg := range q.args {
		fmt.Fprintf(&b, "\t\t<string>%s</string>\n", plistEscape.Replace(arg))
	}
	fmt.Fprintf(&b, "\t</array>\n\t<key>StartCalendarInterval</key>\n\t<dict>\n\t\t<key>Hour</key>\n\t\t<integer>%d</integer>\n\t\t<key>Minute</key>\n\t\t<integer>%d</integer>\n\t</dict>\n", q.hour, q.minute)
	fmt.Fprintf(&b, "\t<key>Umask</key>\n\t<integer>63</integer>\n\t<key>WorkingDirectory</key>\n\t<string>%s</string>\n</dict>\n</plist>\n", plistEscape.Replace(q.root))
	return b.Bytes()
}

func parseQualityPlist(data []byte) (qualityPlist, bool) {
	strs, ints, ok := plistValues(data)
	if !ok || len(strs) < 5 || len(ints) != 3 || ints[2] != 63 {
		return qualityPlist{}, false
	}
	q := qualityPlist{path: strs[0], home: strs[1], label: strs[2], args: strs[3 : len(strs)-1], root: strs[len(strs)-1], hour: ints[0], minute: ints[1]}
	return q, bytes.Equal(data, q.render())
}

// qualityService is the .service half of a Linux quality wakeup. v0.29.0 ran
// `/bin/bash "<scripts>/talos.sh" quality due`; native Talos writes the same
// unit with ExecStart="<talos>" quality due, so only that line differs.
type qualityService struct {
	cwd, path, home string
	program         string // the ExecStart program
	script          string // the talos.sh that /bin/bash runs, "" for a native unit
}

func (q qualityService) render() []byte {
	exec := systemdWord(q.program, true)
	if q.script != "" {
		exec = "/bin/bash " + systemdWord(q.script, true)
	}
	return fmt.Appendf(nil, "[Unit]\nDescription=Talos quality due\n\n[Service]\nType=oneshot\nWorkingDirectory=%s\nEnvironment=%s\nEnvironment=%s\nExecStart=%s quality due\nUMask=0077\n",
		q.cwd, systemdWord("PATH="+q.path, false), systemdWord("TALOS_HOME="+q.home, false), exec)
}

func parseQualityService(data []byte) (qualityService, bool) {
	lines := strings.Split(string(data), "\n")
	if len(lines) != 11 {
		return qualityService{}, false
	}
	var q qualityService
	var ok [5]bool
	q.cwd, ok[0] = strings.CutPrefix(lines[5], "WorkingDirectory=")
	pathWord, _ := strings.CutPrefix(lines[6], "Environment=")
	homeWord, _ := strings.CutPrefix(lines[7], "Environment=")
	pathValue, okPath := systemdUnword(pathWord, false)
	homeValue, okHome := systemdUnword(homeWord, false)
	q.path, ok[1] = strings.CutPrefix(pathValue, "PATH=")
	q.home, ok[2] = strings.CutPrefix(homeValue, "TALOS_HOME=")
	exec, _ := strings.CutPrefix(lines[8], "ExecStart=")
	exec, ok[3] = strings.CutSuffix(exec, " quality due")
	if word, legacy := strings.CutPrefix(exec, "/bin/bash "); legacy {
		q.script, ok[4] = systemdUnword(word, true)
	} else {
		q.program, ok[4] = systemdUnword(exec, true)
	}
	for _, good := range append(ok[:], okPath, okHome) {
		if !good {
			return qualityService{}, false
		}
	}
	return q, bytes.Equal(data, q.render())
}
