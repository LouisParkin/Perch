package perch

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// shortCalls sends Perch-built prompts to the Local model or a Cloud slot as
// the Router decides, keeping the per-route usage for the Stage report.
type shortCalls struct {
	config   machineConfig
	endpoint *localEndpoint
	options  Options
	base     StageRequest
	claude   string
	runDir   string
	state    *runState
	redact   func(string) string
	routes   []string
	calls    map[string]int
	usage    map[string]*Usage
	elapsed  map[string]time.Duration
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

func newShortCalls(config machineConfig, endpoint *localEndpoint, options Options, base StageRequest, runDir string, state *runState, redact func(string) string) *shortCalls {
	return &shortCalls{config: config, endpoint: endpoint, options: options, base: base, claude: filepath.Dir(base.ConfigDirectory),
		runDir: runDir, state: state, redact: redact, calls: map[string]int{}, usage: map[string]*Usage{}, elapsed: map[string]time.Duration{}}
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

// routing is the short call as the Router sees it.
func (c shortCall) routing() Call {
	return Call{Stage: c.stage, Ticket: c.ticket, Prompt: &Prompt{Chars: len(c.prompt), MaxTokens: c.maxTokens}}
}

// standIn makes a Stage's Perch-built short call in place of its Skill run
// when r offers the Local model and the built call fits, and has write
// record the checked reply. build's ok is false when no short call is
// possible. done is false when the Stage runs its Skill at the returned
// route.
func (s *shortCalls) standIn(ctx context.Context, r Route, build func() (shortCall, bool, error), write func(reply string) error) (Route, bool, error) {
	if !r.Offer {
		return r, false, nil
	}
	c, ok, err := build()
	if err != nil || !ok {
		return r, false, err
	}
	if r = route(c.routing(), s.endpoint.routing()); !r.Short {
		return r, false, nil
	}
	reply, r, ok, err := s.onLocal(ctx, c, r)
	if err != nil || !ok {
		return r, false, err
	}
	return r, true, write(reply)
}

// onLocal makes a short call r sends to the Local model. It returns ok with
// a reply that passed its check; otherwise the route the call takes next,
// recorded as an Escalation unless the endpoint stopped answering.
func (s *shortCalls) onLocal(ctx context.Context, c shortCall, r Route) (string, Route, bool, error) {
	local, err := s.local(ctx, c)
	if err != nil {
		return "", r, false, err
	}
	if local.failure == nil && c.check(local.reply) {
		return local.reply, r, true, nil
	}
	if errors.Is(local.failure, errLocalUnavailable) {
		r, _ = r.Next(Unavailable, "")
		return "", r, false, nil
	}
	reason := "failed check: " + s.redact(firstLine(local.reply))
	if local.failure != nil {
		reason = s.redact(local.failure.Error())
	}
	r, failure := r.Next(Failed, reason)
	s.state.Escalations = append(s.state.Escalations, *failure)
	return "", r, false, nil
}

// call returns the reply to one short prompt, from the Cloud slot when the
// Local model is not routed or fails.
func (s *shortCalls) call(ctx context.Context, c shortCall) (string, error) {
	name, r := c.name, route(c.routing(), s.endpoint.routing())
	if r.Short {
		reply, next, ok, err := s.onLocal(ctx, c, r)
		if err != nil || ok {
			return reply, err
		}
		r = next
		name += "-" + r.Slot
	}
	request := s.base
	request.Stage, request.Slot, request.Cloud = c.stage, r.Slot, s.config.slot(r.Slot)
	request.ConfigDirectory = filepath.Join(s.claude, name)
	request.Prompt = c.prompt
	start := s.options.Clock.Now()
	turn, err := s.options.Runner.Start(ctx, request)
	s.tally(r.Label, turn.Usage, s.options.Clock.Now().Sub(start))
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

// local makes the Local call; err is fatal to the Run.
func (s *shortCalls) local(ctx context.Context, c shortCall) (localResult, error) {
	local, err := s.endpoint.call(ctx, c.prompt, c.maxTokens)
	if local.sent {
		if !errors.Is(local.failure, errLocalUnavailable) {
			s.tally(routeLocal+" "+s.state.Local.Model, local.reply.Usage, local.elapsed)
			s.state.LocalCalls++
			s.state.LocalUsage.add(local.reply.Usage)
		}
		if err := recordTurn(s.runDir, c.name, Turn{Transcript: local.reply.Transcript, Usage: local.reply.Usage}, s.state, s.redact); err != nil {
			return localResult{}, err
		}
	}
	if err != nil {
		return localResult{}, err
	}
	return localResult{reply: local.reply.Text, failure: local.failure}, nil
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
	// The run report states the avoided spend, once.
	return fmt.Sprintf("Local endpoint: %d calls, %d input tokens, %d output tokens.\n",
		state.LocalCalls, state.LocalUsage.Input, state.LocalUsage.Output)
}
