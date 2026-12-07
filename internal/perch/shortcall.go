package perch

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
)

// shortCalls sends Perch-built prompts to the Local model or a Cloud slot as
// the Router decides, charging each to the Ledger.
type shortCalls struct {
	config   machineConfig
	endpoint *localEndpoint
	options  Options
	base     StageRequest
	claude   string
	ledger   *Ledger
	redact   func(string) string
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

func newShortCalls(config machineConfig, endpoint *localEndpoint, options Options, base StageRequest, ledger *Ledger, redact func(string) string) *shortCalls {
	return &shortCalls{config: config, endpoint: endpoint, options: options, base: base, claude: filepath.Dir(base.ConfigDirectory),
		ledger: ledger, redact: redact}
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
	local, err := s.local(ctx, c, r)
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
	return "", r, false, s.ledger.Escalate(failure)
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
	request.transcript, request.short = name, true
	turn, err := s.options.Runner.Start(ctx, request)
	return turn.Text, err
}

// localResult is a Local call's reply, or why it failed.
type localResult struct {
	reply   string
	failure error
}

// local makes the Local call, charged to the Ledger with r; err is fatal to
// the Run.
func (s *shortCalls) local(ctx context.Context, c shortCall, r Route) (localResult, error) {
	var local localCall
	var fatal error
	_, err := s.ledger.Charge(ctx, Charge{Stage: c.stage, Route: r, Short: true, Transcript: c.name}, func(float64) (Turn, error) {
		local, fatal = s.endpoint.call(ctx, c.prompt, c.maxTokens)
		turn := Turn{Text: local.reply.Text, Usage: local.reply.Usage, Transcript: local.reply.Transcript}
		switch {
		case !local.sent:
			return turn, errUncharged
		case errors.Is(local.failure, errLocalUnavailable):
			return turn, local.failure
		}
		return turn, nil
	})
	if ledgerFailed(err) {
		return localResult{}, err
	}
	if fatal != nil {
		return localResult{}, fatal
	}
	return localResult{reply: local.reply.Text, failure: local.failure}, nil
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}
