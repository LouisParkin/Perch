package perch_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

const reviewFixtures = "../../testdata/fixtures/review/"

// replayReviewFixture answers a review run by writing its recorded findings,
// and the fix pass by applying its recorded patch.
func replayReviewFixture(t *testing.T, request perch.StageRequest) perch.Turn {
	t.Helper()
	slug := filepath.Base(request.Directory)
	turn := recordedTurn(t, read(t, reviewFixtures+request.Stage+".jsonl"), slug)
	if request.Stage == "fix" {
		cmd := exec.Command("git", "apply", "-")
		cmd.Dir, cmd.Stdin = request.Directory, bytes.NewReader([]byte(read(t, reviewFixtures+"fix.patch")))
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("apply fix patch: %v: %s", err, output)
		}
		return turn
	}
	write(t, filepath.Join(request.Directory, ".scratch", slug, request.Stage+".md"), read(t, reviewFixtures+request.Stage+".md"))
	return turn
}

// recordedTurn is the result event of a recorded-style fixture.
func recordedTurn(t *testing.T, data, slug string) perch.Turn {
	t.Helper()
	var turn perch.Turn
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		var event struct {
			Type      string
			Result    string
			SessionID string `json:"session_id"`
			Usage     perch.Usage
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == "result" {
			turn = perch.Turn{Text: strings.ReplaceAll(event.Result, "__slug__", slug), SessionID: event.SessionID,
				Usage: event.Usage, Done: true, Transcript: []byte(data)}
		}
	}
	return turn
}

func (r *planRunner) review(ctx context.Context, request perch.StageRequest) (perch.Turn, error) {
	r.reviews = append(r.reviews, request)
	var budget time.Duration
	if deadline, ok := ctx.Deadline(); ok {
		budget = time.Until(deadline)
	}
	r.reviewBudgets = append(r.reviewBudgets, budget)
	r.reviewHeads = append(r.reviewHeads, git(r.t, request.Directory, "rev-parse", "HEAD"))
	scripted, ok := r.reviewRuns[request.Stage]
	if !ok {
		turn := replayReviewFixture(r.t, request)
		if r.beforeReview != nil {
			r.beforeReview(request)
		}
		return turn, nil
	}
	for name, content := range scripted.files {
		write(r.t, filepath.Join(request.Directory, name), content)
	}
	if r.beforeReview != nil {
		r.beforeReview(request)
	}
	return perch.Turn{Text: scripted.reply, SessionID: request.Stage + "-session", Done: scripted.err == nil && !scripted.incomplete,
		Usage: perch.Usage{Input: 30, Output: 10}, Transcript: []byte(`{"type":"result"}`)}, scripted.err
}

func (r *planRunner) fix(request perch.StageRequest) (perch.Turn, error) {
	r.fixes = append(r.fixes, request)
	if r.fixRun == nil {
		return replayReviewFixture(r.t, request), nil
	}
	for name, content := range r.fixRun.files {
		write(r.t, filepath.Join(request.Directory, name), content)
	}
	return perch.Turn{Text: r.fixRun.reply, SessionID: "fix-session", Done: r.fixRun.err == nil && !r.fixRun.incomplete,
		Usage: perch.Usage{Input: 70, Output: 30}, Transcript: []byte(`{"type":"result"}`)}, r.fixRun.err
}

// runFeatureThroughFix drives every Stage up to fix for one easy Ticket whose
// Attempt writes limiter.go; configure scripts the review and fix runs.
func runFeatureThroughFix(t *testing.T, configure func(*planRunner)) implementRun {
	t.Helper()
	project, config := newPlanProjectWithTests(t, "test ! -e FAIL")
	tickets, ratings := oneTicket("easy: small")
	runner := newPlanRunner(t, tickets, ratings...)
	runner.attempts = []attempt{green("limiter.go")}
	if configure != nil {
		configure(runner)
	}
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	return implementRun{project: project, config: config, runner: runner, terminal: terminal, err: err}
}

