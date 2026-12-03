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

// reviewRun runs code-review on one axis and checks the findings. failure is
// the Stage check it failed, show whether the model's reply explains it, and
// err is fatal to the Run.
func reviewRun(ctx context.Context, short *shortCalls, run StageRequest, name string, axis reviewAxis, written []string, diff stageDiff, release func()) (turn Turn, failure error, show bool, err error) {
	runCtx, cancel := context.WithTimeout(ctx, attemptDeadline)
	turn, runErr := startWithDiff(runCtx, short.options.Runner, run, diff)
	expired := errors.Is(runCtx.Err(), context.DeadlineExceeded)
	cancel()
	release()
	if err := recordTurn(short.runDir, name, turn, short.state, short.redact); err != nil {
		return turn, nil, false, err
	}
	if ctx.Err() != nil {
		return turn, nil, false, ctx.Err()
	}
	switch {
	case expired:
		return turn, fmt.Errorf("%s: deadline of %s exceeded", axis.stage, attemptDeadline), false, nil
	case runErr != nil:
		return turn, fmt.Errorf("%s: %w", axis.stage, runErr), false, nil
	case !turn.Done:
		// Partial findings from a turn cut off at its limit must not pass.
		return turn, fmt.Errorf("%s: incomplete turn", axis.stage), true, nil
	}
	if err := readFindings(run.Directory, axis); err != nil {
		return turn, err, true, nil
	}
	allowed := append(slices.Clone(written), filepath.ToSlash(findingsPath(run.Directory, axis.stage)))
	if err := refuseUnreviewedChanges(ctx, run.Directory, axis.stage, func(file string) bool {
		return slices.Contains(allowed, file)
	}); err != nil {
		return turn, fmt.Errorf("%w (review runs may write only their findings)", err), false, nil
	}
	return turn, nil, false, nil
}

// maxDiffPrompt is the largest prompt that carries a diff. The prompt is one
// command-line argument, and Linux limits one to 128 KiB.
const maxDiffPrompt = 96 << 10

// stageDiff is a diff too large for a Stage run's prompt, which Perch writes
// to file, relative to the worktree, for the run to read. The worktree's
// .perch/ suits it: the base commit's .gitignore covers it and no run may
// edit it. file is "" when the diff is in the prompt.
type stageDiff struct{ file, diff string }

// diffPrompt is head, the diff and tail when that fits in maxDiffPrompt,
// else head and tail around the name of file.
func diffPrompt(head, label, diff, tail, file string) (string, stageDiff) {
	// A fence longer than any backtick run in the diff can't be closed by it.
	fence := strings.Repeat("`", max(3, longestRun(diff, '`')+1))
	prompt := head + fmt.Sprintf("%s, shown in full below:\n%sdiff\n%s\n%s", label, fence, diff, fence) + tail
	if len(prompt) <= maxDiffPrompt {
		return prompt, stageDiff{}
	}
	return head + fmt.Sprintf("it is too large to include, so read it in parts from %s, which holds exactly that diff.", file) + tail,
		stageDiff{file: file, diff: diff}
}

// startWithDiff starts run with its diff file written, and removes the file
// before returning, so no change check or Checkpoint sees it.
func startWithDiff(ctx context.Context, runner StageRunner, run StageRequest, diff stageDiff) (Turn, error) {
	if diff.file == "" {
		return runner.Start(ctx, run)
	}
	path := filepath.Join(run.Directory, diff.file)
	if err := writeDiffFile(path, diff.diff); err != nil {
		return Turn{}, fmt.Errorf("write %s: %w", diff.file, err)
	}
	turn, err := runner.Start(ctx, run)
	if removeErr := os.Remove(path); removeErr != nil {
		err = errors.Join(err, fmt.Errorf("remove %s: %w", diff.file, removeErr))
	}
	return turn, err
}

// writeDiffFile refuses to follow a symlink the Project's tests may have left
// in the worktree.
func writeDiffFile(path, diff string) error {
	dir := filepath.Dir(path)
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = file.WriteString(diff + "\n")
	return errors.Join(err, file.Close())
}

