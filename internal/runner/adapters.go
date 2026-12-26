package runner

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// maxArgument is the longest argument that Linux accepts, less its NUL.
const maxArgument = 131071

// ErrShellSyntax reports an agents.runner_cmd that only a shell could run.
var ErrShellSyntax = errors.New("runner_cmd needs a shell")

// Template is a parsed agents.runner_cmd: leading NAME=value settings, then a
// program and its arguments. It understands quotes, backslashes, a leading ~/
// and a leading exec, and it substitutes $NAME, ${NAME}, ${NAME:-text} and
// $(cat), which stands for the prompt. A substituted value always stays within
// its own argument. Everything else that a shell would interpret is refused:
// pipes, redirections, lists, globs, other command substitutions, builtins and
// keywords.
type Template struct {
	settings []word
	words    []word
}

type word struct {
	parts  []part
	quoted bool // kept even when it is empty
}

type part struct {
	text   string // literal text, or what an unset name stands for
	name   string // a variable
	empty  bool   // text also stands for a variable that is set and empty
	prompt bool
	quoted bool
}

func (w word) dynamic() bool {
	return slices.ContainsFunc(w.parts, func(p part) bool { return p.name != "" || p.prompt })
}

// literal is the text of a word that no quote and no substitution touches.
func (w word) literal() string {
	if len(w.parts) == 1 && !w.quoted && !w.dynamic() {
		return w.parts[0].text
	}
	return ""
}

func (w *word) add(text string, quoted bool) {
	if last := len(w.parts) - 1; last >= 0 && w.parts[last].name == "" && !w.parts[last].prompt &&
		w.parts[last].quoted == quoted {
		w.parts[last].text += text
		return
	}
	w.parts = append(w.parts, part{text: text, quoted: quoted})
}

var (
	setting      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	variable     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*`)
	bracedName   = regexp.MustCompile("^\\{([A-Za-z_][A-Za-z0-9_]*)(?:(:?-)([^$`\"'\\\\{}]*))?\\}")
	promptSource = regexp.MustCompile(`^\([ \t]*cat[ \t]*\)`)
	shellWords   = strings.Fields("! { } . : [[ alias bg break builtin case cd command continue declare do done " +
		"elif else esac eval exit export fg fi for function getopts hash if in jobs let local read readonly " +
		"return select set shift source then time times trap type typeset ulimit umask unalias unset until " +
		"wait while")
	shells = strings.Fields("sh bash dash ash zsh ksh mksh fish csh tcsh busybox")
)

func shellError(what string) error { return fmt.Errorf("%w: %s", ErrShellSyntax, what) }

// ParseTemplate parses an agents.runner_cmd. The error wraps ErrShellSyntax when
// the command relies on a shell.
func ParseTemplate(text string) (*Template, error) {
	text = strings.TrimSpace(text)
	var words []word
	var current word
	started := false
	end := func() {
		if started {
			words = append(words, current)
		}
		current, started = word{}, false
	}
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case c == ' ' || c == '\t':
			end()
			i++
			continue
		case c == '\'':
			size := strings.IndexByte(text[i+1:], '\'')
			if size < 0 {
				return nil, errors.New("runner_cmd has an unterminated quote")
			}
			current.add(text[i+1:i+1+size], true)
			current.quoted = true
			i += size + 2
		case c == '"':
			next, err := current.addQuoted(text, i+1)
			if err != nil {
				return nil, err
			}
			current.quoted = true
			i = next
		case c == '\\':
			if i+1 == len(text) || text[i+1] == '\n' {
				return nil, shellError("a line continuation")
			}
			_, size := utf8.DecodeRuneInString(text[i+1:])
			current.add(text[i+1:i+1+size], true)
			current.quoted = true
			i += 1 + size
		case c == '$':
			next, err := current.addDollar(text, i, false)
			if err != nil {
				return nil, err
			}
			i = next
		case c == '~' && !started:
			if i+1 < len(text) && text[i+1] != '/' && text[i+1] != ' ' && text[i+1] != '\t' {
				return nil, shellError("~name")
			}
			current.parts = append(current.parts, part{name: "HOME"})
			i++
		case c == '#' && !started, strings.IndexByte("|&;<>()`*?[\r\n", c) >= 0:
			return nil, shellError(strconv.Quote(string(rune(c))) + " outside quotes")
		default:
			current.add(text[i:i+1], false)
			i++
		}
		started = true
	}
	end()

	t := &Template{words: words}
	for len(t.words) > 0 {
		parts := t.words[0].parts
		if len(parts) == 0 || parts[0].quoted || parts[0].name != "" || !setting.MatchString(parts[0].text) {
			break
		}
		t.settings, t.words = append(t.settings, t.words[0]), t.words[1:]
	}
	if len(t.words) > 0 && t.words[0].literal() == "exec" {
		t.words = t.words[1:]
	}
	if len(t.words) == 0 {
		return nil, errors.New("runner_cmd names no program")
	}
	if name := t.words[0].literal(); slices.Contains(shellWords, name) || name == "exec" {
		return nil, shellError(name)
	}
	return t, nil
}

