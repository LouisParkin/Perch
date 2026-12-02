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

// parseRating reads a rating reply; anything unreadable counts as medium.
func parseRating(reply string) (string, string) {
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
		return strings.ToLower(match[1]), reason
	}
	return "medium", "unparseable rating, treated as medium"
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
func planStage(ctx context.Context, config machineConfig, request StageRequest, options Options, runDir string, state *runState, redact func(string) string) error {
	claude := filepath.Dir(request.ConfigDirectory)
	start := options.Clock.Now()
	request.Stage, request.Slot, request.Cloud = "plan", "workhorse", config.slot("workhorse")
	request.ConfigDirectory = filepath.Join(claude, "plan")
	request.Prompt = fmt.Sprintf("Use /mattpocock-skills:to-tickets to break the approved Spec at %s into Tickets.\n"+
		"Write one file per Ticket under %s, named NN-<slug>.md and numbered from 01 in dependency order.",
		specPath(request.Directory), issuesPath(request.Directory))
	turn, err := options.Runner.Start(ctx, request)
	planUsage := turn.Usage
	if recordErr := recordTurn(runDir, "plan-001", turn, state, redact); recordErr != nil {
		return recordErr
	}
	if err != nil {
		return fmt.Errorf("plan: %w", err)
	}
	tickets, err := readTickets(request.Directory)
	if err == nil && len(tickets) == 0 {
		err = fmt.Errorf("plan: to-tickets wrote no Tickets in %s", issuesPath(request.Directory))
	}
	if err != nil {
		// The model may have asked or refused instead of writing Tickets.
		return errors.Join(err, options.Terminal.Show(redact(turn.Text)+"\n"))
	}
	spec, err := readSpec(request.Directory)
	if err != nil {
		return err
	}
	var rateUsage Usage
	rateStart := options.Clock.Now()
	for i := range tickets {
		rate := request
		rate.Stage, rate.Slot, rate.Cloud = "rate", "fast", config.slot("fast")
		rate.ConfigDirectory = filepath.Join(claude, "rate-"+tickets[i].number)
		rate.Prompt = ratingRubric + "\n\nThe approved Spec, for the risks it flags:\n" + spec +
			"\n\nTicket " + tickets[i].file + ":\n" + tickets[i].content
		reply, err := options.Runner.Start(ctx, rate)
		rateUsage.add(reply.Usage)
		if recordErr := recordTurn(runDir, "rate-"+tickets[i].number, reply, state, redact); recordErr != nil {
			return recordErr
		}
		if err != nil {
			return fmt.Errorf("plan: rate Ticket %s: %w", tickets[i].number, err)
		}
		tickets[i].rating, tickets[i].reason = parseRating(reply.Text)
		if err := writeRating(request.Directory, &tickets[i]); err != nil {
			return err
		}
	}
	rateElapsed := options.Clock.Now().Sub(rateStart)
	stateFile := filepath.Join(runDir, "state.json")
	for {
		shown := planTable(tickets)
		state.Dialogue = append(state.Dialogue, exchange{Stage: "plan", Question: shown})
		if err := saveState(stateFile, *state, redact); err != nil {
			return err
		}
		if err := options.Terminal.Show(redact(shown) + "\nOverride a rating with \"NN easy|medium|hard\", /approve to accept the plan, or /quit.\n"); err != nil {
			return err
		}
		answer, err := options.Terminal.Answer(ctx)
		if err != nil {
			return fmt.Errorf("plan input: %w", err)
		}
		state.Dialogue[len(state.Dialogue)-1].Answer = answer
		if err := saveState(stateFile, *state, redact); err != nil {
			return err
		}
		answer = strings.TrimSpace(answer)
		switch {
		case answer == "/approve":
			return checkpointPlan(ctx, request, options, tickets, planUsage, rateUsage, start, rateElapsed)
		case answer == "/quit":
			return fmt.Errorf("plan stopped without approval; work is kept at %s", request.Directory)
		}
		match := ratingOverride.FindStringSubmatch(answer)
		index := -1
		for i := range tickets {
			if match != nil && tickets[i].number == match[1] {
				index = i
			}
		}
		if index < 0 {
			if err := options.Terminal.Show(fmt.Sprintf("Not understood: %q.\n", answer)); err != nil {
				return err
			}
			continue
		}
		tickets[index].rating, tickets[index].reason = match[2], "developer override"
		if err := writeRating(request.Directory, &tickets[index]); err != nil {
			return err
		}
	}
}

func checkpointPlan(ctx context.Context, request StageRequest, options Options, shown []planTicket, planUsage, rateUsage Usage, start time.Time, rateElapsed time.Duration) error {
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
	elapsed := options.Clock.Now().Sub(start)
	return options.Terminal.Show(stageReport("plan", "workhorse", 1, planUsage, elapsed) +
		stageReport("rate", "fast", len(current), rateUsage, rateElapsed) +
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
