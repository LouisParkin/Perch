package perch_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/LouisParkin/Perch/internal/perch"
)

func TestFeaturePlanRatesTicketsAndCheckpointsAfterApproval(t *testing.T) {
	project, config := newPlanProject(t)
	runner := newFeatureRunner(t, map[string]string{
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
	if len(runner.of("plan")) != 1 || runner.of("plan")[0].Slot != "workhorse" || runner.of("plan")[0].Cloud.Model != "claude-sonnet-5-5" {
		t.Fatalf("want one to-tickets call on workhorse, got %+v", runner.of("plan"))
	}
	for _, want := range []string{"mattpocock-skills:to-tickets", ".scratch/add-rate-limiting/spec.md", ".scratch/add-rate-limiting/issues"} {
		if !strings.Contains(runner.of("plan")[0].Prompt, want) {
			t.Errorf("plan prompt lacks %q", want)
		}
	}
	if len(runner.of("rate")) != 2 {
		t.Fatalf("want one rating call per Ticket, got %d", len(runner.of("rate")))
	}
	for i, title := range []string{"Per-client limiter", "Apply the limiter to GET /{code}"} {
		rate := runner.of("rate")[i]
		if rate.Slot != "fast" || rate.Cloud.Model != "claude-haiku-5-5" || !strings.Contains(rate.Prompt, title) {
			t.Fatalf("rating call %d not on fast for %q: %+v", i, title, rate)
		}
	}
	branch := "perch/add-rate-limiting"
	spec := git(t, project, "show", branch+":.scratch/add-rate-limiting/spec.md")
	for i, rate := range runner.of("rate") {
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

// runnerFunc is a fake for one Stage: it answers that Stage's Start calls.
type runnerFunc func(ctx context.Context, request perch.StageRequest) (perch.Turn, error)

// stagesRunner is the Stage runner for feature tests. It records every
// request; a Stage the scenario fakes runs its fake, grill and spec replay
// their fixtures, and every other Stage answers from its fixture.
type stagesRunner struct {
	t        *testing.T
	spec     *specFixtureRunner
	fakes    map[string]runnerFunc
	mu       sync.Mutex
	requests []perch.StageRequest
}

// newFeatureRunner fakes plan writing tickets and the Cloud rating calls
// answering ratings in order.
func newFeatureRunner(t *testing.T, tickets map[string]string, ratings ...string) *stagesRunner {
	r := &stagesRunner{t: t, spec: &specFixtureRunner{t: t, grill: &replayRunner{t: t}}, fakes: map[string]runnerFunc{}}
	return r.with("plan", writesTickets(t, tickets, "Wrote the Tickets.")).with("rate", rates(t, ratings...))
}

// with fakes stage.
func (r *stagesRunner) with(stage string, fake runnerFunc) *stagesRunner {
	r.fakes[stage] = fake
	return r
}

// then runs hook after each call that answers stage, with the call's
// 1-based number, before the turn returns to Perch.
func (r *stagesRunner) then(stage string, hook func(request perch.StageRequest, n int)) *stagesRunner {
	answer, n := r.answerer(stage), 0
	return r.with(stage, func(ctx context.Context, request perch.StageRequest) (perch.Turn, error) {
		turn, err := answer(ctx, request)
		n++
		hook(request, n)
		return turn, err
	})
}

func (r *stagesRunner) answerer(stage string) runnerFunc {
	if fake, ok := r.fakes[stage]; ok {
		return fake
	}
	return func(ctx context.Context, request perch.StageRequest) (perch.Turn, error) {
		if turn, ok := fixturePlanTurn(r.t, request); ok {
			return turn, nil
		}
		return r.spec.Start(ctx, request)
	}
}

func (r *stagesRunner) Start(ctx context.Context, request perch.StageRequest) (perch.Turn, error) {
	r.mu.Lock()
	r.requests = append(r.requests, request)
	r.mu.Unlock()
	return r.answerer(request.Stage)(ctx, request)
}

func (r *stagesRunner) Continue(ctx context.Context, request perch.StageRequest, session, answer string) (perch.Turn, error) {
	if request.Stage != "grill" && request.Stage != "spec" {
		return perch.Turn{}, fmt.Errorf("%s must not be continued", request.Stage)
	}
	r.mu.Lock()
	r.requests = append(r.requests, request)
	r.mu.Unlock()
	return r.spec.Continue(ctx, request, session, answer)
}

// of is the requests for any of stages, in order.
func (r *stagesRunner) of(stages ...string) []perch.StageRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	var requests []perch.StageRequest
	for _, request := range r.requests {
		if slices.Contains(stages, request.Stage) {
			requests = append(requests, request)
		}
	}
	return requests
}

// writesTickets is a plan run that writes tickets under the Run's issues
// directory and replies reply.
func writesTickets(t *testing.T, tickets map[string]string, reply string) runnerFunc {
	return func(_ context.Context, request perch.StageRequest) (perch.Turn, error) {
		dir := filepath.Join(request.Directory, ".scratch", filepath.Base(request.Directory), "issues")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for name, content := range tickets {
			write(t, filepath.Join(dir, name), content)
		}
		return perch.Turn{Text: reply, SessionID: "plan-fixture-session", Done: true,
			Usage: perch.Usage{Input: 40, Output: 20}, Transcript: []byte(`{"type":"result"}`)}, nil
	}
}

// rates answers Cloud rating calls with ratings in order.
func rates(t *testing.T, ratings ...string) runnerFunc {
	n := 0
	return func(context.Context, perch.StageRequest) (perch.Turn, error) {
		n++
		if n > len(ratings) {
			t.Fatalf("unexpected rating call %d", n)
		}
		return perch.Turn{Text: ratings[n-1], SessionID: fmt.Sprintf("rate-%d", n), Done: true,
			Usage: perch.Usage{Input: 8, Output: 4}, Transcript: []byte(`{"type":"result"}`)}, nil
	}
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
	runner := newFeatureRunner(t, map[string]string{
		"01-limiter.md":      ticket("01", "Per-client limiter", "None (can start immediately)"),
		"02-wire-handler.md": ticket("02", "Apply the limiter", "01"),
	}, "It depends on how you look at it.", "easy: small")
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "02 hard", "/approve", "/approve"}}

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
}

func TestFeaturePlanFailsWithoutAPlanCheckpoint(t *testing.T) {
	for _, tt := range []struct {
		name    string
		tickets map[string]string
		ratings []string
		want    string
	}{
		{name: "no Tickets", tickets: map[string]string{}, want: "wrote no Tickets"},
		{name: "rating call fails", tickets: map[string]string{"01-a.md": ticket("01", "A", "None")}, want: "rate Ticket 01"},
		{name: "Ticket without its heading", tickets: map[string]string{"01-a.md": "no heading\n"}, want: `heading "# 01: <title>"`},
		{name: "stray file beside the Tickets", tickets: map[string]string{"01-a.md": ticket("01", "A", "None"), "notes.md": "scratch\n"},
			ratings: []string{"easy: a"}, want: "notes.md is not a Ticket"},
		{name: "misnamed Ticket", tickets: map[string]string{"01-a.md": ticket("01", "A", "None"), "1-b.md": ticket("01", "B", "None")},
			ratings: []string{"easy: a"}, want: "1-b.md is not a Ticket"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project, config := newPlanProject(t)
			runner := newFeatureRunner(t, tt.tickets).with("plan", writesTickets(t, tt.tickets, "Which issue tracker should I use?")).
				with("rate", failingRates(tt.ratings...))
			terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

			err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
				Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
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
	runner := newFeatureRunner(t, map[string]string{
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
	runner.with("rate", (&perch.ClaudeRunner{Executable: fakeClaude(t, records, records)}).Start)
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

	err = perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err != nil {
		t.Fatal(err)
	}
	if len(runner.of("rate")) != 2 || runner.of("rate")[0].Slot != "fast" || len(runner.of("rate")[0].Prompt) <= 128<<10 {
		t.Fatalf("want two Cloud rating calls with prompts over 128 KiB, got %d", len(runner.of("rate")))
	}
	issues := "perch/add-rate-limiting:.scratch/add-rate-limiting/issues/"
	for _, name := range []string{"01-limiter.md", "02-wire-handler.md"} {
		if got := git(t, project, "show", issues+name); !strings.Contains(got, "**Rating:** easy — one module") {
			t.Fatalf("Ticket %s not rated by the Cloud call:\n%s", name, got)
		}
	}
	if record := processRecord(t, records); record.Stdin != runner.of("rate")[1].Prompt {
		t.Fatal("the rating call did not receive its whole prompt on stdin")
	}
}

// failingRates answers ratings in order, then fails each further rating call.
func failingRates(ratings ...string) runnerFunc {
	n := 0
	return func(context.Context, perch.StageRequest) (perch.Turn, error) {
		n++
		if n > len(ratings) {
			return perch.Turn{Transcript: []byte(`{"type":"result"}`)}, fmt.Errorf("Bedrock throttled the request")
		}
		return perch.Turn{Text: ratings[n-1], SessionID: fmt.Sprintf("rate-%d", n), Done: true,
			Usage: perch.Usage{Input: 8, Output: 4}, Transcript: []byte(`{"type":"result"}`)}, nil
	}
}

func TestFeaturePlanUsesTheSpecSlotDefaultsWithAnAPIKey(t *testing.T) {
	project, config := newProject(t, "true")
	runner := newFeatureRunner(t, map[string]string{"01-a.md": ticket("01", "A", "None")}, "easy: a")
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err != nil {
		t.Fatal(err)
	}
	if runner.of("plan")[0].Cloud.Model != "claude-sonnet-5-5" || runner.of("rate")[0].Cloud.Model != "claude-haiku-5-5" {
		t.Fatalf("want the Spec's workhorse and fast defaults, got %q and %q", runner.of("plan")[0].Cloud.Model, runner.of("rate")[0].Cloud.Model)
	}
}

func TestFeatureOnBedrockRequiresEverySlotModel(t *testing.T) {
	project, config := newProject(t, "true")
	write(t, config, "[cloud]\nauth = \"bedrock\"\nregion = \"eu-west-1\"\n"+
		"[slots.frontier]\nmodel = \"eu.anthropic.claude-opus-5-5\"\n[skills]\ndirectory = \"/fixture/skills\"\n")

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: newFeatureRunner(t, nil), Terminal: &scriptedTerminal{}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err == nil || !strings.Contains(err.Error(), "slots.workhorse") || !strings.Contains(err.Error(), "slots.fast") {
		t.Fatalf("want Bedrock to require workhorse and fast models, got %v", err)
	}
}
