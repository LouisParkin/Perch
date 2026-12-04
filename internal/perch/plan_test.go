package perch_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

func TestFeaturePlanRatesTicketsAndCheckpointsAfterApproval(t *testing.T) {
	project, config := newPlanProject(t)
	runner := newPlanRunner(t, map[string]string{
		"01-limiter.md":      ticket("01", "Per-client limiter", "None (can start immediately)"),
		"02-wire-handler.md": ticket("02", "Apply the limiter to GET /{code}", "01"),
	}, "easy: one module, no new dependency", "hard: touches concurrency")
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err != nil {
		t.Fatal(err)
	}
	if len(runner.plans) != 1 || runner.plans[0].Slot != "workhorse" || runner.plans[0].Cloud.Model != "claude-sonnet-5-5" {
		t.Fatalf("want one to-tickets call on workhorse, got %+v", runner.plans)
	}
	for _, want := range []string{"mattpocock-skills:to-tickets", ".scratch/add-rate-limiting/spec.md", ".scratch/add-rate-limiting/issues"} {
		if !strings.Contains(runner.plans[0].Prompt, want) {
			t.Errorf("plan prompt lacks %q", want)
		}
	}
	if len(runner.rates) != 2 {
		t.Fatalf("want one rating call per Ticket, got %d", len(runner.rates))
	}
	for i, title := range []string{"Per-client limiter", "Apply the limiter to GET /{code}"} {
		rate := runner.rates[i]
		if rate.Slot != "fast" || rate.Cloud.Model != "claude-haiku-5-5" || !strings.Contains(rate.Prompt, title) {
			t.Fatalf("rating call %d not on fast for %q: %+v", i, title, rate)
		}
	}
	branch := "perch/add-rate-limiting"
	spec := git(t, project, "show", branch+":.scratch/add-rate-limiting/spec.md")
	for i, rate := range runner.rates {
		if !strings.Contains(rate.Prompt, spec) {
			t.Fatalf("rating call %d can't see the Spec, so its risks can't make a Ticket hard", i)
		}
	}
	issues := ".scratch/add-rate-limiting/issues/"
	if got := git(t, project, "show", branch+":"+issues+"01-limiter.md"); !strings.Contains(got, "**Rating:** easy — one module, no new dependency") {
		t.Fatalf("Ticket 01 not checkpointed with its rating:\n%s", got)
	}
	if got := git(t, project, "show", branch+":"+issues+"02-wire-handler.md"); !strings.Contains(got, "**Rating:** hard — touches concurrency") {
		t.Fatalf("Ticket 02 not checkpointed with its rating:\n%s", got)
	}
	if got := git(t, project, "log", "--format=%B", branch); !strings.Contains(got, "Perch-Checkpoint: plan") {
		t.Fatalf("no plan Checkpoint:\n%s", got)
	}
	output := terminal.output.String()
	for _, want := range []string{"01 Per-client limiter: easy", "02 Apply the limiter to GET /{code} (blocked by 01): hard"} {
		if !strings.Contains(output, want) {
			t.Errorf("plan shown to the developer lacks %q:\n%s", want, output)
		}
	}
}

func newPlanProject(t *testing.T) (string, string) {
	t.Helper()
	project, config := newProject(t, "true")
	write(t, config, "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_TEST_API_KEY\"\n"+
		"[slots.frontier]\nmodel = \"claude-opus-5-5\"\n[slots.workhorse]\nmodel = \"claude-sonnet-5-5\"\n"+
		"[slots.fast]\nmodel = \"claude-haiku-5-5\"\n[skills]\ndirectory = \"/fixture/skills\"\n")
	return project, config
}

func ticket(number, title, blockedBy string) string {
	return fmt.Sprintf("# %s: %s\n\n**What to build:** %s.\n\n**Blocked by:** %s\n\n**Status:** ready-for-agent\n\n- [ ] It works\n",
		number, title, title, blockedBy)
}

// planRunner replays grill and spec from their fixtures, writes the given
// Ticket files when plan runs, and answers rating calls in order.
type planRunner struct {
	t       *testing.T
	spec    *specFixtureRunner
	tickets map[string]string
	ratings []string
	reply   string
	// rateUsage overrides each rating call's usage.
	rateUsage *perch.Usage
	plans     []perch.StageRequest
	rates     []perch.StageRequest
	after     func(perch.StageRequest)

	attempts      []attempt
	implements    []perch.StageRequest
	beforeAttempt func(perch.StageRequest, int)

	// reviewRuns and fixRun script those Stages; without them the review
	// fixtures answer.
	reviewRuns  map[string]attempt
	fixRun      *attempt
	reviews     []perch.StageRequest
	reviewHeads []string
	// reviewBudgets is the time each review run had before its deadline, or 0.
	reviewBudgets []time.Duration
	beforeReview  func(perch.StageRequest)
	fixes         []perch.StageRequest

	// deliverRun scripts the PR-text call; without it the deliver fixture
	// answers.
	deliverRun    *attempt
	delivers      []perch.StageRequest
	beforeDeliver func(perch.StageRequest)
}

