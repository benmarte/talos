package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/benmarte/talos/internal/tunnel"
)

func runTunnel(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if args[0] == "doctor" && len(args) != 1 {
		return pipelineStop(stdout, "usage", 2)
	}
	// Even verify uses an operator credential to check the local dashboard.
	if os.Getenv("TALOS_RESULT_READONLY") == "1" {
		return pipelineStop(stdout, "result-readonly", 1)
	}
	for _, key := range []string{"TALOS_ROLE", "TALOS_DISPATCH_ID", "TALOS_RESULT_CONTEXT", "TALOS_RUN_PID", "TALOS_RUN_POLICY", "TALOS_RUN_SEAL", "TALOS_RUN_PROJECT", "TALOS_RUN_BASE_BLOB", "TALOS_RUN_DRAFT"} {
		if os.Getenv(key) != "" {
			fmt.Fprintln(stderr, "tunnel: operator context required")
			return 1
		}
	}
	home, root := os.Getenv("HOME"), os.Getenv("TALOS_HOME")
	if root == "" && home != "" {
		root = filepath.Join(home, ".talos")
	}
	return tunnel.Run(ctx, args, home, root, stdout, stderr)
}