// checkpointCommit returns the commit on the Run's branch with the given
// subject, or "".
func checkpointCommit(t *testing.T, project, subject string) string {
	t.Helper()
	for _, line := range strings.Split(git(t, project, "log", "--format=%H %s", "perch/add-rate-limiting"), "\n") {
		if hash, s, _ := strings.Cut(line, " "); s == subject {
			return hash
		}
	}
	return ""
}

func TestFeatureReviewsEachAxisOnItsOwnSlotAndCommitsTheFindings(t *testing.T) {
	run := runFeatureThroughFix(t, nil)

	if run.err != nil {
		t.Fatal(run.err)
	}
	reviews := run.runner.reviews
	if len(reviews) != 2 || reviews[0].Stage != "review-standards" || reviews[0].Slot != "fast" || reviews[0].Cloud.Model != "claude-haiku-5-5" ||
		reviews[1].Stage != "review-spec" || reviews[1].Slot != "frontier" || reviews[1].Cloud.Model != "claude-opus-5-5" {
		t.Fatalf("want Standards on fast then Spec on frontier, got %+v", reviews)
	}
	planned, implemented := checkpointCommit(t, run.project, "Perch: plan"), checkpointCommit(t, run.project, "Perch: implement/01")
	for i, want := range [][]string{
		{"mattpocock-skills:code-review", planned, "Standards axis", ".scratch/add-rate-limiting/review-standards.md"},
		{"mattpocock-skills:code-review", planned, "Spec axis", ".scratch/add-rate-limiting/review-spec.md", ".scratch/add-rate-limiting/spec.md"},
	} {
		for _, w := range want {
			if !strings.Contains(reviews[i].Prompt, w) {
				t.Errorf("%s prompt lacks %q:\n%s", reviews[i].Stage, w, reviews[i].Prompt)
			}
		}
		if run.runner.reviewHeads[i] != implemented {
			t.Errorf("%s did not run from the implement Checkpoint", reviews[i].Stage)
		}
	}
	for i, budget := range run.runner.reviewBudgets {
		if budget <= 0 || budget > 30*time.Minute {
			t.Errorf("%s ran without a deadline of at most 30 minutes (%s left)", reviews[i].Stage, budget)
		}
	}
	if strings.Contains(reviews[0].Prompt, "Spec axis") || strings.Contains(reviews[1].Prompt, "Standards axis") {
		t.Fatal("a review run was steered to both axes")
	}
	review := checkpointCommit(t, run.project, "Perch: review")
	if review == "" {
		t.Fatal("no review Checkpoint")
	}
	for _, axis := range []string{"review-standards", "review-spec"} {
		got := git(t, run.project, "show", review+":.scratch/add-rate-limiting/"+axis+".md")
		if got != strings.TrimSpace(read(t, reviewFixtures+axis+".md")) {
			t.Fatalf("%s findings not committed with the review Checkpoint:\n%s", axis, got)
		}
	}
	if changed := git(t, run.project, "diff", "--name-only", implemented, review); changed !=
		".scratch/add-rate-limiting/review-spec.md\n.scratch/add-rate-limiting/review-standards.md" {
		t.Fatalf("review Checkpoint holds more than the findings:\n%s", changed)
	}
	output := run.terminal.output.String()
	for _, want := range []string{
		"review-standards: fast, 1 call, 10 input tokens, 9498 output tokens, 35582 cache creation tokens, 107464 cache read tokens",
		"review-spec: frontier, 1 call, 10 input tokens, 3423 output tokens, 32034 cache creation tokens, 104586 cache read tokens",
		"Checkpoint: perch/add-rate-limiting (review).",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("report lacks %q:\n%s", want, output)
		}
	}
}

