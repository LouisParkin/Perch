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

// Every runner call has a deadline, and they are all here. A Local short
// call is bounded in lease.call instead, by the time budget plus the decode
// time of its reply.
const (
	// skillDeadline bounds a Skill run: an implement Attempt, a review axis,
	// fix, plan, deliver, and each grill or spec turn.
	skillDeadline = 30 * time.Minute
	// shortDeadline bounds a Perch-built short call on a Cloud slot.
	shortDeadline = 5 * time.Minute
)

// stages is the Stage run (#8): it routes, leases, times, starts or
// continues, charges and classifies each of a Run's model calls, escalates a
// failed Local run and resets before rerunning it. It is the only caller of
// the StageRunner and of Ledger.Charge. Execute builds one per Run.
type stages struct {
	runner  StageRunner
	ledger  *Ledger
	local   *localEndpoint
	config  machineConfig
	base    StageRequest
	options Options
	redact  func(string) string
}

// newStages takes base as the Run's request: its Directory and
// SkillsDirectory, and in ConfigDirectory the directory that holds each
// run's Claude configuration.
func newStages(runner StageRunner, ledger *Ledger, local *localEndpoint, config machineConfig,
	base StageRequest, options Options, redact func(string) string) *stages {
	return &stages{runner: runner, ledger: ledger, local: local, config: config, base: base, options: options, redact: redact}
}

func (s *stages) worktree() string { return s.base.Directory }

// Skill is one Skill run of a Stage. The zero value of every optional field
// is a plain run, checked only for a Done turn.
type Skill struct {
	Stage, Ticket, Prompt string
	// Number numbers an implement Attempt, or a grill or spec turn, in its
	// transcript name.
	Number int
	// Check runs after a Done turn. Its error fails the run, in its own
	// words; refused(why) makes the Outcome Refused, quiet(err) keeps the
	// reply unshown, and fatal(err) stops the Run.
	Check   func(context.Context, Turn) error
	Allowed []string
	// Diff is written before Start and removed after it returns.
	Diff stageDiff
	// Clean are paths, relative to the worktree, that git clean misses, such
	// as an ignored .scratch; they are removed before a rerun.
	Clean []string
	// Checkpoint is where an Attempt resets the worktree before it starts.
	Checkpoint string
	// StandIn builds the Local short call that replaces the Skill when the
	// Route offers one; ok is false when none can be built.
	StandIn func(context.Context) (c shortCall, ok bool, err error)
	// Reply continues the session with the developer's answer.
	Reply *Reply
}

type Reply struct{ Session, Answer string }

// Attempt is how one Skill run at one Route ended. Reason is set for
// Failed and Refused.
type Attempt struct {
	Turn    Turn
	Outcome Outcome
	Reason  string
}

// Failure is a Stage whose Skill run failed on its top rung: Reason is the
// Stage's own wording of why.
type Failure struct{ Stage, Reason string }

func (f *Failure) Error() string { return f.Reason }

// stageRule is how a Stage words a failed Skill run and recovers from it.
// The Stages differ, as they did before the Stage run; #83 tracks making them
// uniform.
type stageRule struct {
	// bare reasons don't name the Stage, and a runner error reads "the Stage
	// runner failed: …".
	bare bool
	// incomplete is the reason for a turn that isn't Done; "" accepts one.
	incomplete string
	// session also counts a turn without a session ID as incomplete.
	session bool
	// showIncomplete shows the reply of an incomplete turn on the top rung.
	// A failed check's reply is shown unless the reason is bare or quiet.
	showIncomplete bool
	// expired is added to the reason when the top rung's deadline passed.
	expired string
	// stopped words the Stage's error from the reason and the worktree. The
	// Stage resets to the commit it started from before stopping.
	stopped string
}

var stageRules = map[string]stageRule{
	"grill":            {incomplete: "incomplete turn or missing session ID", session: true, expired: "; nothing was checkpointed"},
	"spec":             {incomplete: "incomplete turn or missing session ID", session: true, expired: "; nothing was checkpointed"},
	"plan":             {incomplete: "incomplete turn", showIncomplete: true},
	"implement":        {bare: true, incomplete: "incomplete turn"},
	"review-standards": {incomplete: "incomplete turn", showIncomplete: true},
	"review-spec":      {incomplete: "incomplete turn", showIncomplete: true},
	"fix":              {bare: true, incomplete: "incomplete turn", stopped: "fix: %s; the Run stopped at the review Checkpoint in %s"},
	"deliver":          {},
}

