package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/benmarte/talos/internal/board"
	"github.com/benmarte/talos/internal/provider"
)

var (
	ownerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	allDigits = regexp.MustCompile(`^[0-9]+$`)
)

// runBootstrap prepares a tracker for the pipeline. Both commands write with
// the operator's credentials, so neither may be started by a stage.
func runBootstrap(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "bootstrap-labels" && args[0] != "bootstrap-board" {
		fmt.Fprintln(stderr, "usage: talos bootstrap-labels [OWNER/REPO] | bootstrap-board [OWNER [PROJECT]]")
		return 2
	}
	verb, rest := args[0], args[1:]
	if !operatorContext() {
		fmt.Fprintln(stderr, verb+": operator context required")
		return 1
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "%s: %s\n", verb, strings.TrimPrefix(strings.TrimPrefix(err.Error(), "provider: "), "board: "))
		return provider.ExitCode(err)
	}
	var owner string
	var project int64
	if verb == "bootstrap-board" {
		var ok bool
		if owner, project, ok = boardTarget(rest); !ok {
			fmt.Fprintln(stderr, "usage: talos bootstrap-board [OWNER [PROJECT] | OWNER/PROJECT]")
			return 2
		}
	} else if len(rest) > 1 || len(rest) == 1 && strings.Count(rest[0], "/") != 1 {
		fmt.Fprintln(stderr, "usage: talos bootstrap-labels [OWNER/REPO]")
		return 2
	}
	dir, err := os.Getwd()
	if err != nil {
		return fail(err)
	}
	env := pipelineEnvironment(false)
	cfg, code := loadConfig(ctx, env, stderr, true)
	if code != 0 {
		return code
	}
	client, err := provider.Open(ctx, dir, env, cfg)
	if err != nil {
		return fail(err)
	}
	if verb == "bootstrap-labels" {
		repo := ""
		if len(rest) == 1 {
			repo = rest[0]
		}
		err = client.BootstrapLabels(ctx, repo, stdout)
	} else {
		var b *board.Board
		if b, err = board.New(dir, env, cfg, client); err == nil {
			err = b.Bootstrap(ctx, owner, project, stdout, stderr)
		}
	}
	if err != nil {
		return fail(err)
	}
	return 0
}

// boardTarget accepts OWNER, OWNER PROJECT and the script's OWNER/PROJECT, where
// either side may be empty to keep the configured value. A lone number could be
// either one, and the wrong guess would write to somebody else's board.
func boardTarget(args []string) (owner string, project int64, ok bool) {
	var number string
	switch len(args) {
	case 0:
		return "", 0, true
	case 1:
		var split bool
		owner, number, split = strings.Cut(args[0], "/")
		if args[0] == "/" || !split && allDigits.MatchString(owner) {
			return "", 0, false
		}
	case 2:
		if owner, number = args[0], args[1]; number == "" {
			return "", 0, false
		}
	default:
		return "", 0, false
	}
	if owner != "" && !ownerName.MatchString(owner) || owner == "" && number == "" {
		return "", 0, false
	}
	if number != "" {
		n, err := strconv.ParseInt(number, 10, 32)
		if err != nil || n <= 0 || strconv.FormatInt(n, 10) != number {
			return "", 0, false
		}
		project = n
	}
	return owner, project, true
}
