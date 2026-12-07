package perch_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/LouisParkin/Perch/internal/perch"
)

const runBranch = "perch/add-rate-limiting"

type session struct {
	t               *testing.T
	project, config string
}

func newSession(t *testing.T) session {
	project, config := newPlanProjectWithTests(t, "test ! -e FAIL")
	return session{t: t, project: project, config: config}
}

// execute runs one perch process against the session's Project.
func (s session) execute(ctx context.Context, runner perch.StageRunner, answers []string, args ...string) (*scriptedTerminal, error) {
	terminal := &scriptedTerminal{answers: answers}
	err := perch.Execute(ctx, args, perch.Options{
		Directory: s.project, ConfigFile: s.config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: s.t},
	})
	return terminal, err
}

func (s session) worktree() string {
	return filepath.Join(s.project, ".perch/worktrees/add-rate-limiting")
}

var throughPlan = []string{"Use a per-client limit.", "/approve", "/approve", "/approve"}

// crashOnAttempt cancels the Run while the given implement Attempt is running.
func crashOnAttempt(runner *stagesRunner, n int) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	runner.then("implement", func(_ perch.StageRequest, got int) {
		if got == n {
			cancel()
		}
	})
	return ctx
}

func TestResumeContinuesImplementAtTheSavedPosition(t *testing.T) {
	s := newSession(t)
	ratings := []string{"easy: small", "easy: wiring"}
	first := newFeatureRunner(t, twoTickets(), ratings...)
	first.with("implement", script(t, green("limiter.go"), red(), red()))
	if _, err := s.execute(crashOnAttempt(first, 3), first, throughPlan, "feature", "Add rate limiting"); err == nil {
		t.Fatal("want the interrupted Run to stop")
	}

	second := newFeatureRunner(t, twoTickets(), ratings...)
	second.with("implement", script(t, red(), green("handler.go")))
	terminal, err := s.execute(context.Background(), second, append([]string{"discard"}, "/approve"), "resume")

	if err != nil {
		t.Fatal(err)
	}
	if got := slots(second.of("implement")); got != "workhorse,frontier" {
		t.Fatalf("want Ticket 02 resumed at workhorse Attempt 2, then escalated; got %s", got)
	}
	if len(second.of("plan")) != 0 || len(second.of("rate")) != 0 {
		t.Fatal("resume reran a checkpointed Stage")
	}
	if !strings.Contains(terminal.output.String(), "Ticket 02, workhorse Attempt 2: tests failed when Perch ran them; escalated to frontier") {
		t.Fatalf("the resumed Attempt is not the saved one:\n%s", terminal.output.String())
	}
	if tree := git(t, s.project, "ls-tree", "-r", "--name-only", runBranch); strings.Contains(tree, "FAIL") || !strings.Contains(tree, "handler.go") {
		t.Fatalf("discarded debris or lost the Ticket:\n%s", tree)
	}
}

func TestResumeReranTheGrillWithTheAnswersSoFar(t *testing.T) {
	s := newSession(t)
	if _, err := s.execute(context.Background(), newFeatureRunner(t, twoTickets(), "easy: a", "easy: b"),
		[]string{"Use a per-client limit."}, "feature", "Add rate limiting"); err == nil {
		t.Fatal("want the interrupted grill to stop")
	}

	runner := newFeatureRunner(t, twoTickets(), "easy: a", "easy: b")
	grill := runner.spec.grill.(*replayRunner)
	terminal, err := s.execute(context.Background(), runner, append(append([]string{"discard"}, throughPlan...), "/approve"), "feature", "Add rate limiting")

	if err != nil {
		t.Fatal(err)
	}
	if len(grill.requests) == 0 || !strings.Contains(grill.requests[0].Prompt, "Answers so far") ||
		!strings.Contains(grill.requests[0].Prompt, "Use a per-client limit.") {
		t.Fatalf("the rerun grill lacks the answers so far: %+v", grill.requests)
	}
	output := terminal.output.String()
	if !strings.Contains(output, "Resuming Run perch/add-rate-limiting") || !strings.Contains(output, "Uncommitted:") {
		t.Fatalf("resume did not ask about the interrupted grill's edits:\n%s", output)
	}
	if strings.Contains(output, "already exists") {
		t.Fatal("an exact, unredacted description should resume without asking")
	}
}

