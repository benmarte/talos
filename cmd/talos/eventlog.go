package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/events"
	"github.com/benmarte/talos/internal/lanes"
)

const eventLogUsage = `Usage: talos events path
       talos events list [--issue N] [--role R] [--event E] [--last K] [--json]
       talos events tail [--issue N] [--role R] [--event E] [--last K] [--json] [--follow|-f]
       talos events note --issue N [--pr M] --kind spec-revised|approval-posted|unblocked|relabelled|code-pushed [--body-file F|-]
       talos events import-usage (--transcript F... | --session-dir D... | --projects-dir D...) [--since DATE] [--repo owner/name] [--dry-run]`

type eventArgs struct {
	verb         string
	filter       events.Filter
	json, follow bool
	issue, pr    *int64
	kind, body   string
	usage        events.UsageSources
}

func parseEventArgs(args []string) (a eventArgs, err error) {
	if len(args) == 0 {
		return a, errors.New("missing verb")
	}
	a.verb = args[0]
	read := a.verb == "list" || a.verb == "tail"
	note, usage := a.verb == "note", a.verb == "import-usage"
	if !read && !note && !usage && a.verb != "path" {
		return a, errors.New("unknown verb")
	}
	if a.verb == "tail" {
		a.filter.Last = 20
	}
	for i := 1; i < len(args); i++ {
		key := args[i]
		switch {
		case read && key == "--json":
			a.json = true
			continue
		case a.verb == "tail" && (key == "--follow" || key == "-f"):
			a.follow = true
			continue
		case usage && key == "--dry-run":
			a.usage.DryRun = true
			continue
		}
		i++
		if i == len(args) || args[i] == "" || strings.HasPrefix(args[i], "--") {
			if slices.Contains([]string{"--issue", "--pr", "--role", "--event", "--last", "--kind", "--body-file", "--repo", "--since", "--transcript", "--session-dir", "--projects-dir"}, key) {
				return a, fmt.Errorf("%s needs a value", key)
			}
			return a, fmt.Errorf("unknown option '%s'", key)
		}
		value := args[i]
		switch {
		case read && key == "--event":
			a.filter.Kinds = []string{value}
		case read && key == "--role":
			a.filter.Role = value
		case read && key == "--last":
			n, err := strconv.ParseUint(value, 10, strconv.IntSize-1)
			if err != nil {
				return a, errors.New("--last must be a non-negative integer")
			}
			a.filter.Last = int(n)
		case (read || note) && key == "--issue", note && key == "--pr":
			n, err := strconv.ParseUint(value, 10, 63)
			if err != nil {
				return a, fmt.Errorf("%s must be digits only", key)
			}
			if key == "--pr" {
				a.pr = events.Count(int64(n))
			} else {
				a.issue = events.Count(int64(n))
				a.filter.Issue = value
			}
		case note && key == "--kind":
			a.kind = value
		case note && key == "--body-file":
			a.body = value
		case usage && key == "--repo":
			a.usage.Repos = append(a.usage.Repos, value)
		case usage && key == "--since":
			a.usage.Since = value
		case usage && key == "--transcript":
			a.usage.Transcripts = append(a.usage.Transcripts, value)
		case usage && key == "--session-dir":
			a.usage.Sessions = append(a.usage.Sessions, value)
		case usage && key == "--projects-dir":
			a.usage.Projects = append(a.usage.Projects, value)
		default:
			return a, fmt.Errorf("unknown option '%s'", key)
		}
	}
	if note && !slices.Contains([]string{"spec-revised", "approval-posted", "unblocked", "relabelled", "code-pushed"}, a.kind) {
		return a, errors.New("--kind must be one of spec-revised, approval-posted, unblocked, relabelled, code-pushed")
	}
	if note && a.issue == nil {
		return a, errors.New("note needs --issue")
	}
	if usage {
		err = a.usage.Validate()
	}
	return a, err
}

func runEventLog(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
		fmt.Fprintln(stdout, eventLogUsage)
		return 0
	}
	bad := func(err error) int {
		fmt.Fprintln(stderr, "pipeline-events:", err)
		fmt.Fprintln(stderr, eventLogUsage)
		return 2
	}
	a, err := parseEventArgs(args)
	if err != nil {
		return bad(err)
	}
	write := a.verb == "note" || a.verb == "import-usage" && !a.usage.DryRun
	if write && (os.Getenv("TALOS_RESULT_READONLY") == "1" || os.Getenv("TALOS_DISPATCH_ID") != "" || os.Getenv("TALOS_RUN_PID") != "" || os.Getenv("TALOS_ROLE") != "" || os.Getenv("TALOS_RESULT_CONTEXT") != "") {
		return pipelineStop(stdout, "result-readonly", 1)
	}
	if ctx.Err() != nil {
		return 130
	}
	env := lanes.GitEnv(os.Environ())
	if a.verb == "import-usage" {
		home := os.Getenv("TALOS_HOME")
		if home == "" && os.Getenv("HOME") != "" {
			home = filepath.Join(os.Getenv("HOME"), ".talos")
		}
		// The launching checkout's override must not apply to a registered project.
		env = slices.DeleteFunc(env, func(s string) bool { return strings.HasPrefix(s, "PIPELINE_CONFIG=") })
		resolve := func(root, file string) string {
			local := env
			if file != "" {
				local = append(env, "PIPELINE_CONFIG="+file)
			}
			cfg, err := config.Load(ctx, root, local)
			if err != nil || len(cfg.LoadErrors()) != 0 {
				return ""
			}
			if enabled, _ := cfg.Text("events.enabled"); enabled != "true" {
				return ""
			}
			configured, _ := cfg.Text("events.path")
			path, err := checkoutLog(ctx, root, local, configured)
			if err != nil {
				return ""
			}
			return path
		}
		counts, err := a.usage.Import(ctx, home, resolve)
		if ctx.Err() != nil {
			return 130
		}
		if err != nil {
			return bad(err)
		}
		if _, err := fmt.Fprintln(stdout, counts); err != nil {
			return 1
		}
		return 0
	}
	var note events.Event
	if a.verb == "note" {
		note, err = events.HandNote(a.kind, a.issue, a.pr, "", "", "", time.Now())
		if err != nil {
			return bad(err)
		}
		body, err := events.NoteBody(a.body, stdin)
		if err != nil {
			return bad(errors.New("--body-file must be a readable regular file or -"))
		}
		if body != "" {
			note, _ = events.HandNote(a.kind, a.issue, a.pr, "", "", body, time.Now())
		}
	}
	cfg, code := loadConfig(ctx, env, stderr, true)
	if code != 0 {
		return code
	}
	if note != nil {
		if enabled, _ := cfg.Text("events.enabled"); enabled != "true" {
			return 0
		}
		repo, _ := cfg.Text("repo")
		if repo == "" {
			repo, _ = cfg.Text("vcs.repo")
		}
		note["repo"] = repo
	}
	configured, _ := cfg.Text("events.path")
	path, err := checkoutLog(ctx, ".", env, configured)
	if err == nil {
		switch a.verb {
		case "path":
			_, err = fmt.Fprintln(stdout, path)
		case "note":
			err = events.Append(ctx, path, note)
		default:
			err = events.Display(ctx, path, a.filter, a.json, a.follow, stdout, stderr)
		}
	}
	if ctx.Err() != nil {
		return 130
	}
	if err != nil {
		fmt.Fprintln(stderr, "events:", err)
		if note == nil {
			return 1
		}
	}
	return 0
}
