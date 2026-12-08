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
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

// attempt is one scripted implement Attempt: what it writes into the
// worktree and the model's final reply.
type attempt struct {
	files      map[string]string
	reply      string
	err        error
	usage      *perch.Usage
	incomplete bool
}

func green(file string) attempt {
	return attempt{files: map[string]string{file: "implemented\n"}, reply: "Done."}
}

// red makes the Project's tests fail: the test command is `test ! -e FAIL`.
func red() attempt {
	return attempt{files: map[string]string{"FAIL": "tests are red\n", "debris.txt": "from a failed Attempt\n"}, reply: "Done."}
}

type implementRun struct {
	project, config string
	runner          *stagesRunner
	terminal        *scriptedTerminal
	forge           *recordingForge
	err             error
}

// runFeatureThroughImplement drives grill, spec and plan with fixtures, then
// implement with the scripted Attempts.
func runFeatureThroughImplement(t *testing.T, tickets map[string]string, ratings []string, attempts ...attempt) implementRun {
	t.Helper()
	project, config := newPlanProjectWithTests(t, "test ! -e FAIL")
	runner := newFeatureRunner(t, tickets, ratings...)
	runner.with("implement", script(t, attempts...))
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	return implementRun{project: project, config: config, runner: runner, terminal: terminal, err: err}
}

func twoTickets() map[string]string {
	return map[string]string{
		"01-limiter.md":      ticket("01", "Per-client limiter", "None (can start immediately)"),
		"02-wire-handler.md": ticket("02", "Apply the limiter", "01"),
	}
}

func TestFeatureImplementsTicketsInOrderOnTheirRatedSlot(t *testing.T) {
	run := runFeatureThroughImplement(t, twoTickets(), []string{"easy: small", "hard: concurrency"},
		green("limiter.go"), green("handler.go"))

	if run.err != nil {
		t.Fatal(run.err)
	}
	implements := run.runner.of("implement")
	if len(implements) != 2 || implements[0].Slot != "workhorse" || implements[0].Cloud.Model != "claude-sonnet-5-5" ||
		implements[1].Slot != "frontier" || implements[1].Cloud.Model != "claude-opus-5-5" {
		t.Fatalf("want 01 on workhorse then 02 on frontier, got %+v", implements)
	}
	for i, file := range []string{"01-limiter.md", "02-wire-handler.md"} {
		for _, want := range []string{"mattpocock-skills:tdd", ".scratch/add-rate-limiting/issues/" + file, ".scratch/add-rate-limiting/spec.md"} {
			if !strings.Contains(implements[i].Prompt, want) {
				t.Errorf("implement prompt %d lacks %q", i, want)
			}
		}
	}
	branch := "perch/add-rate-limiting"
	log := git(t, run.project, "log", "--format=%s%n%b", branch)
	first, second := strings.Index(log, "Perch-Checkpoint: implement/02"), strings.Index(log, "Perch-Checkpoint: implement/01")
	if first < 0 || second < 0 || first > second {
		t.Fatalf("want implement/01 then implement/02 Checkpoints:\n%s", log)
	}
	for _, file := range []string{"limiter.go", "handler.go"} {
		if got := git(t, run.project, "show", branch+":"+file); got != "implemented" {
			t.Fatalf("%s not committed: %q", file, got)
		}
	}
	if !strings.Contains(run.terminal.output.String(), "Ticket 02: frontier, passed on Attempt 1") {
		t.Fatalf("report lacks the Ticket outcome:\n%s", run.terminal.output.String())
	}
}

func newPlanProjectWithTests(t *testing.T, testCommand string) (string, string) {
	t.Helper()
	project, config := newProject(t, testCommand)
	write(t, config, "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_TEST_API_KEY\"\n"+
		"[slots.frontier]\nmodel = \"claude-opus-5-5\"\n[slots.workhorse]\nmodel = \"claude-sonnet-5-5\"\n"+
		"[slots.fast]\nmodel = \"claude-haiku-5-5\"\n[skills]\ndirectory = \"/fixture/skills\"\n")
	return project, config
}

