package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/control"
	"github.com/benmarte/talos/internal/dashboard"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/lanes"
)

const version = "Talos Go development build (reference: v0.29.0)"

const usage = version + `

Usage:
  talos version
  talos status [--line]
  talos template NAME.md
  talos config show [--origin-only] [--profiles] [KEY-PREFIX]  (also: config --show)
  talos config explain KEY
  talos config get KEY
  talos config --dump
  talos config --has KEY
  talos config validate
  talos agents --resolve ROLE
  talos vcs VERB [ARGS...]
  talos env
  talos docs-gate PR --issue ISSUE
  talos test-audit [--file-issues] [--max N]
  talos map [--refresh | --forget SLUG]
  talos doctor
  talos tunnel VERB [ARGS...]
  talos git-credential get | store | erase
  talos github-app [ARGS...]
  talos state [--summary]
  talos run [--issue N] [--max-iterations N] [--lane auto|DIR] [--wait-retry]
  talos run --lane auto|DIR --refill N,N,... [--max-iterations N]
  talos run --detach --issue N [--max-iterations N] [--lane auto|DIR]
  talos run --list | --status ID | --logs ID | --handoff
  talos run --stop [ID] [--now]
  talos lease prune
  talos claim ISSUE
  talos next [--issue N]
  talos prompt ROLE --issue N [--pr M] [--shape first|fix-round|restamp|design-review|spec-repair]
               [--draft] [--embed-change] [--worktree DIR] [--preamble-file FILE]
               [--restamp-file FILE] [--spec-source SOURCE] [--prior-file FILE]
               [--title-file FILE] [--body-file FILE] [--ci-failure-file FILE]
               [--docs-paths-file FILE] [--saved-work-file FILE] [--driver-checkout]
               [--qa-run-rc N] [--ci-sha SHA]
  talos done ROLE --issue N [--pr M] [--verdict WORD] --summary-file FILE|-
             [--shape design-review|spec-repair] [--draft] [--ci-pending]
             [--tokens N] [--tool-uses N] [--duration-s N] [--model NAME] [--sha SHA]
  talos gate fix-round ISSUE STAGE [--pr M [--conflict]]
  talos gate merge PR ISSUE [--head SHA]
  talos criteria ids SPEC | marker-rows SPEC|-
  talos criteria spec-check SPEC|-|--document
  talos criteria spec-usable [--no-mapping] ISSUE [ISSUE-JSON]
  talos criteria placement ISSUE | label-check ISSUE | red-check ISSUE [REF]
  talos criteria revise-spec ISSUE
  talos criteria qa-run ISSUE PR [--base BRANCH] [--ack-changed REASON]
  talos criteria map OUTPUT [--spec SPEC] [--pass-re ERE] [--fail-re ERE]
  talos criteria report --spec SPEC --red OUTPUT --head OUTPUT --red-sha SHA
                 [--frozen OUTPUT] [--rerun OUTPUT] [--ack-changed REASON]
  talos criteria test-footprint PR | test-budget PR|--branch | test-audit [--file-issues [--max N]]
  talos worktree VERB [ARGS...]
    list, status, create, remove, sweep, tag, checkpoint, handoff, save, save-covers,
    restore, to-base, commit-docs, docs-pushed, pr-worktree, free-pr-branch
  talos sweep [ISSUE...]
  talos post-merge PR ISSUE [--ci-runs N] [--heal] | PR ISSUE --handoff [--details-file FILE]
  talos verify [--issue N] [--worktree DIR] [--role ROLE] [--base BRANCH]
               [--all | --guards] [-- COMMAND...]
  talos queue list | status | run
  talos summary [ISSUE...]
  talos cost | scoreboard | retro | quality | score | bench | evidence [ARGS...]
  talos replay | effectiveness [ARGS...]
  talos events summary FILE
  talos events path | list | tail | note | import-usage [ARGS...]
  talos events cost | scoreboard | retro | replay | effectiveness [ARGS...]
  talos ui [--repo DIR] [--events FILE] [--port N] [--edit] [--no-open] [--service]
  talos ui --stop | --install-service | --uninstall-service
  talos settings [--repo DIR] [--port N] [--no-open]

--profiles appends profile names when no prefix is given. --has checks
files only, without printing a value (0 present, 1 absent, 3 unreadable).
get prints the resolved text without a trailing newline (empty if unset).
--dump emits NUL-delimited key/value pairs. Both are unmasked; use show
for redacted output. agents --resolve does not run an agent.

vcs sends the verb to the configured provider. Pipe a comment body with
--body-file - (for example: talos vcs comment-issue 42 --body-file -).

run drives up to 20 passes by default. --detach prints a run ID on admission.
--stop without an ID asks the clone to stop; --stop --now targets this checkout.
next takes a local lease for dispatch or merge; claim assigns an issue separately.
Use --summary-file - to pipe a stage summary to done.

state prints state=<JSON> or, with --summary, where= lines for the hosted
pipeline. prompt writes the stage instructions and prints prompt_file=<path>.
gate merge checks the bound head and reports a verdict. It may update the
PR or enqueue it, but does not run merge-pr.

The UI listens on 127.0.0.1 only. Without --events, run inside a Git
checkout to use events.path in the Git common directory. The port defaults
to dashboard.port or the last available port. ui is read-only unless --edit
is specified. settings opens the editor. Stop with Ctrl+C or talos ui --stop.
`

