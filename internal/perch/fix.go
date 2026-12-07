package perch

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
)

// fixStage makes one Perch-owned pass over the review findings on
// workhorse. It never retries or escalates (#8): a failed pass stops the Run
// at the review Checkpoint.
func fixStage(ctx context.Context, config machineConfig, request StageRequest, options Options, runDir string, state *runState, redact func(string) string) error {
	worktree := request.Directory
	project, err := readProjectConfig(worktree)
	if err != nil {
		return fmt.Errorf("fix: %w", err)
	}
	test, allowed := project.Commands.test(), project.Commands.allowed()
	if test == "" {
		return fmt.Errorf("fix: configure commands.test in the committed .perch.toml")
	}
	reviewed, err := gitCommand(ctx, worktree, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	record := worktreeCheckpoints(worktree)
	standards, spec := record.scratch("review-standards.md"), record.scratch("review-spec.md")
	start := options.Clock.Now()
	run := request
	// fix takes the same slot in every column.
	r := route(Call{Stage: "fix"}, localRouting{})
	run.Stage, run.Slot, run.Cloud = "fix", r.Slot, config.slot(r.Slot)
	run.ConfigDirectory = filepath.Join(filepath.Dir(request.ConfigDirectory), "fix")
	run.AllowedCommands = allowed
	run.Prompt = fmt.Sprintf("Make one pass over the review findings in %s and %s.\n"+
		"Address each finding that warrants a code change; leave both findings files unchanged.\n"+
		"The approved Spec is %s.\n"+
		"Perch runs the Project's tests with `%s` after you finish and makes the Checkpoint.",
		standards, spec, record.scratch("spec.md"), test)
	runCtx, cancel := context.WithTimeout(ctx, attemptDeadline)
	turn, runErr := options.Runner.Start(runCtx, run)
	expired := errors.Is(runCtx.Err(), context.DeadlineExceeded)
	cancel()
	if err := recordTurn(runDir, "fix-001", turn, state, redact); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	reason := ""
	switch {
	case expired:
		reason = fmt.Sprintf("deadline of %s exceeded", attemptDeadline)
	case runErr != nil:
		reason = "the Stage runner failed: " + redact(runErr.Error())
	case !turn.Done:
		reason = "incomplete turn"
	}
	if reason == "" {
		if changed, err := gitStdout(ctx, worktree, "status", "--porcelain", "--", standards, spec); err != nil {
			return err
		} else if changed != "" {
			reason = "the findings files were changed"
		} else if passed, expired := runProjectTests(ctx, worktree, test, testDeadline(options)); expired {
			reason = fmt.Sprintf("tests exceeded the deadline of %s when Perch ran them", testDeadline(options))
		} else if !passed {
			reason = "tests failed when Perch ran them"
		}
	}
	if reason != "" {
		if err := resetToCheckpoint(ctx, worktree, reviewed); err != nil {
			return err
		}
		return fmt.Errorf("fix: %s; the Run stopped at the review Checkpoint in %s", reason, worktree)
	}
	if err := record.mark(ctx, "fix"); err != nil {
		return err
	}
	return options.Terminal.Show(stageReport("fix", r.Label, 1, turn.Usage, options.Clock.Now().Sub(start)) +
		fmt.Sprintf("Checkpoint: perch/%s (fix).\n", filepath.Base(worktree)))
}
