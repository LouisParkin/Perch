package perch_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LouisParkin/Perch/internal/perch"
)

// pricedSession prices every slot at $1000 per million tokens, so a token
// costs $0.001: grill, spec, plan and rate cost $0.161 together, and each
// implement Attempt $0.15 (see planRunner and the spec fixtures' usage).
func pricedSession(t *testing.T, cap string) session {
	s := newSession(t)
	const price = "input_price = 1000.0\noutput_price = 1000.0\n"
	write(t, s.config, "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_TEST_API_KEY\"\n"+
		"[budget]\ncap = "+cap+"\n"+
		"[slots.frontier]\nmodel = \"claude-opus-5-5\"\n"+price+
		"[slots.workhorse]\nmodel = \"claude-sonnet-5-5\"\n"+price+
		"[slots.fast]\nmodel = \"claude-haiku-5-5\"\n"+price+"[skills]\ndirectory = \"/fixture/skills\"\n")
	return s
}

func TestFeaturePausesAtTheSpendingCapWithoutAStrikeAndResumes(t *testing.T) {
	s := pricedSession(t, "0.2")
	tickets, ratings := oneTicket("easy: small")
	first := newPlanRunner(t, tickets, ratings...)
	first.attempts = []attempt{red()}
	terminal, err := s.execute(context.Background(), first, append(throughPlan, "stop"), "feature", "Add rate limiting")

	if err == nil || !strings.Contains(err.Error(), "spending cap") {
		t.Fatalf("want the Run paused at the spending cap, got %v", err)
	}
	if !strings.Contains(terminal.output.String(), "Spending cap of $0.20 reached: $0.31 spent") {
		t.Fatalf("the developer was not asked at the cap:\n%s", terminal.output.String())
	}
	if got := first.implements[0].MaxBudgetUSD; got < 0.0389 || got > 0.0391 {
		t.Fatalf("want --max-budget-usd at the remaining $0.039, got %v", got)
	}

	second := newPlanRunner(t, tickets, ratings...)
	second.attempts = []attempt{green("limiter.go")}
	terminal, err = s.execute(context.Background(), second, []string{"raise 1000", "/approve"}, "resume")

	if err != nil {
		t.Fatal(err)
	}
	output := terminal.output.String()
	if !strings.Contains(output, "Spending cap of $0.20 reached") {
		t.Fatalf("resume did not ask about the cap again:\n%s", output)
	}
	if got := slots(second.implements); got != "workhorse" {
		t.Fatalf("want the Ticket to stay on workhorse, got %s", got)
	}
	if strings.Contains(output, "Attempt 2:") || !strings.Contains(output, "Ticket 01: workhorse, passed on Attempt 2") {
		t.Fatalf("the budget stop counted as a strike:\n%s", output)
	}
	for _, want := range []string{
		"Run report:",
		"implement  workhorse  2 calls  200 in  100 out  cache 0%  0 Escalations  $0.30",
		"Cloud cost: $",
		"Avoided spend: $0.0000",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("report lacks %q:\n%s", want, output)
		}
	}
}

func TestFeatureReportsCacheShareAndPricesCacheReads(t *testing.T) {
	s := pricedSession(t, "1000")
	tickets, ratings := oneTicket("easy: small")
	runner := newPlanRunner(t, tickets, ratings...)
	cached := green("limiter.go")
	cached.usage = &perch.Usage{Input: 100, CacheRead: 300, Output: 50}
	runner.attempts = []attempt{cached}

	terminal, err := s.execute(context.Background(), runner, append(throughPlan, "/approve"), "feature", "Add rate limiting")

	if err != nil {
		t.Fatal(err)
	}
	// 100 input + 300 cache reads at 0.1× + 50 output, at $1000 per million.
	if !strings.Contains(terminal.output.String(), "implement  workhorse  1 call  400 in  50 out  cache 75%  0 Escalations  $0.18") {
		t.Fatalf("report lacks the cache share or cache pricing:\n%s", terminal.output.String())
	}
}

