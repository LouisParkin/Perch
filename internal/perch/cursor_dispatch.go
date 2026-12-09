package perch

import (
	"context"
	"fmt"
	"os"
)

// RunnerDeps injects backends for tests. Production uses Runner().
type RunnerDeps struct {
	Claude *ClaudeRunner
	// Cursor, when non-nil, is used for every cursor-api-key Stage call.
	// Production leaves it nil and builds an unexported cursorRunner per call.
	Cursor StageRunner
	// NewCursor builds the Cursor backend for a call when Cursor is nil.
	// Tests set it to point at an httptest fake bridge without abusing Cloud fields.
	NewCursor func(token string, request StageRequest) StageRunner
}

// dispatchRunner routes each Stage call to the right backend:
// cursor-api-key → cursorRunner, api-key/bedrock → ClaudeRunner.
type dispatchRunner struct {
	deps RunnerDeps
}

// Runner returns the production StageRunner: a dispatcher that sends
// cursor-api-key calls to the unexported Cursor backend and everything else
// to the Claude Code runner.
func Runner() StageRunner {
	return RunnerFrom(RunnerDeps{Claude: &ClaudeRunner{}})
}

// RunnerFrom returns a StageRunner with the given backends. Tests inject a
// ClaudeRunner fake and/or NewCursor pointing at an httptest bridge.
func RunnerFrom(deps RunnerDeps) StageRunner {
	if deps.Claude == nil {
		deps.Claude = &ClaudeRunner{}
	}
	return &dispatchRunner{deps: deps}
}

func (d *dispatchRunner) Start(ctx context.Context, request StageRequest) (Turn, error) {
	runner, err := d.pick(request)
	if err != nil {
		return Turn{}, err
	}
	return runner.Start(ctx, request)
}

func (d *dispatchRunner) Continue(ctx context.Context, request StageRequest, session, answer string) (Turn, error) {
	runner, err := d.pick(request)
	if err != nil {
		return Turn{}, err
	}
	return runner.Continue(ctx, request, session, answer)
}

func (d *dispatchRunner) pick(request StageRequest) (StageRunner, error) {
	switch request.Cloud.Auth {
	case "cursor-api-key":
		if d.deps.Cursor != nil {
			return d.deps.Cursor, nil
		}
		token := os.Getenv(request.Cloud.APIKeyEnv)
		if token == "" {
			return nil, fmt.Errorf("credential environment variable %s is empty", request.Cloud.APIKeyEnv)
		}
		if d.deps.NewCursor != nil {
			return d.deps.NewCursor(token, request), nil
		}
		return &cursorRunner{token: token}, nil
	case "api-key", "bedrock":
		return d.deps.Claude, nil
	case "":
		if request.Slot == routeLocal {
			return d.deps.Claude, nil
		}
		return nil, fmt.Errorf("no Cloud auth method set for slot %q", request.Slot)
	default:
		return nil, fmt.Errorf("unsupported Cloud authentication method %q", request.Cloud.Auth)
	}
}
