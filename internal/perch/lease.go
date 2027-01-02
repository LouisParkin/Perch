package perch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"time"
)

// tierMeasurement is the Tier a Run took when it started for one Local
// endpoint. localEndpoint is the only writer of Unavailable.
type tierMeasurement struct {
	localMeasurement
	// Unavailable is why the endpoint was lost; it stays set for the Run.
	Unavailable string `json:"unavailable,omitempty"`
}

// localEndpoint is one Local endpoint for the Run, held to its Tier
// measurement. Losing it moves only the Local slots on that endpoint to Cloud
// slots, which is routing, not an error or an Escalation.
type localEndpoint struct {
	name     string
	config   *localConfig
	adapter  endpointAdapter
	state    *runState
	run      *localRun
	terminal Terminal
	clock    Clock
	redact   func(string) string
}

// localRun is the Run's Local endpoints and Local slot bindings.
type localRun struct {
	config   machineConfig
	general  localSlotBinding
	coder    localSlotBinding
	byName   map[string]*localEndpoint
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

// openTier binds the Run to its Local endpoints. On a new Run it snapshots
// each endpoint's Tier; on resume it checks the measurements. It returns nil
// when the machine config has no Local endpoint.
func openTier(ctx context.Context, config machineConfig, options Options, redact func(string) string, state *runState) (*localRun, error) {
	resumed := state.Tier != ""
	if !resumed {
		if err := measureLocalEndpoints(ctx, config, options, redact, state); err != nil {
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
	general, coder, err := config.localSlots()
	if err != nil {
		return nil, err
	}
	lr := &localRun{
		config: config, general: general, coder: coder, state: state,
		terminal: options.Terminal, clock: options.Clock, redact: redact,
		byName: map[string]*localEndpoint{},
	}
	for name, cfg := range config.localEndpoints {
		lr.byName[name] = &localEndpoint{
			name: name, config: cfg, adapter: newEndpointAdapter(cfg), state: state, run: lr,
			terminal: options.Terminal, clock: options.Clock, redact: redact,
		}
	}
	if !resumed {
		return lr, nil
	}
	for _, ep := range lr.byName {
		if !ep.available() {
			continue
		}
		m := ep.measurement()
		if m == nil {
			continue
		}
		if err := ep.adapter.probe(ctx, &m.localMeasurement); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err := ep.lose(err, "this Run"); err != nil {
				return lr, err
			}
		}
	}
	return lr, nil
}

// measureLocalEndpoints snapshots each Local endpoint's Tier at Run start.
func measureLocalEndpoints(ctx context.Context, config machineConfig, options Options, redact func(string) string, state *runState) error {
	state.Tier = tierCloudOnly
	state.Local, state.LocalEndpoints = nil, nil
	if config.Local == nil {
		return nil
	}
	general, coder, err := config.localSlots()
	if err != nil {
		return err
	}
	multi := len(config.localEndpoints) > 1 || general.Endpoint != coder.Endpoint
	names := make([]string, 0, len(config.localEndpoints))
	for name := range config.localEndpoints {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		cfg := config.localEndpoints[name]
		m, notice, err := snapshotEndpoint(ctx, cfg, options, multi, name)
		if err != nil {
			return err
		}
		if notice != "" {
			if err := options.Terminal.Show(redact(notice)); err != nil {
				return err
			}
		}
		if multi {
			if state.LocalEndpoints == nil {
				state.LocalEndpoints = map[string]*tierMeasurement{}
			}
			state.LocalEndpoints[name] = m
		}
		if name == general.Endpoint && m != nil {
			state.Local, state.Tier = m, m.Tier
		}
	}
	// When the only endpoint was unavailable at start, leave Local nil (same as
	// pre-#129) so resume does not probe an empty measurement and print a loss.
	return nil
}

func snapshotEndpoint(ctx context.Context, cfg *localConfig, options Options, multi bool, name string) (*tierMeasurement, string, error) {
	if saved, ok := loadMeasurement(); ok && saved.Managed && cfg.managed != nil {
		saved.URL, saved.Tier = "", cfg.Thresholds.tier(saved)
		m := &tierMeasurement{localMeasurement: saved}
		return m, endpointNotice(name, multi, saved.String()), nil
	}
	acquired, err := acquireLocal(ctx, cfg, options.Clock, false)
	if err != nil {
		return nil, "", err
	}
	if acquired.Unavailable != nil {
		status := acquired.unavailableStatus(cfg) + "; this Run uses the cloud-only Tier."
		if !multi {
			// Legacy single endpoint: match main — no state.Local until a real measure.
			return nil, endpointNotice(name, multi, status), nil
		}
		m := &tierMeasurement{
			localMeasurement: localMeasurement{URL: cfg.URL, Managed: cfg.managed != nil, Tier: tierCloudOnly},
			Unavailable:      acquired.unavailableStatus(cfg),
		}
		return m, endpointNotice(name, multi, status), nil
	}
	m := &tierMeasurement{localMeasurement: acquired.localMeasurement}
	return m, endpointNotice(name, multi, acquired.String()), nil
}

func endpointNotice(name string, multi bool, body string) string {
	if multi {
		return fmt.Sprintf("Local endpoint %q: %s\n", name, body)
	}
	return "Local endpoint: " + body + "\n"
}

func (lr *localRun) singleEndpoint() bool {
	return lr == nil || (len(lr.byName) == 1 && lr.general.Endpoint == lr.coder.Endpoint)
}

func (lr *localRun) routing() localRouting {
	if lr == nil {
		return localRouting{Tier: tierCloudOnly}
	}
	return lr.slotRouting(lr.general)
}

func (lr *localRun) routingImplement() localRouting {
	if lr == nil {
		return localRouting{Tier: tierCloudOnly}
	}
	return lr.slotRouting(lr.coder)
}

func (lr *localRun) slotRouting(binding localSlotBinding) localRouting {
	if lr == nil {
		return localRouting{Tier: tierCloudOnly}
	}
	ep := lr.byName[binding.Endpoint]
	if ep == nil {
		return localRouting{Tier: tierCloudOnly}
	}
	// Route on the model the endpoint actually serves (#55). Config slot models
	// name what managed swap will load later (#57 Q7); until then they must not
	// override the measured model or easy Tickets can hit a Local model that does not take them.
	return ep.routing()
}

func (lr *localRun) lease(ctx context.Context, stage string) (*LocalLease, func(), error) {
	if lr == nil {
		return nil, func() {}, nil
	}
	ep := lr.byName[lr.general.Endpoint]
	if stage == "implement" {
		ep = lr.byName[lr.coder.Endpoint]
	}
	if ep == nil {
		return nil, func() {}, nil
	}
	return ep.lease(ctx)
}

func (lr *localRun) call(ctx context.Context, prompt string, maxTokens int) (localCall, error) {
	if lr == nil {
		return localCall{failure: errLocalUnavailable}, nil
	}
	ep := lr.byName[lr.general.Endpoint]
	if ep == nil {
		return localCall{failure: errLocalUnavailable}, nil
	}
	return ep.call(ctx, prompt, maxTokens)
}

func (e *localEndpoint) measurement() *tierMeasurement {
	if e == nil || e.state == nil {
		return nil
	}
	if e.state.LocalEndpoints != nil {
		if m := e.state.LocalEndpoints[e.name]; m != nil {
			return m
		}
	}
	if e.run == nil || e.state.Local == nil {
		return nil
	}
	if e.name == e.run.general.Endpoint || e.name == e.run.coder.Endpoint {
		return e.state.Local
	}
	return nil
}

func (e *localEndpoint) available() bool {
	m := e.measurement()
	return e != nil && m != nil && m.Unavailable == ""
}

// lose moves this endpoint's Local slots to Cloud slots for the rest of the
// Run; scope names what moves in the notice ("this Run" or "the rest of the
// Run" on a single Local endpoint).
func (e *localEndpoint) lose(err error, scope string) error {
	msg := e.redact(err.Error())
	if m := e.measurement(); m != nil {
		m.Unavailable = msg
	}
	if e.state.Local != nil && e.run != nil && e.name == e.run.general.Endpoint {
		e.state.Local.Unavailable = msg
	}
	if e.run == nil || e.run.singleEndpoint() {
		return e.terminal.Show(e.redact(fmt.Sprintf(
			"Local endpoint became unavailable (%s); %s uses the cloud-only Tier.\n", msg, scope)))
	}
	return e.terminal.Show(e.redact(fmt.Sprintf(
		`Local endpoint %q became unavailable (%s); Local slots on this endpoint use Cloud slots for the rest of the Run.`+"\n", e.name, msg)))
}

// lease holds the endpoint for one agent run until release. A nil lease is
// when the slot routes to Cloud; release is never nil and must be called once.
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
	m := e.measurement()
	model := ""
	if m != nil {
		model = m.Model
	}
	return &LocalLease{URL: e.config.URL, Model: model, Token: token}, release, nil
}

// hold holds the endpoint once it still serves the Tier measurement.
func (e *localEndpoint) hold(ctx context.Context) (func(), error) {
	m := e.measurement()
	if m == nil {
		return nil, fmt.Errorf("no Tier measurement for Local endpoint %q", e.name)
	}
	measured := &m.localMeasurement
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
	m := e.measurement()
	release, err := e.hold(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return localCall{}, ctx.Err()
		}
		return localCall{failure: fmt.Errorf("%w: %v", errLocalUnavailable, err)}, e.lose(err, "the rest of the Run")
	}
	defer release()
	deadline := e.config.TimeBudget.Duration + time.Duration(float64(maxTokens)/m.Decode*float64(time.Second))
	callCtx, cancel := context.WithTimeout(ctx, deadline)
	start := e.clock.Now()
	reply, failure := message(callCtx, e.config, m.Model, prompt, maxTokens)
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

// localRouting is what the Router reads of one Local slot's endpoint. Tier is
// that endpoint's measured Tier; Available is false once the endpoint is lost.
type localRouting struct {
	Tier       string
	Available  bool
	Model      string
	Prefill    float64
	Decode     float64
	Context    int
	TimeBudget time.Duration
	// Endpoint names the Local endpoint when the Run has more than one.
	Endpoint string
}

func (e *localEndpoint) routing() localRouting {
	if e == nil {
		return localRouting{Tier: tierCloudOnly}
	}
	r := localRouting{Available: e.available(), TimeBudget: e.config.TimeBudget.Duration, Endpoint: e.name}
	if m := e.measurement(); m != nil {
		r.Tier, r.Model, r.Prefill, r.Decode, r.Context = m.Tier, m.Model, m.Prefill, m.Decode, m.Context
		if !e.available() {
			r.Tier = tierCloudOnly
		}
	} else {
		r.Tier = tierCloudOnly
	}
	return r
}
