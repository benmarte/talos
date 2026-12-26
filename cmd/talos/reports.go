package main

import (
	"context"
	"io"
	"os"

	"github.com/benmarte/talos/internal/analytics"
	"github.com/benmarte/talos/internal/config"
	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/lanes"
)

func runReport(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return reportWithQuality(ctx, args, stdout, stderr, analytics.QualityState{}, "")
}

func reportWithQuality(ctx context.Context, args []string, stdout, stderr io.Writer, quality analytics.QualityState, expected string) int {
	if len(args) == 0 {
		return pipelineStop(stdout, "usage", 2)
	}
	// Explicit snapshots and suite validation are independent of the local
	// profile, checkout, provider and orchestrator transcript.
	var source engine.ReportSource
	source.Quality = quality
	if args[0] != "replay" && args[0] != "effectiveness" {
		source.Dir = "."
		source.Env = lanes.GitEnv(os.Environ())
		source.LoadConfig = func() (*config.Config, int) {
			cfg, code := loadConfig(ctx, source.Env, stderr, true)
			if code == 0 && expected != "" {
				if sum, err := qualityConfig(cfg); err != nil || sum != expected {
					return nil, 1
				}
			}
			return cfg, code
		}
	}
	return source.Run(ctx, args, stdout, stderr)
}
