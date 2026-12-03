package perch_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

const fullTierKey = "coli-full-private-value"

// runFullTier runs a feature against a fake external Local endpoint that
// measures as full-Tier capable and serves Qwen3-Coder; configure scripts
// the Stage runner and the endpoint before the Run.
func runFullTier(t *testing.T, tickets map[string]string, configure func(*planRunner, *colibri)) localRun {
	t.Helper()
	project, config := newPlanProjectWithTests(t, "test ! -e FAIL")
	write(t, config, "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_TEST_API_KEY\"\n"+
		"[slots.frontier]\nmodel = \"claude-opus-5-5\"\n[slots.workhorse]\nmodel = \"claude-sonnet-5-5\"\ninput_price = 3\noutput_price = 15\n"+
		"[slots.fast]\nmodel = \"claude-haiku-5-5\"\n[skills]\ndirectory = \"/fixture/skills\"\n")
	clock := &steppedClock{now: time.Unix(100, 0)}
	endpoint := newColibri(t, clock)
	endpoint.model, endpoint.prefill, endpoint.decode, endpoint.context = "qwen3-coder-30b", 2000, 50, 131072
	endpoint.apiKey = fullTierKey
	t.Setenv("LAN_COLI", fullTierKey)
	useLocal(t, config, endpoint.url, "api_key_env = \"LAN_COLI\"\n")
	endpoint.reply = localReplies{}.reply
	runner := newPlanRunner(t, tickets)
	if configure != nil {
		configure(runner, endpoint)
	}
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: clock, Forge: &recordingForge{t: t},
	})
	return localRun{project: project, runner: runner, terminal: terminal, endpoint: endpoint, clock: clock, err: err}
}

func assertLease(t *testing.T, request perch.StageRequest, endpoint *colibri) {
	t.Helper()
	if request.Slot != "local" || request.Local == nil || request.Local.URL != endpoint.url ||
		request.Local.Model != "qwen3-coder-30b" || request.Local.Token != fullTierKey {
		t.Fatalf("%s did not run on the Local lease: slot %q, lease %+v", request.Stage, request.Slot, request.Local)
	}
	if request.MaxBudgetUSD != 0 {
		t.Fatalf("%s on Local was given a Cloud budget backstop of $%.2f", request.Stage, request.MaxBudgetUSD)
	}
}

type ledgerState struct {
	Ledger []struct {
		Stage, Slot string
	}
	LocalCalls int `json:"local_calls"`
	LocalUsage struct {
		Input  int64 `json:"input_tokens"`
		Output int64 `json:"output_tokens"`
	} `json:"local_usage"`
	Escalations []struct{ Stage, Ticket, Slot, Next, Reason string }
}

