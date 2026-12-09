package perch

import (
	"context"
	"fmt"
	"os"
)

// dispatchRunner routes each Stage call to the right backend:
// cursor-api-key → cursorRunner, api-key/bedrock → ClaudeRunner.
type dispatchRunner struct {
	claude *ClaudeRunner
}

// Runner returns the production StageRunner: a dispatcher that sends
// cursor-api-key calls to the unexported Cursor backend and everything else
// to the Claude Code runner.
func Runner() StageRunner {
	return &dispatchRunner{claude: &ClaudeRunner{}}
}

// RunnerFrom returns a StageRunner using the given ClaudeRunner for
// api-key/bedrock calls. Tests inject fakes through it.
func RunnerFrom(claude *ClaudeRunner) StageRunner {
	return &dispatchRunner{claude: claude}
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
		token := os.Getenv(request.Cloud.APIKeyEnv)
		if token == "" {
			return nil, fmt.Errorf("credential environment variable %s is empty", request.Cloud.APIKeyEnv)
		}
		return &cursorRunner{
			baseURL: cursorBridgeURL(request),
			token:   token,
		}, nil
	case "api-key", "bedrock":
		return d.claude, nil
	case "":
		if request.Slot == routeLocal {
			return d.claude, nil
		}
		return nil, fmt.Errorf("no Cloud auth method set for slot %q", request.Slot)
	default:
		return nil, fmt.Errorf("unsupported Cloud authentication method %q", request.Cloud.Auth)
	}
}

// cursorBridgeURL returns the bridge URL for a request. In production this
// will come from the bridge process's ready line; for now, tests inject it
// through the CloudSlotConfig or the cursorRunner directly.
func cursorBridgeURL(request StageRequest) string {
	// In tests, the URL is passed through the Region field as a workaround.
	// In production, the bridge process reports its URL on its ready line.
	if request.Cloud.Region != "" {
		return request.Cloud.Region
	}
	return "http://127.0.0.1:43581"
}
