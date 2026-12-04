package perch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	ticketFileName = regexp.MustCompile(`^(\d{2})-[a-z0-9][a-z0-9-]*\.md$`)
	ticketHeading  = regexp.MustCompile(`(?m)^#\s+(\d{2}):\s*(.+?)\s*$`)
	blockedByLine  = regexp.MustCompile(`(?m)^\*\*Blocked by:\*\*[ \t]*(.*)$`)
	ratingLine     = regexp.MustCompile(`(?m)^\*\*Rating:\*\*[ \t]*(easy|medium|hard)[ \t]+—[ \t]+(.*)\n?`)
	ticketNumber   = regexp.MustCompile(`\b\d{2}\b`)
	ratingReply    = regexp.MustCompile(`(?i)^[*_\s]*(easy|medium|hard)\b[*_]*[ \t]*[:\-—–]?[ \t]*(.*)$`)
	ratingOverride = regexp.MustCompile(`^(\d{2})\s+(easy|medium|hard)$`)
)

const maxTicketBytes = 64 << 10

const ratingRubric = `Rate this Ticket's difficulty for routing it to a model:
- easy: one module, no new dependency, an obvious test seam
- medium: several files, or a new dependency
- hard: crosses module boundaries; touches concurrency, security or data migration; or the Spec flags it as risky
Reply with exactly one line: "easy: <reason>", "medium: <reason>" or "hard: <reason>".`

type planTicket struct {
	file      string
	number    string
	title     string
	blockedBy []string
	rating    string
	reason    string
	content   string
}

func issuesPath(worktree string) string {
	return filepath.Join(".scratch", filepath.Base(worktree), "issues")
}

// readTickets reads the Ticket files to-tickets wrote, in number order.
func readTickets(worktree string) ([]planTicket, error) {
	rel := issuesPath(worktree)
	full := worktree
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		full = filepath.Join(full, part)
		info, err := os.Lstat(full)
		if err != nil {
			return nil, fmt.Errorf("plan: read Tickets in %s: %w", rel, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, fmt.Errorf("plan: %s must be a real directory", rel)
		}
	}
	entries, err := os.ReadDir(full)
	if err != nil {
		return nil, err
	}
	var tickets []planTicket
	for _, entry := range entries {
		match := ticketFileName.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		info, err := os.Lstat(filepath.Join(full, entry.Name()))
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() > maxTicketBytes {
			return nil, fmt.Errorf("plan: Ticket %s must be a regular file under %d KiB", entry.Name(), maxTicketBytes>>10)
		}
		data, err := os.ReadFile(filepath.Join(full, entry.Name()))
		if err != nil {
			return nil, err
		}
		ticket := planTicket{file: filepath.Join(rel, entry.Name()), number: match[1], content: string(data)}
		heading := ticketHeading.FindStringSubmatch(ticket.content)
		if heading == nil || heading[1] != ticket.number {
			return nil, fmt.Errorf("plan: Ticket %s must start with the heading \"# %s: <title>\"", entry.Name(), ticket.number)
		}
		ticket.title = heading[2]
		if blocked := blockedByLine.FindStringSubmatch(ticket.content); blocked != nil {
			ticket.blockedBy = ticketNumber.FindAllString(blocked[1], -1)
		}
		if rated := ratingLine.FindStringSubmatch(ticket.content); rated != nil {
			ticket.rating, ticket.reason = rated[1], strings.TrimSpace(rated[2])
		}
		tickets = append(tickets, ticket)
	}
	sort.Slice(tickets, func(i, j int) bool { return tickets[i].number < tickets[j].number })
	return tickets, nil
}

// ratingMaxTokens bounds a Local rating reply: one line.
const ratingMaxTokens = 128

// parseRating reads a rating reply; anything unreadable counts as medium.
func parseRating(reply string) (string, string) {
	if rating, reason, ok := readRating(reply); ok {
		return rating, reason
	}
	return "medium", "unparseable rating, treated as medium"
}

func readRating(reply string) (string, string, bool) {
	for _, line := range strings.Split(reply, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		match := ratingReply.FindStringSubmatch(line)
		if match == nil {
			break
		}
		reason := strings.TrimSpace(match[2])
		if reason == "" {
			reason = "no reason given"
		}
		return strings.ToLower(match[1]), reason, true
	}
	return "", "", false
}

// writeRating records the rating in the Ticket file, after its Blocked by
// line, replacing any earlier rating.
func writeRating(worktree string, ticket *planTicket) error {
	content := ratingLine.ReplaceAllString(ticket.content, "")
	line := fmt.Sprintf("**Rating:** %s — %s\n", ticket.rating, strings.ReplaceAll(ticket.reason, "\n", " "))
	if loc := blockedByLine.FindStringIndex(content); loc != nil {
		content = content[:loc[1]] + "\n\n" + strings.TrimSuffix(line, "\n") + content[loc[1]:]
	} else {
		loc := ticketHeading.FindStringIndex(content)
		content = content[:loc[1]] + "\n\n" + strings.TrimSuffix(line, "\n") + content[loc[1]:]
	}
	if err := os.WriteFile(filepath.Join(worktree, ticket.file), []byte(content), 0600); err != nil {
		return err
	}
	ticket.content = content
	return nil
}

