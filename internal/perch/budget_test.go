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
// implement Attempt $0.15 (see writesTickets, rates, script and the spec fixtures' usage).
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
	first := newFeatureRunner(t, tickets, ratings...)
	first.with("implement", script(t, red()))
	terminal, err := s.execute(context.Background(), first, append(throughPlan, "stop"), "feature", "Add rate limiting")

	if err == nil || !strings.Contains(err.Error(), "spending cap") {
		t.Fatalf("want the Run paused at the spending cap, got %v", err)
	}
	if !strings.Contains(terminal.output.String(), "Spending cap of $0.20 reached: $0.31 spent") {
		t.Fatalf("the developer was not asked at the cap:\n%s", terminal.output.String())
	}

	second := newFeatureRunner(t, tickets, ratings...)
	second.with("implement", script(t, green("limiter.go")))
	terminal, err = s.execute(context.Background(), second, []string{"raise 1000", "/approve"}, "resume")

	if err != nil {
		t.Fatal(err)
	}
	output := terminal.output.String()
	if !strings.Contains(output, "Spending cap of $0.20 reached") {
		t.Fatalf("resume did not ask about the cap again:\n%s", output)
	}
	if got := slots(second.of("implement")); got != "workhorse" {
		t.Fatalf("want the Ticket to stay on workhorse, got %s", got)
	}
	if got := runLedger(t, s.project).Escalations; len(got) != 1 || got[0].Attempt != 1 ||
		!strings.Contains(output, "Ticket 01: workhorse, passed on Attempt 2") {
		t.Fatalf("the budget stop counted as a strike: %+v\n%s", got, output)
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
			runner := newFeatureRunner(t, nil)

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

func budgetStop() attempt {
	return attempt{files: map[string]string{"debris.txt": "from a stopped Attempt\n"}, reply: "Partial.",
		err: fmt.Errorf("Claude stopped at --max-budget-usd: %w", perch.ErrBudgetStop)}
}

func TestFeatureRerunsAnAttemptStoppedAtTheBackstopAfterARaise(t *testing.T) {
	s := pricedSession(t, "5")
	tickets, ratings := oneTicket("easy: small")
	runner := newFeatureRunner(t, tickets, ratings...)
	runner.with("implement", script(t, budgetStop(), red(), green("limiter.go")))

	_, err := s.execute(context.Background(), runner, append(throughPlan, "raise 6", "raise 1000", "/approve"), "feature", "Add rate limiting")

	if err != nil {
		t.Fatal(err)
	}
	if got := slots(runner.of("implement")); got != "workhorse,workhorse,workhorse" {
		t.Fatalf("want the stopped Attempt rerun on workhorse without a strike, got %s", got)
	}
	if got := runLedger(t, s.project).Escalations; len(got) != 1 || got[0].Slot != "workhorse" || got[0].Attempt != 1 {
		t.Fatalf("want the rerun to be workhorse Attempt 1, got %+v", got)
	}
	if got := runner.of("implement")[1].MaxBudgetUSD; got < 5.6889 || got > 5.6891 {
		t.Fatalf("want --max-budget-usd at the remaining $5.689 of the raised cap, got %v", got)
	}
	if tree := git(t, s.project, "ls-tree", "-r", "--name-only", "perch/add-rate-limiting"); strings.Contains(tree, "debris.txt") {
		t.Fatalf("the rerun did not start from the Ticket's Checkpoint:\n%s", tree)
	}
}

func TestFeatureRecordsTheGrillsSpendingCapQuestionButNeverSendsItToClaude(t *testing.T) {
	s := pricedSession(t, "0.001")
	if _, err := s.execute(context.Background(), newFeatureRunner(t, twoTickets()),
		[]string{"Use a per-client limit.", "stop"}, "feature", "Add rate limiting"); err == nil || !strings.Contains(err.Error(), "spending cap") {
		t.Fatalf("want the grill paused at the spending cap, got %v", err)
	}

	runner := newFeatureRunner(t, twoTickets())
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