// addQuoted adds the text of a double-quoted string that begins at i, and
// returns the index after its closing quote.
func (w *word) addQuoted(text string, i int) (int, error) {
	w.add("", true)
	for i < len(text) {
		switch c := text[i]; c {
		case '"':
			return i + 1, nil
		case '`':
			return 0, shellError("a command substitution")
		case '$':
			next, err := w.addDollar(text, i, true)
			if err != nil {
				return 0, err
			}
			i = next
		case '\\':
			if i+1 < len(text) && strings.IndexByte("$`\"\\", text[i+1]) >= 0 {
				i++
			}
			w.add(text[i:i+1], true)
			i++
		default:
			w.add(text[i:i+1], true)
			i++
		}
	}
	return 0, errors.New("runner_cmd has an unterminated quote")
}

// addDollar adds the substitution that the $ at i begins.
func (w *word) addDollar(text string, i int, quoted bool) (int, error) {
	rest := text[i+1:]
	if name := variable.FindString(rest); name != "" {
		w.parts = append(w.parts, part{name: name, quoted: quoted})
		return i + 1 + len(name), nil
	}
	if match := bracedName.FindStringSubmatch(rest); match != nil {
		w.parts = append(w.parts, part{name: match[1], text: match[3], empty: match[2] == ":-", quoted: quoted})
		return i + 1 + len(match[0]), nil
	}
	if match := promptSource.FindString(rest); match != "" {
		w.parts = append(w.parts, part{prompt: true, quoted: quoted})
		return i + 1 + len(match), nil
	}
	if rest != "" && strings.IndexByte("{(@*#?$!-0123456789'\"", rest[0]) >= 0 && !(quoted && rest[0] == '"') {
		return 0, shellError("$" + rest[:1])
	}
	w.add("$", quoted)
	return i + 1, nil
}

// UsesPrompt reports whether an argument holds the prompt. The command then
// gets nothing on stdin.
func (t *Template) UsesPrompt() bool {
	uses := func(w word) bool {
		return slices.ContainsFunc(w.parts, func(p part) bool { return p.prompt })
	}
	return slices.ContainsFunc(t.words, uses) || slices.ContainsFunc(t.settings, uses)
}

// Expand substitutes the variables of env and the prompt. It returns the
// argument vector and the settings to add to the command's environment.
func (t *Template) Expand(env []string, prompt string) (argv, settings []string, err error) {
	scope := env
	for _, w := range t.settings {
		text, err := w.expand(scope, prompt)
		if err != nil {
			return nil, nil, err
		}
		name, value, _ := strings.Cut(text, "=")
		scope = setenv(scope, name, value)
		settings = append(settings, text)
	}
	for _, w := range t.words {
		if w.dynamic() && scriptNext(argv) {
			return nil, nil, shellError("a value substituted into the script of a shell's -c")
		}
		text, err := w.expand(env, prompt)
		if err != nil {
			return nil, nil, err
		}
		if text != "" || w.quoted {
			argv = append(argv, text)
		}
	}
	if len(argv) == 0 || argv[0] == "" {
		return nil, nil, errors.New("runner_cmd names no program")
	}
	return argv, settings, nil
}

// scriptNext reports whether the next argument is the script of a shell's -c. A
// value that became part of one would be read by that shell. The arguments after
// the script are safe.
func scriptNext(argv []string) bool {
	shell := slices.IndexFunc(argv, func(arg string) bool { return slices.Contains(shells, filepath.Base(arg)) })
	if shell < 0 {
		return false
	}
	script := false
	for _, arg := range argv[shell+1:] {
		if !strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "--") {
			return false
		}
		script = script || strings.Contains(arg, "c")
	}
	return script
}

func (w word) expand(env []string, prompt string) (string, error) {
	var text strings.Builder
	for _, p := range w.parts {
		switch {
		case p.prompt:
			text.WriteString(strings.TrimRight(prompt, "\n"))
		case p.name != "":
			value, ok := lookupEnv(env, p.name)
			if !ok || (value == "" && p.empty) {
				value = p.text
			}
			text.WriteString(value)
		default:
			text.WriteString(p.text)
		}
	}
	return text.String(), checkArgument(text.String())
}

// checkArgument refuses what an argument vector cannot carry.
func checkArgument(text string) error {
	if len(text) > maxArgument {
		return errors.New("prompt-too-large")
	}
	if strings.IndexByte(text, 0) >= 0 {
		return errors.New("prompt-contains-nul")
	}
	return nil
}

