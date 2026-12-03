package perch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// attemptDeadline bounds one implement Attempt; exceeding it fails the Attempt.
const attemptDeadline = 30 * time.Minute

// defaultTestDeadline bounds one run of the Project's tests by Perch.
const defaultTestDeadline = 10 * time.Minute

const refusalPrefix = "PERCH-REFUSAL:"

// ladder is the order an implement Ticket climbs on failure.
var ladder = []string{routeLocal, "workhorse", "frontier"}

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

func nextSlot(slot string) string {
	for i, s := range ladder {
		if s == slot && i+1 < len(ladder) {
			return ladder[i+1]
		}
	}
	return ""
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

// committedCommands reads the committed Project commands from the worktree for
// the named Stage.
func committedCommands(worktree, stage string) (test string, allowed []string, err error) {
	var config struct {
		Commands struct {
			Test  string `toml:"test"`
			Build string `toml:"build"`
			Lint  string `toml:"lint"`
		} `toml:"commands"`
	}
	data, err := os.ReadFile(filepath.Join(worktree, ".perch.toml"))
	if err != nil {
		return "", nil, fmt.Errorf("%s: read the committed .perch.toml: %w", stage, err)
	}
	if err := toml.NewDecoder(bytes.NewReader(data)).Decode(&config); err != nil {
		return "", nil, fmt.Errorf("%s: parse the committed .perch.toml: %w", stage, err)
	}
	for _, command := range []string{config.Commands.Test, config.Commands.Build, config.Commands.Lint} {
		if strings.TrimSpace(command) != "" {
			allowed = append(allowed, strings.TrimSpace(command))
		}
	}
	return strings.TrimSpace(config.Commands.Test), allowed, nil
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
func implementStage(ctx context.Context, config machineConfig, request StageRequest, options Options, runDir string, state *runState, done map[string]bool, redact func(string) string) error {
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
	test, allowed, err := committedCommands(worktree, "implement")
	if err != nil {
		return err
	}
	if test == "" {
		return fmt.Errorf("implement: configure commands.test in the committed .perch.toml")
	}
	testDeadline := testDeadline(options)
	start := options.Clock.Now()
	usage := map[string]*Usage{}
	calls := map[string]int{}
	var outcomes []string
	attempts := 0
	noted := false
	for _, ticket := range tickets {
		if done["implement/"+ticket.number] {
			continue
		}
		base, err := gitCommand(ctx, worktree, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		slot, atSlot, total := route("implement", runTier(state), ticket.rating, false), 0, 0
		// Easy Tickets run on Local only on the allowlisted coder model (#20).
		if slot == routeLocal && localModels[state.Local.Model] != coderModel {
			slot = "workhorse"
			if !noted {
				noted = true
				if err := options.Terminal.Show(fmt.Sprintf("The Local endpoint serves %s, not %s; easy Tickets start on workhorse, which is routing, not Escalation.\n", localModels[state.Local.Model], coderModel)); err != nil {
					return err
				}
			}
		}
		for _, f := range state.Escalations {
			if f.Ticket == ticket.number {
				total++
			}
		}
		// A resumed Run continues at the saved position, so the strikes taken
		// before the interruption still count.
		if p := state.Position; p != nil && p.Ticket == ticket.number {
			slot, atSlot = p.Slot, p.Attempt-1
		}
		if e := state.Exhausted; e != nil && e.Ticket == ticket.number {
			if err := askExhausted(ctx, options, stateFile, state, redact, worktree); err != nil {
				return err
			}
			slot, atSlot = e.Slot, e.Attempt
		}
		for {
			reason, refused, unchanged := "", false, false
			pause := state.Pause
			if pause != nil && pause.Ticket == ticket.number {
				slot, atSlot, unchanged = pause.Slot, pause.Attempt, true
			} else {
				pause = nil
				var lease *LocalLease
				release := func() {}
				if slot == routeLocal {
					if lease, release, err = localLease(ctx, config, options, state, redact); err != nil {
						return err
					}
					if lease == nil {
						slot, atSlot = nextSlot(slot), 0
						release = func() {}
					}
				}
				atSlot++
				total++
				attempts++
				state.Position = &attemptPosition{Ticket: ticket.number, Slot: slot, Attempt: atSlot}
				if err := saveState(stateFile, *state, redact); err != nil {
					release()
					return err
				}
				if err := resetToCheckpoint(ctx, worktree, base); err != nil {
					release()
					return err
				}
				attempt := request
				attempt.Stage, attempt.Slot, attempt.Cloud, attempt.Local = "implement", slot, config.slot(slot), lease
				label := slot
				if slot == routeLocal {
					attempt.Cloud, label = CloudSlotConfig{}, routeLocal+" "+lease.Model
				}
				attempt.ConfigDirectory = filepath.Join(claude, fmt.Sprintf("implement-%s-%d", ticket.number, total))
				attempt.AllowedCommands = allowed
				attempt.Prompt = implementPrompt(worktree, ticket, test, slot)
				attemptCtx, cancel := context.WithTimeout(ctx, attemptDeadline)
				turn, runErr := options.Runner.Start(attemptCtx, attempt)
				expired := errors.Is(attemptCtx.Err(), context.DeadlineExceeded)
				cancel()
				release()
				if usage[label] == nil {
					usage[label] = &Usage{}
				}
				usage[label].add(turn.Usage)
				calls[label]++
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
					atSlot--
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
			if reason == "" {
				if unchanged {
					if pause == nil {
						pause = &unchangedPause{Ticket: ticket.number, Slot: slot, Attempt: atSlot}
					}
					choice, err := askUnchanged(ctx, options, stateFile, state, redact, *pause)
					if err != nil {
						return err
					}
					entry := failedAttempt{Ticket: ticket.number, Slot: slot, Attempt: atSlot,
						Reason: "unchanged worktree with green tests; developer chose " + choice}
					if choice == "escalate" {
						entry.Next = nextSlot(slot)
					}
					state.Escalations = append(state.Escalations, entry)
					if err := saveState(stateFile, *state, redact); err != nil {
						return err
					}
					switch choice {
					case "another attempt":
						atSlot--
						continue
					case "escalate":
						slot, atSlot = entry.Next, 0
						continue
					}
					passed = "marked done by the developer"
				}
			}
			if reason == "" {
				if err := checkpoint(ctx, worktree, "implement/"+ticket.number); err != nil {
					return err
				}
				state.Position = nil
				if err := saveState(stateFile, *state, redact); err != nil {
					return err
				}
				outcomes = append(outcomes, fmt.Sprintf("Ticket %s: %s, %s on Attempt %d", ticket.number, slot, passed, total))
				break
			}
			failure := failedAttempt{Ticket: ticket.number, Slot: slot, Attempt: atSlot, Reason: reason}
			next := slot
			if atSlot >= 2 || (refused && slot != "frontier") {
				next, atSlot = nextSlot(slot), 0
				failure.Next = next
			}
			state.Escalations = append(state.Escalations, failure)
			if next == "" {
				state.Position = nil
				state.Exhausted = &attemptPosition{Ticket: ticket.number, Slot: slot, Attempt: failure.Attempt}
			}
			if err := saveState(stateFile, *state, redact); err != nil {
				return err
			}
			if next == "" {
				if err := resetToCheckpoint(ctx, worktree, base); err != nil {
					return err
				}
				if err := askExhausted(ctx, options, stateFile, state, redact, worktree); err != nil {
					return err
				}
				next, atSlot = slot, failure.Attempt
			}
			slot = next
		}
	}
	return options.Terminal.Show(implementReport(usage, calls, outcomes, state.Escalations, options.Clock.Now().Sub(start), filepath.Base(worktree)))
}

func unchangedSince(ctx context.Context, worktree, base string) (bool, error) {
	head, err := gitCommand(ctx, worktree, "rev-parse", "HEAD")
	if err != nil {
		return false, err
	}
	status, err := gitCommand(ctx, worktree, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return false, err
	}
	return head == base && status == "", nil
}

// askUnchanged pauses the Run until the developer decides what an Attempt
// that changed nothing means. escalate is offered only below frontier.
func askUnchanged(ctx context.Context, options Options, stateFile string, state *runState, redact func(string) string, pause unchangedPause) (string, error) {
	choices := []string{"mark done", "another attempt"}
	if nextSlot(pause.Slot) != "" {
		choices = append(choices, "escalate")
	}
	question := fmt.Sprintf("Ticket %s: %s Attempt %d changed nothing and the tests pass.\nChoose %s.\n",
		pause.Ticket, pause.Slot, pause.Attempt, strings.Join(choices, ", "))
	state.Pause = &pause
	choice, err := askSaved(ctx, options, stateFile, state, redact, question, choices...)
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
	choice, err := askSaved(ctx, options, stateFile, state, redact, paused+"\n"+history+"Choose another attempt or stop.\n", "another attempt", "stop")
	if err != nil {
		return fmt.Errorf("implement: %s: %w\n%s", paused, err, history)
	}
	if choice == "stop" {
		return fmt.Errorf("implement: %s\n%s", paused, history)
	}
	state.Exhausted = nil
	return saveState(stateFile, *state, redact)
}

// askSaved asks a pause's question until the answer is one of the choices,
// saving each question before waiting and each answer before going on.
func askSaved(ctx context.Context, options Options, stateFile string, state *runState, redact func(string) string, question string, choices ...string) (string, error) {
	for {
		state.Dialogue = append(state.Dialogue, exchange{Stage: "implement", Question: question})
		if err := saveState(stateFile, *state, redact); err != nil {
			return "", err
		}
		if err := options.Terminal.Show(question); err != nil {
			return "", err
		}
		answer, err := options.Terminal.Answer(ctx)
		if err != nil {
			return "", err
		}
		state.Dialogue[len(state.Dialogue)-1].Answer = answer
		if err := saveState(stateFile, *state, redact); err != nil {
			return "", err
		}
		if answer = strings.TrimSpace(answer); slices.Contains(choices, answer) {
			return answer, nil
		}
		if err := options.Terminal.Show(fmt.Sprintf("Not understood: %q.\n", answer)); err != nil {
			return "", err
		}
	}
}

func implementPrompt(worktree string, ticket planTicket, test, slot string) string {
	prompt := fmt.Sprintf("Use /mattpocock-skills:tdd to implement Ticket %s (%s).\n"+
		"The approved Spec is %s; use the seams in its Test seams section.\n"+
		"Perch runs the Project's tests with `%s` after you finish and makes the Checkpoint.",
		ticket.file, ticket.title, specPath(worktree), test)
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
