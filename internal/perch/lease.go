package perch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

// tierMeasurement is the Tier a Run took when it started. state.Local is the
// only copy of it, and localEndpoint the only writer of Unavailable.
type tierMeasurement struct {
	localMeasurement
	// Unavailable is why the endpoint was lost; it stays set for the Run.
	Unavailable string `json:"unavailable,omitempty"`
}

// localEndpoint is the Run's Local endpoint, held to the Tier measurement in
// state.Local. Losing the endpoint moves the rest of the Run to the
// cloud-only Tier, which is routing, not an error or an Escalation.
type localEndpoint struct {
	config   *localConfig
	adapter  endpointAdapter
	state    *runState
	terminal Terminal
	clock    Clock
	redact   func(string) string
}

// endpointAdapter is what differs between a managed and an external Local
// endpoint. want is the Tier measurement the endpoint must still serve; nil
// checks only that it answers.
type endpointAdapter interface {
	// hold keeps the endpoint up until release.
	hold(ctx context.Context, want *localMeasurement) (release func(), err error)
	// probe checks a running endpoint.
	probe(ctx context.Context, want *localMeasurement) error
}

func newEndpointAdapter(config *localConfig) endpointAdapter {
	if config.managed != nil {
		return managedAdapter{config.managed}
	}
	return externalAdapter{config}
}

// managedAdapter checks what the managed colibri serves each time it starts.
type managedAdapter struct{ colibri *managedColibri }

func (a managedAdapter) hold(ctx context.Context, want *localMeasurement) (func(), error) {
	return a.colibri.use(ctx, want)
}

func (managedAdapter) probe(context.Context, *localMeasurement) error { return nil }

type externalAdapter struct{ config *localConfig }

func (externalAdapter) hold(context.Context, *localMeasurement) (func(), error) {
	return func() {}, nil
}

func (a externalAdapter) probe(ctx context.Context, want *localMeasurement) error {
	model, contextLength, err := identify(ctx, a.config)
	if err != nil {
		return err
	}
	if want != nil && (model != want.Model || contextLength != want.Context) {
		return fmt.Errorf("%s now serves %s with a %d-token context, not the measured %s with a %d-token context",
			a.config.name(), model, contextLength, want.Model, want.Context)
	}
	return nil
}

// openTier binds the Run to the Local endpoint. On a new Run it takes or
// reloads the Tier measurement into state; on resume it checks state.Local
// against the endpoint. It returns nil, the cloud-only Tier, when the machine
// config has no Local endpoint.
func openTier(ctx context.Context, config machineConfig, options Options, redact func(string) string, state *runState) (*localEndpoint, error) {
	// A resumed Run keeps its Tier measurement; one that lost state.json takes a new one.
	resumed := state.Tier != ""
	if !resumed {
		if err := measureTier(ctx, config, options, redact, state); err != nil {
			return nil, err
		}
	}
	if config.Local == nil {
		if state.Local == nil || state.Local.Unavailable != "" {
			return nil, nil
		}
		state.Local.Unavailable = "the machine config no longer has a Local endpoint"
		return nil, options.Terminal.Show("Local endpoint: " + state.Local.Unavailable + "; this Run uses the cloud-only Tier.\n")
	}
	e := &localEndpoint{config: config.Local, adapter: newEndpointAdapter(config.Local), state: state,
		terminal: options.Terminal, clock: options.Clock, redact: redact}
	if !resumed || !e.available() {
		return e, nil
	}
	if err := e.adapter.probe(ctx, &state.Local.localMeasurement); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return e, e.lose(err, "this Run")
	}
	return e, nil
}

// measureTier starts a Run's state with the Local endpoint's Tier, measured
// now if the endpoint changed since perch init.
func measureTier(ctx context.Context, config machineConfig, options Options, redact func(string) string, state *runState) error {
	state.Tier = tierCloudOnly
	if config.Local == nil {
		return nil
	}
	// A measured managed colibri starts when a Local call first needs it.
	if saved, ok := loadMeasurement(); ok && saved.Managed && config.Local.managed != nil {
		saved.URL, saved.Tier = "", config.Local.Thresholds.tier(saved)
		state.Tier, state.Local = saved.Tier, &tierMeasurement{localMeasurement: saved}
		return options.Terminal.Show(redact("Local endpoint: " + saved.String() + "\n"))
	}
	acquired, err := acquireLocal(ctx, config.Local, options.Clock, false)
	if err != nil {
		return err
	}
	if acquired.Unavailable != nil {
		return options.Terminal.Show(redact("Local endpoint: " + acquired.unavailableStatus(config.Local) + "; this Run uses the cloud-only Tier.\n"))
	}
	state.Tier, state.Local = acquired.Tier, &tierMeasurement{localMeasurement: acquired.localMeasurement}
	return options.Terminal.Show(redact("Local endpoint: " + acquired.String() + "\n"))
}