// flagValue is the value of the last `flag value` or `flag=value` in args.
func flagValue(args []string, flag string) string {
	value, previous := "", ""
	for _, arg := range args {
		if text, ok := strings.CutPrefix(arg, flag+"="); ok {
			value = text
		} else if previous == flag {
			value = arg
		}
		previous = arg
	}
	return value
}

func hasFlag(args []string, flags ...string) bool {
	return slices.ContainsFunc(args, func(arg string) bool {
		name, _, _ := strings.Cut(arg, "=")
		return slices.Contains(flags, name)
	})
}

func hasControl(text string) bool { return strings.ContainsFunc(text, unicode.IsControl) }

func validEffort(effort string) bool {
	return slices.Contains([]string{"low", "medium", "high", "max"}, effort)
}

// invocation is one runner's command line, with what it adds to the stage's
// environment.
type invocation struct {
	argv    []string
	env     []string
	noStdin bool   // the prompt is an argument
	effort  string // the --effort in effect, for the record
}

// invocation builds the command of one attempt. The prompt goes on stdin,
// except for Antigravity, whose print mode takes it only as an argument.
func (s *stage) invocation(c Connection, env []string, asJSON bool) (invocation, error) {
	args := c.Args
	switch c.Runner {
	case Codex:
		return invocation{argv: slices.Concat([]string{"codex", "exec"}, args, []string{"-"})}, nil
	case Gemini:
		return invocation{argv: slices.Concat([]string{"gemini"}, args)}, nil
	case Pi:
		return invocation{argv: slices.Concat([]string{"pi", "-p"}, args)}, nil
	case Antigravity:
		if err := checkArgument(s.prompt); err != nil {
			return invocation{}, fmt.Errorf("antigravity takes the prompt as one argument of at most %d bytes: %w", maxArgument, err)
		}
		return invocation{argv: slices.Concat([]string{"agy"}, args, []string{"-p", s.prompt}), noStdin: true}, nil
	case Custom:
		if strings.TrimSpace(c.Command) == "" {
			return invocation{}, fmt.Errorf("agents.runner=custom requires agents.runner_cmd (role=%s)", s.req.Role)
		}
		template, err := ParseTemplate(c.Command)
		if err != nil {
			return invocation{}, err
		}
		argv, settings, err := template.Expand(env, s.prompt)
		return invocation{argv: argv, env: settings, noStdin: template.UsesPrompt()}, err
	case Claude:
		return s.claude(c, env, asJSON), nil
	}
	return invocation{}, fmt.Errorf("unknown agents.runner %q", c.Runner)
}

func (s *stage) claude(c Connection, env []string, asJSON bool) invocation {
	inv := invocation{effort: flagValue(c.Args, "--effort")}
	// A value that the caller has set is kept.
	add := func(name, value string) {
		if _, set := lookupEnv(env, name); !set {
			inv.env = append(inv.env, name+"="+value)
		}
	}
	if s.req.Role == "developer" || s.req.Role == "qa" {
		add("CLAUDE_CODE_PROMPT_CACHE_TTL", "1h") // they wait on test suites
	}
	add("CMUX_CLAUDE_HOOKS_DISABLED", "1") // no one is there to answer that hook
	if c.ContextWindow > 0 {
		add("CLAUDE_CODE_AUTO_COMPACT_WINDOW", strconv.Itoa(c.ContextWindow))
	}

	sources := "project" // leaves the user's own CLAUDE.md out of a stage
	if s.req.Parallel != nil {
		sources = ""
	}
	inv.argv = append([]string{"claude", "-p", "--setting-sources", sources}, c.Args...)
	if flagValue(c.Args, "--model") == "" && c.Model != "" &&
		!hasControl(c.Model) && !strings.ContainsFunc(c.Model, unicode.IsSpace) {
		inv.argv = append(inv.argv, "--model", c.Model)
	}
	if inv.effort == "" {
		effort := cmp.Or(c.restampEffort, c.Effort)
		if validEffort(effort) {
			inv.argv = append(inv.argv, "--effort", effort)
			inv.effort = effort
		} else if effort != "" {
			s.warn("effort %q must be one of low, medium, high, max -- not passed", clip(effort, 64))
		}
	}
	if asJSON {
		inv.argv = append(inv.argv, "--output-format", "json")
	}
	// The -- ends the flags that take several values.
	inv.argv = append(append(inv.argv, s.permissions(c)...), "--")
	return inv
}

func clip(text string, size int) string {
	if runes := []rune(text); len(runes) > size {
		return string(runes[:size])
	}
	return text
}

// Claude permissions. `claude -p` has no one to answer an approval prompt, so a
// stage gets a scoped allowlist for its role.

