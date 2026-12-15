package perch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Anthropic prices cache writes (5-minute) at 1.25× and cache reads at 0.1×
// the input price.
const (
	cacheWriteFactor = 1.25
	cacheReadFactor  = 0.1
)

// errUncharged is returned by a Charge's call that never reached a model,
// such as a Local call to an endpoint already lost: the Ledger records
// nothing for it.
var errUncharged = errors.New("the call reached no model")

// ledgerError is the Ledger failing to write a transcript or state.json.
// It is fatal to the Run, never a failed Attempt.
type ledgerError struct{ err error }

func (e *ledgerError) Error() string { return e.err.Error() }
func (e *ledgerError) Unwrap() error { return e.err }

func ledgerFailed(err error) bool {
	var failed *ledgerError
	return errors.As(err, &failed)
}

// Ledger is the Run's Ledger (#8): the one path every model call takes, the
// one writer of Escalation records, and the report made from them. It owns
// runState's Calls, Usage, Cost, Cap, BudgetPause, Ledger, Escalations,
// LocalCalls and LocalUsage, and saves the whole runState, so fields other
// owners set before a call or an Escalation are written with it.
type Ledger struct {
	state     *runState
	runDir    string
	redact    func(string) string
	config    machineConfig
	cap       float64
	clock     Clock
	questions *questionLog
	// stages are this process's calls, for the Stage lines: state.json keeps
	// neither Local routes nor which call an Escalation left.
	stages map[string]*stageCalls
	last   *routeCalls
}

type stageCalls struct {
	// short and skill are the Perch-built short calls and the Skill runs,
	// each by route in the order first charged.
	short, skill []*routeCalls
	// escalations are the Escalations that left a short call.
	escalations []failedAttempt
	// from and to span the calls, from the first's start to the last's end.
	from, to time.Time
}

type routeCalls struct {
	stage, slot, label string
	short              bool
	calls              int
	usage              Usage
	elapsed            time.Duration
	// escalations are the Escalations that left this Skill run's route.
	escalations []failedAttempt
}

func newLedger(state *runState, runDir string, redact func(string) string, config machineConfig, cap float64, clock Clock, questions *questionLog) *Ledger {
	return &Ledger{state: state, runDir: runDir, redact: redact, config: config, cap: cap, clock: clock, questions: questions,
		stages: map[string]*stageCalls{}}
}

// Charge is one model call as the Ledger records it.
type Charge struct {
	// Stage is "implement" for Attempts too.
	Stage string
	Route Route
	// Short says the call is a Perch-built short call, on either route.
	Short bool
	// Transcript is the transcript's file name in the Run directory, without .jsonl.
	Transcript string
}

// Charge makes call, the one path every model call takes. A Cloud call
// first passes the spending cap, asking the developer through the Question
// log once the Run's spend reaches it, and is given the rest of the cap as
// Claude Code's backstop; a Local call is given 0 and never stops at the cap.
// The call is then priced (cache writes and reads at their factors), its
// redacted transcript written and its counts added, and runState saved once.
//
// A refused call returns errSpendingCap and still counts in Calls (#82). A
// call stopped at the backstop asks too, and returns errSpendingCap, or
// errBudgetRaised when the developer raised the cap. A Local call whose error
// wraps errLocalUnavailable was lost with the endpoint: it counts in Calls
// but not as a Local call. errUncharged from call records nothing. Writing
// the transcript or state.json fails with a ledgerError, as does a Charge
// without a Transcript name, before its call.
func (l *Ledger) Charge(ctx context.Context, c Charge, call func(maxBudgetUSD float64) (Turn, error)) (Turn, error) {
	// An unnamed transcript would overwrite <runDir>/.jsonl on every such call.
	if c.Transcript == "" {
		return Turn{}, &ledgerError{fmt.Errorf("charge %s on %s: no transcript name", c.Stage, c.Route.Label)}
	}
	cloud := c.Route.Slot != routeLocal
	var turn Turn
	var err error
	if cloud {
		err = l.check(ctx, c.Stage)
	}
	l.last = nil
	if err == nil {
		budget := 0.0
		if cloud {
			budget = l.limit() - l.state.Cost
		}
		start := l.clock.Now()
		turn, err = call(budget)
		elapsed := l.clock.Now().Sub(start)
		if errors.Is(err, errUncharged) {
			return turn, err
		}
		lost := errors.Is(err, errLocalUnavailable)
		if cloud {
			l.price(c.Stage, c.Route.Slot, turn.Usage, elapsed)
		} else if !lost {
			l.state.LocalCalls++
			l.state.LocalUsage.add(turn.Usage)
		}
		if !lost {
			l.tally(c, turn.Usage, start, elapsed)
		}
		if cloud && errors.Is(err, ErrBudgetStop) {
			l.state.BudgetPause = &budgetPause{Spent: l.state.Cost, Cap: l.limit(), Backstop: true}
			if err = l.check(ctx, c.Stage); err == nil {
				err = fmt.Errorf("%w: the cap is now $%.2f; perch resume reruns the %s Stage", errBudgetRaised, l.limit(), c.Stage)
			}
		}
	}
	if writeErr := os.WriteFile(filepath.Join(l.runDir, c.Transcript+".jsonl"), []byte(l.redact(string(turn.Transcript))), 0600); writeErr != nil {
		return turn, &ledgerError{writeErr}
	}
	l.state.Calls++
	l.state.Usage.add(turn.Usage)
	if saveErr := l.save(); saveErr != nil {
		return turn, saveErr
	}
	return turn, err
}

