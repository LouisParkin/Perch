package perch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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

// standardsFiles are where Projects document how code should be written,
// as the code-review Skill looks for them.
var standardsFiles = []string{"AGENTS.md", "CLAUDE.md", "CODING_STANDARDS.md", "CONTRIBUTING.md"}

// The rest of a Local Standards prompt is the code-review Skill's own text
// (ADR-0004); Perch adds only the axis and the reply format.
const (
	standardsBrief = `Review this diff on the Standards axis only: does the code follow the Project's documented coding standards below?
Do not review whether the diff implements its Spec. You are the code-review Skill's Standards reviewer and cannot read files:
its brief and smell baseline, the Project's standards and the diff are below.`
	standardsReplyFormat = `Reply with the findings only: a numbered Markdown list, or exactly "No findings.", then one line with the number of
findings and the worst one.`
)

// standardsMaxTokens bounds a Local Standards reply of about 400 words.
const standardsMaxTokens = 1024

var (
	standardsHeading = regexp.MustCompile(`(?i)^#{1,6}[ \t]+standards[ \t]*\n`)
	findingsStart    = regexp.MustCompile(`^(\d+[.)][ \t]|No findings\.?($|\s))`)
)

// standardsFindings reads a Local Standards reply as findings, without the
// axis heading the reply may repeat.
func standardsFindings(reply string) (string, bool) {
	body := strings.TrimSpace(standardsHeading.ReplaceAllString(strings.TrimSpace(reply)+"\n", ""))
	return body, findingsStart.MatchString(body)
}

// standardsOnLocal reviews the Standards axis with one Perch-built short
// prompt, the Project's standards and the whole diff, when the Router sends
// it to the Local model, and writes the findings under the axis heading.
// done is false when the axis belongs to the Skill run on fast.
func standardsOnLocal(ctx context.Context, short *shortCalls, worktree, planned string, axis reviewAxis, redact func(string) string) (bool, error) {
	return short.standIn(ctx, func() (shortCall, bool, error) {
		return standardsCall(ctx, short.base.SkillsDirectory, worktree, planned, axis)
	}, func(reply string) error {
		body, _ := standardsFindings(reply)
		path := findingsPath(worktree, axis.stage)
		if err := os.WriteFile(filepath.Join(worktree, path), []byte(redact("## "+axis.axis+"\n\n"+body+"\n")), 0o644); err != nil {
			return fmt.Errorf("%s: write %s: %w", axis.stage, path, err)
		}
		return readFindings(worktree, axis)
	})
}

func standardsCall(ctx context.Context, skills, worktree, planned string, axis reviewAxis) (shortCall, bool, error) {
	diff, err := gitCommand(ctx, worktree, "diff", planned+"...HEAD")
	if err != nil {
		return shortCall{}, false, err
	}
	baseline, brief, ok := codeReviewStandards(skills)
	if !ok {
		return shortCall{}, false, nil
	}
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "%s\n\nThe brief:\n%s\n\nThe smell baseline:\n%s\n\nThe Project's standards:\n", standardsBrief, brief, baseline)
	documented := false
	for _, name := range standardsFiles {
		info, err := os.Lstat(filepath.Join(worktree, name))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := readWorktreeFile(worktree, name, axis.stage, "standards", maxFindingsBytes)
		if err != nil {
			// Too large to fit, or unreadable: the Skill on fast finds the standards itself.
			return shortCall{}, false, nil
		}
		fmt.Fprintf(&prompt, "\n--- %s ---\n%s\n", name, strings.TrimSpace(string(data)))
		documented = true
	}
	if !documented {
		prompt.WriteString("None documented; use the smells only.\n")
	}
	fmt.Fprintf(&prompt, "\nThe diff (git diff %s...HEAD):\n%s\n\n%s\n", planned, diff, standardsReplyFormat)
	return shortCall{stage: axis.stage, name: axis.stage + "-local", prompt: prompt.String(), maxTokens: standardsMaxTokens,
		check: func(reply string) bool { _, ok := standardsFindings(reply); return ok }}, true, nil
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
	short := newShortCalls(config, options, request, runDir, state, redact)
	for _, axis := range reviewAxes(worktree) {
		if axis.stage == "review-standards" {
			done, err := standardsOnLocal(ctx, short, worktree, planned, axis, redact)
			if err != nil {
				return err
			}
			report.WriteString(short.report(axis.stage))
			if done {
				written = append(written, filepath.ToSlash(findingsPath(worktree, axis.stage)))
				continue
			}
		}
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