var (
	permissionModes = []string{"acceptEdits", "auto", "bypassPermissions", "manual", "dontAsk", "plan"}
	safePath        = regexp.MustCompile(`^[A-Za-z0-9._/+@=:%-]+$`)
	safeName        = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	userRule        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\([^()]*\))?$`)
	verifyRule      = regexp.MustCompile(`^[A-Za-z0-9./_][A-Za-z0-9 ./_=:@%+-]*$`)
)

func (s *stage) permissions(c Connection) []string {
	role, agents := s.req.Role, s.r.Config.Agents
	own := agents.Roles[role]
	if s.req.Parallel != nil {
		return []string{"--restricted", "--safe-mode", "--disable-slash-commands", "--strict-mcp-config",
			"--no-session-persistence", "--tools", "Read,Grep,Glob", "--allowedTools", "Read", "Grep", "Glob"}
	}
	var args []string
	browser := s.r.Browser && slices.Contains([]string{"developer", "qa", "designer"}, role)
	if browser {
		// The server is configuration, not a permission: it is added even when
		// the runner's own arguments decide the permissions.
		args = append(args, s.browserConfig()...)
	}
	if hasFlag(c.Args, "--dangerously-skip-permissions", "--allow-dangerously-skip-permissions") {
		return args
	}
	if !hasFlag(c.Args, "--permission-mode") {
		mode := cmp.Or(own.ClaudePermissionMode, agents.ClaudePermissionMode)
		if slices.Contains(permissionModes, mode) {
			args = append(args, "--permission-mode", mode)
		} else if mode != "" {
			s.warn("agents.claude_permission_mode must be one of: %s -- ignoring it", strings.Join(permissionModes, " "))
		}
		if role == "docs" && mode != "auto" && mode != "bypassPermissions" &&
			slices.ContainsFunc(s.r.DocsPaths, func(path string) bool {
				return strings.HasPrefix(strings.TrimPrefix(path, "./"), ".claude/")
			}) {
			s.warn("docs.paths names a path under .claude/, which headless claude refuses to edit unless the docs role runs with claude_permission_mode: auto (or bypassPermissions)")
		}
	}
	if hasFlag(c.Args, "--allowedTools", "--allowed-tools") {
		return args
	}

	// The install is readable, and read-only whatever the role may edit.
	var denied, scripts []string
	if s.r.Install != "" {
		scripts = []string{filepath.Join(s.r.Install, "scripts")}
		if physical, err := filepath.EvalSymlinks(scripts[0]); err == nil && physical != scripts[0] {
			scripts = append(scripts, physical)
		}
		if !within(s.dir, scripts[0]) && !within(scripts[0], s.dir) {
			for _, dir := range scripts {
				args = append(args, "--add-dir", dir)
				if safePath.MatchString(dir) {
					denied = append(denied, "Edit(/"+dir+"/**)", "Write(/"+dir+"/**)")
				} else {
					s.warn("the Talos scripts dir has characters a permission rule cannot hold; a stage can read it but it is not denied to Edit/Write")
				}
			}
		}
	}
	for _, file := range s.req.GuardFiles {
		if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
			continue
		}
		paths := []string{file}
		if dir, err := filepath.EvalSymlinks(filepath.Dir(file)); err == nil && filepath.Join(dir, filepath.Base(file)) != file {
			paths = append(paths, filepath.Join(dir, filepath.Base(file)))
		}
		for _, path := range paths {
			if safePath.MatchString(path) {
				denied = append(denied, "Edit(/"+path+")", "Write(/"+path+")")
			} else {
				s.warn("a resolved config file has characters a permission rule cannot hold; a stage can read it but it is not denied to Edit/Write (the checksum still guards it)")
			}
		}
	}

	rules := []string{"Read", "Glob", "Grep"}
	if role != "scorer" && role != "retro" { // those two judge what is in the prompt
		rules = append(rules, s.scriptRules(scripts)...)
		rules = append(rules, "Bash(git status:*)", "Bash(git diff:*)", "Bash(git log:*)", "Bash(git show:*)",
			"Bash(git rev-parse:*)", "Bash(git ls-files:*)", "Bash(git branch)", "Bash(git branch --show-current)",
			"Bash(git branch --list:*)")
	}
	switch role {
	case "developer":
		rules = append(rules, "Edit", "Write", "Bash(git:*)")
	case "docs":
		rules = append(rules, "Edit", "Write")
	}
	if role == "developer" || role == "qa" || role == "validator" {
		for i, command := range s.r.Verify {
			if len(command) <= 200 && verifyRule.MatchString(command) {
				rules = append(rules, "Bash("+command+":*)")
			} else if command != "" {
				s.warn("verify command #%d is not plain words, so no permission rule is made for it; add one with agents.claude_allowed_tools if the stage needs it", i+1)
			}
		}
	}
	tools := own.ClaudeAllowedTools
	if len(tools) == 0 {
		tools = agents.ClaudeAllowedTools
	}
	for _, tool := range tools {
		if len(tool) <= 500 && !hasControl(tool) && !strings.Contains(tool, ",") && userRule.MatchString(tool) {
			rules = append(rules, tool)
		} else if tool != "" {
			s.warn("agents.claude_allowed_tools: dropped an entry that is not a permission rule (Name or Name(args), no comma, no parentheses inside)")
		}
	}
	if browser {
		rules = append(rules, "mcp__playwright")
	}
	args = append(append(args, "--allowedTools"), rules...)
	if len(denied) > 0 {
		args = append(append(args, "--disallowedTools"), denied...)
	}
	return args
}

// scriptRules allows the pipeline scripts that this install holds, by name.
func (s *stage) scriptRules(dirs []string) []string {
	if len(dirs) == 0 {
		return nil
	}
	home := getenv(s.env, "HOME")
	if !safePath.MatchString(home) {
		home = ""
	}
	files, _ := filepath.Glob(filepath.Join(globEscape(dirs[0]), "pipeline-*.sh"))
	files = append(files, filepath.Join(dirs[0], "talos.sh"))
	var rules []string
	for _, file := range files {
		name := filepath.Base(file)
		if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() || !safeName.MatchString(name) {
			continue
		}
		rules = append(rules, "Bash(bash scripts/"+name+":*)", "Bash(bash ./scripts/"+name+":*)")
		for _, dir := range dirs {
			if !safePath.MatchString(dir) {
				continue
			}
			rules = append(rules, "Bash(bash "+dir+"/"+name+":*)")
			// An agent writes the install as ~/.talos/scripts/X, and a rule matches
			// the text of a command.
			if rest, ok := strings.CutPrefix(dir, strings.TrimRight(home, "/")+"/"); ok && home != "" {
				rules = append(rules, "Bash(bash ~/"+rest+"/"+name+":*)")
			}
		}
	}
	return rules
}

func globEscape(path string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(path)
}

// within reports whether path is dir or inside it.
func within(path, dir string) bool {
	return strings.HasPrefix(path+"/", strings.TrimRight(dir, "/")+"/")
}

// browserConfig names Talos's pinned Playwright server, unless the repository
// has a server of that name.
func (s *stage) browserConfig() []string {
	top, _ := git(s.ctx, s.dir, s.env, "", "rev-parse", "--show-toplevel")
	for _, dir := range []string{s.dir, top} {
		data, err := os.ReadFile(filepath.Join(dir, ".mcp.json"))
		var file struct {
			Servers map[string]json.RawMessage `json:"mcpServers"`
		}
		if dir == "" || err != nil || json.Unmarshal(data, &file) != nil {
			continue
		}
		if _, ok := file.Servers["playwright"]; ok {
			return nil
		}
	}
	name := "playwright.json"
	if s.req.Role == "designer" {
		name = "playwright-design.json"
	}
	path := filepath.Join(s.r.Install, "templates", "mcp", name)
	if info, err := os.Stat(path); s.r.Install == "" || err != nil || !info.Mode().IsRegular() {
		s.warn("qa.browser is playwright but this install has no templates/mcp/%s; reinstall Talos", name)
		return nil
	}
	return []string{"--mcp-config", path}
}

// claudeGateway reports whether a claude stage goes to an endpoint that is not
// Anthropic's: ANTHROPIC_BASE_URL in env, else in the last --settings of args.
func claudeGateway(dir string, env, args []string) bool {
	url := getenv(env, "ANTHROPIC_BASE_URL")
	if url == "" {
		settings := []byte(flagValue(args, "--settings"))
		if len(settings) == 0 {
			return false
		}
		if settings[0] != '{' {
			path := string(settings)
			if !filepath.IsAbs(path) {
				path = filepath.Join(dir, path)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return false
			}
			settings = data
		}
		var file struct {
			Env map[string]any `json:"env"`
		}
		if json.Unmarshal(settings, &file) != nil {
			return false
		}
		url, _ = file.Env["ANTHROPIC_BASE_URL"].(string)
	}
	if _, rest, ok := strings.Cut(url, "://"); ok {
		url = rest
	}
	if end := strings.IndexAny(url, "/?"); end >= 0 {
		url = url[:end]
	}
	host, _, _ := strings.Cut(url[strings.LastIndexByte(url, '@')+1:], ":")
	return host != "" && !strings.EqualFold(host, "api.anthropic.com")
}

// Usage is what one attempt reported about itself. A nil figure was not
// reported, which is never the same as zero.
type Usage struct {
	// Tokens is input, output and cache writes. Cache reads are never in it.
	Tokens           *int64
	InputTokens      *int64
	OutputTokens     *int64
	CacheWriteTokens *int64
	CacheReadTokens  *int64
	ToolUses         *int64
	Model            string // "" is unknown
}

const (
	countLimit   = 1e15 // a count has at most 15 digits
	claudeOutput = 64 << 20
	sidecarSize  = 64 << 10
	maxJSONDepth = 1000
)

var reportedModel = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,100}$`)