type refusalError struct{ why string }

func (r *refusalError) Error() string { return "Refusal: " + r.why }

// refused is a Check's Refusal, which escalates at once below the top rung.
func refused(why string) error { return &refusalError{why} }

type quietError struct{ error }

func (e quietError) Unwrap() error { return e.error }

// quiet is a Check failure whose reply doesn't explain it, so it isn't shown.
func quiet(err error) error { return quietError{err} }

type fatalError struct{ error }

func (e fatalError) Unwrap() error { return e.error }

// fatal is a Check error that stops the Run rather than failing the run.
func fatal(err error) error { return fatalError{err} }

// verdict is a Skill run classified, in this order: the context ended
// (returned as an error), the spending cap, the deadline, the runner's
// error, a turn that isn't Done, and the Check.
type verdict int

const (
	passed verdict = iota
	// unleased: the Local endpoint was lost before the run started.
	unleased
	capped
	timedOut
	runnerFailed
	incomplete
	checkFailed
	refusedRun
)

type ran struct {
	turn    Turn
	verdict verdict
	err     error
}

// Run runs k up its whole Escalation ladder: the stand-in when the Route
// offers one, then the Skill. A failure below the top rung is recorded as an
// Escalation, the worktree is cleaned and reset, and the Skill reruns on the
// next rung; the first run never resets, so work the developer kept on
// resume survives. A failure on the top rung is a *Failure; any other error
// is fatal to the Run.
func (s *stages) Run(ctx context.Context, k Skill) (Turn, error) {
	r := route(Call{Stage: k.Stage}, s.local.routing())
	if r.Offer && k.StandIn != nil {
		var done bool
		var err error
		if r, done, err = s.standIn(ctx, r, k.StandIn); err != nil || done {
			return Turn{}, err
		}
	}
	rule := stageRules[k.Stage]
	from := ""
	if rule.stopped != "" {
		var err error
		if from, err = gitCommand(ctx, s.worktree(), "rev-parse", "HEAD"); err != nil {
			return Turn{}, err
		}
	}
	for {
		v, err := s.try(ctx, r, k)
		if err != nil {
			return v.turn, err
		}
		switch v.verdict {
		case passed:
			return v.turn, nil
		case unleased:
			// The Router only puts Local at the bottom of a ladder with a Cloud
			// rung above it, so dropping it always leaves a slot to run.
			r, _ = r.Next(Unavailable, "")
			continue
		}
		// A run stopped by the spending cap is not a failure and never escalates.
		if r.Top || v.verdict == capped {
			return v.turn, s.stop(ctx, k, v, from)
		}
		outcome := Failed
		if v.verdict == refusedRun {
			outcome = Refused
		}
		next, f := r.Next(outcome, s.reason(k, v))
		if err := s.ledger.Escalate(f); err != nil {
			return v.turn, err
		}
		for _, path := range k.Clean {
			if err := os.RemoveAll(filepath.Join(s.worktree(), path)); err != nil {
				return v.turn, err
			}
		}
		if err := resetToCheckpoint(ctx, s.worktree(), "HEAD"); err != nil {
			return v.turn, err
		}
		r = next
	}
}

// Attempt runs k once at r, for a caller that climbs its own ladder: a lost
// Local endpoint is Unavailable with nothing run, a raised cap is Retry, and
// a cap stop resets to k.Checkpoint and returns the cap's error.
func (s *stages) Attempt(ctx context.Context, r Route, k Skill) (Attempt, error) {
	v, err := s.try(ctx, r, k)
	a := Attempt{Turn: v.turn}
	if err != nil {
		return a, err
	}
	switch v.verdict {
	case passed:
		a.Outcome = Done
	case unleased:
		a.Outcome = Unavailable
	case capped:
		if errors.Is(v.err, errBudgetRaised) {
			a.Outcome = Retry
			return a, nil
		}
		// A budget stop is not a strike: resume reruns the Attempt from its Checkpoint.
		if k.Checkpoint != "" {
			return a, errors.Join(v.err, resetToCheckpoint(ctx, s.worktree(), k.Checkpoint))
		}
		return a, v.err
	case refusedRun:
		a.Outcome, a.Reason = Refused, s.reason(k, v)
	default:
		a.Outcome, a.Reason = Failed, s.reason(k, v)
	}
	return a, nil
}