// Escalate records the Escalation f that Route.Next returned, and saves
// runState. A nil f, which Next returns when there is nothing to record, does
// nothing.
func (l *Ledger) Escalate(f *failedAttempt) error {
	if f == nil {
		return nil
	}
	l.state.Escalations = append(l.state.Escalations, *f)
	// An Escalation always follows the call it judges.
	if r := l.last; r != nil && r.slot == f.Slot && r.stage == escalationStage(*f) {
		if r.short {
			l.stages[r.stage].escalations = append(l.stages[r.stage].escalations, *f)
		} else {
			r.escalations = append(r.escalations, *f)
		}
	}
	return l.save()
}

func (l *Ledger) save() error {
	if err := saveState(filepath.Join(l.runDir, "state.json"), *l.state, l.redact); err != nil {
		return &ledgerError{err}
	}
	return nil
}

func (l *Ledger) limit() float64 {
	if l.state.Cap > 0 {
		return l.state.Cap
	}
	return l.cap
}

// check asks the developer to raise the cap or pause the Run once the Run's
// Cloud spend reaches it. The question is a Pause of stage, so its answer never
// joins the Stage's dialogue.
func (l *Ledger) check(ctx context.Context, stage string) error {
	if l.state.BudgetPause == nil && l.state.Cost < l.limit() {
		return nil
	}
	if l.state.BudgetPause == nil {
		l.state.BudgetPause = &budgetPause{Spent: l.state.Cost, Cap: l.limit()}
	}
	reached := fmt.Sprintf("Spending cap of $%.2f reached: $%.2f spent.\n", l.limit(), l.state.Cost)
	if l.state.BudgetPause.Backstop {
		reached = fmt.Sprintf("The runner stopped at the $%.2f spending cap; Perch counts $%.2f spent.\n", l.limit(), l.state.Cost)
	}
	floor := max(l.state.Cost, l.limit())
	cap, err := Ask(ctx, l.questions,
		Question{Stage: stage, Ask: reached, Hint: "Answer raise <USD> to set a higher cap for this Run, or stop to pause it.\n", Pause: true},
		func(answer string) (float64, error) { return parseRaise(answer, floor) })
	var input *inputError
	if errors.As(err, &input) {
		return fmt.Errorf("%w: the Run is paused (%v); perch resume asks again", errSpendingCap, input.err)
	}
	if err != nil {
		return err
	}
	if cap == 0 {
		return fmt.Errorf("%w: the Run is paused; perch resume asks again", errSpendingCap)
	}
	l.state.Cap, l.state.BudgetPause = cap, nil
	return l.save()
}

