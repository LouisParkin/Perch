package perch

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

const maxFindingsBytes = 64 << 10

type reviewAxis struct{ stage, slot, axis, brief string }

// reviewAxes are the two single-axis code-review runs, routed per #8's
// cloud-only Router table. Each run's findings file is named after its Stage.
func reviewAxes(worktree string) []reviewAxis {
	return []reviewAxis{
		{"review-standards", "fast", "Standards",
			"Review only whether the diff follows the Project's documented coding standards and the Skill's smell baseline."},
		{"review-spec", "frontier", "Spec",
			"Review only whether the diff faithfully implements the approved Spec at " + specPath(worktree) + "; it is the originating spec."},
	}
}

func findingsPath(worktree, stage string) string {
	return filepath.Join(".scratch", filepath.Base(worktree), stage+".md")
}

// readFindings checks a review run's findings file: a regular file with
// content under its axis heading, so a question, a Refusal or the other axis
// fails the Stage check.
func readFindings(worktree string, axis reviewAxis) error {
	path := findingsPath(worktree, axis.stage)
	data, err := readWorktreeFile(worktree, path, axis.stage, "findings", maxFindingsBytes)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(data)) == "" {
		return fmt.Errorf("%s: %s is empty", axis.stage, path)
	}
	if !hasSection(string(data), axis.axis) {
		return fmt.Errorf("%s: %s must have findings under a Markdown heading named '%s'", axis.stage, path, axis.axis)
	}
	return nil
}

// reviewStage runs code-review once per axis against the diff implement
// added since the plan Checkpoint, then commits both findings files.
func reviewStage(ctx context.Context, config machineConfig, request StageRequest, options Options, runDir string, state *runState, redact func(string) string) error {
	claude := filepath.Dir(request.ConfigDirectory)
	worktree := request.Directory
	planned, err := gitCommand(ctx, worktree, "log", "-1", "--format=%H", "--grep=^Perch-Checkpoint: plan$")
	if err != nil {
		return err
	}
	if planned == "" {
		return fmt.Errorf("review: no plan Checkpoint to review from")
	}
	var report strings.Builder
	var written []string
	for _, axis := range reviewAxes(worktree) {
		start := options.Clock.Now()
		run := request
		run.Stage, run.Slot, run.Cloud = axis.stage, axis.slot, config.slot(axis.slot)
		run.ConfigDirectory = filepath.Join(claude, axis.stage)
		run.AllowedCommands = nil
		run.Prompt = fmt.Sprintf("Use /mattpocock-skills:code-review on the %s axis only, against the fixed point %s (the plan Checkpoint), "+
			"so the diff is `git diff %s...HEAD`.\n%s\nWrite the findings to %s.",
			axis.axis, planned, planned, axis.brief, findingsPath(worktree, axis.stage))
		runCtx, cancel := context.WithTimeout(ctx, attemptDeadline)
		turn, err := options.Runner.Start(runCtx, run)
		expired := errors.Is(runCtx.Err(), context.DeadlineExceeded)
		cancel()
		if recordErr := recordTurn(runDir, axis.stage+"-001", turn, state, redact); recordErr != nil {
			return recordErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch {
		case expired:
			return fmt.Errorf("%s: deadline of %s exceeded", axis.stage, attemptDeadline)
		case err != nil:
			return fmt.Errorf("%s: %w", axis.stage, err)
		case !turn.Done:
			// Partial findings from a turn cut off at its limit must not pass.
			return errors.Join(fmt.Errorf("%s: incomplete turn", axis.stage), options.Terminal.Show(redact(turn.Text)+"\n"))
		}
		if err := readFindings(worktree, axis); err != nil {
			// The model may have asked or refused instead of writing findings.
			return errors.Join(err, options.Terminal.Show(redact(turn.Text)+"\n"))
		}
		written = append(written, filepath.ToSlash(findingsPath(worktree, axis.stage)))
		if err := refuseUnreviewedChanges(ctx, worktree, axis.stage, func(file string) bool {
			return slices.Contains(written, file)
		}); err != nil {
			return fmt.Errorf("%w (review runs may write only their findings)", err)
		}
		report.WriteString(stageReport(axis.stage, axis.slot, 1, turn.Usage, options.Clock.Now().Sub(start)))
	}
	// Projects often ignore .scratch; the findings must still be part of the
	// Checkpoint, without force-adding other ignored files.
	if _, err := gitCommand(ctx, worktree, append([]string{"add", "--force", "--"}, written...)...); err != nil {
		return err
	}
	if err := checkpoint(ctx, worktree, "review"); err != nil {
		return err
	}
	return options.Terminal.Show(report.String() + fmt.Sprintf("Checkpoint: perch/%s (review).\n", filepath.Base(worktree)))
}