// Mark makes stage's Checkpoint and shows its report.
func (s *stages) Mark(ctx context.Context, stage string, with ...artefact) error {
	if err := worktreeCheckpoints(s.worktree()).mark(ctx, stage, with...); err != nil {
		return err
	}
	scopes := map[string][]string{"plan": {"plan", "rate"}, "review": {"review-standards", "review-spec"}}[stage]
	if scopes == nil {
		scopes = []string{stage}
	}
	var report strings.Builder
	for _, scope := range scopes {
		report.WriteString(s.ledger.Report(Scope{Stage: scope}).Lines)
	}
	fmt.Fprintf(&report, "Checkpoint: perch/%s (%s).\n", filepath.Base(s.worktree()), stage)
	return s.options.Terminal.Show(report.String())
}

// try is one Skill run at r, holding a Lease for a Local run until the
// runner returns; err is fatal to the Run.
func (s *stages) try(ctx context.Context, r Route, k Skill) (ran, error) {
	var lease *LocalLease
	release := func() {}
	if r.Slot == routeLocal {
		var err error
		if lease, release, err = s.local.lease(ctx); err != nil {
			return ran{}, err
		}
		if lease == nil {
			return ran{verdict: unleased}, nil
		}
	}
	if k.Checkpoint != "" {
		if err := resetToCheckpoint(ctx, s.worktree(), k.Checkpoint); err != nil {
			release()
			return ran{}, err
		}
	}
	turn, expired, err := s.start(ctx, r, k, lease)
	release()
	return s.classify(ctx, k, turn, expired, err)
}

// start writes k's diff file, runs k through the Ledger within
// skillDeadline, and removes the diff file, so no check or Checkpoint sees it.
func (s *stages) start(ctx context.Context, r Route, k Skill, lease *LocalLease) (turn Turn, expired bool, err error) {
	config, transcript := k.names(r)
	request := s.base
	request.Stage, request.Slot, request.Local = k.Stage, r.Slot, lease
	request.Cloud = s.cloudFor(r.Slot)
	request.ConfigDirectory = filepath.Join(s.base.ConfigDirectory, config)
	request.Prompt, request.AllowedCommands = k.Prompt, k.Allowed
	if k.Diff.file != "" {
		path := filepath.Join(s.worktree(), k.Diff.file)
		if err := writeDiffFile(path, k.Diff.diff); err != nil {
			return Turn{}, false, fmt.Errorf("write %s: %w", k.Diff.file, err)
		}
		defer func() {
			if removeErr := os.Remove(path); removeErr != nil {
				err = errors.Join(err, fmt.Errorf("remove %s: %w", k.Diff.file, removeErr))
			}
		}()
	}
	turn, expired, err = s.chargeCloud(ctx, Charge{Stage: k.Stage, Route: r, Transcript: transcript}, &request, skillDeadline,
		func(ctx context.Context, req StageRequest) (Turn, error) {
			if k.Reply != nil {
				return s.runner.Continue(ctx, req, k.Reply.Session, k.Reply.Answer)
			}
			return s.runner.Start(ctx, req)
		})
	return turn, expired, err
}

// cloudFor resolves the Cloud slot config, using Cursor sticky pool state.
func (s *stages) cloudFor(slot string) CloudSlotConfig {
	if slot == "" || slot == routeLocal {
		return CloudSlotConfig{}
	}
	if s.config.Cloud.Auth == "cursor-api-key" {
		return resolveCursorSlot(s.config, s.ledger.state, slot)
	}
	return s.config.slot(slot)
}

