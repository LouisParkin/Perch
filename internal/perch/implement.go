package perch

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// attemptDeadline bounds one implement Attempt; exceeding it fails the Attempt.
const attemptDeadline = 30 * time.Minute

// defaultTestDeadline bounds one run of the Project's tests by Perch.
const defaultTestDeadline = 10 * time.Minute

const refusalPrefix = "PERCH-REFUSAL:"

type attemptPosition struct {
	Ticket  string `json:"ticket"`
	Slot    string `json:"slot"`
	Attempt int    `json:"attempt"`
}

// unchangedPause is the question asked when an Attempt changed nothing and
// the tests pass; it is saved so the question survives a restart (#38).
type unchangedPause struct {
	Ticket  string `json:"ticket"`
	Slot    string `json:"slot"`
	Attempt int    `json:"attempt"`
}

type failedAttempt struct {
	// Stage is empty for implement Attempts.
	Stage   string `json:"stage,omitempty"`
	Ticket  string `json:"ticket"`
	Slot    string `json:"slot"`
	Attempt int    `json:"attempt"`
	Reason  string `json:"reason"`
	Next    string `json:"next,omitempty"`
}

// dependencyOrder sorts Tickets so each comes after the Tickets that block
// it, keeping number order otherwise.
func dependencyOrder(tickets []planTicket) ([]planTicket, error) {
	byNumber := map[string]planTicket{}
	for _, t := range tickets {
		byNumber[t.number] = t
	}
	done := map[string]bool{}
	var order []planTicket
	for len(order) < len(tickets) {
		progressed := false
		for _, t := range tickets {
			if done[t.number] {
				continue
			}
			ready := true
			for _, blocker := range t.blockedBy {
				if _, known := byNumber[blocker]; known && !done[blocker] {
					ready = false
				}
			}
			if ready {
				done[t.number], progressed = true, true
				order = append(order, t)
			}
		}
		if !progressed {
			return nil, fmt.Errorf("implement: the Tickets' blockers form a cycle")
		}
	}
	return order, nil
}

