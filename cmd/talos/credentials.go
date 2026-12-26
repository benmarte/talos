package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/hostauth"
)

func runCredentials(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "git-credential" {
		// Git may add operations. Only get can ever return credentials.
		if len(args) < 2 || args[1] != "get" {
			_, _ = io.Copy(io.Discard, stdin)
			return 0
		}
		if file, ok := stdout.(*os.File); ok {
			if info, err := file.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
				fmt.Fprintln(stderr, "talos: git-credential: refusing terminal output")
				return 1
			}
		}
	} else if len(args) < 2 || args[0] != "github-app" {
		fmt.Fprintln(stderr, "usage: talos github-app create [--name <name>] | token [--repo owner/name] | protect [--repo owner/name | --all] [--yes] | doctor")
		return 2
	}
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "talos: cannot resolve credential directory")
		return 1
	}
	env := pipelineEnvironment(false)
	cfg, err := config.Load(ctx, dir, env)
	if err != nil {
		return configLoadError(stderr, err)
	}
	if args[0] == "github-app" {
		return hostauth.App(ctx, dir, env, cfg, args[1:], stdin, stdout, stderr)
	}
	if err := hostauth.GitCredential(ctx, dir, env, cfg, stdin, stdout); err != nil {
		fmt.Fprintln(stderr, "talos: git-credential:", err)
		return 1
	}
	return 0
}