func TestFeatureRejectsAnUnpricedCloudSlotUpFront(t *testing.T) {
	for _, tt := range []struct{ name, config, want, unwanted string }{
		{"api-key with a non-default model", "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_TEST_API_KEY\"\n" +
			"[slots.frontier]\nmodel = \"claude-opus-5-5\"\n[slots.workhorse]\nmodel = \"claude-sonnet-4-5\"\n",
			"slots.workhorse.input_price and slots.workhorse.output_price", "slots.frontier"},
		{"Bedrock", "[cloud]\nauth = \"bedrock\"\nregion = \"eu-west-1\"\n" +
			"[slots.frontier]\nmodel = \"eu.anthropic.claude-opus-5-5\"\ninput_price = 4.0\noutput_price = 20.0\n" +
			"[slots.workhorse]\nmodel = \"eu.anthropic.claude-sonnet-5-5\"\ninput_price = 2.0\n" +
			"[slots.fast]\nmodel = \"eu.anthropic.claude-haiku-5-5\"\n",
			"slots.workhorse.output_price, slots.fast.input_price and slots.fast.output_price", "slots.frontier"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newSession(t)
			write(t, s.config, tt.config+"[skills]\ndirectory = \"/fixture/skills\"\n")
			runner := newPlanRunner(t, nil)

			_, err := s.execute(context.Background(), runner, throughPlan, "feature", "Add rate limiting")

			if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), tt.unwanted) {
				t.Fatalf("want a config error naming %s, got %v", tt.want, err)
			}
			if _, err := os.Stat(s.worktree()); !os.IsNotExist(err) {
				t.Fatal("the Run started before the config error")
			}
		})
	}
}

func TestFeaturePricesTheDefaultModelsAtListPrices(t *testing.T) {
	s := newSession(t)
	runner := newPlanRunner(t, twoTickets(), "easy: small", "hard: concurrency")
	runner.rateUsage = &perch.Usage{Input: 1_000_000, Output: 200_000}
	million := &perch.Usage{Input: 1_000_000, Output: 100_000}
	workhorse, frontier := green("limiter.go"), green("handler.go")
	workhorse.usage, frontier.usage = million, million
	runner.attempts = []attempt{workhorse, frontier}

	terminal, err := s.execute(context.Background(), runner, append(throughPlan, "/approve"), "feature", "Add rate limiting")

	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"rate  fast  2 calls  2000000 in  400000 out  cache 0%  0 Escalations  $0.40",
		"implement  workhorse  1 call  1000000 in  100000 out  cache 0%  0 Escalations  $3.00",
		"implement  frontier  1 call  1000000 in  100000 out  cache 0%  0 Escalations  $6.00",
	} {
		if !strings.Contains(terminal.output.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, terminal.output.String())
		}
	}
}

// budgetStop is an Attempt Claude Code cut off at its --max-budget-usd backstop.
func budgetStop() attempt {
	return attempt{files: map[string]string{"debris.txt": "from a stopped Attempt\n"}, reply: "Partial.",
		err: fmt.Errorf("Claude stopped at --max-budget-usd: %w", perch.ErrBudgetStop)}
}

func TestFeaturePausesWhenClaudeStopsAtTheBackstopAndResumeAsksAgain(t *testing.T) {
	s := pricedSession(t, "5")
	tickets, ratings := oneTicket("easy: small")
	first := newPlanRunner(t, tickets, ratings...)
	first.attempts = []attempt{budgetStop()}
	terminal, err := s.execute(context.Background(), first, append(throughPlan, "stop"), "feature", "Add rate limiting")

	if err == nil || !strings.Contains(err.Error(), "spending cap") {
		t.Fatalf("want the Run paused at the spending cap, got %v", err)
	}
	if !strings.Contains(terminal.output.String(), "Claude Code stopped at the $5.00 spending cap; Perch counts $0.31 spent.\n"+
		"Answer raise <USD>") {
		t.Fatalf("the developer was not asked at the backstop:\n%s", terminal.output.String())
	}

	second := newPlanRunner(t, tickets, ratings...)
	second.attempts = []attempt{green("limiter.go")}
	terminal, err = s.execute(context.Background(), second, []string{"raise 6", "raise 1000", "/approve"}, "resume")

	if err != nil {
		t.Fatal(err)
	}
	output := terminal.output.String()
	if !strings.Contains(output, "Claude Code stopped at the $5.00 spending cap") {
		t.Fatalf("resume reran the stopped Attempt without asking:\n%s", output)
	}
	if got := slots(second.implements); got != "workhorse" || strings.Contains(output, "Escalation history") {
		t.Fatalf("the budget stop counted as a strike (%s):\n%s", got, output)
	}
}