func (l *Ledger) price(stage, slot string, usage Usage, elapsed time.Duration) {
	var price slotPrice
	if l.config.Cloud.Auth == "cursor-api-key" {
		cloud := resolveCursorSlot(l.config, l.state, slot)
		price, _ = l.config.priceModel(slot, cloud.Model)
	} else {
		price, _ = l.config.price(slot)
	}
	var cost float64
	if price.absoluteCache {
		cost = (float64(usage.Input)*price.input +
			float64(usage.CacheCreation)*price.cacheWrite +
			float64(usage.CacheRead)*price.cacheRead +
			float64(usage.Output)*price.output) / 1e6
	} else {
		cost = (float64(usage.Input)*price.input +
			float64(usage.CacheCreation)*price.input*cacheWriteFactor +
			float64(usage.CacheRead)*price.input*cacheReadFactor +
			float64(usage.Output)*price.output) / 1e6
	}
	l.state.Cost += cost
	for i := range l.state.Ledger {
		if e := &l.state.Ledger[i]; e.Stage == stage && e.Slot == slot {
			e.Calls++
			e.Usage.add(usage)
			e.Cost += cost
			e.Elapsed += elapsed
			return
		}
	}
	l.state.Ledger = append(l.state.Ledger, ledgerEntry{Stage: stage, Slot: slot, Calls: 1, Usage: usage, Cost: cost, Elapsed: elapsed})
}

func (l *Ledger) tally(c Charge, usage Usage, start time.Time, elapsed time.Duration) {
	s := l.stages[c.Stage]
	if s == nil {
		s = &stageCalls{from: start}
		l.stages[c.Stage] = s
	}
	s.to = start.Add(elapsed)
	routes := &s.skill
	if c.Short {
		routes = &s.short
	}
	var r *routeCalls
	for _, seen := range *routes {
		if seen.label == c.Route.Label {
			r = seen
		}
	}
	if r == nil {
		r = &routeCalls{stage: c.Stage, slot: c.Route.Slot, label: c.Route.Label, short: c.Short}
		*routes = append(*routes, r)
	}
	r.calls++
	r.usage.add(usage)
	r.elapsed += elapsed
	l.last = r
}

// escalationStage and escalationRow decode the two encodings of a record:
// an implement Attempt's record carries no Stage, and a Local short call has
// no run report row of its own, so its Escalation counts on the slot it
// escalated to. counts is false for a record that did not move up a rung.
func escalationStage(f failedAttempt) string {
	if f.Stage == "" {
		return "implement"
	}
	return f.Stage
}

func escalationRow(f failedAttempt) (stage, slot string, counts bool) {
	slot = f.Slot
	if slot == routeLocal {
		slot = f.Next
	}
	return escalationStage(f), slot, f.Next != ""
}

// Scope is what a Report covers: a Stage's lines, a Ticket's records, or,
// for the zero value, the whole Run.
type Scope struct{ Stage, Ticket string }

type Report struct {
	// Lines are the Stage's lines for this process's calls, or the Local
	// summary and the run report for the zero Scope.
	Lines string
	// History is implement's Escalation history.
	History string
	// Records counts the records for Scope.Ticket in any Stage (#82).
	Records int
	// Reason is the last recorded reason for Scope.Ticket.
	Reason string
}

// Report reports s from the Ledger, without I/O.
func (l *Ledger) Report(s Scope) Report {
	var r Report
	switch {
	case s.Stage != "":
		r.Lines = l.stageLines(s.Stage)
	case s.Ticket == "":
		r.Lines = l.runLines()
	}
	var history []failedAttempt
	for _, f := range l.state.Escalations {
		if f.Stage == "" {
			history = append(history, f)
		}
		if s.Ticket != "" && f.Ticket == s.Ticket {
			r.Records++
			r.Reason = f.Reason
		}
	}
	if len(history) > 0 {
		var b strings.Builder
		b.WriteString("Escalation history:\n")
		for _, f := range history {
			line := fmt.Sprintf("  Ticket %s, %s Attempt %d: %s", f.Ticket, f.Slot, f.Attempt, f.Reason)
			if f.Next != "" {
				line += "; escalated to " + f.Next
			}
			b.WriteString(line + "\n")
		}
		r.History = b.String()
	}
	return r
}