func (e *localEndpoint) available() bool {
	return e != nil && e.state.Local != nil && e.state.Local.Unavailable == ""
}

// lose moves the rest of the Run to the cloud-only Tier; rest names what
// moves in the notice.
func (e *localEndpoint) lose(err error, rest string) error {
	e.state.Local.Unavailable = e.redact(err.Error())
	return e.terminal.Show(e.redact(fmt.Sprintf(
		"Local endpoint became unavailable (%s); %s uses the cloud-only Tier.\n", e.state.Local.Unavailable, rest)))
}

// lease holds the endpoint for one agent run until release. A nil lease is
// the cloud-only Tier; release is never nil and must be called once.
func (e *localEndpoint) lease(ctx context.Context) (*LocalLease, func(), error) {
	none := func() {}
	if r := e.routing(); !r.Available || r.Tier == tierCloudOnly {
		return nil, none, nil
	}
	release, err := e.hold(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, none, ctx.Err()
		}
		return nil, none, e.lose(err, "the rest of the Run")
	}
	token := e.config.token
	if token == "" && e.config.APIKeyEnv != "" {
		token = os.Getenv(e.config.APIKeyEnv)
	}
	return &LocalLease{URL: e.config.URL, Model: e.state.Local.Model, Token: token}, release, nil
}

// hold holds the endpoint once it still serves the Tier measurement.
func (e *localEndpoint) hold(ctx context.Context) (func(), error) {
	measured := &e.state.Local.localMeasurement
	release, err := e.adapter.hold(ctx, measured)
	if err != nil {
		return nil, err
	}
	if err := e.adapter.probe(ctx, measured); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// localCall is one short call to the measured model.
type localCall struct {
	reply   localReply
	elapsed time.Duration
	// sent says a request reached the endpoint, so its transcript is recorded.
	sent bool
	// failure is errLocalUnavailable when the endpoint was lost (already
	// recorded and shown); otherwise a deadline, a 4xx or a truncated reply.
	failure error
}

// call sends one short prompt to the measured model within the time budget
// plus the decode time of maxTokens. err is ctx.Err() or a Terminal failure;
// localCall is filled in either way.
func (e *localEndpoint) call(ctx context.Context, prompt string, maxTokens int) (localCall, error) {
	if !e.available() {
		return localCall{failure: errLocalUnavailable}, nil
	}
	measured := &e.state.Local.localMeasurement
	release, err := e.hold(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return localCall{}, ctx.Err()
		}
		return localCall{failure: fmt.Errorf("%w: %v", errLocalUnavailable, err)}, e.lose(err, "the rest of the Run")
	}
	defer release()
	deadline := e.config.TimeBudget.Duration + time.Duration(float64(maxTokens)/measured.Decode*float64(time.Second))
	callCtx, cancel := context.WithTimeout(ctx, deadline)
	start := e.clock.Now()
	reply, failure := message(callCtx, e.config, measured.Model, prompt, maxTokens)
	result := localCall{reply: reply, elapsed: e.clock.Now().Sub(start), sent: true, failure: failure}
	expired := errors.Is(callCtx.Err(), context.DeadlineExceeded) || result.elapsed > deadline
	cancel()
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	switch {
	case expired:
		result.failure = fmt.Errorf("deadline of %s exceeded", deadline.Round(time.Second))
	case errors.Is(failure, errLocalUnavailable):
		return result, e.lose(failure, "the rest of the Run")
	case failure == nil && reply.Truncated:
		result.failure = fmt.Errorf("reply cut off at the %d-token limit", maxTokens)
	}
	return result, nil
}

// localRouting is what the Router reads of the endpoint. Tier is the Run's
// measured Tier; Available is false once the endpoint is lost.
type localRouting struct {
	Tier       string
	Available  bool
	Model      string
	Prefill    float64
	Decode     float64
	Context    int
	TimeBudget time.Duration
}

func (e *localEndpoint) routing() localRouting {
	if e == nil {
		return localRouting{Tier: tierCloudOnly}
	}
	r := localRouting{Tier: e.state.Tier, Available: e.available(), TimeBudget: e.config.TimeBudget.Duration}
	if m := e.state.Local; m != nil {
		r.Model, r.Prefill, r.Decode, r.Context = m.Model, m.Prefill, m.Decode, m.Context
	}
	return r
}