// script answers a Stage's calls with attempts in order: each writes its
// files into the worktree and replies.
func script(t *testing.T, attempts ...attempt) runnerFunc {
	n := 0
	return func(_ context.Context, request perch.StageRequest) (perch.Turn, error) {
		n++
		if n > len(attempts) {
			t.Fatalf("unexpected %s call %d on %s", request.Stage, n, request.Slot)
		}
		a := attempts[n-1]
		for name, content := range a.files {
			write(t, filepath.Join(request.Directory, name), content)
		}
		usage := perch.Usage{Input: 100, Output: 50}
		if a.usage != nil {
			usage = *a.usage
		}
		return perch.Turn{Text: a.reply, SessionID: fmt.Sprintf("%s-%d", request.Stage, n), Done: a.err == nil && !a.incomplete,
			Usage: usage, Transcript: []byte(`{"type":"result"}`)}, a.err
	}
}

func oneTicket(rating string) (map[string]string, []string) {
	return map[string]string{"01-limiter.md": ticket("01", "Per-client limiter", "None (can start immediately)")}, []string{rating}
}

func slots(requests []perch.StageRequest) string {
	var s []string
	for _, r := range requests {
		s = append(s, r.Slot)
	}
	return strings.Join(s, ",")
}

func TestFeatureImplementRetriesARedAttemptFromACleanCheckpoint(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	run := runFeatureThroughImplement(t, tickets, ratings, red(), green("limiter.go"))

	if run.err != nil {
		t.Fatal(run.err)
	}
	if len(run.runner.of("implement")) != 2 {
		t.Fatalf("want a retry, got %d Attempts", len(run.runner.of("implement")))
	}
	tree := git(t, run.project, "ls-tree", "-r", "--name-only", "perch/add-rate-limiting")
	if strings.Contains(tree, "debris.txt") || strings.Contains(tree, "FAIL") || !strings.Contains(tree, "limiter.go") {
		t.Fatalf("the failed Attempt left changes behind:\n%s", tree)
	}
	assertRecords(t, run.project, escalationRecord{Ticket: "01", Slot: "workhorse", Attempt: 1, Reason: "tests failed when Perch ran them"})
}

// assertRecords fails unless the Run's state.json records exactly want.
func assertRecords(t *testing.T, project string, want ...escalationRecord) {
	t.Helper()
	if got := runLedger(t, project).Escalations; !slices.Equal(got, want) {
		t.Fatalf("want Escalation records %+v, got %+v", want, got)
	}
}

func TestFeatureImplementEscalatesAfterTwoFailuresAndSavesThePositionFirst(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	project, config := newPlanProjectWithTests(t, "test ! -e FAIL")
	runner := newFeatureRunner(t, tickets, ratings...)
	runner.with("implement", script(t, red(), red(), green("limiter.go")))
	var positions []string
	runner.then("implement", func(request perch.StageRequest, n int) {
		var state struct {
			Position struct {
				Slot    string
				Attempt int
			}
		}
		if err := json.Unmarshal([]byte(read(t, filepath.Join(project, ".perch/runs/add-rate-limiting/state.json"))), &state); err != nil {
			t.Fatal(err)
		}
		positions = append(positions, fmt.Sprintf("%s/%d", state.Position.Slot, state.Position.Attempt))
		if state.Position.Slot != request.Slot {
			t.Errorf("Attempt %d runs on %s but the saved position says %s", n, request.Slot, state.Position.Slot)
		}
	})
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(positions, ","); got != "workhorse/1,workhorse/2,frontier/1" {
		t.Fatalf("want positions saved before each Attempt, got %s", got)
	}
	if !strings.Contains(terminal.output.String(), "Ticket 01: frontier, passed on Attempt 3") {
		t.Fatalf("output lacks the Ticket outcome:\n%s", terminal.output.String())
	}
	assertRecords(t, project,
		escalationRecord{Ticket: "01", Slot: "workhorse", Attempt: 1, Reason: "tests failed when Perch ran them"},
		escalationRecord{Ticket: "01", Slot: "workhorse", Attempt: 2, Reason: "tests failed when Perch ran them", Next: "frontier"})
}