func planTable(tickets []planTicket) string {
	var b strings.Builder
	b.WriteString("Tickets:\n")
	for _, t := range tickets {
		blocked := ""
		if len(t.blockedBy) > 0 {
			blocked = " (blocked by " + strings.Join(t.blockedBy, ", ") + ")"
		}
		fmt.Fprintf(&b, "%s %s%s: %s — %s\n", t.number, t.title, blocked, t.rating, t.reason)
	}
	return b.String()
}

// planStage splits the approved Spec into Tickets, rates each one, and lets
// the developer override ratings before the plan Checkpoint.
func planStage(ctx context.Context, config machineConfig, local *localEndpoint, request StageRequest, options Options, runDir string, state *runState, redact func(string) string) error {
	request.Stage = "plan"
	request.Prompt = fmt.Sprintf("Use /mattpocock-skills:to-tickets to break the approved Spec at %s into Tickets.\n"+
		"Write one file per Ticket under %s, named NN-<slug>.md and numbered from 01 in dependency order.",
		specPath(request.Directory), issuesPath(request.Directory))
	tickets, planReport, err := splitTickets(ctx, config, local, request, options, runDir, state, redact)
	if err != nil {
		return err
	}
	spec, err := readSpec(request.Directory)
	if err != nil {
		return err
	}
	short := newShortCalls(config, local, options, request, runDir, state, redact)
	for i := range tickets {
		reply, err := short.call(ctx, shortCall{
			stage: "rate", name: "rate-" + tickets[i].number, ticket: tickets[i].number,
			prompt: ratingRubric + "\n\nThe approved Spec, for the risks it flags:\n" + spec +
				"\n\nTicket " + tickets[i].file + ":\n" + tickets[i].content,
			maxTokens: ratingMaxTokens, check: func(reply string) bool { _, _, ok := readRating(reply); return ok },
		})
		if err != nil {
			return fmt.Errorf("plan: rate Ticket %s: %w", tickets[i].number, err)
		}
		tickets[i].rating, tickets[i].reason = parseRating(reply)
		if err := writeRating(request.Directory, &tickets[i]); err != nil {
			return err
		}
	}
	questions := newQuestionLog(options.Terminal, state, filepath.Join(runDir, "state.json"), redact)
	for {
		answer, err := Ask(ctx, questions, Question{Stage: "plan", Ask: planTable(tickets),
			Hint: "\nOverride a rating with \"NN easy|medium|hard\", /approve to accept the plan, or /quit.\n"},
			func(answer string) (planAnswer, error) { return parsePlanAnswer(answer, tickets) })
		if err != nil {
			return err
		}
		switch {
		case answer.approve:
			return checkpointPlan(ctx, request, options, tickets, planReport+short.report("rate"))
		case answer.quit:
			return fmt.Errorf("plan stopped without approval; work is kept at %s", request.Directory)
		}
		tickets[answer.ticket].rating, tickets[answer.ticket].reason = answer.rating, "developer override"
		if err := writeRating(request.Directory, &tickets[answer.ticket]); err != nil {
			return err
		}
	}
}

// planAnswer is the developer's answer to the plan: approve, quit, or an
// override of one Ticket's rating.
type planAnswer struct {
	approve, quit bool
	ticket        int
	rating        string
}

func parsePlanAnswer(answer string, tickets []planTicket) (planAnswer, error) {
	switch answer {
	case "/approve":
		return planAnswer{approve: true}, nil
	case "/quit":
		return planAnswer{quit: true}, nil
	}
	match := ratingOverride.FindStringSubmatch(answer)
	if match == nil {
		return planAnswer{}, errors.New(`Override a rating with "NN easy|medium|hard".`)
	}
	for i := range tickets {
		if tickets[i].number == match[1] {
			return planAnswer{ticket: i, rating: match[2]}, nil
		}
	}
	return planAnswer{}, fmt.Errorf("There is no Ticket %s.", match[1])
}