func newPlanRunner(t *testing.T, tickets map[string]string, ratings ...string) *planRunner {
	return &planRunner{t: t, spec: &specFixtureRunner{t: t, grill: &replayRunner{t: t}},
		tickets: tickets, ratings: ratings, reply: "Wrote the Tickets."}
}

func (r *planRunner) Start(ctx context.Context, request perch.StageRequest) (perch.Turn, error) {
	switch request.Stage {
	case "plan":
		r.plans = append(r.plans, request)
		dir := filepath.Join(request.Directory, ".scratch", filepath.Base(request.Directory), "issues")
		if err := os.MkdirAll(dir, 0700); err != nil {
			r.t.Fatal(err)
		}
		for name, content := range r.tickets {
			write(r.t, filepath.Join(dir, name), content)
		}
		if r.after != nil {
			r.after(request)
		}
		return perch.Turn{Text: r.reply, SessionID: "plan-fixture-session", Done: true,
			Usage: perch.Usage{Input: 40, Output: 20}, Transcript: []byte(`{"type":"result"}`)}, nil
	case "implement":
		return r.implement(request)
	case "review-standards", "review-spec":
		return r.review(ctx, request)
	case "fix":
		return r.fix(request)
	case "deliver":
		return r.deliver(request)
	case "rate":
		r.rates = append(r.rates, request)
		if len(r.rates) > len(r.ratings) {
			r.t.Fatalf("unexpected rating call %d", len(r.rates))
		}
		usage := perch.Usage{Input: 8, Output: 4}
		if r.rateUsage != nil {
			usage = *r.rateUsage
		}
		return perch.Turn{Text: r.ratings[len(r.rates)-1], SessionID: fmt.Sprintf("rate-%d", len(r.rates)), Done: true,
			Usage: usage, Transcript: []byte(`{"type":"result"}`)}, nil
	}
	return r.spec.Start(ctx, request)
}

func (r *planRunner) Continue(ctx context.Context, request perch.StageRequest, session, answer string) (perch.Turn, error) {
	if request.Stage != "grill" && request.Stage != "spec" {
		return perch.Turn{}, fmt.Errorf("%s must not be continued", request.Stage)
	}
	return r.spec.Continue(ctx, request, session, answer)
}

// fixturePlanTurn answers the Stages after spec for tests about earlier
// Stages: one Ticket, rated easy, implemented by a no-op Attempt, then the
// review, fix and deliver fixtures.
func fixturePlanTurn(t *testing.T, request perch.StageRequest) (perch.Turn, bool) {
	t.Helper()
	switch request.Stage {
	case "plan":
		dir := filepath.Join(request.Directory, ".scratch", filepath.Base(request.Directory), "issues")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, "01-fixture.md"), ticket("01", "Fixture Ticket", "None (can start immediately)"))
		return perch.Turn{Text: "Wrote the Tickets.", SessionID: "plan-fixture-session", Done: true, Transcript: []byte(`{"type":"result"}`)}, true
	case "rate":
		return perch.Turn{Text: "easy: fixture", SessionID: "rate-fixture-session", Done: true, Transcript: []byte(`{"type":"result"}`)}, true
	case "implement":
		write(t, filepath.Join(request.Directory, filepath.Base(request.ConfigDirectory)+".go"), "package fixture\n")
		return perch.Turn{Text: "Done.", SessionID: "implement-fixture-session", Done: true, Transcript: []byte(`{"type":"result"}`)}, true
	case "review-standards", "review-spec", "fix":
		return replayReviewFixture(t, request), true
	case "deliver":
		return replayDeliverFixture(t, request), true
	}
	return perch.Turn{}, false
}