// stageLines are one line per route: the short calls' routes, Local first,
// then the Escalations that left them; then each Skill run's route followed
// by the Escalations that left it. Each line's time is its route's calls,
// except implement's: its routes are sorted by label, each shows the
// Stage's span from its first call to the end of its last, and its
// Escalations are its history.
func (l *Ledger) stageLines(stage string) string {
	s := l.stages[stage]
	if s == nil {
		return ""
	}
	var b strings.Builder
	line := func(r *routeCalls, elapsed time.Duration) {
		noun := "calls"
		if r.calls == 1 {
			noun = "call"
		}
		fmt.Fprintf(&b, "%s: %s, %d %s, %d input tokens, %d output tokens, %d cache creation tokens, %d cache read tokens, %s\n",
			stage, r.label, r.calls, noun, r.usage.Input, r.usage.Output, r.usage.CacheCreation, r.usage.CacheRead, elapsed)
	}
	escalation := func(f failedAttempt) {
		call := f.Stage
		if f.Ticket != "" {
			call += " Ticket " + f.Ticket
		}
		fmt.Fprintf(&b, "Escalation: %s on the Local model: %s; escalated to %s\n", call, f.Reason, f.Next)
	}
	if stage == "implement" {
		routes := append([]*routeCalls(nil), s.skill...)
		sort.SliceStable(routes, func(i, j int) bool { return routes[i].label < routes[j].label })
		for _, r := range routes {
			line(r, s.to.Sub(s.from))
		}
		return b.String()
	}
	for _, local := range []bool{true, false} {
		for _, r := range s.short {
			if (r.slot == routeLocal) == local {
				line(r, r.elapsed)
			}
		}
	}
	for _, f := range s.escalations {
		escalation(f)
	}
	for _, r := range s.skill {
		line(r, r.elapsed)
		for _, f := range r.escalations {
			escalation(f)
		}
	}
	return b.String()
}

// runLines are the Run's Local share, when it has a Local endpoint, and the
// run report: one row per Stage and Cloud slot, then the Cloud cost and the
// spend the Local share avoided. Input tokens include cache writes and
// reads; the cache share is reads over all input. Each Escalation counts
// once, on its row.
func (l *Ledger) runLines() string {
	var b strings.Builder
	if l.config.Local != nil {
		fmt.Fprintf(&b, "Local endpoint: %d calls, %d input tokens, %d output tokens.\n",
			l.state.LocalCalls, l.state.LocalUsage.Input, l.state.LocalUsage.Output)
	}
	if tiers := l.localEndpointTiers(); len(tiers) > 0 {
		b.WriteString("Local endpoint Tiers:\n")
		for _, line := range tiers {
			b.WriteString(line + "\n")
		}
	}
	b.WriteString("Run report:\n")
	escalations := map[[2]string]int{}
	for _, f := range l.state.Escalations {
		if stage, slot, counts := escalationRow(f); counts {
			escalations[[2]string{stage, slot}]++
		}
	}
	for _, e := range l.state.Ledger {
		input := e.Usage.Input + e.Usage.CacheCreation + e.Usage.CacheRead
		var share int64
		if input > 0 {
			share = e.Usage.CacheRead * 100 / input
		}
		n := escalations[[2]string{e.Stage, e.Slot}]
		fmt.Fprintf(&b, "%s  %s  %d %s  %d in  %d out  cache %d%%  %d %s  $%.2f  %s\n",
			e.Stage, e.Slot, e.Calls, plural(e.Calls, "call", "calls"), input, e.Usage.Output, share,
			n, plural(n, "Escalation", "Escalations"), e.Cost, e.Elapsed)
	}
	fmt.Fprintf(&b, "Cloud cost: $%.2f\n", l.state.Cost)
	prices, _ := l.config.price("workhorse")
	avoided := (float64(l.state.LocalUsage.Input)*prices.input + float64(l.state.LocalUsage.Output)*prices.output) / 1e6
	// Four decimals: a few short Local calls avoid well under a cent.
	fmt.Fprintf(&b, "Avoided spend: $%.4f (Local tokens at workhorse rates)\n", avoided)
	return b.String()
}

func (l *Ledger) localEndpointTiers() []string {
	if len(l.state.LocalEndpoints) < 2 {
		return nil
	}
	names := make([]string, 0, len(l.state.LocalEndpoints))
	for name := range l.state.LocalEndpoints {
		names = append(names, name)
	}
	sort.Strings(names)
	lines := make([]string, 0, len(names))
	for _, name := range names {
		m := l.state.LocalEndpoints[name]
		if m == nil {
			continue
		}
		tier := m.Tier
		if m.Unavailable != "" {
			tier = tierCloudOnly + " (lost)"
		}
		lines = append(lines, fmt.Sprintf("  %s: Tier %s", name, tier))
	}
	return lines
}