// jsonObject keeps the order of its keys, which decides between two models that
// used the same number of tokens.
type jsonObject struct {
	keys   []string
	values map[string]any
}

func (o *jsonObject) get(name string) any {
	if o == nil {
		return nil
	}
	return o.values[name]
}

// parseJSON reads exactly one JSON value. Objects are *jsonObject, arrays are
// []any and numbers are json.Number. With unique, a repeated key is an error.
func parseJSON(data []byte, unique bool) (any, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("invalid UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, err := decodeJSON(decoder, unique, 0)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("more than one JSON value")
	}
	return value, nil
}

func decodeJSON(decoder *json.Decoder, unique bool, depth int) (any, error) {
	if depth > maxJSONDepth {
		return nil, errors.New("JSON is nested too deeply")
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('['):
		list := []any{}
		for decoder.More() {
			value, err := decodeJSON(decoder, unique, depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, value)
		}
		_, err = decoder.Token()
		return list, err
	case json.Delim('{'):
		object := &jsonObject{values: make(map[string]any)}
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, ok := token.(string)
			if !ok {
				return nil, errors.New("JSON object without a key")
			}
			value, err := decodeJSON(decoder, unique, depth+1)
			if err != nil {
				return nil, err
			}
			if _, again := object.values[key]; !again {
				object.keys = append(object.keys, key)
			} else if unique {
				return nil, fmt.Errorf("JSON key %q is repeated", key)
			}
			object.values[key] = value
		}
		_, err = decoder.Token()
		return object, err
	}
	return token, nil
}