func TestFeatureReviewFailsWithoutAReviewCheckpoint(t *testing.T) {
	findings := ".scratch/add-rate-limiting/review-standards.md"
	for _, tt := range []struct {
		name   string
		run    attempt
		after  func(t *testing.T, worktree string)
		want   string
		replay bool
	}{
		{name: "no findings", run: attempt{reply: "Which fixed point should I use?"}, want: "review-standards.md", replay: true},
		{name: "empty findings", run: attempt{files: map[string]string{findings: " \n"}, reply: "Done."}, want: "empty"},
		{name: "clarifying question", run: attempt{files: map[string]string{findings: "Which fixed point should I review from?\n"}, reply: "Done."},
			want: "heading named 'Standards'"},
		{name: "refusal", run: attempt{files: map[string]string{findings: "PERCH-REFUSAL: the diff is too large to review.\n"}, reply: "Done."},
			want: "heading named 'Standards'"},
		{name: "wrong axis", run: attempt{files: map[string]string{findings: "## Spec\n\n1. Idle expiry is untested.\n"}, reply: "Done."},
			want: "heading named 'Standards'"},
		{name: "axis heading with nothing under it", run: attempt{files: map[string]string{findings: "## Standards\n\n## Spec\n\n1. Idle expiry is untested.\n"}, reply: "Done."},
			want: "heading named 'Standards'"},
		{name: "symlinked findings", run: attempt{reply: "Done."}, after: func(t *testing.T, worktree string) {
			write(t, filepath.Join(worktree, "elsewhere.md"), "## Standards\n")
			if out, err := exec.Command("ln", "-s", "../../elsewhere.md", filepath.Join(worktree, findings)).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}, want: "symlink"},
		{name: "incomplete turn", run: attempt{files: map[string]string{findings: "## Standards\n\n1. `limiter.go`: possible\n"},
			reply: "Stopped at the turn limit.", incomplete: true}, want: "incomplete turn"},
		{name: "edits code", run: attempt{files: map[string]string{findings: "## Standards\n1. Renamed it.\n", "limiter.go": "rewritten by review\n"}, reply: "Done."},
			want: "limiter.go"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run := runFeatureThroughFix(t, func(r *planRunner) {
				r.reviewRuns = map[string]attempt{"review-standards": tt.run}
				if tt.after != nil {
					r.beforeReview = func(request perch.StageRequest) { tt.after(t, request.Directory) }
				}
			})

			if run.err == nil || !strings.Contains(run.err.Error(), tt.want) {
				t.Fatalf("want an error containing %q, got %v", tt.want, run.err)
			}
			if checkpointCommit(t, run.project, "Perch: review") != "" {
				t.Fatal("a failed review was checkpointed")
			}
			if len(run.runner.fixes) != 0 {
				t.Fatal("fix ran after a failed review")
			}
			if tt.replay && !strings.Contains(run.terminal.output.String(), tt.run.reply) {
				t.Fatal("the model's reply was not shown when it wrote no findings")
			}
		})
	}
}

func TestFeatureFixRunsOnceOnWorkhorseAndCommitsAFixCheckpoint(t *testing.T) {
	run := runFeatureThroughFix(t, nil)

	if run.err != nil {
		t.Fatal(run.err)
	}
	fixes := run.runner.fixes
	if len(fixes) != 1 || fixes[0].Stage != "fix" || fixes[0].Slot != "workhorse" || fixes[0].Cloud.Model != "claude-sonnet-5-5" {
		t.Fatalf("want one fix pass on workhorse, got %+v", fixes)
	}
	for _, want := range []string{".scratch/add-rate-limiting/review-standards.md", ".scratch/add-rate-limiting/review-spec.md", "test ! -e FAIL"} {
		if !strings.Contains(fixes[0].Prompt, want) {
			t.Errorf("fix prompt lacks %q:\n%s", want, fixes[0].Prompt)
		}
	}
	if fmt.Sprint(fixes[0].AllowedCommands) != "[test ! -e FAIL]" {
		t.Fatalf("fix may not run the Project's commands: %q", fixes[0].AllowedCommands)
	}
	fixed := checkpointCommit(t, run.project, "Perch: fix")
	if fixed == "" || git(t, run.project, "rev-parse", fixed+"^") != checkpointCommit(t, run.project, "Perch: review") {
		t.Fatal("want the fix Checkpoint directly on the review Checkpoint")
	}
	if got := git(t, run.project, "show", fixed+":limiter_test.go"); !strings.Contains(got, "TestIdleEntriesExpire") {
		t.Fatalf("fix pass not committed:\n%s", got)
	}
	output := run.terminal.output.String()
	for _, want := range []string{"fix: workhorse, 1 call, 12 input tokens, 2400 output tokens", "Checkpoint: perch/add-rate-limiting (fix).", "Checkpoint: perch/add-rate-limiting (deliver)."} {
		if !strings.Contains(output, want) {
			t.Errorf("report lacks %q:\n%s", want, output)
		}
	}
}