func TestResumeRerunsAnInterruptedSpecWithTheAnswersSoFar(t *testing.T) {
	s := newSession(t)
	change := "Require Retry-After."
	if _, err := s.execute(context.Background(), newFeatureRunner(t, twoTickets()),
		[]string{"Use a per-client limit.", "/approve", change}, "feature", "Add rate limiting"); err == nil {
		t.Fatal("want the interrupted Spec to stop")
	}

	runner := newFeatureRunner(t, twoTickets(), "easy: a", "easy: b")
	_, err := s.execute(context.Background(), runner, append([]string{"discard", "/approve", "/approve"}, "/approve"), "resume")

	if err != nil {
		t.Fatal(err)
	}
	if grill := runner.spec.grill.(*replayRunner); len(grill.requests) != 0 {
		t.Fatal("resume reran the checkpointed grill")
	}
	if len(runner.spec.requests) == 0 || !strings.Contains(runner.spec.requests[0].Prompt, "Answers so far") ||
		!strings.Contains(runner.spec.requests[0].Prompt, change) {
		t.Fatalf("the rerun Spec lacks the answers so far: %+v", runner.spec.requests)
	}
	if !strings.Contains(git(t, s.project, "log", "--format=%B", runBranch), "Perch-Checkpoint: spec") {
		t.Fatal("the rerun Spec was not checkpointed")
	}
}

func TestResumeRerunsAnInterruptedPlanAfterTheSpec(t *testing.T) {
	s := newSession(t)
	if _, err := s.execute(context.Background(), newFeatureRunner(t, twoTickets(), "easy: a", "easy: b"),
		throughPlan[:3], "feature", "Add rate limiting"); err == nil {
		t.Fatal("want the interrupted plan to stop")
	}

	runner := newFeatureRunner(t, twoTickets(), "easy: a", "easy: b")
	terminal, err := s.execute(context.Background(), runner, append([]string{"discard", "/approve"}, "/approve"), "resume")

	if err != nil {
		t.Fatal(err)
	}
	if grill := runner.spec.grill.(*replayRunner); len(grill.requests) != 0 || len(runner.spec.requests) != 0 {
		t.Fatal("resume reran a checkpointed Stage before the plan")
	}
	if len(runner.of("plan")) != 1 || len(runner.of("rate")) != 2 {
		t.Fatalf("want the plan rerun once with its ratings, got %d plans and %d ratings", len(runner.of("plan")), len(runner.of("rate")))
	}
	if !strings.Contains(terminal.output.String(), "Uncommitted:") {
		t.Fatalf("resume did not ask about the interrupted plan's Tickets:\n%s", terminal.output.String())
	}
	if !strings.Contains(git(t, s.project, "log", "--format=%B", runBranch), "Perch-Checkpoint: plan") {
		t.Fatal("the rerun plan was not checkpointed")
	}
}

func TestResumeAsksASavedUnchangedPauseAgain(t *testing.T) {
	s := newSession(t)
	tickets, ratings := oneTicket("easy: small")
	first := newFeatureRunner(t, tickets, ratings...)
	first.with("implement", script(t, noOp()))
	if _, err := s.execute(context.Background(), first, throughPlan, "feature", "Add rate limiting"); err == nil {
		t.Fatal("want the Run paused")
	}

	second := newFeatureRunner(t, tickets, ratings...)
	second.with("implement", script(t))
	terminal, err := s.execute(context.Background(), second, append([]string{"mark done"}, "/approve"), "resume", "add-rate-limiting")

	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(terminal.output.String(), "Ticket 01: workhorse Attempt 1 changed nothing") {
		t.Fatalf("the pause was not asked again:\n%s", terminal.output.String())
	}
	if !strings.Contains(git(t, s.project, "log", "--format=%B", runBranch), "Perch-Checkpoint: implement/01") {
		t.Fatal("mark done after resume did not checkpoint the Ticket")
	}
}