// count reads a real integer from 0 to 15 digits. A boolean, a float, a string
// and a negative number are all unknown.
func count(value any) *int64 {
	number, ok := value.(json.Number)
	if !ok {
		return nil
	}
	n, err := strconv.ParseInt(number.String(), 10, 64)
	if err != nil || n < 0 || n >= countLimit {
		return nil
	}
	return &n
}

// sum adds counts. One unknown makes the sum unknown.
func sum(counts ...*int64) *int64 {
	var total int64
	for _, n := range counts {
		if n == nil {
			return nil
		}
		total += *n
	}
	if total >= countLimit {
		return nil
	}
	return &total
}

// ParseClaudeResult reads what `claude --output-format json` printed: the
// message that text mode would print, without its last newline, and the usage
// summed over every model that ran. It is false for anything else, a truncated
// object included, and then nothing is known of the usage.
func ParseClaudeResult(raw []byte) (message string, usage Usage, ok bool) {
	if len(raw) > claudeOutput {
		return "", Usage{}, false
	}
	value, err := parseJSON(raw, false)
	if err != nil {
		return "", Usage{}, false
	}
	result, _ := value.(*jsonObject)
	if list, isList := value.([]any); isList {
		for _, item := range list {
			if object, isObject := item.(*jsonObject); isObject && object.get("type") == "result" {
				result = object
			}
		}
	}
	message, ok = result.get("result").(string)
	if !ok {
		return "", Usage{}, false
	}

	names := [4]string{"input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"}
	entries, _ := result.get("usage").(*jsonObject)
	sources := []*jsonObject{entries}
	models := []string{""}
	if byModel, _ := result.get("modelUsage").(*jsonObject); byModel != nil && len(byModel.keys) > 0 {
		names = [4]string{"inputTokens", "outputTokens", "cacheCreationInputTokens", "cacheReadInputTokens"}
		sources, models = nil, byModel.keys
		for _, model := range models {
			entry, _ := byModel.values[model].(*jsonObject)
			sources = append(sources, entry)
		}
	}

	// Each figure stands on its own: one that is missing from any model leaves
	// out that figure and nothing else.
	figures := [4]**int64{&usage.InputTokens, &usage.OutputTokens, &usage.CacheWriteTokens, &usage.CacheReadTokens}
	for i, figure := range figures {
		var counts []*int64
		for _, source := range sources {
			counts = append(counts, count(source.get(names[i])))
		}
		*figure = sum(counts...)
	}
	var totals []*int64
	busiest := int64(-1)
	for i, source := range sources {
		written := source.get(names[2])
		if _, reported := source.lookup(names[2]); source != nil && !reported {
			written = json.Number("0") // no cache writes to report
		}
		input, output, cache := count(source.get(names[0])), count(source.get(names[1])), count(written)
		totals = append(totals, input, output, cache)
		if input != nil && output != nil && cache != nil && *input+*output+*cache > busiest {
			busiest = *input + *output + *cache
			usage.Model = models[i]
		}
	}
	usage.Tokens = sum(totals...)
	if slices.Contains(totals, nil) || !reportedModel.MatchString(usage.Model) {
		usage.Model = ""
	}
	return message, usage, true
}

