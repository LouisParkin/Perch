package perch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const routeLocal = "local"

const (
	// charsPerToken undercounts the ~4 characters per token of English so
	// code and markup are not underestimated.
	charsPerToken = 3
	fitMargin     = 1.25
)

// route is the Router (#8): the Local model or the Cloud slot for a call.
// fits says whether a short prompt fits the time budget.
func route(stage, tier, difficulty string, fits bool) string {
	switch stage {
	case "rate", "deliver":
		if tier != tierCloudOnly && fits {
			return routeLocal
		}
		return "fast"
	case "plan":
		if tier == tierFull {
			return routeLocal
		}
		return "workhorse"
	case "review-standards":
		// The full Tier runs the Skill on Local; the light Tier a short prompt.
		if tier == tierFull || (tier == tierLight && fits) {
			return routeLocal
		}
		return "fast"
	case "implement":
		switch {
		case difficulty == "hard":
			return "frontier"
		case difficulty == "easy" && tier == tierFull:
			return routeLocal
		}
		return "workhorse"
	}
	panic("route: unknown Stage " + stage)
}

// localSnapshot is the Tier a Run took when it started.
type localSnapshot struct {
	localMeasurement
	// Unavailable is why the endpoint stopped answering during the Run.
	Unavailable string `json:"unavailable,omitempty"`
}

func estimateTokens(prompt string) float64 {
	return float64((len(prompt)+charsPerToken-1)/charsPerToken) * fitMargin
}

// shortCalls sends Perch-built prompts to the Local model or a Cloud slot as
// the Router decides, keeping the per-route usage for the Stage report.
type shortCalls struct {
	config  machineConfig
	options Options
	base    StageRequest
	claude  string
	runDir  string
	state   *runState
	redact  func(string) string
	routes  []string
	calls   map[string]int
	usage   map[string]*Usage
	elapsed map[string]time.Duration
}

type shortCall struct {
	stage  string
	name   string
	ticket string
	prompt string
	// maxTokens bounds the Local reply, and with the decode speed its deadline.
	maxTokens int
	// check validates the reply; a Local reply that fails it escalates to the
	// Stage's cloud-only slot.
	check func(string) bool
}

func newShortCalls(config machineConfig, options Options, base StageRequest, runDir string, state *runState, redact func(string) string) *shortCalls {
	return &shortCalls{config: config, options: options, base: base, claude: filepath.Dir(base.ConfigDirectory),
		runDir: runDir, state: state, redact: redact, calls: map[string]int{}, usage: map[string]*Usage{}, elapsed: map[string]time.Duration{}}
}

// runTier is the Run's Tier snapshot, or cloud-only once the Local endpoint
// stopped answering.
func runTier(state *runState) string {
	if state.Local == nil || state.Local.Unavailable != "" {
		return tierCloudOnly
	}
	return state.Tier
}

// localUnavailable moves the rest of the Run to the cloud-only column, which
// is routing, not Escalation.
func localUnavailable(options Options, snapshot *localSnapshot, redact func(string) string, err error) error {
	snapshot.Unavailable = redact(err.Error())
	return options.Terminal.Show(fmt.Sprintf(
		"Local endpoint became unavailable (%s); the rest of the Run uses the cloud-only Tier.\n", snapshot.Unavailable))
}

// localLease holds the Run's Local endpoint for one agent run until release.
// It is nil when the endpoint is unavailable.
func localLease(ctx context.Context, config machineConfig, options Options, state *runState, redact func(string) string) (*LocalLease, func(), error) {
	snapshot := state.Local
	if runTier(state) == tierCloudOnly || config.Local == nil {
		return nil, nil, nil
	}
	release := func() {}
	var err error
	if managed := config.Local.managed; managed != nil {
		release, err = managed.use(ctx)
	} else {
		_, _, err = identify(ctx, config.Local)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, localUnavailable(options, snapshot, redact, err)
	}
	token := config.Local.token
	if token == "" && config.Local.APIKeyEnv != "" {
		token = os.Getenv(config.Local.APIKeyEnv)
	}
	return &LocalLease{URL: config.Local.URL, Model: snapshot.Model, Token: token}, release, nil
}

