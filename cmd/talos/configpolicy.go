package main

import (
	"context"
	"fmt"
	"io"

	"github.com/benmarte/talos/internal/config"
)

// These reads have their own trust gates. In particular the guard compares
// the original project layer on stdin, not whatever is on disk after a stage.
func runConfigPolicy(ctx context.Context, verb string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	arity := 1
	if verb == "--project-layer" || verb == "--run-check" {
		arity = 0
	}
	if len(args) != arity || arity == 1 && args[0] == "" {
		fmt.Fprint(stderr, usage)
		return 2
	}
	var policy config.RunPolicy
	var err error
	switch verb {
	case "--project-layer":
		data, err := config.ProjectLayer(ctx, ".", nil)
		if err != nil {
			return configLoadError(stderr, err)
		}
		if _, err := stdout.Write(data); err != nil {
			return 1
		}
		return 0
	case "--guard-digest":
		data, err := io.ReadAll(stdin)
		if err != nil {
			return 1
		}
		digest, err := config.GuardDigest(ctx, ".", nil, data, args[0])
		if err != nil {
			return configLoadError(stderr, err)
		}
		if _, err := fmt.Fprintln(stdout, digest); err != nil {
			return 1
		}
		return 0
	case "--pin-run":
		policy, err = config.PinRun(ctx, ".", nil, args[0])
	case "--seal-run":
		policy, err = config.SealRun(ctx, ".", nil, args[0])
	case "--move-run":
		policy, err = config.MoveRun(ctx, ".", nil, args[0])
	case "--run-check":
		err = config.CheckRun(ctx, ".", nil)
	default:
		return 2
	}
	if err != nil {
		return configLoadError(stderr, err)
	}
	if verb != "--run-check" {
		if _, err := fmt.Fprintln(stdout, policy.Seal, policy.Policy); err != nil {
			return 1
		}
	}
	return 0
}