// refusal returns the reason when the reply's final line is a Refusal.
func refusal(reply string) (string, bool) {
	lines := strings.Split(strings.TrimRight(reply, " \t\r\n"), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if !strings.HasPrefix(last, refusalPrefix) {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(last, refusalPrefix)), true
}

func resetToCheckpoint(ctx context.Context, worktree, base string) error {
	if _, err := gitCommand(ctx, worktree, "reset", "--hard", base); err != nil {
		return err
	}
	_, err := gitCommand(ctx, worktree, "clean", "-fd")
	return err
}

// runProjectTests reports whether the Project's tests pass, and whether they
// ran out of time.
func runProjectTests(ctx context.Context, worktree, test string, deadline time.Duration) (passed, expired bool) {
	testCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	cmd := processCommand(testCtx, "sh", "-c", test)
	cmd.Dir = worktree
	cmd.Env = projectEnvironment()
	err := cmd.Run()
	return err == nil, errors.Is(testCtx.Err(), context.DeadlineExceeded)
}

// implementStage implements each Ticket test-first, one at a time, climbing
// the Escalation ladder when an Attempt fails (#8, ADR-0005).
func implementStage(ctx context.Context, config machineConfig, local *localEndpoint, request StageRequest, options Options, runDir string, state *runState, progress history, redact func(string) string) error {
	claude := filepath.Dir(request.ConfigDirectory)
	worktree := request.Directory
	stateFile := filepath.Join(runDir, "state.json")
	tickets, err := readTickets(worktree)
	if err != nil {
		return err
	}
	tickets, err = dependencyOrder(tickets)
	if err != nil {
		return err
	}
	project, err := readProjectConfig(worktree)
	if err != nil {
		return fmt.Errorf("implement: %w", err)
	}
	test, allowed := project.Commands.test(), project.Commands.allowed()
	if test == "" {
		return fmt.Errorf("implement: configure commands.test in the committed .perch.toml")
	}
	testDeadline := testDeadline(options)
	start := options.Clock.Now()
	usage := map[string]*Usage{}
	calls := map[string]int{}
	var outcomes []string
	noted := false
	for _, ticket := range tickets {
		if progress.done("implement/" + ticket.number) {
			continue
		}
		base, err := gitCommand(ctx, worktree, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		total := 0
		for _, f := range state.Escalations {
			if f.Ticket == ticket.number {
				total++
			}
		}
		call := Call{Stage: "implement", Ticket: ticket.number, Difficulty: ticket.rating}
		// A resumed Run continues at the saved position, so the strikes taken
		// before the interruption still count.
		if p := state.Position; p != nil && p.Ticket == ticket.number {
			call.At = &attemptPosition{Ticket: ticket.number, Slot: p.Slot, Attempt: p.Attempt - 1}
		}
		r := route(call, local.routing())
		if r.Note != "" && !noted {
			noted = true
			if err := options.Terminal.Show(r.Note + "\n"); err != nil {
				return err
			}
		}
		if e := state.Exhausted; e != nil && e.Ticket == ticket.number {
			if err := askExhausted(ctx, options, stateFile, state, redact, worktree); err != nil {
				return err
			}
			call.At = &attemptPosition{Ticket: ticket.number, Slot: e.Slot, Attempt: e.Attempt}
			r = route(call, local.routing())
		}
		pause := state.Pause
		if pause != nil && pause.Ticket == ticket.number {
			call.At = &attemptPosition{Ticket: ticket.number, Slot: pause.Slot, Attempt: pause.Attempt - 1}
			r = route(call, local.routing())
		} else {
			pause = nil
		}
		for {
			reason, refused, unchanged := "", false, pause != nil
			if pause == nil {
				var lease *LocalLease
				release := func() {}
				if r.Slot == routeLocal {
					if lease, release, err = local.lease(ctx); err != nil {
						return err
					}
					if lease == nil {
						r, _ = r.Next(Unavailable, "")
					}
				}
				total++
				state.Position = &attemptPosition{Ticket: ticket.number, Slot: r.Slot, Attempt: r.Attempt}
				if err := saveState(stateFile, *state, redact); err != nil {
					release()
					return err
				}
				if err := resetToCheckpoint(ctx, worktree, base); err != nil {
					release()
					return err
				}
				attempt := request
				attempt.Stage, attempt.Slot, attempt.Cloud, attempt.Local = "implement", r.Slot, config.slot(r.Slot), lease
				if r.Slot == routeLocal {
					attempt.Cloud = CloudSlotConfig{}
				}
				attempt.ConfigDirectory = filepath.Join(claude, fmt.Sprintf("implement-%s-%d", ticket.number, total))
				attempt.AllowedCommands = allowed
				attempt.Prompt = implementPrompt(worktree, ticket, test, r.Slot)
				attemptCtx, cancel := context.WithTimeout(ctx, attemptDeadline)
				turn, runErr := options.Runner.Start(attemptCtx, attempt)
				expired := errors.Is(attemptCtx.Err(), context.DeadlineExceeded)
				cancel()
				release()
				if usage[r.Label] == nil {
					usage[r.Label] = &Usage{}
				}
				usage[r.Label].add(turn.Usage)
				calls[r.Label]++
				if err := recordTurn(runDir, fmt.Sprintf("implement-%s-%03d", ticket.number, total), turn, state, redact); err != nil {
					return err
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				// A budget stop is not a strike; the saved position resumes this
				// Attempt from the Ticket's Checkpoint.
				if errors.Is(runErr, errSpendingCap) {
					return errors.Join(runErr, resetToCheckpoint(ctx, worktree, base))
				}
				// A raised cap reruns the stopped Attempt from the Checkpoint.
				if errors.Is(runErr, errBudgetRaised) {
					r, _ = r.Next(Retry, "")
					continue
				}
				switch {
				case expired:
					reason = fmt.Sprintf("deadline of %s exceeded", attemptDeadline)
				case runErr != nil:
					reason = "the Stage runner failed: " + redact(runErr.Error())
				case !turn.Done:
					reason = "incomplete turn"
				}
				if reason == "" {
					if why, ok := refusal(turn.Text); ok {
						reason, refused = "Refusal: "+redact(why), true
					} else if passed, expired := runProjectTests(ctx, worktree, test, testDeadline); expired {
						reason = fmt.Sprintf("tests exceeded the deadline of %s when Perch ran them", testDeadline)
					} else if !passed {
						reason = "tests failed when Perch ran them"
					}
				}
				if reason == "" {
					if unchanged, err = unchangedSince(ctx, worktree, base); err != nil {
						return err
					}
				}
			}
			passed := "passed"
			if reason == "" && unchanged {
				if pause == nil {
					pause = &unchangedPause{Ticket: ticket.number, Slot: r.Slot, Attempt: r.Attempt}
				}
				choice, err := askUnchanged(ctx, options, stateFile, state, redact, *pause, r.Top)
				if err != nil {
					return err
				}
				pause = nil
				outcome := map[string]Outcome{"mark done": Done, "another attempt": Retry, "escalate": Escalate}[choice]
				var entry *failedAttempt
				r, entry = r.Next(outcome, "unchanged worktree with green tests; developer chose "+choice)
				state.Escalations = append(state.Escalations, *entry)
				if err := saveState(stateFile, *state, redact); err != nil {
					return err
				}
				if outcome != Done {
					continue
				}
				passed = "marked done by the developer"
			}
			if reason == "" {
				if err := worktreeCheckpoints(worktree).mark(ctx, "implement/"+ticket.number); err != nil {
					return err
				}
				state.Position = nil
				if err := saveState(stateFile, *state, redact); err != nil {
					return err
				}
				outcomes = append(outcomes, fmt.Sprintf("Ticket %s: %s, %s on Attempt %d", ticket.number, r.Slot, passed, total))
				break
			}
			outcome := Failed
			if refused {
				outcome = Refused
			}
			var failure *failedAttempt
			r, failure = r.Next(outcome, reason)
			state.Escalations = append(state.Escalations, *failure)
			if r.Slot == "" {
				state.Position = nil
				state.Exhausted = &attemptPosition{Ticket: ticket.number, Slot: failure.Slot, Attempt: failure.Attempt}
			}
			if err := saveState(stateFile, *state, redact); err != nil {
				return err
			}
			if r.Slot == "" {
				if err := resetToCheckpoint(ctx, worktree, base); err != nil {
					return err
				}
				if err := askExhausted(ctx, options, stateFile, state, redact, worktree); err != nil {
					return err
				}
				call.At = &attemptPosition{Ticket: ticket.number, Slot: failure.Slot, Attempt: failure.Attempt}
				r = route(call, local.routing())
			}
		}
	}
	return options.Terminal.Show(implementReport(usage, calls, outcomes, state.Escalations, options.Clock.Now().Sub(start), filepath.Base(worktree)))
}

func unchangedSince(ctx context.Context, worktree, base string) (bool, error) {
	head, err := gitCommand(ctx, worktree, "rev-parse", "HEAD")
	if err != nil {
		return false, err
	}
	status, err := gitStdout(ctx, worktree, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return false, err
	}
	return head == base && status == "", nil
}

// askUnchanged pauses the Run until the developer decides what an Attempt
// that changed nothing means. escalate is offered only below the top rung.
func askUnchanged(ctx context.Context, options Options, stateFile string, state *runState, redact func(string) string, pause unchangedPause, top bool) (string, error) {
	choices := []string{"mark done", "another attempt"}
	if !top {
		choices = append(choices, "escalate")
	}
	question := Question{Stage: "implement", Pause: true,
		Ask:  fmt.Sprintf("Ticket %s: %s Attempt %d changed nothing and the tests pass.\n", pause.Ticket, pause.Slot, pause.Attempt),
		Hint: fmt.Sprintf("Choose %s.\n", strings.Join(choices, ", "))}
	state.Pause = &pause
	choice, err := Ask(ctx, newQuestionLog(options.Terminal, state, stateFile, redact), question, OneOf(choices...))
	if err != nil {
		return "", fmt.Errorf("implement: the Run is paused on Ticket %s, which changed nothing: %w", pause.Ticket, err)
	}
	state.Pause = nil
	return choice, saveState(stateFile, *state, redact)
}

// askExhausted pauses the Run on a Ticket that failed at the top of the
// Escalation ladder. Only the developer's another attempt clears the pause.
func askExhausted(ctx context.Context, options Options, stateFile string, state *runState, redact func(string) string, worktree string) error {
	e := *state.Exhausted
	var reason string
	for _, f := range state.Escalations {
		if f.Ticket == e.Ticket {
			reason = f.Reason
		}
	}
	how := "twice"
	if e.Attempt > 2 {
		how = "again"
	}
	paused := fmt.Sprintf("Ticket %s failed %s on %s (%s); the Run is paused at the Ticket's base Checkpoint in %s",
		e.Ticket, how, e.Slot, reason, worktree)
	history := escalationHistory(state.Escalations)
	choice, err := Ask(ctx, newQuestionLog(options.Terminal, state, stateFile, redact),
		Question{Stage: "implement", Ask: paused + "\n" + history, Hint: "Choose another attempt or stop.\n", Pause: true},
		OneOf("another attempt", "stop"))
	if err != nil {
		return fmt.Errorf("implement: %s: %w\n%s", paused, err, history)
	}
	if choice == "stop" {
		return fmt.Errorf("implement: %s\n%s", paused, history)
	}
	state.Exhausted = nil
	return saveState(stateFile, *state, redact)
}

func implementPrompt(worktree string, ticket planTicket, test, slot string) string {
	prompt := fmt.Sprintf("Use /mattpocock-skills:tdd to implement Ticket %s (%s).\n"+
		"The approved Spec is %s; use the seams in its Test seams section.\n"+
		"Perch runs the Project's tests with `%s` after you finish and makes the Checkpoint.",
		ticket.file, ticket.title, worktreeCheckpoints(worktree).scratch("spec.md"), test)
	if slot != "frontier" {
		prompt += "\nIf this Ticket is beyond you, make no changes and end your reply with exactly one final line: " +
			refusalPrefix + " <reason>"
	}
	return prompt
}

func implementReport(usage map[string]*Usage, calls map[string]int, outcomes []string, failures []failedAttempt, elapsed time.Duration, slug string) string {
	var b strings.Builder
	slots := make([]string, 0, len(usage))
	for slot := range usage {
		slots = append(slots, slot)
	}
	sort.Strings(slots)
	for _, slot := range slots {
		b.WriteString(stageReport("implement", slot, calls[slot], *usage[slot], elapsed))
	}
	for _, outcome := range outcomes {
		b.WriteString(outcome + "\n")
	}
	b.WriteString(escalationHistory(failures))
	fmt.Fprintf(&b, "Checkpoint: perch/%s (implement).\n", slug)
	return b.String()
}

// escalationHistory lists the implement Escalations; Local short-call
// Escalations carry their Stage and are reported with it.
func escalationHistory(failures []failedAttempt) string {
	var history []failedAttempt
	for _, f := range failures {
		if f.Stage == "" {
			history = append(history, f)
		}
	}
	if len(history) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Escalation history:\n")
	for _, f := range history {
		line := fmt.Sprintf("  Ticket %s, %s Attempt %d: %s", f.Ticket, f.Slot, f.Attempt, f.Reason)
		if f.Next != "" {
			line += "; escalated to " + f.Next
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

func testDeadline(options Options) time.Duration {
	if options.TestTimeout > 0 {
		return options.TestTimeout
	}
	return defaultTestDeadline
}