func main() {
	args := os.Args[1:]
	if filepath.Base(os.Args[0]) == "commit-msg" && os.Getenv("TALOS_COAUTHOR") != "" {
		os.Exit(commitMessage(args))
	}
	if len(args) == 1 && args[0] == "_watch" {
		os.Exit(control.Watch())
	}
	// A foreground driver owns its signals: TERM normally means stop after
	// this pass, not cancellation of a provider write in progress.
	if len(args) > 0 && args[0] == "run" && !controlCommand(args[1:]) {
		os.Exit(run(context.Background(), args, os.Stdout, os.Stderr))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, args, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, usage)
		return 0
	}
	switch args[0] {
	case "version", "--version", "config", "agents", "vcs", "events", "ui", "settings", "run", "status", "template",
		"summary", "cost", "scoreboard", "retro", "quality", "score", "bench", "evidence", "replay", "effectiveness", "queue",
		"env", "docs-gate", "test-audit", "map", "doctor", "tunnel", "git-credential", "github-app",
		"state", "prompt", "gate", "lease", "claim", "next", "done", "criteria", "worktree", "sweep", "post-merge", "verify":
	default:
		fmt.Fprintf(stderr, "talos: unknown command %q\n", args[0])
		fmt.Fprint(stderr, usage)
		return 2
	}
	for _, arg := range args[1:] {
		if arg == "--" {
			break
		}
		if arg == "--help" || arg == "-h" {
			fmt.Fprint(stdout, usage)
			return 0
		}
	}
	switch args[0] {
	case "template":
		if len(args) == 2 && filepath.Base(args[1]) == args[1] && strings.HasSuffix(args[1], ".md") {
			body, err := fs.ReadFile(talos.Assets(), "templates/comments/"+args[1])
			if err != nil {
				fmt.Fprintln(stderr, "talos: unknown comment template")
				return 1
			}
			if _, err := stdout.Write(body); err != nil {
				return 1
			}
			return 0
		}
	case "status":
		if len(args) == 1 || len(args) == 2 && args[1] == "--line" {
			runStatus(ctx, os.Stdin, stdout)
			return 0
		}
	case "version", "--version":
		if len(args) == 1 {
			fmt.Fprintln(stdout, version)
			return 0
		}
	case "config":
		return runConfig(ctx, args[1:], stdout, stderr)
	case "agents":
		return runAgents(ctx, args[1:], stdout, stderr)
	case "vcs":
		return runVCS(ctx, args[1:], os.Stdin, stdout, stderr)
	case "env", "docs-gate":
		return runContextCommand(ctx, args, stdout, stderr)
	case "map":
		return runMap(ctx, args[1:], stdout, stderr)
	case "tunnel", "doctor":
		return runTunnel(ctx, args, stdout, stderr)
	case "git-credential", "github-app":
		return runCredentials(ctx, args, os.Stdin, stdout, stderr)
	case "test-audit":
		return runPipeline(ctx, append([]string{"criteria"}, args...), stdout, stderr)
	case "run":
		return runDriver(ctx, args[1:], stdout, stderr)
	case "state", "prompt", "gate", "lease", "claim", "next", "done", "criteria", "worktree", "sweep", "post-merge", "verify", "queue":
		return runPipeline(ctx, args, stdout, stderr)
	case "quality":
		return runQuality(ctx, args[1:], stdout, stderr)
	case "summary", "cost", "scoreboard", "retro", "score", "bench", "evidence", "replay", "effectiveness":
		return runReport(ctx, args, stdout, stderr)
	case "events":
		if len(args) > 1 {
			switch args[1] {
			case "retro":
				return runReport(ctx, args, stdout, stderr)
			case "cost", "scoreboard", "replay", "effectiveness":
				return runReport(ctx, args[1:], stdout, stderr)
			case "path", "list", "tail", "note", "import-usage":
				return runEventLog(ctx, args[1:], os.Stdin, stdout, stderr)
			}
		}
		if len(args) == 3 && args[1] == "summary" && args[2] != "" && !strings.HasPrefix(args[2], "-") {
			if err := summarize(args[2], stdout); err != nil {
				fmt.Fprintln(stderr, "events:", err)
				return 1
			}
			return 0
		}
	case "ui", "settings":
		return runUI(ctx, args, stdout, stderr)
	}
	fmt.Fprint(stderr, usage)
	return 2
}

