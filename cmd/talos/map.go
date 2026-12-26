package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/benmarte/talos/internal/engine"
	"github.com/benmarte/talos/internal/projectmap"
	"github.com/benmarte/talos/internal/router"
)

func runMap(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	refresh := len(args) == 1 && args[0] == "--refresh"
	forget := len(args) == 2 && args[0] == "--forget"
	if len(args) != 0 && !refresh && !forget {
		return pipelineStop(stdout, "usage", 2)
	}
	if os.Getenv("TALOS_RESULT_READONLY") == "1" {
		return pipelineStop(stdout, "result-readonly", 1)
	}
	fail := func(err error) int {
		if ctx.Err() != nil {
			return pipelineStop(stdout, "interrupted", 130)
		}
		if errors.Is(err, projectmap.ErrUnknown) {
			return pipelineStop(stdout, "usage", 2)
		}
		// Never forward a provider response, origin, path or config value.
		if strings.HasPrefix(err.Error(), "registry refused:") || errors.Is(err, projectmap.ErrBusy) {
			fmt.Fprintln(stderr, "talos-map:", err)
		}
		return pipelineStop(stdout, "map-failed", 1)
	}
	if ctx.Err() != nil {
		return fail(ctx.Err())
	}
	env := os.Environ()
	home := projectmap.Home(env)
	if forget {
		if err := projectmap.Forget(home, args[1]); err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "forgot="+args[1])
		return 0
	}
	// Validate before config.Load can use a registry slug to pick a project
	// layer. The writer repeats this check under its lock after a refresh.
	if _, err := projectmap.Entries(home); err != nil {
		return fail(err)
	}
	env = append(env, "TALOS_PROFILE_RUNNER_OPTIONAL=1")
	if refresh {
		env = append(env, "TALOS_MAP_REFRESH=1", "TALOS_SPRINT_CALLER=")
	}
	cfg, code := loadConfig(ctx, env, stderr, true)
	if code != 0 {
		return pipelineStop(stdout, "config-unreadable", 1)
	}
	// The provider answers first. A failed collect is what the operator must
	// hear about, also where this checkout has no page to draw yet.
	var state *router.State
	var e *engine.Engine
	if refresh {
		var err error
		e, err = engine.Open(ctx, ".", env, cfg, func(line string) { fmt.Fprintln(stderr, line) })
		if err != nil {
			return pipelineStop(stdout, "state-unavailable", 1)
		}
		state, err = e.Collect(ctx, 0)
		if err != nil {
			if ctx.Err() != nil {
				return fail(ctx.Err())
			}
			if note := engine.CollectNote("map", err); note != "" {
				fmt.Fprintln(stderr, note)
			}
			if stop := router.StopFor(err); stop != nil && stop.Reason == router.StopStateUnavailable {
				return stateFailure(stdout, err)
			}
			return pipelineStop(stdout, "state-unavailable", 1)
		}
	}
	project, err := projectmap.Resolve(ctx, ".", env, cfg)
	if err != nil {
		return fail(err)
	}
	if refresh {
		if err = refreshMap(ctx, project, state, e.Provider.Do, stderr); err != nil {
			return fail(err)
		}
	}
	path, err := project.Publish(ctx, true)
	if errors.Is(err, projectmap.ErrBusy) && path != "" {
		fmt.Fprintln(stderr, "talos-map:", err)
	} else if err != nil {
		return fail(err)
	}
	fmt.Fprintln(stdout, "map="+path)
	return 0
}

// A collect has already read and cached the available issue titles. Only a
// missing one warrants a second list. Incomplete remote history never erases
// the previous successful read or changes the active driver's run record.
func refreshMap(ctx context.Context, p *projectmap.Project, state *router.State, read func(context.Context, string, []string, []byte) ([]byte, error), stderr io.Writer) error {
	if err := projectmap.Update(ctx, p.StateDir(), state.JSON(), nil, nil); err != nil {
		return err
	}
	since := time.Unix(stateNow(), 0).UTC().AddDate(0, 0, -7).Format(time.DateOnly)
	merged, err := read(ctx, "list-merged-prs", []string{"--since", since}, nil)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var records []json.RawMessage
	if err != nil || json.Unmarshal(merged, &records) != nil || records == nil {
		fmt.Fprintln(stderr, "warn reason=merged-unavailable")
	} else if err = projectmap.Update(ctx, p.StateDir(), nil, merged, nil); err != nil {
		return err
	}
	if p.MissingTitles(state) {
		data, err := read(ctx, "list-issues", []string{"--no-body"}, nil)
		var list []json.RawMessage
		if err == nil && json.Unmarshal(data, &list) == nil {
			titles := make([]router.IssueTitle, 0, len(list))
			for _, raw := range list {
				var item struct {
					Number, ID int
					Title      string
				}
				if json.Unmarshal(raw, &item) != nil {
					continue
				}
				if item.Number == 0 {
					item.Number = item.ID
				}
				if item.Number > 0 && item.Title != "" {
					titles = append(titles, router.IssueTitle{Issue: item.Number, Title: item.Title})
				}
			}
			p.StoreTitles(ctx, titles)
		}
	}
	return ctx.Err()
}
