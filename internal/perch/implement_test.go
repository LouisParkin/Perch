package perch_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
	runner          *planRunner
	terminal        *scriptedTerminal
	forge           *recordingForge
	err             error
}

// runFeatureThroughImplement drives grill, spec and plan with fixtures, then
// implement with the scripted Attempts.
func runFeatureThroughImplement(t *testing.T, tickets map[string]string, ratings []string, attempts ...attempt) implementRun {
	t.Helper()
	project, config := newPlanProjectWithTests(t, "test ! -e FAIL")
	runner := newPlanRunner(t, tickets, ratings...)
	runner.attempts = attempts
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
	implements := run.runner.implements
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

func (r *planRunner) implement(request perch.StageRequest) (perch.Turn, error) {
	if r.attempts == nil {
		turn, _ := fixturePlanTurn(r.t, request)
		return turn, nil
	}
	r.implements = append(r.implements, request)
	if len(r.implements) > len(r.attempts) {
		r.t.Fatalf("unexpected implement Attempt %d on %s", len(r.implements), request.Slot)
	}
	a := r.attempts[len(r.implements)-1]
	for name, content := range a.files {
		write(r.t, filepath.Join(request.Directory, name), content)
	}
	if r.beforeAttempt != nil {
		r.beforeAttempt(request, len(r.implements))
	}
	usage := perch.Usage{Input: 100, Output: 50}
	if a.usage != nil {
		usage = *a.usage
	}
	return perch.Turn{Text: a.reply, SessionID: fmt.Sprintf("implement-%d", len(r.implements)), Done: a.err == nil,
		Usage: usage, Transcript: []byte(`{"type":"result"}`)}, a.err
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
	if got := slots(run.runner.implements); got != "workhorse,workhorse" {
		t.Fatalf("want a retry on workhorse, got %s", got)
	}
	tree := git(t, run.project, "ls-tree", "-r", "--name-only", "perch/add-rate-limiting")
	if strings.Contains(tree, "debris.txt") || strings.Contains(tree, "FAIL") || !strings.Contains(tree, "limiter.go") {
		t.Fatalf("the failed Attempt left changes behind:\n%s", tree)
	}
	if !strings.Contains(run.terminal.output.String(), "Ticket 01, workhorse Attempt 1: tests failed when Perch ran them") {
		t.Fatalf("report lacks the failed Attempt:\n%s", run.terminal.output.String())
	}
}

func TestFeatureImplementEscalatesAfterTwoFailuresAndSavesThePositionFirst(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	project, config := newPlanProjectWithTests(t, "test ! -e FAIL")
	runner := newPlanRunner(t, tickets, ratings...)
	runner.attempts = []attempt{red(), red(), green("limiter.go")}
	var positions []string
	runner.beforeAttempt = func(request perch.StageRequest, n int) {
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
	}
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
	if !strings.Contains(terminal.output.String(), "workhorse Attempt 2: tests failed when Perch ran them; escalated to frontier") ||
		!strings.Contains(terminal.output.String(), "Ticket 01: frontier, passed on Attempt 3") {
		t.Fatalf("report lacks the Escalation:\n%s", terminal.output.String())
	}
	// The run report counts each Escalation once, on the row of the slot it left.
	for _, row := range []string{`(?m)^implement  workhorse  2 calls  .*  1 Escalation  `, `(?m)^implement  frontier  1 call  .*  0 Escalations  `} {
		if !regexp.MustCompile(row).MatchString(terminal.output.String()) {
			t.Errorf("run report lacks %s:\n%s", row, terminal.output.String())
		}
	}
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
	if !strings.Contains(output, "Ticket 01, frontier Attempt 3: tests failed") || !strings.Contains(output, "Ticket 01: frontier, passed on Attempt 4") {
		t.Fatalf("further Attempts are not numbered after the failed ones:\n%s", output)
	}
}

func TestFeatureImplementTreatsAFinalRefusalAsAFailedAttemptThatEscalatesAtOnce(t *testing.T) {
	tickets, ratings := oneTicket("medium: two files")
	refusing := green("partial.go")
	refusing.reply = "I looked at it.\nPERCH-REFUSAL: needs a lock-free design I can't do reliably\n"
	run := runFeatureThroughImplement(t, tickets, ratings, refusing, green("limiter.go"))

	if run.err != nil {
		t.Fatal(run.err)
	}
	if got := slots(run.runner.implements); got != "workhorse,frontier" {
		t.Fatalf("want a Refusal to escalate without a second workhorse Attempt, got %s", got)
	}
	if !strings.Contains(run.terminal.output.String(), "workhorse Attempt 1: Refusal: needs a lock-free design I can't do reliably; escalated to frontier") {
		t.Fatalf("report lacks the Refusal and its reason:\n%s", run.terminal.output.String())
	}
	if strings.Contains(git(t, run.project, "ls-tree", "-r", "--name-only", "perch/add-rate-limiting"), "partial.go") {
		t.Fatal("the refused Attempt's edits were kept")
	}
	if !strings.Contains(run.runner.implements[0].Prompt, "PERCH-REFUSAL:") || strings.Contains(run.runner.implements[1].Prompt, "PERCH-REFUSAL:") {
		t.Fatal("only levels below frontier are offered the Refusal line")
	}
}

func TestFeatureImplementIgnoresARefusalThatIsNotTheFinalLine(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	quoting := green("limiter.go")
	quoting.reply = "The prompt said I could answer PERCH-REFUSAL: <reason>, but\nPERCH-REFUSAL: not needed\nIt was easy; done."
	run := runFeatureThroughImplement(t, tickets, ratings, quoting)

	if run.err != nil || slots(run.runner.implements) != "workhorse" {
		t.Fatalf("want a pass on the first Attempt, got %v after %s", run.err, slots(run.runner.implements))
	}
}

func TestFeatureImplementCountsARunnerFailureAsAFailedAttempt(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	broken := attempt{reply: "", err: fmt.Errorf("stream-json ended early")}
	run := runFeatureThroughImplement(t, tickets, ratings, broken, green("limiter.go"))

	if run.err != nil || slots(run.runner.implements) != "workhorse,workhorse" {
		t.Fatalf("want a retry after the runner failed, got %v after %s", run.err, slots(run.runner.implements))
	}
	if !strings.Contains(run.terminal.output.String(), "Attempt 1: the Stage runner failed: stream-json ended early") {
		t.Fatalf("report lacks the runner failure:\n%s", run.terminal.output.String())
	}
}

func noOp() attempt { return attempt{reply: "Nothing to do: an earlier Ticket already did this."} }

func runFeatureWithPauseAnswers(t *testing.T, testCommand string, tickets map[string]string, ratings, answers []string, attempts ...attempt) implementRun {
	t.Helper()
	project, config := newPlanProjectWithTests(t, testCommand)
	runner := newPlanRunner(t, tickets, ratings...)
	runner.attempts = attempts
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
	if !strings.Contains(output, "unchanged worktree with green tests; developer chose mark done") {
		t.Fatalf("Escalation history lacks the developer's choice:\n%s", output)
	}
}

func TestFeatureImplementRunsAnotherAttemptAfterAnUnchangedOneWithoutCountingIt(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	run := runFeatureWithPauseAnswers(t, "test ! -e FAIL", tickets, ratings,
		[]string{"another attempt", "another attempt"}, noOp(), noOp(), red(), green("limiter.go"))

	if run.err != nil {
		t.Fatal(run.err)
	}
	if got := slots(run.runner.implements); got != "workhorse,workhorse,workhorse,workhorse" {
		t.Fatalf("want two retries then a red and a green Attempt on workhorse, got %s", got)
	}
	if !strings.Contains(run.terminal.output.String(), "Ticket 01, workhorse Attempt 1: unchanged worktree with green tests; developer chose another attempt\n") {
		t.Fatalf("Escalation history lacks the other attempt:\n%s", run.terminal.output.String())
	}
}

func TestFeatureImplementEscalatesAnUnchangedAttemptWhenTheDeveloperAsks(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	run := runFeatureWithPauseAnswers(t, "test ! -e FAIL", tickets, ratings,
		[]string{"maybe", "escalate"}, noOp(), green("limiter.go"))

	if run.err != nil {
		t.Fatal(run.err)
	}
	if got := slots(run.runner.implements); got != "workhorse,frontier" {
		t.Fatalf("want an escalation to frontier, got %s", got)
	}
	output := run.terminal.output.String()
	if !strings.Contains(output, `Not understood: "maybe"`) ||
		!strings.Contains(output, "workhorse Attempt 1: unchanged worktree with green tests; developer chose escalate; escalated to frontier") {
		t.Fatalf("report lacks the developer's escalation:\n%s", output)
	}
}

func TestFeatureImplementFailsAnUnchangedAttemptWithRedTests(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	project, config := newPlanProjectWithTests(t, "test ! -e FAIL")
	runner := newPlanRunner(t, tickets, ratings...)
	runner.attempts = []attempt{noOp(), green("limiter.go")}
	// A git-ignored file turns the tests red while the worktree stays unchanged.
	runner.beforeAttempt = func(request perch.StageRequest, n int) {
		fail := filepath.Join(request.Directory, "FAIL")
		if n == 1 {
			write(t, filepath.Join(project, ".git/info/exclude"), "FAIL\n")
			write(t, fail, "red\n")
		} else if err := os.Remove(fail); err != nil {
			t.Fatal(err)
		}
	}
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err != nil {
		t.Fatal(err)
	}
	output := terminal.output.String()
	if strings.Contains(output, "changed nothing") ||
		!strings.Contains(output, "Ticket 01, workhorse Attempt 1: tests failed when Perch ran them") {
		t.Fatalf("an unchanged red Attempt should be an ordinary failure:\n%s", output)
	}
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

func TestFeatureImplementFailsAnAttemptWhoseTestsHang(t *testing.T) {
	tickets, ratings := oneTicket("easy: small")
	project, config := newPlanProjectWithTests(t, "if [ -e SLOW ]; then sleep 30; fi; test ! -e FAIL")
	runner := newPlanRunner(t, tickets, ratings...)
	runner.attempts = []attempt{{files: map[string]string{"SLOW": "hangs\n"}, reply: "Done."}, green("limiter.go")}
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
		TestTimeout: 300 * time.Millisecond,
	})

	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(terminal.output.String(), "Ticket 01, workhorse Attempt 1: tests exceeded the deadline of 300ms when Perch ran them") {
		t.Fatalf("a hanging test run did not fail the Attempt:\n%s", terminal.output.String())
	}
}

func TestFeatureRunsTheProjectsTestsWithoutTheDevelopersSecrets(t *testing.T) {
	t.Setenv("PERCH_LEAK_TOKEN", "developer-private-value")
	t.Setenv("GOOGLE_API_KEY", "developer-private-value")
	tickets, ratings := oneTicket("easy: small")
	project, config := newPlanProjectWithTests(t, `test -z "$PERCH_LEAK_TOKEN" && test -z "$GOOGLE_API_KEY" && test -n "$HOME" && test ! -e FAIL`)
	runner := newPlanRunner(t, tickets, ratings...)
	runner.attempts = []attempt{green("limiter.go")}
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err != nil {
		t.Fatalf("the Project's tests saw the developer's environment: %v", err)
	}
	if slots(runner.implements) != "workhorse" {
		t.Fatalf("want one passing Attempt, got %s", slots(runner.implements))
	}
}