// splitTickets runs to-tickets where the Router sends it. A Local run that
// fails its check is retried once on workhorse from a clean worktree.
func splitTickets(ctx context.Context, config machineConfig, local *localEndpoint, request StageRequest, options Options, runDir string, state *runState, redact func(string) string) ([]planTicket, string, error) {
	claude := filepath.Dir(request.ConfigDirectory)
	var report strings.Builder
	slot := route("plan", runTier(state), "", false)
	for {
		run := request
		run.Slot, run.Cloud, run.ConfigDirectory = slot, config.slot(slot), filepath.Join(claude, "plan")
		name, label, release := "plan-001", slot, func() {}
		if slot == routeLocal {
			lease, done, err := local.lease(ctx)
			if err != nil {
				return nil, "", err
			}
			if lease == nil {
				slot = "workhorse"
				continue
			}
			run.Cloud, run.Local, release = CloudSlotConfig{}, lease, done
			run.ConfigDirectory, name, label = filepath.Join(claude, "plan-local"), "plan-local", routeLocal+" "+lease.Model
		}
		start := options.Clock.Now()
		turn, err := options.Runner.Start(ctx, run)
		release()
		report.WriteString(stageReport("plan", label, 1, turn.Usage, options.Clock.Now().Sub(start)))
		if recordErr := recordTurn(runDir, name, turn, state, redact); recordErr != nil {
			return nil, "", recordErr
		}
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		var tickets []planTicket
		failure := err
		if err != nil {
			failure = fmt.Errorf("plan: %w", err)
		} else if !turn.Done {
			failure = fmt.Errorf("plan: incomplete turn")
		} else if tickets, failure = readTickets(request.Directory); failure == nil && len(tickets) == 0 {
			failure = fmt.Errorf("plan: to-tickets wrote no Tickets in %s", issuesPath(request.Directory))
		}
		if failure == nil {
			return tickets, report.String(), nil
		}
		if slot != routeLocal {
			if err != nil {
				return nil, "", failure
			}
			// The model may have asked or refused instead of writing Tickets.
			return nil, "", errors.Join(failure, options.Terminal.Show(redact(turn.Text)+"\n"))
		}
		f := failedAttempt{Stage: "plan", Slot: routeLocal, Attempt: 1, Reason: redact(failure.Error()), Next: "workhorse"}
		state.Escalations = append(state.Escalations, f)
		report.WriteString(escalationLine(f))
		if err := saveState(filepath.Join(runDir, "state.json"), *state, redact); err != nil {
			return nil, "", err
		}
		// Projects often ignore .scratch, which git clean leaves alone.
		if err := os.RemoveAll(filepath.Join(request.Directory, issuesPath(request.Directory))); err != nil {
			return nil, "", err
		}
		if err := resetToCheckpoint(ctx, request.Directory, "HEAD"); err != nil {
			return nil, "", err
		}
		slot = "workhorse"
	}
}

func checkpointPlan(ctx context.Context, request StageRequest, options Options, shown []planTicket, report string) error {
	current, err := readTickets(request.Directory)
	if err != nil {
		return err
	}
	if len(current) == 0 {
		return fmt.Errorf("plan: no Tickets in %s", issuesPath(request.Directory))
	}
	for _, t := range current {
		if t.rating == "" {
			return fmt.Errorf("plan: Ticket %s has no rating", t.number)
		}
	}
	if len(current) != len(shown) {
		return fmt.Errorf("plan: Tickets changed after they were shown; refusing to checkpoint unreviewed content")
	}
	for i := range current {
		if current[i].file != shown[i].file || current[i].content != shown[i].content {
			return fmt.Errorf("plan: Tickets changed after they were shown; refusing to checkpoint unreviewed content")
		}
	}
	// Only the Tickets the developer saw may enter the Checkpoint; anything
	// else in the folder was neither shown nor rated.
	entries, err := os.ReadDir(filepath.Join(request.Directory, issuesPath(request.Directory)))
	if err != nil {
		return err
	}
	ticketFiles := map[string]bool{}
	for _, t := range current {
		ticketFiles[filepath.ToSlash(t.file)] = true
	}
	for _, entry := range entries {
		if !ticketFiles[filepath.ToSlash(filepath.Join(issuesPath(request.Directory), entry.Name()))] {
			return fmt.Errorf("plan: %s is not a Ticket (want NN-<slug>.md); remove it before approving", entry.Name())
		}
	}
	if err := refuseUnreviewedChanges(ctx, request.Directory, "plan", func(file string) bool {
		return ticketFiles[file]
	}); err != nil {
		return err
	}
	// Projects often ignore .scratch; the approved Tickets must still be part
	// of the Checkpoint, without force-adding other ignored files.
	add := []string{"add", "--force", "--"}
	for _, t := range current {
		add = append(add, t.file)
	}
	if _, err := gitCommand(ctx, request.Directory, add...); err != nil {
		return err
	}
	if err := checkpoint(ctx, request.Directory, "plan"); err != nil {
		return err
	}
	return options.Terminal.Show(report +
		fmt.Sprintf("Checkpoint: perch/%s (plan).\n", filepath.Base(request.Directory)))
}

func stageReport(stage, slot string, calls int, usage Usage, elapsed time.Duration) string {
	noun := "calls"
	if calls == 1 {
		noun = "call"
	}
	return fmt.Sprintf("%s: %s, %d %s, %d input tokens, %d output tokens, %d cache creation tokens, %d cache read tokens, %s\n",
		stage, slot, calls, noun, usage.Input, usage.Output, usage.CacheCreation, usage.CacheRead, elapsed)
}

// recordTurn saves one call's redacted transcript and adds its usage to the
// Run's ledger.
func recordTurn(runDir, name string, turn Turn, state *runState, redact func(string) string) error {
	if err := os.WriteFile(filepath.Join(runDir, name+".jsonl"), []byte(redact(string(turn.Transcript))), 0600); err != nil {
		return err
	}
	state.Calls++
	state.Usage.add(turn.Usage)
	return saveState(filepath.Join(runDir, "state.json"), *state, redact)
}