func TestFeatureRerunsAnAttemptStoppedAtTheBackstopAfterARaise(t *testing.T) {
	s := pricedSession(t, "5")
	tickets, ratings := oneTicket("easy: small")
	runner := newPlanRunner(t, tickets, ratings...)
	runner.attempts = []attempt{budgetStop(), red(), green("limiter.go")}

	terminal, err := s.execute(context.Background(), runner, append(throughPlan, "raise 4", "raise 6", "raise 1000", "/approve"), "feature", "Add rate limiting")

	if err != nil {
		t.Fatal(err)
	}
	output := terminal.output.String()
	if !strings.Contains(output, `Not understood: "raise 4". A raised cap must exceed $5.00.`) {
		t.Fatalf("a raise below the stopped cap was accepted:\n%s", output)
	}
	if got := slots(runner.implements); got != "workhorse,workhorse,workhorse" {
		t.Fatalf("want the stopped Attempt rerun on workhorse without a strike, got %s:\n%s", got, output)
	}
	if !strings.Contains(output, "Escalation history:\n  Ticket 01, workhorse Attempt 1: tests failed") {
		t.Fatalf("want the rerun to be workhorse Attempt 1:\n%s", output)
	}
	if got := runner.implements[1].MaxBudgetUSD; got < 5.6889 || got > 5.6891 {
		t.Fatalf("want --max-budget-usd at the remaining $5.689 of the raised cap, got %v", got)
	}
	if tree := git(t, s.project, "ls-tree", "-r", "--name-only", "perch/add-rate-limiting"); strings.Contains(tree, "debris.txt") {
		t.Fatalf("the rerun did not start from the Ticket's Checkpoint:\n%s", tree)
	}
}

func TestFeatureRecordsTheGrillsSpendingCapQuestionButNeverSendsItToClaude(t *testing.T) {
	s := pricedSession(t, "0.001")
	if _, err := s.execute(context.Background(), newPlanRunner(t, twoTickets()),
		[]string{"Use a per-client limit.", "stop"}, "feature", "Add rate limiting"); err == nil || !strings.Contains(err.Error(), "spending cap") {
		t.Fatalf("want the grill paused at the spending cap, got %v", err)
	}

	runner := newPlanRunner(t, twoTickets())
	grill := runner.spec.grill.(*replayRunner)
	_, _ = s.execute(context.Background(), runner, []string{"raise 1000", "Use a per-client limit.", "/approve"}, "resume")

	if len(grill.requests) == 0 || !strings.Contains(grill.requests[0].Prompt, "Use a per-client limit.") {
		t.Fatalf("the rerun grill lacks the answers so far: %+v", grill.requests)
	}
	prompts := grill.requests[0].Prompt
	for _, request := range runner.spec.requests {
		prompts += request.Prompt
	}
	if strings.Contains(prompts, "Spending cap") || strings.Contains(prompts, "raise 1000") || strings.Contains(prompts, `"stop"`) {
		t.Fatalf("a spending cap question reached Claude:\n%s", prompts)
	}
	var state struct {
		Dialogue []struct {
			Stage, Question, Answer string
			Pause                   bool
		}
	}
	if err := json.Unmarshal([]byte(read(t, filepath.Join(s.project, ".perch/runs/add-rate-limiting/state.json"))), &state); err != nil {
		t.Fatal(err)
	}
	var answers []string
	for _, e := range state.Dialogue {
		if e.Pause && e.Stage == "grill" && strings.HasPrefix(e.Question, "Spending cap of $0.00 reached") {
			answers = append(answers, e.Answer)
		}
	}
	if !slices.Equal(answers, []string{"stop", "raise 1000"}) {
		t.Fatalf("want both spending cap answers recorded as grill pauses, got %v in %+v", answers, state.Dialogue)
	}
}

func TestFeatureReportCountsEachEscalationOnTheSlotItLeft(t *testing.T) {
	s := pricedSession(t, "1000")
	tickets, ratings := oneTicket("easy: small")
	runner := newPlanRunner(t, tickets, ratings...)
	runner.attempts = []attempt{red(), red(), green("limiter.go")}

	terminal, err := s.execute(context.Background(), runner, append(throughPlan, "/approve"), "feature", "Add rate limiting")

	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"implement  workhorse  2 calls  200 in  100 out  cache 0%  1 Escalation  $0.30",
		"implement  frontier  1 call  100 in  50 out  cache 0%  0 Escalations  $0.15",
	} {
		if !strings.Contains(terminal.output.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, terminal.output.String())
		}
	}
}