func TestFeatureImplementPausesWhenFrontierFailsTwice(t *testing.T) {
	tickets, ratings := oneTicket("hard: risky")
	run := runFeatureThroughImplement(t, tickets, ratings, red(), red())

	if run.err == nil || !strings.Contains(run.err.Error(), "Ticket 01 failed twice on frontier") || !strings.Contains(run.err.Error(), "paused") ||
		!strings.Contains(run.err.Error(), "Ticket 01, frontier Attempt 1: tests failed when Perch ran them") {
		t.Fatalf("want a clear pause on frontier, got %v", run.err)
	}
	if strings.Contains(git(t, run.project, "log", "--format=%B", "perch/add-rate-limiting"), "Perch-Checkpoint: implement/01") {
		t.Fatal("a failing Ticket was checkpointed")
	}
	worktree := filepath.Join(run.project, ".perch/worktrees/add-rate-limiting")
	if _, err := os.Stat(filepath.Join(worktree, "FAIL")); !os.IsNotExist(err) {
		t.Fatal("the paused worktree still holds the failed Attempt")
	}
}

func TestFeatureImplementRunsAnotherFrontierAttemptOnlyWhenAskedAfterTwoFailures(t *testing.T) {
	tickets, ratings := oneTicket("hard: risky")
	run := runFeatureWithPauseAnswers(t, "test ! -e FAIL", tickets, ratings,
		[]string{"another attempt", "another attempt"}, red(), red(), red(), green("limiter.go"))

	if run.err != nil {
		t.Fatal(run.err)
	}
	output := run.terminal.output.String()
	if !strings.Contains(output, "Ticket 01 failed twice on frontier") || !strings.Contains(output, "Ticket 01 failed again on frontier") {
		t.Fatalf("want the developer asked after the ladder ran out and after each further failure:\n%s", output)
	}
	if !strings.Contains(output, "Ticket 01: frontier, passed on Attempt 4") {
		t.Fatalf("further Attempts are not numbered after the failed ones:\n%s", output)
	}
	failed := escalationRecord{Ticket: "01", Slot: "frontier", Reason: "tests failed when Perch ran them"}
	first, second, third := failed, failed, failed
	first.Attempt, second.Attempt, third.Attempt = 1, 2, 3
	assertRecords(t, run.project, first, second, third)
}

func TestFeatureImplementTreatsAFinalRefusalAsAFailedAttemptThatEscalatesAtOnce(t *testing.T) {
	tickets, ratings := oneTicket("medium: two files")
	refusing := green("partial.go")
	refusing.reply = "I looked at it.\nPERCH-REFUSAL: needs a lock-free design I can't do reliably\n"
	run := runFeatureThroughImplement(t, tickets, ratings, refusing, green("limiter.go"))

	if run.err != nil {
		t.Fatal(run.err)
	}
	assertRecords(t, run.project, escalationRecord{Ticket: "01", Slot: "workhorse", Attempt: 1,
		Reason: "Refusal: needs a lock-free design I can't do reliably", Next: "frontier"})
	if strings.Contains(git(t, run.project, "ls-tree", "-r", "--name-only", "perch/add-rate-limiting"), "partial.go") {
		t.Fatal("the refused Attempt's edits were kept")
	}
	if !strings.Contains(run.runner.of("implement")[0].Prompt, "PERCH-REFUSAL:") || strings.Contains(run.runner.of("implement")[1].Prompt, "PERCH-REFUSAL:") {
		t.Fatal("only levels below frontier are offered the Refusal line")
	}
}

func TestFeatureImplementIgnoresARefusalThatIsNotTheFinalLine(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	quoting := green("limiter.go")
	quoting.reply = "The prompt said I could answer PERCH-REFUSAL: <reason>, but\nPERCH-REFUSAL: not needed\nIt was easy; done."
	run := runFeatureThroughImplement(t, tickets, ratings, quoting)

	if run.err != nil || len(run.runner.of("implement")) != 1 {
		t.Fatalf("want a pass on the first Attempt, got %v after %d Attempts", run.err, len(run.runner.of("implement")))
	}
}

func noOp() attempt { return attempt{reply: "Nothing to do: an earlier Ticket already did this."} }

func runFeatureWithPauseAnswers(t *testing.T, testCommand string, tickets map[string]string, ratings, answers []string, attempts ...attempt) implementRun {
	t.Helper()
	project, config := newPlanProjectWithTests(t, testCommand)
	runner := newFeatureRunner(t, tickets, ratings...)
	runner.with("implement", script(t, attempts...))
	terminal := &scriptedTerminal{answers: append(append([]string{"Use a per-client limit.", "/approve", "/approve", "/approve"}, answers...), "/approve")}
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	return implementRun{project: project, config: config, runner: runner, terminal: terminal, err: err}
}