func (o *jsonObject) lookup(name string) (any, bool) {
	if o == nil {
		return nil, false
	}
	value, ok := o.values[name]
	return value, ok
}

// ParseUsageFile reads the sidecar that a custom runner may write to
// $TALOS_USAGE_FILE: one JSON object with the optional keys tokens, tool_uses
// and model. A file that is missing, partial, ambiguous or too large reports
// nothing.
func ParseUsageFile(path string) Usage {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > sidecarSize {
		return Usage{}
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) > sidecarSize {
		return Usage{}
	}
	value, err := parseJSON(data, true)
	object, ok := value.(*jsonObject)
	if err != nil || !ok {
		return Usage{}
	}
	usage := Usage{Tokens: count(object.get("tokens")), ToolUses: count(object.get("tool_uses"))}
	if model, ok := object.get("model").(string); ok && reportedModel.MatchString(model) {
		usage.Model = model
	}
	return usage
}

// Class is what a finished attempt means for the next one.
type Class string

const (
	ClassOK       Class = "ok"
	ClassProvider Class = "provider" // the provider failed: another may be tried
	ClassTask     Class = "task"     // the stage failed: nothing else is tried
	ClassRefused  Class = "refused"  // the provider failed after a possible write
)

const (
	windowBytes  = 64 << 10
	windowLines  = 20
	claudeModels = `([Ff]able|[Hh]aiku|[Oo]pus|[Ss]onnet)`
)

var (
	timeoutLine = regexp.MustCompile(`(?m)^pipeline-agent: reason=stage-timeout `)
	// Every shape is anchored to the start of a line, so that model prose about a
	// rate limit never looks like one.
	claudeShapes = []struct {
		detail string
		shape  *regexp.Regexp
	}{
		{"quota", regexp.MustCompile(`(?m)^(?:API Error: [0-9]{3} .*)?(?:[Cc]redit balance is too low|(?:Claude AI )?[Uu]sage limit reached)`)},
		{"quota", regexp.MustCompile(`(?m)^(?:[Cc]laude )?(?:5-hour|[Dd]aily|[Ww]eekly|[Mm]onthly|[Ss]ession|[Uu]sage|` + claudeModels + `(?: [0-9.]+)?) limit reached`)},
		{"quota", regexp.MustCompile(`(?m)^You(?:'ve|’ve| have) hit your (?:[A-Za-z-]+ ){0,4}limit(?: ·|\.|$)`)},
		{"auth", regexp.MustCompile(`(?m)^(?:API Error: 401(?: |$)|Invalid API key|API Error: .*authentication_error)`)},
		{"429", regexp.MustCompile(`(?m)^API Error: 429(?: |$)`)},
		{"overloaded", regexp.MustCompile(`(?m)^API Error: (?:5[0-9]{2}(?: |$)|.*overloaded_error)`)},
		{"network", regexp.MustCompile(`(?m)^(?:(?:API Error|Error): .*(?:ECONNRESET|ETIMEDOUT|ENOTFOUND)|getaddrinfo ENOTFOUND|connect ETIMEDOUT|read ECONNRESET)`)},
	}
)

// Classify says what a runner's exit means, from its status and the last lines
// of its output streams. Status 75 is a provider error from any runner. Only
// claude has error shapes that are known. Anything else that fails is the
// task's own failure, and so is a stage timeout, whatever was printed before.
func Classify(runner ID, code int, output ...string) (Class, string) {
	switch code {
	case 0:
		return ClassOK, ""
	case ExitProvider:
		return ClassProvider, "exit75"
	}
	text := window(output)
	if code == ExitTimeout && timeoutLine.MatchString(text) {
		return ClassTask, "timeout"
	}
	if runner == Claude {
		for _, known := range claudeShapes {
			if known.shape.MatchString(text) {
				return ClassProvider, known.detail
			}
		}
	}
	return ClassTask, ""
}

// window is the text that Classify and ReadQuotaReset read: the last 20 lines of
// the last 64 KB of each stream, then the strings of each result object in them.
func window(output []string) string {
	var text strings.Builder
	for _, stream := range output {
		stream = stream[max(0, len(stream)-windowBytes):]
		stream = strings.ToValidUTF8(strings.ReplaceAll(stream, "\x00", ""), "\uFFFD")
		last := strings.Split(strings.TrimSuffix(stream, "\n"), "\n")
		last = last[max(0, len(last)-windowLines):]
		text.WriteString(strings.Join(last, "\n") + "\n")
		for _, line := range last {
			if !strings.Contains(line, `"result"`) {
				continue
			}
			value, err := parseJSON([]byte(line), false)
			if err != nil {
				continue
			}
			items, isList := value.([]any)
			if !isList {
				items = []any{value}
			}
			for _, item := range items {
				object, ok := item.(*jsonObject)
				if !ok || object.get("type") != "result" {
					continue
				}
				faults, _ := object.get("errors").([]any)
				for _, message := range append([]any{object.get("result")}, faults...) {
					if message, ok := message.(string); ok {
						text.WriteString(strings.ReplaceAll(message, "\n", " ") + "\n")
					}
				}
			}
		}
	}
	return text.String()
}