func configLoadError(stderr io.Writer, err error) int {
	var refusal *config.Error
	if errors.As(err, &refusal) {
		// The detailed message can include profile names or invalid values.
		fmt.Fprintln(stderr, "config:", refusal.Reason)
		return refusal.ExitCode
	}
	fmt.Fprintln(stderr, "config:", err)
	return config.ExitUnreadable
}

func loadConfig(ctx context.Context, env []string, stderr io.Writer, requireComplete bool) (*config.Config, int) {
	cfg, err := config.Load(ctx, ".", env)
	if err != nil {
		return nil, configLoadError(stderr, err)
	}
	if layers := cfg.LoadErrors(); len(layers) != 0 {
		fmt.Fprintf(stderr, "config: unreadable configuration: %s\n", strings.Join(layers, ", "))
		if requireComplete {
			return nil, config.ExitUnreadable
		}
	}
	return cfg, 0
}

func runConfig(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	verb, rest := args[0], args[1:]
	var key string
	var originOnly, profiles bool
	switch verb {
	case "show", "--show":
		for i, arg := range rest {
			switch {
			case arg == "--origin-only" && !originOnly:
				originOnly = true
			case arg == "--profiles" && !profiles:
				profiles = true
			case i == len(rest)-1 && !strings.HasPrefix(arg, "-"):
				key = arg
			default:
				fmt.Fprintln(stderr, "usage: talos config show [--origin-only] [--profiles] [KEY-PREFIX]")
				return 2
			}
		}
	case "explain", "get", "--has":
		if len(rest) != 1 || rest[0] == "" || strings.HasPrefix(rest[0], "-") {
			fmt.Fprintf(stderr, "usage: talos config %s KEY\n", verb)
			return 2
		}
		key = rest[0]
	case "validate", "--dump":
		if len(rest) != 0 {
			fmt.Fprintf(stderr, "usage: talos config %s\n", verb)
			return 2
		}
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}

	if verb == "--has" {
		cfg, err := config.LoadFileLayers(ctx, ".", os.Environ())
		if err != nil {
			return configLoadError(stderr, err)
		}
		present, err := cfg.Has(key)
		if err != nil {
			return configLoadError(stderr, err)
		}
		if !present {
			return 1
		}
		return 0
	}

	cfg, code := loadConfig(ctx, nil, stderr, verb == "validate")
	if code != 0 {
		return code
	}
	var err error
	switch {
	case verb == "validate":
		_, err = fmt.Fprintln(stdout, "config: valid")
	case verb == "explain":
		err = explain(cfg, key, stdout)
	case verb == "get":
		text, _ := cfg.Text(key)
		_, err = io.WriteString(stdout, text)
	case verb == "--dump":
		err = cfg.Dump(stdout)
	case profiles && key == "":
		err = cfg.ShowWithProfiles(stdout, originOnly)
	default:
		err = cfg.Show(stdout, key, originOnly)
	}
	if err != nil {
		fmt.Fprintln(stderr, "config:", err)
		return 1
	}
	return 0
}