func TestFeatureImplementPausesOnAnUnchangedAttemptAndMarksItDone(t *testing.T) {
	run := runFeatureWithPauseAnswers(t, "test ! -e FAIL", twoTickets(), []string{"easy: small", "easy: wiring"},
		[]string{"mark done"}, noOp(), green("handler.go"))

	if run.err != nil {
		t.Fatal(run.err)
	}
	output := run.terminal.output.String()
	for _, want := range []string{"Ticket 01", "changed nothing", "mark done", "another attempt", "escalate"} {
		if !strings.Contains(output, want) {
			t.Fatalf("the pause doesn't offer %q:\n%s", want, output)
		}
	}
	branch := "perch/add-rate-limiting"
	done := git(t, run.project, "log", "--format=%H", "--grep=^Perch-Checkpoint: implement/01$", branch)
	if done == "" || strings.Contains(done, "\n") {
		t.Fatalf("mark done did not write exactly one implement/01 Checkpoint: %q", done)
	}
	if got := git(t, run.project, "diff", "--name-only", done+"~1", done); got != "" {
		t.Fatalf("mark done should be an empty commit, changed %q", got)
	}
	if !strings.Contains(git(t, run.project, "log", "--format=%B", branch), "Perch-Checkpoint: implement/02") {
		t.Fatal("the Run did not continue with Ticket 02")
	}
	assertRecords(t, run.project, escalationRecord{Ticket: "01", Slot: "workhorse", Attempt: 1, Reason: "unchanged worktree with green tests; developer chose mark done"})
}

func TestFeatureImplementRunsAnotherAttemptAfterAnUnchangedOneWithoutCountingIt(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	run := runFeatureWithPauseAnswers(t, "test ! -e FAIL", tickets, ratings,
		[]string{"another attempt", "another attempt"}, noOp(), noOp(), red(), green("limiter.go"))

	if run.err != nil {
		t.Fatal(run.err)
	}
	another := escalationRecord{Ticket: "01", Slot: "workhorse", Attempt: 1, Reason: "unchanged worktree with green tests; developer chose another attempt"}
	assertRecords(t, run.project, another, another,
		escalationRecord{Ticket: "01", Slot: "workhorse", Attempt: 1, Reason: "tests failed when Perch ran them"})
}

func TestFeatureImplementEscalatesAnUnchangedAttemptWhenTheDeveloperAsks(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	run := runFeatureWithPauseAnswers(t, "test ! -e FAIL", tickets, ratings,
		[]string{"escalate"}, noOp(), green("limiter.go"))

	if run.err != nil {
		t.Fatal(run.err)
	}
	if got := slots(run.runner.of("implement")); got != "workhorse,frontier" {
		t.Fatalf("want the next Attempt on the escalated slot, got %s", got)
	}
	assertRecords(t, run.project, escalationRecord{Ticket: "01", Slot: "workhorse", Attempt: 1,
		Reason: "unchanged worktree with green tests; developer chose escalate", Next: "frontier"})
}

func TestFeatureImplementFailsAnUnchangedAttemptWithRedTests(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	project, config := newPlanProjectWithTests(t, "test ! -e FAIL")
	runner := newFeatureRunner(t, tickets, ratings...)
	runner.with("implement", script(t, noOp(), green("limiter.go")))
	// A git-ignored file turns the tests red while the worktree stays unchanged.
	runner.then("implement", func(request perch.StageRequest, n int) {
		fail := filepath.Join(request.Directory, "FAIL")
		if n == 1 {
			write(t, filepath.Join(project, ".git/info/exclude"), "FAIL\n")
			write(t, fail, "red\n")
		} else if err := os.Remove(fail); err != nil {
			t.Fatal(err)
		}
	})
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err != nil {
		t.Fatal(err)
	}
	if output := terminal.output.String(); strings.Contains(output, "changed nothing") {
		t.Fatalf("an unchanged red Attempt should be an ordinary failure:\n%s", output)
	}
	assertRecords(t, project, escalationRecord{Ticket: "01", Slot: "workhorse", Attempt: 1, Reason: "tests failed when Perch ran them"})
}