func TestFeatureFixFailureStopsTheRunAtTheReviewCheckpoint(t *testing.T) {
	for _, tt := range []struct {
		name string
		fix  attempt
		want string
	}{
		{name: "tests red", fix: red(), want: "tests failed when Perch ran them"},
		{name: "runner fails", fix: attempt{files: map[string]string{"debris.txt": "half done\n"}, err: fmt.Errorf("stream-json ended early")},
			want: "the Stage runner failed: stream-json ended early"},
		{name: "findings rewritten", fix: attempt{files: map[string]string{".scratch/add-rate-limiting/review-spec.md": "## Spec\n\nNo findings.\n"}, reply: "Done."},
			want: "the findings files were changed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run := runFeatureThroughFix(t, func(r *planRunner) { r.fixRun = &tt.fix })

			if run.err == nil || !strings.Contains(run.err.Error(), tt.want) || !strings.Contains(run.err.Error(), "stopped at the review Checkpoint") {
				t.Fatalf("want a clear stop at the review Checkpoint (%q), got %v", tt.want, run.err)
			}
			if len(run.runner.fixes) != 1 {
				t.Fatalf("want exactly one fix pass, got %d", len(run.runner.fixes))
			}
			if checkpointCommit(t, run.project, "Perch: fix") != "" {
				t.Fatal("a failed fix was checkpointed")
			}
			worktree := filepath.Join(run.project, ".perch/worktrees/add-rate-limiting")
			if git(t, worktree, "rev-parse", "HEAD") != checkpointCommit(t, run.project, "Perch: review") {
				t.Fatal("the worktree is not at the review Checkpoint")
			}
			if status := git(t, worktree, "status", "--porcelain"); status != "" {
				t.Fatalf("the failed fix left changes behind:\n%s", status)
			}
		})
	}
}

func TestFeatureFixWithNothingToChangeStillCommitsAFixCheckpoint(t *testing.T) {
	run := runFeatureThroughFix(t, func(r *planRunner) { r.fixRun = &attempt{reply: "No finding warranted a code change."} })

	if run.err != nil {
		t.Fatal(run.err)
	}
	fixed := checkpointCommit(t, run.project, "Perch: fix")
	if fixed == "" || git(t, run.project, "diff", "--name-only", fixed+"^", fixed) != "" {
		t.Fatal("want an empty fix Checkpoint")
	}
}

func TestFeatureFixNamesItselfWhenTheProjectCommandsCannotBeRead(t *testing.T) {
	run := runFeatureThroughFix(t, func(r *planRunner) {
		r.attempts = []attempt{{files: map[string]string{"limiter.go": "implemented\n", ".perch.toml": "[commands\n"}, reply: "Done."}}
	})

	if run.err == nil || !strings.HasPrefix(run.err.Error(), "fix: parse the committed .perch.toml") {
		t.Fatalf("want a fix error about .perch.toml, got %v", run.err)
	}
	if len(run.runner.fixes) != 0 || checkpointCommit(t, run.project, "Perch: fix") != "" {
		t.Fatal("fix ran without readable Project commands")
	}
}