func explain(cfg *config.Config, key string, out io.Writer) error {
	// Show owns redaction and origin formatting. Its filter is a prefix,
	// but an explanation must never include a sibling or a child key.
	var rows bytes.Buffer
	if err := cfg.Show(&rows, key, false); err != nil {
		return err
	}
	for row := range bytes.Lines(rows.Bytes()) {
		name, _, _ := bytes.Cut(row, []byte{'\t'})
		if string(name) == key {
			_, err := out.Write(row)
			return err
		}
	}
	return errors.New("unknown configuration key")
}

func count(value any) (uint64, bool) {
	switch n := value.(type) {
	case json.Number:
		u, err := strconv.ParseUint(string(n), 10, 64)
		return u, err == nil
	case float64:
		return uint64(n), n >= 0 && n < 1<<64 && float64(uint64(n)) == n
	case int64:
		return uint64(n), n >= 0
	case int:
		return uint64(n), n >= 0
	default:
		return 0, false
	}
}

type tokenTotal struct {
	sum      uint64
	recorded int
}

func (t *tokenTotal) add(value any) error {
	if n, ok := count(value); ok {
		if n > ^uint64(0)-t.sum {
			return errors.New("token total exceeds uint64")
		}
		t.sum += n
		t.recorded++
	}
	return nil
}

func (t tokenTotal) String() string {
	if t.recorded == 0 {
		return "unrecorded"
	}
	return strconv.FormatUint(t.sum, 10)
}