func TestFeaturePlanTreatsAnUnreadableRatingAsMediumAndTakesOverrides(t *testing.T) {
	project, config := newPlanProject(t)
	runner := newPlanRunner(t, map[string]string{
		"01-limiter.md":      ticket("01", "Per-client limiter", "None (can start immediately)"),
		"02-wire-handler.md": ticket("02", "Apply the limiter", "01"),
	}, "It depends on how you look at it.", "easy: small")
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "what?", "02 hard", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err != nil {
		t.Fatal(err)
	}
	issues := "perch/add-rate-limiting:.scratch/add-rate-limiting/issues/"
	if got := git(t, project, "show", issues+"01-limiter.md"); !strings.Contains(got, "**Rating:** medium — unparseable rating, treated as medium") {
		t.Fatalf("unreadable rating not treated as medium:\n%s", got)
	}
	if got := git(t, project, "show", issues+"02-wire-handler.md"); !strings.Contains(got, "**Rating:** hard — developer override") ||
		strings.Contains(got, "easy") {
		t.Fatalf("override is not the committed rating:\n%s", got)
	}
	if !strings.Contains(terminal.output.String(), `Not understood: "what?"`) {
		t.Fatal("an unrecognised answer was not reported")
	}
}

func TestFeaturePlanFailsWithoutAPlanCheckpoint(t *testing.T) {
	for _, tt := range []struct {
		name    string
		tickets map[string]string
		ratings []string
		after   func(perch.StageRequest)
		want    string
	}{
		{name: "no Tickets", tickets: map[string]string{}, want: "wrote no Tickets"},
		{name: "rating call fails", tickets: map[string]string{"01-a.md": ticket("01", "A", "None")}, want: "rate Ticket 01"},
		{name: "change outside the Tickets", tickets: map[string]string{"01-a.md": ticket("01", "A", "None")}, ratings: []string{"easy: a"},
			after: func(request perch.StageRequest) {
				write(t, filepath.Join(request.Directory, "README.md"), "edited by to-tickets\n")
			},
			want: "did not review: README.md"},
		{name: "Ticket without its heading", tickets: map[string]string{"01-a.md": "no heading\n"}, want: `heading "# 01: <title>"`},
		{name: "stray file beside the Tickets", tickets: map[string]string{"01-a.md": ticket("01", "A", "None"), "notes.md": "scratch\n"},
			ratings: []string{"easy: a"}, want: "notes.md is not a Ticket"},
		{name: "misnamed Ticket", tickets: map[string]string{"01-a.md": ticket("01", "A", "None"), "1-b.md": ticket("01", "B", "None")},
			ratings: []string{"easy: a"}, want: "1-b.md is not a Ticket"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project, config := newPlanProject(t)
			runner := newPlanRunner(t, tt.tickets, tt.ratings...)
			runner.reply = "Which issue tracker should I use?"
			runner.after = tt.after
			terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

			err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
				Directory: project, ConfigFile: config, Runner: &failingRates{planRunner: runner}, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
			})

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want an error containing %q, got %v", tt.want, err)
			}
			if strings.Contains(git(t, project, "log", "--format=%B", "perch/add-rate-limiting"), "Perch-Checkpoint: plan") {
				t.Fatal("a failed plan was checkpointed")
			}
			if tt.name == "no Tickets" && !strings.Contains(terminal.output.String(), "Which issue tracker should I use?") {
				t.Fatal("the model's reply was not shown when it wrote no Tickets")
			}
		})
	}
}

func TestFeaturePlanRatesTicketsAgainstASpecOverTheArgumentLimitOnACloudSlot(t *testing.T) {
	t.Setenv("PERCH_TEST_API_KEY", "sk-ant-plan-private-value")
	project, config := newPlanProject(t)
	runner := newPlanRunner(t, map[string]string{
		"01-limiter.md":      ticket("01", "Per-client limiter", "None (can start immediately)"),
		"02-wire-handler.md": ticket("02", "Apply the limiter", "01"),
	})
	// Linux limits one argument to 128 KiB (MAX_ARG_STRLEN).
	padding := "\n## Background\n\n" + strings.Repeat("A long paragraph of approved context for the rating call.\n", 2600)
	runner.spec.after = func(request perch.StageRequest, _ int) {
		path := filepath.Join(request.Directory, ".scratch", filepath.Base(request.Directory), "spec.md")
		write(t, path, read(t, path)+padding)
	}
	records := t.TempDir()
	stream := strings.Split(strings.TrimSpace(read(t, "../../testdata/fixtures/spike-01/bedrock-isolated.jsonl")), "\n")
	var result map[string]any
	if err := json.Unmarshal([]byte(stream[len(stream)-1]), &result); err != nil {
		t.Fatal(err)
	}
	result["result"] = "easy: one module"
	last, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	stream[len(stream)-1] = string(last)
	write(t, filepath.Join(records, "response.jsonl"), strings.Join(stream, "\n")+"\n")
	rates := &claudeRates{planRunner: runner, claude: &perch.ClaudeRunner{Executable: fakeClaude(t, records, records)}}
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

	err = perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: rates, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err != nil {
		t.Fatal(err)
	}
	if len(runner.rates) != 2 || runner.rates[0].Slot != "fast" || len(runner.rates[0].Prompt) <= 128<<10 {
		t.Fatalf("want two Cloud rating calls with prompts over 128 KiB, got %d", len(runner.rates))
	}
	issues := "perch/add-rate-limiting:.scratch/add-rate-limiting/issues/"
	for _, name := range []string{"01-limiter.md", "02-wire-handler.md"} {
		if got := git(t, project, "show", issues+name); !strings.Contains(got, "**Rating:** easy — one module") {
			t.Fatalf("Ticket %s not rated by the Cloud call:\n%s", name, got)
		}
	}
	if record := processRecord(t, records); record.Stdin != runner.rates[1].Prompt {
		t.Fatal("the rating call did not receive its whole prompt on stdin")
	}
}

