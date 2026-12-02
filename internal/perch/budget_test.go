package perch_test

import (
	"context"
	"strings"
	"testing"

	"github.com/LouisParkin/Perch/internal/perch"
)

// pricedSession prices only workhorse, so the cap is reached during implement:
// plan costs $0.06 and each implement Attempt $0.15 (see planRunner usage).
func pricedSession(t *testing.T, cap string) session {
	s := newSession(t)
	write(t, s.config, "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_TEST_API_KEY\"\n"+
		"[budget]\ncap = "+cap+"\n"+
		"[slots.frontier]\nmodel = \"claude-opus-5-5\"\n"+
		"[slots.workhorse]\nmodel = \"claude-sonnet-5-5\"\ninput_price = 1000.0\noutput_price = 1000.0\n"+
		"[slots.fast]\nmodel = \"claude-haiku-5-5\"\n[skills]\ndirectory = \"/fixture/skills\"\n")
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
	if !strings.Contains(terminal.output.String(), "Spending cap of $0.20 reached: $0.21 spent") {
		t.Fatalf("the developer was not asked at the cap:\n%s", terminal.output.String())
	}
	if got := first.implements[0].MaxBudgetUSD; got < 0.139 || got > 0.141 {
		t.Fatalf("want --max-budget-usd at the remaining $0.14, got %v", got)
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
		"Avoided spend: $0.00",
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