func summarize(path string, out io.Writer) error {
	rows, malformed, err := events.Read(path)
	if err != nil {
		return err
	}
	var tokens, cache tokenTotal
	for _, row := range rows {
		if err := tokens.add(row["tokens"]); err != nil {
			return err
		}
		if err := cache.add(row["cache_read_tokens"]); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(out, "events=%d malformed=%d tokens=%s tokens_unrecorded=%d cache_read_tokens=%s cache_unrecorded=%d\n",
		len(rows), malformed, tokens, len(rows)-tokens.recorded, cache, len(rows)-cache.recorded)
	return err
}

func runUI(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	settingsPage := args[0] == "settings"
	home := os.Getenv("TALOS_HOME")
	if home == "" && os.Getenv("HOME") != "" {
		home = filepath.Join(os.Getenv("HOME"), ".talos")
	}
	if !settingsPage && len(args) == 2 {
		switch args[1] {
		case "--stop", "--install-service", "--uninstall-service":
			if !filepath.IsAbs(home) || os.Getenv("TALOS_RESULT_READONLY") == "1" || os.Getenv("TALOS_DISPATCH_ID") != "" || os.Getenv("TALOS_RUN_PID") != "" || os.Getenv("TALOS_ROLE") != "" {
				fmt.Fprintln(stderr, "ui: operator context required")
				return 1
			}
			if args[1] != "--stop" {
				return runUIService(ctx, args[1] == "--install-service", stdout, stderr)
			}
			if err := dashboard.StopUI(ctx, home, stdout); err != nil {
				fmt.Fprintln(stderr, "ui:", err)
				return 1
			}
			return 0
		}
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	repo := flags.String("repo", ".", "project checkout")
	service := false
	if !settingsPage {
		flags.BoolVar(&service, "service", false, "run as the user's dashboard service")
	}
	flags.SetOutput(stderr)
	var path, port string
	edit := flags.Bool("edit", settingsPage, "allow authenticated settings saves and lane control")
	noOpen := flags.Bool("no-open", false, "print the local URL without launching a browser")
	flags.Func("events", "event log file", func(s string) error {
		if s == "" || strings.HasPrefix(s, "-") {
			return errors.New("expected a file path")
		}
		path = s
		return nil
	})
	flags.Func("port", "loopback port (0-65535)", func(s string) error {
		n, err := strconv.ParseUint(s, 10, 16)
		if err != nil {
			return errors.New("expected a port from 0 to 65535")
		}
		port = strconv.FormatUint(n, 10)
		return nil
	})
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: talos ui [--events FILE] [--port N] [--edit] [--no-open]")
		return 2
	}
	dir, err := filepath.Abs(*repo)
	if err != nil || *repo == "" || strings.HasPrefix(*repo, "-") {
		return 2
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		fmt.Fprintln(stderr, "ui: expected a directory")
		return 1
	}
	env := lanes.GitEnv(os.Environ())
	if port == "" {
		port = "0"
		global, err := config.LoadGlobal(ctx, dir, env)
		if err != nil {
			return configLoadError(stderr, err)
		}
		if value, ok := global.Get("dashboard.port"); ok && (global.Origin("dashboard.port") != "default" || value != nil && value != "") {
			n, valid := count(value)
			if !valid || n < 1024 || n > 65535 {
				fmt.Fprintln(stderr, "ui: dashboard.port must be an integer 1024-65535")
				return 3
			}
			port = strconv.FormatUint(n, 10)
		}
	}
	if path == "" {
		cfg, err := config.Load(ctx, dir, env)
		if err == nil {
			configured, _ := cfg.Text("events.path")
			path, err = checkoutLog(ctx, dir, env, configured)
		}
		if err != nil && !settingsPage && !service {
			fmt.Fprintln(stderr, "ui:", err)
			return 1
		}
	}
	options := dashboard.Options{Dir: dir, Env: env, AllowWrites: *edit, SettingsPage: settingsPage, Managed: true, Service: service}
	if !service && !*noOpen && os.Getenv("TALOS_SETTINGS_NO_OPEN") != "1" {
		options.OpenURL = func(link string) {
			opener := "/usr/bin/xdg-open"
			if runtime.GOOS == "darwin" {
				opener = "/usr/bin/open"
			}
			// Never resolve a program on a project-provided PATH with the
			// bootstrap credential in its argv. Headless hosts get the URL too.
			cmd := exec.CommandContext(ctx, opener, link)
			if cmd.Start() == nil {
				go cmd.Wait()
			}
		}
	}
	if err := dashboard.Serve(ctx, "127.0.0.1:"+port, path, stdout, options); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(stderr, "ui:", err)
		return 1
	}
	return 0
}

func checkoutLog(ctx context.Context, dir string, env []string, path string) (string, error) {
	// A bare repository also has a common directory, but is not a checkout.
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--path-format=absolute", "--git-common-dir", "--is-inside-work-tree")
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.Output()
	common, inside := strings.CutSuffix(string(out), "\ntrue\n")
	if err != nil || !inside || !filepath.IsAbs(common) {
		return "", errors.New("run inside a Git checkout or supply --events FILE")
	}
	if filepath.IsAbs(path) {
		return path, nil
	}
	path = filepath.Clean(path)
	if !filepath.IsLocal(path) || path == "." {
		return "", errors.New("invalid events.path: expected a file inside the Git common directory")
	}
	root, err := os.OpenRoot(common)
	if err != nil {
		return "", err
	}
	defer root.Close()
	// Do not follow an escaping symlink, but let Watch wait for a new log.
	if _, err := root.Stat(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return filepath.Join(common, path), nil
}