// fits says whether a short call fits the time budget and, when the endpoint
// reports one, its context.
func (s *shortCalls) fits(c shortCall) bool {
	local := s.state.Local
	if local == nil {
		return false
	}
	tokens := estimateTokens(c.prompt)
	if local.Context > 0 && tokens+float64(c.maxTokens) > float64(local.Context) {
		return false
	}
	return tokens <= s.config.Local.TimeBudget.Seconds()*local.Prefill
}

func (s *shortCalls) tally(route string, usage Usage, elapsed time.Duration) {
	if s.usage[route] == nil {
		s.usage[route] = &Usage{}
		s.routes = append(s.routes, route)
	}
	s.calls[route]++
	s.usage[route].add(usage)
	s.elapsed[route] += elapsed
}

func (s *shortCalls) routesLocal(c shortCall) bool {
	return route(c.stage, runTier(s.state), "", s.fits(c)) == routeLocal
}

// standIn makes a Stage's Perch-built short call in place of its Skill run
// when the Router sends it to the Local model, and has write record the
// checked reply. build's ok is false when no short call is possible; done is
// false when the Stage runs its Skill on the cloud-only slot.
func (s *shortCalls) standIn(ctx context.Context, build func() (shortCall, bool, error), write func(reply string) error) (bool, error) {
	if runTier(s.state) == tierCloudOnly {
		return false, nil
	}
	c, ok, err := build()
	if err != nil || !ok || !s.routesLocal(c) {
		return false, err
	}
	reply, ok, err := s.onLocal(ctx, c)
	if err != nil || !ok {
		return false, err
	}
	return true, write(reply)
}

// onLocal makes a short call the Router sent to the Local model. It returns
// ok with a reply that passed its check; otherwise the call belongs on the
// Stage's cloud-only slot, recorded as an Escalation unless the endpoint
// stopped answering.
func (s *shortCalls) onLocal(ctx context.Context, c shortCall) (string, bool, error) {
	local, err := s.local(ctx, c)
	if err != nil {
		return "", false, err
	}
	if local.failure == nil && c.check(local.reply) {
		return local.reply, true, nil
	}
	if !errors.Is(local.failure, errLocalUnavailable) {
		reason := "failed check: " + s.redact(firstLine(local.reply))
		if local.failure != nil {
			reason = s.redact(local.failure.Error())
		}
		s.state.Escalations = append(s.state.Escalations, failedAttempt{Stage: c.stage, Ticket: c.ticket,
			Slot: routeLocal, Attempt: 1, Reason: reason, Next: route(c.stage, tierCloudOnly, "", false)})
	}
	return "", false, nil
}

// call returns the reply to one short prompt, from the Cloud slot when the
// Local model is not routed or fails.
func (s *shortCalls) call(ctx context.Context, c shortCall) (string, error) {
	name, slot := c.name, route(c.stage, tierCloudOnly, "", false)
	if s.routesLocal(c) {
		reply, ok, err := s.onLocal(ctx, c)
		if err != nil || ok {
			return reply, err
		}
		name += "-" + slot
	}
	request := s.base
	request.Stage, request.Slot, request.Cloud = c.stage, slot, s.config.slot(slot)
	request.ConfigDirectory = filepath.Join(s.claude, name)
	request.Prompt = c.prompt
	start := s.options.Clock.Now()
	turn, err := s.options.Runner.Start(ctx, request)
	s.tally(slot, turn.Usage, s.options.Clock.Now().Sub(start))
	if recordErr := recordTurn(s.runDir, name, turn, s.state, s.redact); recordErr != nil {
		return "", recordErr
	}
	return turn.Text, err
}

// localResult is a Local call's reply, or why it failed.
type localResult struct {
	reply   string
	failure error
}

