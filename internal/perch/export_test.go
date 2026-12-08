package perch

import (
	"context"
	"encoding/json"
	"errors"
)

// RunTier exposes a Run's Lease interface to the tests in perch_test, which
// hold the Colibri, Local endpoint and Clock fakes.
type RunTier struct {
	config   machineConfig
	state    runState
	endpoint *localEndpoint
}

// OpenRunTier opens the Tier of a resumed Run whose state.json holds state, or
// of a new Run when state is empty. Close it even when err is set.
func OpenRunTier(ctx context.Context, options Options, state string) (*RunTier, error) {
	config, err := loadConfig(options.ConfigFile)
	if err != nil {
		return nil, err
	}
	if err := openLocal(&config, options); err != nil {
		return nil, err
	}
	tier := &RunTier{config: config}
	if state != "" {
		if err := json.Unmarshal([]byte(state), &tier.state); err != nil {
			return tier, err
		}
	}
	tier.endpoint, err = openTier(ctx, config, options, config.redactor(), &tier.state)
	return tier, err
}

func (t *RunTier) Close(ctx context.Context) error { return closeLocal(ctx, t.config) }

func (t *RunTier) Lease(ctx context.Context) (*LocalLease, func(), error) {
	return t.endpoint.lease(ctx)
}

// LocalCall is a short call's outcome; Lost says the endpoint was lost.
type LocalCall struct {
	Text    string
	Sent    bool
	Lost    bool
	Failure error
}

func (t *RunTier) Call(ctx context.Context, prompt string, maxTokens int) (LocalCall, error) {
	call, err := t.endpoint.call(ctx, prompt, maxTokens)
	return LocalCall{Text: call.reply.Text, Sent: call.sent, Lost: errors.Is(call.failure, errLocalUnavailable), Failure: call.failure}, err
}

// LocalRouting mirrors localRouting.
type LocalRouting = localRouting

func (t *RunTier) Routing() LocalRouting { return t.endpoint.routing() }

// State is the Run's state.json.
func (t *RunTier) State() string {
	data, err := json.Marshal(t.state)
	if err != nil {
		panic(err)
	}
	return string(data)
}

var DefuseMentions = defuseMentions