// chargeCloud runs a Cloud call through the Ledger. For cursor-api-key pools,
// each sticky candidate is its own Charge so failed advance attempts still
// record usage and reduce the remaining budget before the next model runs.
func (s *stages) chargeCloud(ctx context.Context, c Charge, request *StageRequest, deadline time.Duration,
	run func(context.Context, StageRequest) (Turn, error)) (Turn, bool, error) {
	var expired bool
	once := func(transcript string) (Turn, error) {
		charge := c
		charge.Transcript = transcript
		return s.ledger.Charge(ctx, charge, func(budget float64) (Turn, error) {
			request.MaxBudgetUSD = budget
			request.Cloud = s.cloudFor(request.Slot)
			var turn Turn
			var err error
			turn, expired, err = s.timed(ctx, deadline, func(ctx context.Context) (Turn, error) {
				return run(ctx, *request)
			})
			return turn, err
		})
	}
	if s.config.Cloud.Auth != "cursor-api-key" || request.Slot == "" || request.Slot == routeLocal {
		turn, err := once(c.Transcript)
		return turn, expired, err
	}
	pool := s.config.slotPool(request.Slot)
	limit := len(pool)
	if limit == 0 {
		limit = 1
	}
	var turn Turn
	var err error
	for attempt := 0; attempt < limit; attempt++ {
		transcript := c.Transcript
		if attempt > 0 {
			transcript = fmt.Sprintf("%s-pool%d", c.Transcript, attempt)
		}
		turn, err = once(transcript)
		if !errors.Is(err, errCursorPoolAdvance) {
			return turn, expired, err
		}
		if advErr := advanceCursorPool(s.config, s.ledger.state, request.Slot); advErr != nil {
			return turn, expired, fmt.Errorf("%w (%v)", advErr, err)
		}
		if saveErr := s.ledger.save(); saveErr != nil {
			return turn, expired, saveErr
		}
	}
	return turn, expired, fmt.Errorf("%w: slots.%s", errCursorPoolExhausted, request.Slot)
}

// timed runs call within d. The call expired when the context's deadline
// passed or the Clock says it took longer, as lease.call judges a Local
// short call, so a fake Clock can expire it without waiting.
func (s *stages) timed(ctx context.Context, d time.Duration, call func(context.Context) (Turn, error)) (Turn, bool, error) {
	callCtx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	start := s.options.Clock.Now()
	turn, err := call(callCtx)
	expired := errors.Is(callCtx.Err(), context.DeadlineExceeded) || s.options.Clock.Now().Sub(start) > d
	return turn, expired, err
}

func (s *stages) classify(ctx context.Context, k Skill, turn Turn, expired bool, err error) (ran, error) {
	if ledgerFailed(err) {
		return ran{turn: turn}, err
	}
	if ctx.Err() != nil {
		return ran{turn: turn}, ctx.Err()
	}
	rule := stageRules[k.Stage]
	switch {
	case errors.Is(err, errSpendingCap) || errors.Is(err, errBudgetRaised):
		return ran{turn: turn, verdict: capped, err: err}, nil
	case expired:
		// A reply that arrives after the deadline is discarded, even when it
		// looks complete: the Stage must not depend on how late a call returns.
		return ran{turn: turn, verdict: timedOut}, nil
	case err != nil:
		return ran{turn: turn, verdict: runnerFailed, err: err}, nil
	case rule.incomplete != "" && (!turn.Done || rule.session && turn.SessionID == ""):
		return ran{turn: turn, verdict: incomplete}, nil
	}
	if k.Check == nil {
		return ran{turn: turn}, nil
	}
	err = k.Check(ctx, turn)
	var stop fatalError
	var why *refusalError
	switch {
	case err == nil:
		return ran{turn: turn}, nil
	case errors.As(err, &stop):
		return ran{turn: turn}, stop.error
	case errors.As(err, &why):
		return ran{turn: turn, verdict: refusedRun, err: err}, nil
	}
	return ran{turn: turn, verdict: checkFailed, err: err}, nil
}

// reason words a failed run as k's Stage does, redacted.
func (s *stages) reason(k Skill, v ran) string {
	rule := stageRules[k.Stage]
	var why string
	switch v.verdict {
	case checkFailed, refusedRun:
		return s.redact(v.err.Error())
	case timedOut:
		why = fmt.Sprintf("deadline of %s exceeded", skillDeadline)
	case incomplete:
		why = rule.incomplete
	default:
		why = v.err.Error()
		if rule.bare {
			why = "the Stage runner failed: " + why
		}
	}
	if !rule.bare {
		why = k.Stage + ": " + why
	}
	return s.redact(why)
}

// stop ends k's Stage after its top rung failed, showing the model's reply
// when it may explain the failure.
func (s *stages) stop(ctx context.Context, k Skill, v ran, from string) error {
	rule := stageRules[k.Stage]
	reason := s.reason(k, v)
	if v.verdict == timedOut {
		reason += rule.expired
	}
	if rule.stopped != "" {
		if err := resetToCheckpoint(ctx, s.worktree(), from); err != nil {
			return err
		}
		return &Failure{Stage: k.Stage, Reason: fmt.Sprintf(rule.stopped, reason, s.worktree())}
	}
	failure := &Failure{Stage: k.Stage, Reason: reason}
	var hidden quietError
	show := !rule.bare && (v.verdict == checkFailed && !errors.As(v.err, &hidden) ||
		v.verdict == incomplete && rule.showIncomplete)
	if show {
		return errors.Join(failure, s.options.Terminal.Show(s.redact(v.turn.Text)+"\n"))
	}
	return failure
}