// QuotaReset is how long a quota failure is worth waiting for.
type QuotaReset struct {
	Seconds int
	Read    bool   // false: the message named no reset that could be read
	Model   string // the one model that the limit is on, "" for the account
}

var (
	quotaModel = regexp.MustCompile(`(?m)^(?:You(?:'ve|’ve| have) hit your (?:[A-Za-z-]+ ){0,3}?|(?:[Cc]laude )?)` +
		claudeModels + `(?: [0-9.]+| [A-Za-z-]+){0,2} limit\b`)
	quotaTime = regexp.MustCompile(`(?i)\bresets\s+(?:(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+(\d{1,2})\s+at\s+)?` +
		`(1[0-2]|0?[1-9])(?::([0-5]\d))?\s*([ap])m\b(?:\s*\(([A-Za-z0-9_+/-]+)\))?`)
	monthNames = strings.Fields("jan feb mar apr may jun jul aug sep oct nov dec")
)

// ReadQuotaReset reads the reset that a quota message names, such as "resets
// 3pm" or "resets Oct 9 at 12am (America/New_York)". A clock time that passed in
// the last two hours is a reset that is late, so it counts as unread, and unread
// is 900 seconds.
func ReadQuotaReset(now time.Time, output ...string) QuotaReset {
	text := window(output)
	unread := QuotaReset{Seconds: defaultDownS}
	if m := quotaModel.FindStringSubmatch(text); m != nil {
		unread.Model = strings.ToLower(m[1])
	}
	m := quotaTime.FindStringSubmatch(text)
	if m == nil {
		return unread
	}
	if m[6] != "" {
		zone, err := time.LoadLocation(m[6])
		if err != nil {
			return unread
		}
		now = now.In(zone)
	}
	hour, _ := strconv.Atoi(m[3])
	minute, _ := strconv.Atoi(m[4]) // "" is 0
	hour %= 12
	if strings.EqualFold(m[5], "p") {
		hour += 12
	}
	year, month, day := now.Date()
	at := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, hour, minute, 0, 0, now.Location())
	}
	read := QuotaReset{Read: true, Model: unread.Model}
	if m[1] == "" {
		reset := at(year, month, day)
		if !reset.After(now) {
			reset = at(year, month, day+1)
			day++
		}
		if now.Sub(at(year, month, day-1)) <= 2*time.Hour {
			return unread
		}
		read.Seconds = min(86400, max(1, int(reset.Unix()-now.Unix())))
		return read
	}
	month = time.Month(slices.Index(monthNames, strings.ToLower(m[1])) + 1)
	day, _ = strconv.Atoi(m[2])
	reset := at(year, month, day)
	if now.Sub(reset) > 180*24*time.Hour { // December that names January
		reset = at(year+1, month, day)
	}
	read.Seconds = int(reset.Unix() - now.Unix())
	if reset.Day() != day || read.Seconds < 1 || read.Seconds > 31*86400 {
		return unread
	}
	return read
}

// GatewayModel asks an OpenAI-compatible /v1/models address for the first model
// that it lists, or the first that match finds. It follows no redirect, uses no
// proxy, and waits five seconds. The error names why there is none: bad-match,
// unreachable, http-<status>, bad-json, empty or no-match.
func GatewayModel(ctx context.Context, url, match, token string) (string, error) {
	pattern, err := regexp.Compile(match)
	if err != nil {
		return "", errors.New("bad-match")
	}
	if lower := strings.ToLower(url); !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return "", errors.New("unreachable")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", errors.New("unreachable")
	}
	request.Header.Set("Accept", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{
		Timeout:       5 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true}, // no proxy
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Do(request)
	if err != nil {
		return "", errors.New("unreachable")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return "", fmt.Errorf("http-%d", response.StatusCode)
	}
	const limit = 1 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return "", errors.New("unreachable")
	}
	value, err := parseJSON(body, false)
	answer, _ := value.(*jsonObject)
	list, ok := answer.get("data").([]any)
	if len(body) > limit || err != nil || !ok {
		return "", errors.New("bad-json")
	}
	listed := false
	for _, item := range list {
		entry, _ := item.(*jsonObject)
		id, _ := entry.get("id").(string)
		if id == "" || hasControl(id) || strings.ContainsFunc(id, unicode.IsSpace) {
			continue
		}
		listed = true
		if pattern.MatchString(id) {
			return id, nil
		}
	}
	if listed {
		return "", errors.New("no-match")
	}
	return "", errors.New("empty")
}