func TestFeatureReviewGivesEachAxisTheWholeDiff(t *testing.T) {
	run := runFeatureThroughFix(t, nil)

	if run.err != nil {
		t.Fatal(run.err)
	}
	planned, implemented := checkpointCommit(t, run.project, "Perch: plan"), checkpointCommit(t, run.project, "Perch: implement/01")
	diff := git(t, run.project, "diff", planned+"..."+implemented)
	if diff == "" {
		t.Fatal("the fixture implement made no diff")
	}
	if len(run.runner.reviews) != 2 {
		t.Fatalf("want both review axes to run, got %d", len(run.runner.reviews))
	}
	for _, review := range run.runner.reviews {
		if !strings.Contains(review.Prompt, diff) {
			t.Errorf("%s prompt lacks the diff, so the model must run git to see it:\n%s", review.Stage, review.Prompt)
		}
	}
}

func TestFeatureReviewReadsALargeDiffFromAFileOutsideTheCheckpoint(t *testing.T) {
	large := strings.Repeat("// a long generated line that makes the diff too large to include\n", 1900)
	diffFiles := map[string]string{}
	run := runFeatureThroughFix(t, func(r *planRunner) {
		r.attempts = []attempt{{files: map[string]string{"generated.go": large}, reply: "Done."}}
		r.beforeReview = func(request perch.StageRequest) {
			diffFiles[request.Stage] = read(t, filepath.Join(request.Directory, ".perch/review.diff"))
		}
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if len(run.runner.reviews) != 2 {
		t.Fatalf("want both review axes to run, got %d", len(run.runner.reviews))
	}
	planned, implemented := checkpointCommit(t, run.project, "Perch: plan"), checkpointCommit(t, run.project, "Perch: implement/01")
	cmd := exec.Command("git", "diff", "--no-color", "--no-ext-diff", "--no-textconv", planned+"..."+implemented)
	cmd.Dir = run.project
	diff, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, review := range run.runner.reviews {
		if len(review.Prompt) > 96<<10 {
			t.Fatalf("%s prompt is %d bytes, over the 96 KiB diff-prompt cap", review.Stage, len(review.Prompt))
		}
		if strings.Contains(review.Prompt, "a long generated line") || !strings.Contains(review.Prompt, ".perch/review.diff") ||
			strings.Contains(review.Prompt, "git") {
			t.Fatalf("%s prompt should name the diff file, not carry the diff or mention git:\n%s", review.Stage, review.Prompt)
		}
		if diffFiles[review.Stage] != string(diff) {
			t.Fatalf("%s diff file does not hold exactly the plan-to-HEAD diff", review.Stage)
		}
	}
	review := checkpointCommit(t, run.project, "Perch: review")
	if review == "" {
		t.Fatal("no review Checkpoint")
	}
	if changed := git(t, run.project, "diff", "--name-only", implemented, review); changed !=
		".scratch/add-rate-limiting/review-spec.md\n.scratch/add-rate-limiting/review-standards.md" {
		t.Fatalf("review Checkpoint holds more than the findings:\n%s", changed)
	}
	if _, err := os.Lstat(filepath.Join(run.project, ".perch/worktrees/add-rate-limiting/.perch/review.diff")); !os.IsNotExist(err) {
		t.Fatalf("the diff file outlived the review runs: %v", err)
	}
}

func TestFeatureReviewFencesADiffThatContainsACodeFence(t *testing.T) {
	run := runFeatureThroughFix(t, func(r *planRunner) {
		r.attempts = []attempt{{files: map[string]string{"limiter.go": "package limiter\n", "NOTES.md": "Example:\n\n```go\nx := 1\n```\n"}, reply: "Done."}}
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if len(run.runner.reviews) != 2 {
		t.Fatalf("want both review axes to run, got %d", len(run.runner.reviews))
	}
	for _, review := range run.runner.reviews {
		if !strings.Contains(review.Prompt, "````diff\n") {
			t.Fatalf("%s prompt's fence can be closed early by the diff's own ``` lines:\n%s", review.Stage, review.Prompt)
		}
	}
}
