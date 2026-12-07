package perch_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

// commitID matches a commit hash, which differs with the time the Run's
// commits are made.
var commitID = regexp.MustCompile(`\b[0-9a-f]{40}\b`)

// tickingRunner advances the Clock by each Cloud or Local Skill run's
// scripted duration, so the Ledger records elapsed time.
type tickingRunner struct {
	perch.StageRunner
	clock *steppedClock
}

func (r tickingRunner) Start(ctx context.Context, request perch.StageRequest) (perch.Turn, error) {
	r.clock.Advance(3 * time.Second)
	return r.StageRunner.Start(ctx, request)
}

func (r tickingRunner) Continue(ctx context.Context, request perch.StageRequest, session, answer string) (perch.Turn, error) {
	r.clock.Advance(2 * time.Second)
	return r.StageRunner.Continue(ctx, request, session, answer)
}

// goldenRun is one perch process of a scripted Run.
type goldenRun struct {
	args    []string
	answers []string
	runner  func(t *testing.T) *stagesRunner
	failure string
}

// TestFeatureStateMatchesTheGolden guards state.json and the terminal
// output byte for byte: each process's final state.json and output, with the
// Project's temporary path, the endpoint's address and commit hashes
// replaced, must equal
// testdata/golden. PERCH_UPDATE_GOLDEN=1 rewrites the files.
func TestFeatureStateMatchesTheGolden(t *testing.T) {
	const prices = "input_price = 1000.0\noutput_price = 1000.0\n"
	for _, tt := range []struct {
		name  string
		cap   string
		local func(*colibri)
		runs  []goldenRun
	}{
		{
			// Light Tier: Cloud Stages, a Local rating that fails its check and
			// escalates to fast, a workhorse Ticket that fails twice and
			// escalates to frontier, a cap pause, stop, then resume and raise.
			name: "light", cap: "0.4",
			local: func(c *colibri) {
				c.reply = localReplies{rate: func(prompt string) (string, time.Duration, int) {
					if strings.Contains(prompt, "Per-client limiter") {
						return "It depends on how you look at it.", 0, 0
					}
					return "hard: touches concurrency", 0, 0
				}}.reply
			},
			runs: []goldenRun{
				{args: []string{"feature", "Add rate limiting"}, answers: append(throughPlan, "stop"), failure: "spending cap reached",
					runner: func(t *testing.T) *stagesRunner {
						r := newFeatureRunner(t, twoTickets(), "easy: small")
						r.with("implement", script(t, red(), red()))
						return r
					}},
				{args: []string{"resume"}, answers: []string{"raise 1000", "/approve"},
					runner: func(t *testing.T) *stagesRunner {
						r := newFeatureRunner(t, twoTickets())
						r.with("implement", script(t, green("limiter.go"), green("handler.go")))
						return r
					}},
			},
		},
		{
			// Full Tier: a Local Skill split that fails and escalates to
			// workhorse, an easy Ticket that fails twice on Local, stops at
			// Claude Code's backstop on workhorse and reruns after a raise, and
			// a hard Ticket that changes nothing and is attempted again.
			name: "full", cap: "5",
			local: func(c *colibri) {
				c.model, c.prefill, c.decode, c.context = "qwen3-coder-30b", 2000, 50, 131072
				c.reply = localReplies{rate: rateByTitle}.reply
			},
			runs: []goldenRun{
				{args: []string{"feature", "Add rate limiting"},
					answers: append(append([]string{}, throughPlan...), "raise 1000", "another attempt", "/approve"),
					runner: func(t *testing.T) *stagesRunner {
						r := newFeatureRunner(t, twoTickets())
						r.with("implement", script(t, red(), red(), budgetStop(), green("limiter.go"), noOp(), green("handler.go")))
						r.then("plan", func(request perch.StageRequest, _ int) {
							if request.Slot == "local" {
								write(t, filepath.Join(request.Directory, ".scratch/add-rate-limiting/issues/01-limiter.md"), "no heading\n")
							}
						})
						return r
					}},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project, config := newPlanProjectWithTests(t, "test ! -e FAIL")
			write(t, config, "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_TEST_API_KEY\"\n"+
				"[budget]\ncap = "+tt.cap+"\n"+
				"[slots.frontier]\nmodel = \"claude-opus-5-5\"\n"+prices+
				"[slots.workhorse]\nmodel = \"claude-sonnet-5-5\"\n"+prices+
				"[slots.fast]\nmodel = \"claude-haiku-5-5\"\n"+prices+
				fmt.Sprintf("[skills]\ndirectory = %q\n", skillsFixture(t)))
			clock := &steppedClock{now: time.Unix(100, 0)}
			endpoint := newColibri(t, clock)
			tt.local(endpoint)
			useLocal(t, config, endpoint.url, "")
			replacer := strings.NewReplacer(project, "<project>", endpoint.url, "<endpoint>")
			normalize := func(s string) string { return commitID.ReplaceAllString(replacer.Replace(s), "<commit>") }
			for i, run := range tt.runs {
				runner := run.runner(t)
				terminal := &scriptedTerminal{answers: run.answers}
				err := perch.Execute(context.Background(), run.args, perch.Options{
					Directory: project, ConfigFile: config, Runner: tickingRunner{runner, clock}, Terminal: terminal, Clock: clock,
					Forge: &recordingForge{t: t},
				})
				if run.failure == "" && err != nil || run.failure != "" && (err == nil || !strings.Contains(err.Error(), run.failure)) {
					t.Fatalf("process %d: want error %q, got %v\n%s", i+1, run.failure, err, terminal.output.String())
				}
				state := normalize(read(t, filepath.Join(project, ".perch/runs/add-rate-limiting/state.json")))
				assertGolden(t, fmt.Sprintf("%s-%d-state.json", tt.name, i+1), state)
				assertGolden(t, fmt.Sprintf("%s-%d-output.txt", tt.name, i+1), normalize(terminal.output.String()))
			}
		})
	}
}

func assertGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("../../testdata/golden", name)
	if os.Getenv("PERCH_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}