func runLedger(t *testing.T, project string) ledgerState {
	t.Helper()
	var state ledgerState
	if err := json.Unmarshal([]byte(read(t, filepath.Join(project, ".perch/runs/add-rate-limiting/state.json"))), &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestFeatureImplementsAnEasyTicketOnTheLocalModelOnTheFullTier(t *testing.T) {
	run := runFullTier(t, twoTickets(), func(r *planRunner, endpoint *colibri) {
		endpoint.reply = localReplies{rate: rateByTitle}.reply
		r.attempts = []attempt{green("limiter.go"), green("handler.go")}
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	implements := run.runner.implements
	if len(implements) != 2 || implements[1].Slot != "frontier" || implements[1].Local != nil {
		t.Fatalf("want the easy Ticket on Local and the hard one on frontier, got %q", slots(implements))
	}
	assertLease(t, implements[0], run.endpoint)
	if !strings.Contains(implements[0].Prompt, "PERCH-REFUSAL:") {
		t.Fatal("the Local Attempt was not offered the Refusal line")
	}
	out := run.terminal.output.String()
	for _, want := range []string{"Tier full.", "implement: local qwen3-coder-30b, 1 call, 100 input tokens, 50 output tokens",
		"implement: frontier, 1 call,", "Ticket 01: local, passed on Attempt 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if escalated(out) {
		t.Fatalf("a passing Local Attempt was reported as an Escalation:\n%s", out)
	}
	state := runLedger(t, run.project)
	for _, e := range state.Ledger {
		if e.Slot == "local" {
			t.Fatalf("a Local run was charged to the Cloud ledger: %+v", state.Ledger)
		}
	}
	if state.LocalUsage.Input < 100 || state.LocalUsage.Output < 50 {
		t.Fatalf("the Local Attempt's usage is not Local usage: %+v", state.LocalUsage)
	}
}

func TestFeatureEscalatesAnEasyTicketFromLocalToWorkhorseToFrontier(t *testing.T) {
	tickets, _ := oneTicket("")
	run := runFullTier(t, tickets, func(r *planRunner, _ *colibri) {
		r.attempts = []attempt{red(), red(), red(), red(), green("limiter.go")}
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if got := slots(run.runner.implements); got != "local,local,workhorse,workhorse,frontier" {
		t.Fatalf("want two Attempts per level up the ladder, got %s", got)
	}
	for _, request := range run.runner.implements[:2] {
		assertLease(t, request, run.endpoint)
	}
	for _, request := range run.runner.implements[2:] {
		if request.Local != nil || request.Cloud.Model == "" {
			t.Fatalf("a Cloud Attempt carried the Local lease: %+v", request)
		}
	}
	out := run.terminal.output.String()
	for _, want := range []string{
		"Ticket 01, local Attempt 1: tests failed when Perch ran them\n",
		"Ticket 01, local Attempt 2: tests failed when Perch ran them; escalated to workhorse",
		"Ticket 01, workhorse Attempt 2: tests failed when Perch ran them; escalated to frontier",
		"Ticket 01: frontier, passed on Attempt 5",
		"implement: local qwen3-coder-30b, 2 calls,",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
}

func TestFeatureEscalatesALocalRefusalToWorkhorseAtOnce(t *testing.T) {
	tickets, _ := oneTicket("")
	refusing := green("partial.go")
	refusing.reply = "I read the Ticket.\nPERCH-REFUSAL: needs a design change across packages\n"
	run := runFullTier(t, tickets, func(r *planRunner, _ *colibri) {
		r.attempts = []attempt{refusing, green("limiter.go")}
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if got := slots(run.runner.implements); got != "local,workhorse" {
		t.Fatalf("want a Local Refusal to escalate without a second Local Attempt, got %s", got)
	}
	if out := run.terminal.output.String(); !strings.Contains(out,
		"Ticket 01, local Attempt 1: Refusal: needs a design change across packages; escalated to workhorse") {
		t.Fatalf("report lacks the Refusal and its reason:\n%s", out)
	}
	if strings.Contains(git(t, run.project, "ls-tree", "-r", "--name-only", "perch/add-rate-limiting"), "partial.go") {
		t.Fatal("the refused Attempt's edits were kept")
	}
}

func TestFeatureSplitsTheSpecIntoTicketsOnTheLocalModelOnTheFullTier(t *testing.T) {
	tickets, _ := oneTicket("")
	run := runFullTier(t, tickets, nil)

	if run.err != nil {
		t.Fatal(run.err)
	}
	if len(run.runner.plans) != 1 {
		t.Fatalf("want one to-tickets run, got %d", len(run.runner.plans))
	}
	assertLease(t, run.runner.plans[0], run.endpoint)
	if len(run.runner.rates) != 0 || len(ratings(run.endpoint.calls())) != 1 {
		t.Fatalf("want the rating as a Local short call, got %d Cloud ratings", len(run.runner.rates))
	}
	out := run.terminal.output.String()
	if !strings.Contains(out, "plan: local qwen3-coder-30b, 1 call, 40 input tokens, 20 output tokens") || escalated(out) {
		t.Fatalf("report lacks the Local plan run:\n%s", out)
	}
	if !strings.Contains(git(t, run.project, "log", "--format=%B", "perch/add-rate-limiting"), "Perch-Checkpoint: plan") {
		t.Fatal("no plan Checkpoint")
	}
}

func TestFeatureRetriesAFailedLocalTicketSplitOnceOnWorkhorse(t *testing.T) {
	tickets, _ := oneTicket("")
	run := runFullTier(t, tickets, func(r *planRunner, _ *colibri) {
		r.after = func(request perch.StageRequest) {
			if request.Slot == "local" {
				// Projects often ignore .scratch, so a reset leaves it alone.
				exclude := git(t, request.Directory, "rev-parse", "--path-format=absolute", "--git-common-dir")
				write(t, filepath.Join(exclude, "info/exclude"), ".scratch/\n")
				write(t, filepath.Join(request.Directory, ".scratch/add-rate-limiting/issues/01-limiter.md"), "no heading\n")
				write(t, filepath.Join(request.Directory, ".scratch/add-rate-limiting/issues/notes.md"), "debris\n")
			}
		}
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if got := slots(run.runner.plans); got != "local,workhorse" {
		t.Fatalf("want one retry on workhorse, got %s", got)
	}
	if run.runner.plans[1].Local != nil || run.runner.plans[1].Cloud.Model != "claude-sonnet-5-5" {
		t.Fatalf("the retry did not run on workhorse: %+v", run.runner.plans[1])
	}
	out := run.terminal.output.String()
	for _, want := range []string{"plan: local qwen3-coder-30b, 1 call,", "plan: workhorse, 1 call,",
		`Escalation: plan on the Local model: plan: Ticket 01-limiter.md must start with the heading "# 01: <title>"; escalated to workhorse`} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if tree := git(t, run.project, "ls-tree", "-r", "--name-only", "perch/add-rate-limiting"); strings.Contains(tree, "notes.md") {
		t.Fatalf("the failed Local split left files behind:\n%s", tree)
	}
	state := runLedger(t, run.project)
	if len(state.Escalations) != 1 || state.Escalations[0].Stage != "plan" || state.Escalations[0].Slot != "local" || state.Escalations[0].Next != "workhorse" {
		t.Fatalf("Escalation not in the Run's ledger: %+v", state.Escalations)
	}
}

func TestFeatureReviewsTheStandardsAxisWithTheSkillOnTheLocalModelOnTheFullTier(t *testing.T) {
	tickets, _ := oneTicket("")
	run := runFullTier(t, tickets, nil)

	if run.err != nil {
		t.Fatal(run.err)
	}
	if got := standardsSlots(run.runner.reviews); got != "local" {
		t.Fatalf("want the Standards Skill on Local, got %q", got)
	}
	for _, review := range run.runner.reviews {
		switch review.Stage {
		case "review-standards":
			assertLease(t, review, run.endpoint)
			if !strings.Contains(review.Prompt, "mattpocock-skills:code-review on the Standards axis") {
				t.Fatalf("the Local Standards run is not the Skill:\n%s", review.Prompt)
			}
		case "review-spec":
			if review.Slot != "frontier" || review.Local != nil {
				t.Fatalf("the Spec axis left frontier: %+v", review)
			}
		}
	}
	if n := len(localCalls(run.endpoint.calls(), standardsPrompt)); n != 0 {
		t.Fatalf("sent %d Standards short calls on the full Tier", n)
	}
	review := checkpointCommit(t, run.project, "Perch: review")
	if got := git(t, run.project, "show", review+":.scratch/add-rate-limiting/review-standards.md"); got != strings.TrimSpace(read(t, reviewFixtures+"review-standards.md")) {
		t.Fatalf("the Local Skill's findings were not committed:\n%s", got)
	}
	out := run.terminal.output.String()
	if !strings.Contains(out, "review-standards: local qwen3-coder-30b, 1 call,") || !strings.Contains(out, "review-spec: frontier, 1 call,") || escalated(out) {
		t.Fatalf("report lacks the Local Standards run:\n%s", out)
	}
}

func TestFeatureRetriesAFailedLocalStandardsSkillOnceOnFast(t *testing.T) {
	tickets, _ := oneTicket("")
	findings := ".scratch/add-rate-limiting/review-standards.md"
	run := runFullTier(t, tickets, func(r *planRunner, _ *colibri) {
		r.reviewRuns = map[string]attempt{"review-standards": {files: map[string]string{findings: "## Standards\n\nNo findings.\n"}, reply: "Done."}}
		r.beforeReview = func(request perch.StageRequest) {
			if request.Slot == "local" {
				write(t, filepath.Join(request.Directory, findings), "I need the Spec first.\n")
				write(t, filepath.Join(request.Directory, "review-debris.txt"), "edited by review\n")
			}
		}
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if got := standardsSlots(run.runner.reviews); got != "local,fast" {
		t.Fatalf("want one retry with the Skill on fast, got %q", got)
	}
	review := checkpointCommit(t, run.project, "Perch: review")
	if got := git(t, run.project, "show", review+":"+findings); got != "## Standards\n\nNo findings." {
		t.Fatalf("the retry's findings were not committed:\n%s", got)
	}
	if tree := git(t, run.project, "ls-tree", "-r", "--name-only", review); strings.Contains(tree, "review-debris.txt") {
		t.Fatalf("the failed Local review's edit was kept:\n%s", tree)
	}
	out := run.terminal.output.String()
	for _, want := range []string{"review-standards: local qwen3-coder-30b, 1 call,", "review-standards: fast, 1 call,",
		"Escalation: review-standards on the Local model: review-standards: " + findings + " must have findings under a Markdown heading named 'Standards'; escalated to fast"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
}

func TestFeatureMovesAgentStagesToTheCloudOnlyColumnWhenTheLocalEndpointStopsAnswering(t *testing.T) {
	tickets, _ := oneTicket("")
	run := runFullTier(t, tickets, func(r *planRunner, endpoint *colibri) {
		r.attempts = []attempt{green("limiter.go")}
		r.after = func(perch.StageRequest) { endpoint.health = http.StatusServiceUnavailable }
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if slots(run.runner.plans) != "local" {
		t.Fatalf("want the split on Local before the endpoint stopped, got %s", slots(run.runner.plans))
	}
	if got := slots(run.runner.implements); got != "workhorse" || run.runner.implements[0].Local != nil {
		t.Fatalf("want the easy Ticket routed to workhorse, got %s", got)
	}
	if got := standardsSlots(run.runner.reviews); got != "fast" {
		t.Fatalf("want the Standards Skill routed to fast, got %q", got)
	}
	out := run.terminal.output.String()
	if !strings.Contains(out, "Local endpoint became unavailable (/health answered 503 Service Unavailable); the rest of the Run uses the cloud-only Tier.") ||
		escalated(out) || strings.Contains(out, "Escalation:") {
		t.Fatalf("unavailability not reported as routing:\n%s", out)
	}
}

// costlySpec makes the Spec run spend the whole default cap.
type costlySpec struct{ *planRunner }

func (r costlySpec) Start(ctx context.Context, request perch.StageRequest) (perch.Turn, error) {
	turn, err := r.planRunner.Start(ctx, request)
	if request.Stage == "spec" {
		turn.Usage = perch.Usage{Input: 1_000_000}
	}
	return turn, err
}

func TestFeatureRunsLocalAgentStagesPastTheSpendingCap(t *testing.T) {
	tickets, _ := oneTicket("")
	project, config := newPlanProjectWithTests(t, "test ! -e FAIL")
	write(t, config, "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_TEST_API_KEY\"\n"+
		"[slots.frontier]\nmodel = \"claude-opus-5-5\"\ninput_price = 10\noutput_price = 50\n[slots.workhorse]\nmodel = \"claude-sonnet-5-5\"\n"+
		"[slots.fast]\nmodel = \"claude-haiku-5-5\"\n[skills]\ndirectory = \"/fixture/skills\"\n")
	clock := &steppedClock{now: time.Unix(100, 0)}
	endpoint := newColibri(t, clock)
	endpoint.model, endpoint.prefill, endpoint.decode, endpoint.context = "qwen3-coder-30b", 2000, 50, 131072
	endpoint.reply = localReplies{}.reply
	useLocal(t, config, endpoint.url, "")
	runner := newPlanRunner(t, tickets)
	runner.attempts = []attempt{green("limiter.go")}
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: costlySpec{runner}, Terminal: terminal, Clock: clock, Forge: &recordingForge{t: t},
	})

	if err == nil || !strings.Contains(err.Error(), "spending cap reached") {
		t.Fatalf("want the Run paused at the cap on the next Cloud run, got %v", err)
	}
	if slots(runner.plans) != "local" || slots(runner.implements) != "local" {
		t.Fatalf("want the split and the Attempt on Local past the cap, got %q and %q", slots(runner.plans), slots(runner.implements))
	}
	out := terminal.output.String()
	implemented, paused := strings.Index(out, "implement: local qwen3-coder-30b, 1 call,"), strings.Index(out, "Spending cap of $10.00 reached")
	if implemented < 0 || paused < implemented || strings.Count(out, "Spending cap of") != 1 {
		t.Fatalf("a Local run stopped at the cap:\n%s", out)
	}
	if reviews := stageSlots(runner.reviews); reviews != "review-standards/local" {
		t.Fatalf("want only the Local Standards run before the pause, got %s", reviews)
	}
}

func stageSlots(requests []perch.StageRequest) string {
	var s []string
	for _, r := range requests {
		s = append(s, r.Stage+"/"+r.Slot)
	}
	return strings.Join(s, ",")
}

func TestFeatureRoutesTheNextAttemptToWorkhorseWhenTheLocalEndpointStopsBetweenAttempts(t *testing.T) {
	tickets, _ := oneTicket("")
	run := runFullTier(t, tickets, func(r *planRunner, endpoint *colibri) {
		r.attempts = []attempt{red(), green("limiter.go")}
		r.beforeAttempt = func(_ perch.StageRequest, n int) {
			if n == 1 {
				endpoint.health = http.StatusServiceUnavailable
			}
		}
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if got := slots(run.runner.implements); got != "local,workhorse" {
		t.Fatalf("want the second Attempt routed to workhorse, got %s", got)
	}
	out := run.terminal.output.String()
	for _, want := range []string{"Ticket 01, local Attempt 1: tests failed when Perch ran them\n",
		"Local endpoint became unavailable (/health answered 503 Service Unavailable)", "Ticket 01: workhorse, passed on Attempt 2"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "escalated to") {
		t.Fatalf("routing around an unavailable endpoint was reported as an Escalation:\n%s", out)
	}
}

func TestFeatureStartsEasyTicketsOnWorkhorseWhenTheLocalModelIsNotQwen3Coder(t *testing.T) {
	run := runFullTier(t, twoTickets(), func(r *planRunner, endpoint *colibri) {
		endpoint.model = "qwen36-35b"
		r.attempts = []attempt{green("limiter.go"), green("handler.go")}
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if got := slots(run.runner.implements); got != "workhorse,workhorse" {
		t.Fatalf("want both easy Tickets to start on workhorse, got %s", got)
	}
	for _, request := range run.runner.implements {
		if request.Local != nil || request.Cloud.Model != "claude-sonnet-5-5" {
			t.Fatalf("an easy Ticket did not run on the workhorse Cloud slot: %+v", request)
		}
	}
	out := run.terminal.output.String()
	note := "The Local endpoint serves Qwen3.6-35B-A3B, not Qwen3-Coder-30B-A3B; easy Tickets start on workhorse, which is routing, not Escalation.\n"
	if strings.Count(out, note) != 1 {
		t.Fatalf("want one note that easy Tickets start on workhorse:\n%s", out)
	}
	for _, want := range []string{"Ticket 01: workhorse, passed on Attempt 1", "Ticket 02: workhorse, passed on Attempt 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if escalated(out) {
		t.Fatalf("starting easy Tickets on workhorse was reported as an Escalation:\n%s", out)
	}
}