// local makes the Local call; err is fatal to the Run. An endpoint that stops
// answering moves the rest of the Run to the cloud-only column, which is
// routing, not Escalation.
func (s *shortCalls) local(ctx context.Context, c shortCall) (localResult, error) {
	snapshot := s.state.Local
	if managed := s.config.Local.managed; managed != nil {
		release, err := managed.use(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return localResult{}, ctx.Err()
			}
			return localResult{failure: fmt.Errorf("%w: %v", errLocalUnavailable, err)}, localUnavailable(s.options, snapshot, s.redact, err)
		}
		defer release()
	}
	deadline := s.config.Local.TimeBudget.Duration +
		time.Duration(float64(c.maxTokens)/snapshot.Decode*float64(time.Second))
	callCtx, cancel := context.WithTimeout(ctx, deadline)
	start := s.options.Clock.Now()
	reply, failure := message(callCtx, s.config.Local, snapshot.Model, c.prompt, c.maxTokens)
	elapsed := s.options.Clock.Now().Sub(start)
	expired := errors.Is(callCtx.Err(), context.DeadlineExceeded) || elapsed > deadline
	cancel()
	unavailable := errors.Is(failure, errLocalUnavailable)
	if !unavailable {
		s.tally(routeLocal+" "+snapshot.Model, reply.Usage, elapsed)
		s.state.LocalCalls++
		s.state.LocalUsage.add(reply.Usage)
	}
	if err := recordTurn(s.runDir, c.name, Turn{Transcript: reply.Transcript, Usage: reply.Usage}, s.state, s.redact); err != nil {
		return localResult{}, err
	}
	if ctx.Err() != nil {
		return localResult{}, ctx.Err()
	}
	switch {
	case expired:
		return localResult{failure: fmt.Errorf("deadline of %s exceeded", deadline.Round(time.Second))}, nil
	case unavailable:
		return localResult{failure: failure}, localUnavailable(s.options, snapshot, s.redact, failure)
	}
	if failure == nil && reply.Truncated {
		failure = fmt.Errorf("reply cut off at the %d-token limit", c.maxTokens)
	}
	return localResult{reply: reply.Text, failure: failure}, nil
}

// report is one Stage report line per route, Local first.
func (s *shortCalls) report(stage string) string {
	var b strings.Builder
	for _, local := range []bool{true, false} {
		for _, r := range s.routes {
			if strings.HasPrefix(r, routeLocal+" ") == local {
				b.WriteString(stageReport(stage, r, s.calls[r], *s.usage[r], s.elapsed[r]))
			}
		}
	}
	for _, f := range s.state.Escalations {
		if f.Stage == stage {
			b.WriteString(escalationLine(f))
		}
	}
	return b.String()
}

// escalationLine reports a Local call of a Stage other than implement that
// escalated to the Stage's cloud-only slot.
func escalationLine(f failedAttempt) string {
	call := f.Stage
	if f.Ticket != "" {
		call += " Ticket " + f.Ticket
	}
	return fmt.Sprintf("Escalation: %s on the Local model: %s; escalated to %s\n", call, f.Reason, f.Next)
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}

// localSummary is the Run's Local share, with the Cloud spend it avoided
// estimated at workhorse rates.
func localSummary(config machineConfig, state runState) string {
	if config.Local == nil {
		return ""
	}
	prices, priced := config.price("workhorse")
	summary := fmt.Sprintf("Local endpoint: %d calls, %d input tokens, %d output tokens; ",
		state.LocalCalls, state.LocalUsage.Input, state.LocalUsage.Output)
	if !priced {
		return summary + "avoided spend unknown (set slots.workhorse input_price and output_price).\n"
	}
	avoided := (float64(state.LocalUsage.Input)*prices.input + float64(state.LocalUsage.Output)*prices.output) / 1e6
	return summary + fmt.Sprintf("avoided spend about $%.4f (Local tokens at workhorse rates).\n", avoided)
}
