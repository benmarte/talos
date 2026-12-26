package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/landwork"
	"github.com/benmarte/talos/internal/router"
)

func runMergebase(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintln(stderr, "pipeline-mergebase:", err)
		if errors.Is(err, landwork.ErrNotMechanical) {
			return 3
		}
		return 1
	}
	usage := errors.New("usage: talos mergebase <PR> [--union-paths <glob,glob,...>] | --union-list | --generated-list | --regenerate <dir> <PR>")
	if len(args) == 0 {
		return fail(usage)
	}
	var dir, override string
	list := len(args) == 1 && (args[0] == "--union-list" || args[0] == "--generated-list")
	generated := args[0] == "--generated-list" || args[0] == "--regenerate"
	var pr int
	if !list {
		number := args[0]
		if args[0] == "--regenerate" {
			if len(args) != 3 || strings.TrimSpace(args[1]) == "" {
				return fail(usage)
			}
			dir, number = args[1], args[2]
		} else {
			for i := 1; i < len(args); i += 2 {
				if args[i] != "--union-paths" || i+1 >= len(args) {
					return fail(usage)
				}
				override = args[i+1]
			}
		}
		var err error
		if pr, err = router.ParseIssue(number); err != nil {
			return fail(usage)
		}
		if os.Getenv("TALOS_RESULT_READONLY") == "1" || os.Getenv("TALOS_RESULT_CONTEXT") != "" || os.Getenv("TALOS_ROLE") != "" || os.Getenv("TALOS_DISPATCH_ID") != "" {
			return fail(errors.New("result-readonly"))
		}
	}
	env := pipelineEnvironment(true)
	cfg, code := loadConfig(ctx, env, stderr, true)
	if code != 0 {
		return 1
	}
	warn := func(line string) { fmt.Fprintln(stderr, line) }
	policy, err := landwork.Resolve(cfg, override, generated, warn)
	if err != nil {
		return fail(err)
	}
	if list {
		if _, err := fmt.Fprintf(stdout, "%s\n", engine.JSONLine(policy.Paths())); err != nil {
			return fail(err)
		}
		return 0
	}
	if generated && len(policy.Paths()) == 0 {
		return fail(errors.New("merge.generated_paths and merge.generate_command are not both set"))
	}
	e, err := engine.Open(ctx, ".", env, cfg, warn)
	if err != nil {
		return fail(err)
	}
	if generated {
		if err := e.RegenerateCandidate(ctx, dir, pr, policy); err != nil {
			return fail(err)
		}
		return 0
	}
	r, err := e.Mergebase(ctx, pr, policy)
	if err != nil {
		return fail(err)
	}
	if _, err := fmt.Fprintf(stdout, "pipeline-mergebase: merged %s into %s (mechanical union: %s) and pushed\nhead=%s\n", r.Base, r.Branch, r.Notes, r.Head); err != nil {
		return fail(err)
	}
	return 0
}