var reviewDiffFile = filepath.Join(".perch", "review.diff")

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
	// The diff goes into the prompt or a diff file, so the review needs no
	// shell commands.
	diff, err := plainDiff(ctx, worktree, planned+"...HEAD")
	if err != nil {
		return err
	}
	var report strings.Builder
	var written []string
	short := newShortCalls(config, options, request, runDir, state, redact)
	for _, axis := range reviewAxes(worktree) {
		slot := axis.slot
		if axis.stage == "review-standards" {
			switch runTier(state) {
			case tierLight:
				done, err := standardsOnLocal(ctx, short, worktree, planned, axis, redact)
				if err != nil {
					return err
				}
				report.WriteString(short.report(axis.stage))
				if done {
					written = append(written, filepath.ToSlash(findingsPath(worktree, axis.stage)))
					continue
				}
			case tierFull:
				slot = route(axis.stage, tierFull, "", false)
			}
		}
		for {
			run := request
			run.Stage, run.Slot, run.Cloud = axis.stage, slot, config.slot(slot)
			run.ConfigDirectory = filepath.Join(claude, axis.stage)
			run.AllowedCommands = nil
			var diffFile stageDiff
			run.Prompt, diffFile = reviewPrompt(axis.axis, planned, diff, axis.brief, findingsPath(worktree, axis.stage))
			name, label, release := axis.stage+"-001", slot, func() {}
			if slot == routeLocal {
				lease, done, err := localLease(ctx, config, options, state, redact)
				if err != nil {
					return err
				}
				if lease == nil {
					slot = axis.slot
					continue
				}
				run.Cloud, run.Local, release = CloudSlotConfig{}, lease, done
				run.ConfigDirectory, name, label = filepath.Join(claude, axis.stage+"-local"), axis.stage+"-local", routeLocal+" "+lease.Model
			}
			start := options.Clock.Now()
			turn, failure, show, err := reviewRun(ctx, short, run, name, axis, written, diffFile, release)
			if err != nil {
				return err
			}
			report.WriteString(stageReport(axis.stage, label, 1, turn.Usage, options.Clock.Now().Sub(start)))
			if failure == nil {
				written = append(written, filepath.ToSlash(findingsPath(worktree, axis.stage)))
				break
			}
			if slot != routeLocal {
				if show {
					// The model may have asked or refused instead of writing findings.
					return errors.Join(failure, options.Terminal.Show(redact(turn.Text)+"\n"))
				}
				return failure
			}
			f := failedAttempt{Stage: axis.stage, Slot: routeLocal, Attempt: 1, Reason: redact(failure.Error()), Next: axis.slot}
			state.Escalations = append(state.Escalations, f)
			report.WriteString(escalationLine(f))
			if err := saveState(filepath.Join(runDir, "state.json"), *state, redact); err != nil {
				return err
			}
			// The Standards axis runs first, so nothing else is uncommitted.
			if err := os.Remove(filepath.Join(worktree, findingsPath(worktree, axis.stage))); err != nil && !os.IsNotExist(err) {
				return err
			}
			if err := resetToCheckpoint(ctx, worktree, "HEAD"); err != nil {
				return err
			}
			slot = axis.slot
		}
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

func reviewPrompt(axis, planned, diff, brief, findings string) (string, stageDiff) {
	head := fmt.Sprintf("Use /mattpocock-skills:code-review on the %s axis only, against the fixed point %s (the plan Checkpoint), "+
		"and the diff is what HEAD adds to it: ", axis, planned)
	tail := fmt.Sprintf("\n%s\nWrite the findings to %s.", brief, findings)
	return diffPrompt(head, fmt.Sprintf("`git diff %s...HEAD`", planned), diff, tail, filepath.ToSlash(reviewDiffFile))
}

func longestRun(s string, c byte) int {
	longest, run := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return longest
}

// plainDiff is git diff without colour, external diff tools or stderr, so
// the model sees exactly the change whatever the developer's git config.
func plainDiff(ctx context.Context, dir, revisions string) (string, error) {
	cmd := processCommand(ctx, "git", "diff", "--no-color", "--no-ext-diff", "--no-textconv", revisions)
	cmd.Dir, cmd.Env = dir, gitEnvironment()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git diff %s: %w: %s", revisions, err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(string(out), "\n"), nil
}