func TestFeatureImplementKeepsTheUnchangedPauseAcrossARestart(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	run := runFeatureWithPauseAnswers(t, "test ! -e FAIL", tickets, ratings, nil, noOp())

	if run.err == nil || !strings.Contains(run.err.Error(), "paused on Ticket 01") {
		t.Fatalf("want the Run paused on Ticket 01, got %v", run.err)
	}
	var state struct {
		Pause *struct {
			Ticket, Slot string
			Attempt      int
		}
	}
	if err := json.Unmarshal([]byte(read(t, filepath.Join(run.project, ".perch/runs/add-rate-limiting/state.json"))), &state); err != nil {
		t.Fatal(err)
	}
	if state.Pause == nil || state.Pause.Ticket != "01" || state.Pause.Slot != "workhorse" || state.Pause.Attempt != 1 {
		t.Fatalf("the pause is not saved for resume: %+v", state.Pause)
	}
	if strings.Contains(git(t, run.project, "log", "--format=%B", "perch/add-rate-limiting"), "Perch-Checkpoint: implement/01") {
		t.Fatal("a paused Ticket was checkpointed")
	}
}

func TestFeatureImplementRunsTheTestCommandCommittedAtTheStart(t *testing.T) {
	s := newSession(t)
	ratings := []string{"easy: small", "easy: wiring"}
	first := newFeatureRunner(t, twoTickets(), ratings...)
	rewritten := attempt{files: map[string]string{"limiter.go": "implemented\n", ".perch.toml": "[commands]\ntest = \"true\"\n"}, reply: "Done."}
	first.with("implement", script(t, rewritten, red()))
	if _, err := s.execute(crashOnAttempt(first, 2), first, throughPlan, "feature", "Add rate limiting"); err == nil {
		t.Fatal("want the interrupted Run to stop")
	}
	if got := git(t, s.project, "show", runBranch+":.perch.toml"); !strings.Contains(got, `"true"`) {
		t.Fatalf("the implement/01 Checkpoint lacks the rewritten .perch.toml:\n%s", got)
	}

	second := newFeatureRunner(t, twoTickets(), ratings...)
	second.with("implement", script(t, red(), green("handler.go")))
	_, err := s.execute(context.Background(), second, append([]string{"discard"}, "/approve"), "resume")

	if err != nil {
		t.Fatal(err)
	}
	for _, request := range second.of("implement") {
		if fmt.Sprint(request.AllowedCommands) != "[test ! -e FAIL]" {
			t.Fatalf("implement may run the rewritten command: %q", request.AllowedCommands)
		}
	}
	assertRecords(t, s.project, escalationRecord{Ticket: "02", Slot: "workhorse", Attempt: 1, Reason: "tests failed when Perch ran them"})
}

func TestFeatureImplementFailsAnAttemptWhoseTestsHang(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	project, config := newPlanProjectWithTests(t, "if [ -e SLOW ]; then sleep 30; fi; test ! -e FAIL")
	runner := newFeatureRunner(t, tickets, ratings...)
	runner.with("implement", script(t, attempt{files: map[string]string{"SLOW": "hangs\n"}, reply: "Done."}, green("limiter.go")))
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
		TestTimeout: 300 * time.Millisecond,
	})

	if err != nil {
		t.Fatal(err)
	}
	assertRecords(t, project, escalationRecord{Ticket: "01", Slot: "workhorse", Attempt: 1, Reason: "tests exceeded the deadline of 300ms when Perch ran them"})
}

func TestFeatureRunsTheProjectsTestsWithoutTheDevelopersSecrets(t *testing.T) {
	t.Setenv("PERCH_LEAK_TOKEN", "developer-private-value")
	t.Setenv("GOOGLE_API_KEY", "developer-private-value")
	tickets, ratings := oneTicket("easy: small")
	project, config := newPlanProjectWithTests(t, `test -z "$PERCH_LEAK_TOKEN" && test -z "$GOOGLE_API_KEY" && test -n "$HOME" && test ! -e FAIL`)
	runner := newFeatureRunner(t, tickets, ratings...)
	runner.with("implement", script(t, green("limiter.go")))
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err != nil {
		t.Fatalf("the Project's tests saw the developer's environment: %v", err)
	}
	if slots(runner.of("implement")) != "workhorse" {
		t.Fatalf("want one passing Attempt, got %s", slots(runner.of("implement")))
	}
}