// names are k's Claude configuration directory and transcript at r.
func (k Skill) names(r Route) (config, transcript string) {
	n := max(k.Number, 1)
	switch {
	case k.Ticket != "":
		return fmt.Sprintf("%s-%s-%d", k.Stage, k.Ticket, n), fmt.Sprintf("%s-%s-%03d", k.Stage, k.Ticket, n)
	case r.Slot == routeLocal:
		return k.Stage + "-local", k.Stage + "-local"
	}
	return k.Stage, fmt.Sprintf("%s-%03d", k.Stage, n)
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
	// write records a stand-in's checked reply as the Skill's file.
	write func(reply string) error
}

// routing is the short call as the Router sees it.
func (c shortCall) routing() Call {
	return Call{Stage: c.stage, Ticket: c.ticket, Prompt: &Prompt{Chars: len(c.prompt), MaxTokens: c.maxTokens}}
}

// Short returns the reply to one Perch-built short prompt, from the Cloud
// slot when the Local model is not routed or fails.
func (s *stages) Short(ctx context.Context, c shortCall) (string, error) {
	name, r := c.name, route(c.routing(), s.local.routing())
	if r.Short {
		reply, next, ok, err := s.onLocal(ctx, c, r)
		if err != nil || ok {
			return reply, err
		}
		r = next
		name += "-" + r.Slot
	}
	request := s.base
	request.Stage, request.Slot = c.stage, r.Slot
	request.Cloud = s.cloudFor(r.Slot)
	request.ConfigDirectory = filepath.Join(s.base.ConfigDirectory, name)
	request.Prompt = c.prompt
	turn, expired, err := s.chargeCloud(ctx, Charge{Stage: c.stage, Route: r, Short: true, Transcript: name}, &request, shortDeadline, s.runner.Start)
	switch {
	case ledgerFailed(err):
		return "", err
	case ctx.Err() != nil:
		return "", ctx.Err()
	case errors.Is(err, errSpendingCap) || errors.Is(err, errBudgetRaised):
		return "", err
	case expired:
		// As in classify, a late reply is discarded.
		return "", fmt.Errorf("deadline of %s exceeded", shortDeadline)
	}
	return turn.Text, err
}

// standIn makes the Local short call build returns in place of the Skill
// run when r offers the Local model and the call fits, and has the call write
// its checked reply. done is false when the Skill runs at the returned route.
func (s *stages) standIn(ctx context.Context, r Route, build func(context.Context) (shortCall, bool, error)) (Route, bool, error) {
	c, ok, err := build(ctx)
	if err != nil || !ok {
		return r, false, err
	}
	if r = route(c.routing(), s.local.routing()); !r.Short {
		return r, false, nil
	}
	reply, r, ok, err := s.onLocal(ctx, c, r)
	if err != nil || !ok {
		return r, false, err
	}
	return r, true, c.write(reply)
}

// onLocal makes a short call r sends to the Local model, charged to the
// Ledger. It returns ok with a reply that passed its check; otherwise the
// route the call takes next, recorded as an Escalation unless the endpoint
// stopped answering. err is fatal to the Run.
func (s *stages) onLocal(ctx context.Context, c shortCall, r Route) (string, Route, bool, error) {
	var local localCall
	var fatal error
	_, err := s.ledger.Charge(ctx, Charge{Stage: c.stage, Route: r, Short: true, Transcript: c.name}, func(float64) (Turn, error) {
		local, fatal = s.local.call(ctx, c.prompt, c.maxTokens)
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
		return "", r, false, err
	}
	if fatal != nil {
		return "", r, false, fatal
	}
	if local.failure == nil && c.check(local.reply.Text) {
		return local.reply.Text, r, true, nil
	}
	if errors.Is(local.failure, errLocalUnavailable) {
		r, _ = r.Next(Unavailable, "")
		return "", r, false, nil
	}
	reason := "failed check: " + s.redact(firstLine(local.reply.Text))
	if local.failure != nil {
		reason = s.redact(local.failure.Error())
	}
	r, failure := r.Next(Failed, reason)
	return "", r, false, s.ledger.Escalate(failure)
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}
