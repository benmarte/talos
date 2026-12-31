package engine

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/benmarte/talos"
	"github.com/benmarte/talos/internal/prompt"
	"github.com/benmarte/talos/internal/provider"
	"github.com/benmarte/talos/internal/router"
)

// The install path is text in the prompt, never a source of role instructions.
// In particular a PR's own scripts/ or templates/ cannot replace the install.
func (e *Engine) scriptsDir() (string, error) {
	home := envValue(e.Env, "TALOS_HOME")
	if home == "" {
		if user := envValue(e.Env, "HOME"); user != "" {
			home = filepath.Join(user, ".talos")
		} else {
			binary, err := os.Executable()
			if err != nil {
				return "", err
			}
			home = filepath.Dir(binary)
		}
	}
	return filepath.Join(home, "scripts"), nil
}

func promptCap(env []string, name string) int {
	n, err := strconv.ParseUint(envValue(env, name), 10, 63)
	if err != nil {
		return 0 // renderer default
	}
	return int(n)
}

type promptClient struct{ gate prompt.Client }

func (c promptClient) Do(ctx context.Context, verb string, args []string, stdin []byte) ([]byte, error) {
	if verb == "pr-checks-required" {
		// Looking for a failure excerpt must not requeue an Azure policy.
		args = append(args, "--no-requeue")
	}
	return c.gate.Do(ctx, verb, args, stdin)
}

// Render returns the stage task and its evidence. Recording a dispatch and
// choosing a runner are separate driver operations, never effects of rendering.
func (e *Engine) Render(ctx context.Context, request prompt.Request) (*prompt.Result, error) {
	switch request.Role {
	case "reviewer", "security", "adversarial":
		// Bind the same key as a driver's dispatch, so that the approval of a
		// review done by hand can be carried over too. A review whose inputs
		// cannot be read gets no key, and its approval holds for one head.
		if request.ReviewKey == "" && request.ResultContext == "" && request.ReviewIdentity == "" && request.PR > 0 && request.Issue > 0 {
			if identity, err := e.liveIdentity(ctx, request.Issue, request.Role); err == nil {
				request.ReviewIdentity = identity
			}
		}
	}
	rendered, err := e.render(ctx, request, nil)
	if err != nil {
		return nil, err
	}
	scripts, err := e.scriptsDir()
	if err != nil {
		return nil, err
	}
	program, err := os.Executable()
	if err != nil {
		return nil, err
	}
	// A manually consumed prompt outlives this process. Refer to embedded
	// templates through the executable, not a deleted stage directory.
	rendered.Prompt = []byte(nativeTask(nativeCommands(program, scripts, ""), rendered.Prompt))
	return rendered, nil
}

// Capture the exact design input used by this render, not a later issue
// revision observed when the developer returns.
func (e *Engine) render(ctx context.Context, request prompt.Request, designDoc *[]byte) (*prompt.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	policy, err := router.PolicyFromLookup(e.routeLookup)
	if err != nil {
		return nil, err
	}
	o, err := router.RouteOptionsFromLookup(e.routeLookup)
	if err != nil {
		return nil, err
	}
	if request.Role == router.StageQA && request.PR > 0 && (request.Shape == "" || request.Shape == prompt.First) && request.QA == nil {
		d, err := e.Decisions(ctx, request.Issue)
		if err != nil {
			return nil, err
		}
		request.QA = &prompt.QAPolicy{ReadyGateLocal: d.ReadyGate == "qa-local", CIParallel: d.ParallelCI, QueueCandidate: d.QueueCI == "candidate"}
	}
	scripts, err := e.scriptsDir()
	if err != nil {
		return nil, err
	}
	client := promptClient{e.Gate}
	pilot := router.Router{Policy: policy, Options: o, Reads: e.routeReads()}
	renderer, err := prompt.New(prompt.Options{
		Files: talos.Assets(), Client: client, Config: e.Config.Get,
		Repo: NewRepository(e.Dir, e.Env), DefaultBranch: e.Base,
		ScriptsDir: scripts, Checkout: e.Dir,
		ChangeMaxBytes: promptCap(e.Env, "TALOS_PROMPT_CHANGE_MAX_BYTES"),
		GuideMaxBytes:  promptCap(e.Env, "TALOS_PROMPT_GUIDE_MAX_BYTES"),
		Pilot:          pilot.PilotTriage,
		Applies: func(_ context.Context, stage string, doc []byte) (bool, error) {
			return policy.StageApplies(stage, doc)
		},
		Design: func(ctx context.Context, issue int, gate string) ([]byte, error) {
			if gate == "pm" {
				gate = "1"
			}
			doc, err := client.Do(provider.WithDesignReview(ctx, gate), "view-issue", []string{strconv.Itoa(issue), "--spec"}, nil)
			if err == nil && designDoc != nil && issue == request.Issue {
				*designDoc = doc
			}
			return doc, err
		},
	})
	if err != nil {
		return nil, err
	}
	if e.Warn != nil {
		ctx = provider.WithNotices(ctx, func(line string) {
			// The prompt itself says how the checks stand.
			if !strings.HasPrefix(line, "pr-checks-required: ") {
				e.Warn(line)
			}
		})
	}
	return renderer.Render(provider.WithDesignReview(ctx, "0"), request)
}