// claudeRates makes rating calls through a ClaudeRunner and its fake claude.
type claudeRates struct {
	*planRunner
	claude *perch.ClaudeRunner
}

func (r *claudeRates) Start(ctx context.Context, request perch.StageRequest) (perch.Turn, error) {
	if request.Stage == "rate" {
		r.rates = append(r.rates, request)
		return r.claude.Start(ctx, request)
	}
	return r.planRunner.Start(ctx, request)
}

// failingRates fails a rating call when no rating was scripted for it.
type failingRates struct{ *planRunner }

func (r *failingRates) Start(ctx context.Context, request perch.StageRequest) (perch.Turn, error) {
	if request.Stage == "rate" && len(r.rates) >= len(r.ratings) {
		r.rates = append(r.rates, request)
		return perch.Turn{Transcript: []byte(`{"type":"result"}`)}, fmt.Errorf("Bedrock throttled the request")
	}
	return r.planRunner.Start(ctx, request)
}

func TestFeaturePlanUsesTheSpecSlotDefaultsWithAnAPIKey(t *testing.T) {
	project, config := newProject(t, "true")
	runner := newPlanRunner(t, map[string]string{"01-a.md": ticket("01", "A", "None")}, "easy: a")
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err != nil {
		t.Fatal(err)
	}
	if runner.plans[0].Cloud.Model != "claude-sonnet-5-5" || runner.rates[0].Cloud.Model != "claude-haiku-5-5" {
		t.Fatalf("want the Spec's workhorse and fast defaults, got %q and %q", runner.plans[0].Cloud.Model, runner.rates[0].Cloud.Model)
	}
}

func TestFeatureOnBedrockRequiresEverySlotModel(t *testing.T) {
	project, config := newProject(t, "true")
	write(t, config, "[cloud]\nauth = \"bedrock\"\nregion = \"eu-west-1\"\n"+
		"[slots.frontier]\nmodel = \"eu.anthropic.claude-opus-5-5\"\n[skills]\ndirectory = \"/fixture/skills\"\n")

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: newPlanRunner(t, nil), Terminal: &scriptedTerminal{}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err == nil || !strings.Contains(err.Error(), "slots.workhorse") || !strings.Contains(err.Error(), "slots.fast") {
		t.Fatalf("want Bedrock to require workhorse and fast models, got %v", err)
	}
}

func TestFeaturePlanCheckpointsDespiteGitLineEndingWarnings(t *testing.T) {
	project, config := newPlanProject(t)
	// A tracked Ticket that plan rewrites; with core.autocrlf=true git diff
	// warns about its line endings on stderr.
	issues := filepath.Join(project, ".scratch/add-rate-limiting/issues")
	write(t, filepath.Join(issues, "01-limiter.md"), "# 01: An older limiter\n")
	git(t, project, "add", "--force", ".scratch")
	git(t, project, "commit", "-qm", "Track an earlier Ticket")
	git(t, project, "push", "-q", "origin", "HEAD")
	git(t, project, "config", "core.autocrlf", "true")
	runner := newPlanRunner(t, map[string]string{"01-limiter.md": ticket("01", "Per-client limiter", "None (can start immediately)")}, "easy: small")
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err != nil && strings.Contains(err.Error(), "refusing to checkpoint") {
		t.Fatalf("a git warning was read as an unreviewed file: %v", err)
	}
	if !strings.Contains(git(t, project, "log", "--format=%B", "perch/add-rate-limiting"), "Perch-Checkpoint: plan") {
		t.Fatalf("no plan Checkpoint: %v", err)
	}
}