func TestResumeWithoutStateJSONLosesDetailButNoProgress(t *testing.T) {
	s := newSession(t)
	ratings := []string{"easy: small", "easy: wiring"}
	first := newFeatureRunner(t, twoTickets(), ratings...)
	first.with("implement", script(t, green("limiter.go"), red()))
	if _, err := s.execute(crashOnAttempt(first, 2), first, throughPlan, "feature", "Add rate limiting"); err == nil {
		t.Fatal("want the interrupted Run to stop")
	}
	if err := os.Remove(filepath.Join(s.project, ".perch/runs/add-rate-limiting/state.json")); err != nil {
		t.Fatal(err)
	}

	second := newFeatureRunner(t, twoTickets(), ratings...)
	second.with("implement", script(t, green("handler.go")))
	terminal, err := s.execute(context.Background(), second, append([]string{"discard"}, "/approve"), "resume")

	if err != nil {
		t.Fatal(err)
	}
	if len(second.of("implement")) != 1 || !strings.Contains(second.of("implement")[0].Prompt, "02-wire-handler.md") {
		t.Fatalf("want only Ticket 02 implemented after resume, got %d Attempts", len(second.of("implement")))
	}
	if !strings.Contains(terminal.output.String(), "state.json is missing") {
		t.Fatal("the lost report detail was not mentioned")
	}
}

func TestResumeKeepsDeveloperChangesWhenAsked(t *testing.T) {
	s := newSession(t)
	tickets, ratings := oneTicket("easy: small")
	first := newFeatureRunner(t, tickets, ratings...)
	first.with("implement", script(t, noOp()))
	if _, err := s.execute(context.Background(), first, throughPlan, "feature", "Add rate limiting"); err == nil {
		t.Fatal("want the Run paused")
	}
	write(t, filepath.Join(s.worktree(), "committed.txt"), "by hand\n")
	git(t, s.worktree(), "add", "committed.txt")
	git(t, s.worktree(), "commit", "-qm", "Developer commit")
	write(t, filepath.Join(s.worktree(), "notes.txt"), "uncommitted\n")

	second := newFeatureRunner(t, tickets, ratings...)
	second.with("implement", script(t))
	terminal, err := s.execute(context.Background(), second, append([]string{"keep", "mark done"}, "/approve"), "resume")

	if err != nil {
		t.Fatal(err)
	}
	output := terminal.output.String()
	if !strings.Contains(output, "notes.txt") || !strings.Contains(output, "Commits after the last Checkpoint") {
		t.Fatalf("resume did not show what it found:\n%s", output)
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
	recorded := false
	for _, e := range state.Dialogue {
		recorded = recorded || e.Stage == "implement" && e.Pause && e.Answer == "keep" && strings.Contains(e.Question, "notes.txt")
	}
	if !recorded {
		t.Fatalf("the keep answer was not recorded as a pause of the Stage resume continues: %+v", state.Dialogue)
	}
	tree := git(t, s.project, "ls-tree", "-r", "--name-only", runBranch)
	if !strings.Contains(tree, "notes.txt") || !strings.Contains(tree, "committed.txt") {
		t.Fatalf("kept changes are missing from the branch:\n%s", tree)
	}
	if !strings.Contains(git(t, s.project, "log", "--format=%B", runBranch), "Perch-Kept: developer changes") {
		t.Fatal("kept changes were not marked")
	}
}

func TestFeatureRefusesABranchItDidNotStart(t *testing.T) {
	s := newSession(t)
	git(t, s.project, "branch", "perch/add-rate-limiting")

	_, err := s.execute(context.Background(), newFeatureRunner(t, twoTickets()), nil, "feature", "Add rate limiting")

	if err == nil || !strings.Contains(err.Error(), "never adopts") {
		t.Fatalf("want an unknown perch/ branch refused, got %v", err)
	}
	if _, statErr := os.Stat(s.worktree()); !os.IsNotExist(statErr) {
		t.Fatal("Perch adopted the branch")
	}
}

func TestResumeRefusesARunAnotherProcessHolds(t *testing.T) {
	s := newSession(t)
	if _, err := s.execute(context.Background(), newFeatureRunner(t, twoTickets()), nil, "feature", "Add rate limiting"); err == nil {
		t.Fatal("want the Run to stop at the first question")
	}
	lock, err := os.Open(filepath.Join(s.project, ".perch/runs/add-rate-limiting/lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	_, err = s.execute(context.Background(), newFeatureRunner(t, twoTickets()), nil, "resume")

	if err == nil || !strings.Contains(err.Error(), "another perch process") {
		t.Fatalf("want a second process refused, got %v", err)
	}
}

func TestFeatureAsksBeforeReusingASlugFromADifferentDescription(t *testing.T) {
	s := newSession(t)
	if _, err := s.execute(context.Background(), newFeatureRunner(t, twoTickets()), nil, "feature", "Add rate limiting"); err == nil {
		t.Fatal("want the Run to stop at the first question")
	}

	terminal, err := s.execute(context.Background(), newFeatureRunner(t, twoTickets()), []string{"new"}, "feature", "Add rate-limiting")

	if err == nil {
		t.Fatal("want the new Run to stop at its first question")
	}
	if !strings.Contains(terminal.output.String(), `A Run perch/add-rate-limiting already exists for "Add rate limiting"`) {
		t.Fatalf("the developer was not asked:\n%s", terminal.output.String())
	}
	if !strings.Contains(git(t, s.project, "log", "--format=%B", "perch/add-rate-limiting-2"), `Perch-Description: "Add rate-limiting"`) {
		t.Fatal("new did not start a -2 Run")
	}
}

func TestFeatureAsksWhenOnlyRedactionMakesDescriptionsMatch(t *testing.T) {
	for _, tt := range []struct{ name, first, second string }{
		{"different credentials", "rotate sk-ant-first-private", "rotate sk-ant-second-private"},
		{"same credential", "rotate sk-ant-first-private", "rotate sk-ant-first-private"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newSession(t)
			if _, err := s.execute(context.Background(), newFeatureRunner(t, twoTickets()), nil, "feature", tt.first); err == nil {
				t.Fatal("want the Run to stop at the first question")
			}

			terminal, _ := s.execute(context.Background(), newFeatureRunner(t, twoTickets()), []string{"resume"}, "feature", tt.second)

			output := terminal.output.String()
			asked := strings.Index(output, "matches this description only after credentials are redacted")
			resumed := strings.Index(output, "Resuming Run perch/rotate-redacted")
			if asked < 0 || resumed < asked {
				t.Fatalf("want the developer asked before any resume:\n%s", output)
			}
			for _, secret := range []string{"first-private", "second-private"} {
				if strings.Contains(output, secret) || strings.Contains(git(t, s.project, "log", "--all", "--format=%B"), secret) {
					t.Fatalf("a credential leaked into output or Git: %s", secret)
				}
				if err := filepath.WalkDir(filepath.Join(s.project, ".perch"), func(path string, entry fs.DirEntry, err error) error {
					if err != nil || entry.IsDir() {
						return err
					}
					if strings.Contains(path, secret) || strings.Contains(read(t, path), secret) {
						t.Errorf("a credential was persisted in %s", path)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestResumeDiscardsACommitPerchDidNotMakeOnlyWhenAsked(t *testing.T) {
	s := newSession(t)
	tickets, ratings := oneTicket("easy: small")
	first := newFeatureRunner(t, tickets, ratings...)
	first.with("implement", script(t, noOp()))
	if _, err := s.execute(context.Background(), first, throughPlan, "feature", "Add rate limiting"); err == nil {
		t.Fatal("want the Run paused")
	}
	write(t, filepath.Join(s.worktree(), "stray.txt"), "by hand\n")
	git(t, s.worktree(), "add", "stray.txt")
	git(t, s.worktree(), "commit", "-qm", "Developer commit")

	second := newFeatureRunner(t, tickets, ratings...)
	second.with("implement", script(t))
	terminal, err := s.execute(context.Background(), second, append([]string{"discard", "mark done"}, "/approve"), "resume")

	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(terminal.output.String(), "Commits after the last Checkpoint") {
		t.Fatalf("resume did not ask about the stray commit:\n%s", terminal.output.String())
	}
	if strings.Contains(git(t, s.project, "ls-tree", "-r", "--name-only", runBranch), "stray.txt") {
		t.Fatal("discard kept the stray commit")
	}
}

func TestResumeAsksAgainAfterFrontierFailedTwiceBeforeAnotherAttempt(t *testing.T) {
	s := newSession(t)
	tickets, ratings := oneTicket("hard: risky")
	first := newFeatureRunner(t, tickets, ratings...)
	first.with("implement", script(t, red(), red()))
	if _, err := s.execute(context.Background(), first, throughPlan, "feature", "Add rate limiting"); err == nil {
		t.Fatal("want the Run paused")
	}

	stopped := newFeatureRunner(t, tickets, ratings...)
	stopped.with("implement", script(t))
	terminal, err := s.execute(context.Background(), stopped, []string{"stop"}, "resume")

	if err == nil || !strings.Contains(err.Error(), "Ticket 01 failed twice on frontier") || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("want stop to keep the Run paused, got %v", err)
	}
	if !strings.Contains(terminal.output.String(), "Choose another attempt or stop") {
		t.Fatalf("the exhausted Escalation ladder was not asked again:\n%s", terminal.output.String())
	}

	second := newFeatureRunner(t, tickets, ratings...)
	second.with("implement", script(t, red(), green("limiter.go")))
	terminal, err = s.execute(context.Background(), second, append([]string{"another attempt", "another attempt"}, "/approve"), "resume")

	if err != nil {
		t.Fatal(err)
	}
	if got := slots(second.of("implement")); got != "frontier,frontier" {
		t.Fatalf("want a frontier Attempt only after each answer, got %q", got)
	}
	output := terminal.output.String()
	if !strings.Contains(output, "Ticket 01, frontier Attempt 3: tests failed") || !strings.Contains(output, "Ticket 01 failed again on frontier") ||
		!strings.Contains(output, "Ticket 01: frontier, passed on Attempt 4") {
		t.Fatalf("the Attempts after the pause are not counted after the two failures:\n%s", output)
	}
	if !strings.Contains(git(t, s.project, "log", "--format=%B", runBranch), "Perch-Checkpoint: implement/01") {
		t.Fatal("the Ticket was not checkpointed")
	}
}

func TestReviewAndDeliverUseThisRunsCheckpointsAfterAnotherRunIsMergedIn(t *testing.T) {
	s := newSession(t)
	tickets, ratings := oneTicket("easy: small")
	first := newFeatureRunner(t, tickets, ratings...)
	first.with("implement", script(t, noOp()))
	if _, err := s.execute(context.Background(), first, throughPlan, "feature", "Add rate limiting"); err == nil {
		t.Fatal("want the Run paused")
	}
	plan := git(t, s.worktree(), "rev-parse", "HEAD")
	base := git(t, s.worktree(), "rev-parse", runBranch+"~4")
	baseBranch := git(t, s.project, "branch", "--show-current")
	// Another Run's start and plan Checkpoints, newer than this Run's, arrive
	// through a merge into the Run's branch.
	git(t, s.project, "checkout", "-q", "-b", "other-run")
	write(t, filepath.Join(s.project, "other.txt"), "another Run\n")
	git(t, s.project, "add", "other.txt")
	future := []string{"GIT_COMMITTER_DATE=2099-01-01T00:00:00Z", "GIT_AUTHOR_DATE=2099-01-01T00:00:00Z"}
	gitWith(t, s.project, future, "commit", "-qm", "Perch: start\n\nPerch-Checkpoint: start\nPerch-Description: \"Other\"\nPerch-Base: elsewhere")
	gitWith(t, s.project, future, "commit", "-q", "--allow-empty", "-m", "Perch: plan\n\nPerch-Checkpoint: plan")
	other := git(t, s.project, "rev-parse", "HEAD")
	git(t, s.project, "checkout", "-q", baseBranch)
	git(t, s.worktree(), "merge", "-q", "--no-ff", "-m", "Merge another Run", "other-run")

	second := newFeatureRunner(t, tickets, ratings...)
	second.with("implement", script(t))
	forge := &recordingForge{t: t}
	terminal := &scriptedTerminal{answers: []string{"keep", "mark done", "/approve"}}
	err := perch.Execute(context.Background(), []string{"resume"}, perch.Options{
		Directory: s.project, ConfigFile: s.config, Runner: second, Terminal: terminal, Clock: fixedClock{}, Forge: forge,
	})

	if err != nil {
		t.Fatalf("%v\n%s", err, terminal.output.String())
	}
	if len(second.of("review-standards", "review-spec")) == 0 {
		t.Fatal("review did not run")
	}
	for _, review := range second.of("review-standards", "review-spec") {
		if !strings.Contains(review.Prompt, "fixed point "+plan) || strings.Contains(review.Prompt, other) {
			t.Fatalf("%s did not review from this Run's plan Checkpoint %s:\n%s", review.Stage, plan, review.Prompt)
		}
	}
	if len(forge.calls) != 1 || forge.calls[0].Base != baseBranch {
		t.Fatalf("want one draft PR into %s, got %+v", baseBranch, forge.calls)
	}
	if !strings.Contains(terminal.output.String(), "Diff summary ("+base+"..HEAD)") {
		t.Fatalf("deliver did not diff from this Run's base commit %s:\n%s", base, terminal.output.String())
	}
}

// gitWith is git with extra environment variables.
func gitWith(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %s: %v", args, out, err)
	}
}

func TestResumeAtDeliverSkipsTheCheckpointedStages(t *testing.T) {
	s := newSession(t)
	tickets, ratings := oneTicket("easy: small")
	first := newFeatureRunner(t, tickets, ratings...)
	first.with("implement", script(t, green("limiter.go")))
	if _, err := s.execute(context.Background(), first, throughPlan, "feature", "Add rate limiting"); err == nil {
		t.Fatal("want the Run to stop at the deliver approval")
	}
	if len(first.of("review-standards", "review-spec")) == 0 || len(first.of("fix")) == 0 {
		t.Fatal("the first Run did not reach deliver")
	}

	second := newFeatureRunner(t, tickets, ratings...)
	second.with("implement", script(t))
	forge := &recordingForge{t: t}
	terminal := &scriptedTerminal{answers: []string{"discard", "/approve"}}
	err := perch.Execute(context.Background(), []string{"resume"}, perch.Options{
		Directory: s.project, ConfigFile: s.config, Runner: second, Terminal: terminal, Clock: fixedClock{}, Forge: forge,
	})

	if err != nil {
		t.Fatal(err)
	}
	if len(second.of("implement")) != 0 || len(second.of("review-standards", "review-spec")) != 0 || len(second.of("fix")) != 0 {
		t.Fatalf("resume reran checkpointed Stages: %d implement, %d review, %d fix", len(second.of("implement")), len(second.of("review-standards", "review-spec")), len(second.of("fix")))
	}
	if len(forge.calls) != 1 || !strings.Contains(git(t, s.project, "log", "-1", "--format=%B", runBranch), "Perch-Checkpoint: deliver") {
		t.Fatal("resume did not finish deliver")
	}
}
