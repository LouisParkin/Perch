package perch

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// deliverRemote is where deliver pushes the Run's branch: always the
// Project's origin remote.
const deliverRemote = "origin"

const maxPRBytes = 64 << 10

var deliverDiffFile = filepath.Join(".perch", "deliver.diff")

func prPath(worktree string) string {
	return filepath.Join(".scratch", filepath.Base(worktree), "pr.md")
}

// readPR reads the model-written pr.md as readSpec reads the Spec.
func readPR(worktree string) (string, error) {
	path := prPath(worktree)
	data, err := readWorktreeFile(worktree, path, "deliver", "PR text", maxPRBytes)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", fmt.Errorf("deliver: %s is empty", path)
	}
	return string(data), nil
}

// splitPR reads pr.md as a "# <title>" line followed by the body.
func splitPR(text string) (title, body string, err error) {
	first, rest, _ := strings.Cut(strings.TrimLeft(text, "\r\n"), "\n")
	title = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(first), "# "))
	if !strings.HasPrefix(strings.TrimSpace(first), "# ") || title == "" {
		return "", "", fmt.Errorf(`deliver: pr.md must start with a "# <title>" line`)
	}
	if len(title) > 256 {
		return "", "", fmt.Errorf("deliver: the pull request title is longer than 256 characters")
	}
	body = strings.TrimSpace(rest)
	if body == "" {
		return "", "", fmt.Errorf("deliver: pr.md has a title but no body")
	}
	return title, body, nil
}

// The rest of a Local PR-text prompt is the pr Skill's own template and
// guidance (ADR-0004); Perch adds only the inputs and the reply format.
const (
	prBrief = `Write the pull request description for this branch from the Tickets, the Spec summary and the diff summary below,
with the pr Skill's template and guidance below. You cannot read files or run commands.`
	prReplyFormat = `Reply with the description only: the first line is "# <title>", a short title, then a blank line, then the body
in the template.`
)

// prMaxTokens bounds a Local PR description.
const prMaxTokens = 1024

var markdownHeading = regexp.MustCompile(`^(#{1,6})[ \t]+(.*?)[ \t]*$`)

// specSummary is the Spec's title with its Problem Statement and Solution
// sections, or the whole Spec when it has neither.
func specSummary(spec string) string {
	var b strings.Builder
	level := 0
	found := false
	for _, line := range strings.Split(spec, "\n") {
		if heading := markdownHeading.FindStringSubmatch(line); heading != nil {
			depth := len(heading[1])
			if level > 0 && depth <= level {
				level = 0
			}
			if depth == 1 {
				b.WriteString(line + "\n")
				continue
			}
			if name := strings.ToLower(heading[2]); level == 0 && (name == "problem statement" || name == "solution") {
				level, found = depth, true
			}
		}
		if level > 0 {
			b.WriteString(line + "\n")
		}
	}
	if !found {
		return strings.TrimSpace(spec)
	}
	return strings.TrimSpace(b.String())
}

// prOnLocal writes pr.md from one Perch-built short prompt when the Router
// sends the PR text to the Local model; done is false when it belongs to the
// pr Skill on fast.
func prOnLocal(ctx context.Context, short *shortCalls, worktree, base string) (bool, error) {
	return short.standIn(ctx, func() (shortCall, bool, error) {
		return prCall(ctx, short.base.SkillsDirectory, worktree, base)
	}, func(reply string) error {
		if err := os.WriteFile(filepath.Join(worktree, prPath(worktree)), []byte(strings.TrimSpace(reply)+"\n"), 0o644); err != nil {
			return fmt.Errorf("deliver: write pr.md: %w", err)
		}
		return nil
	})
}

func prCall(ctx context.Context, skills, worktree, base string) (shortCall, bool, error) {
	stat, err := gitCommand(ctx, worktree, "diff", "--stat", base+"..HEAD")
	if err != nil {
		return shortCall{}, false, err
	}
	// The pr Skill on fast reads the branch itself, so it can still describe
	// a branch whose Tickets or Spec Perch can't read.
	tickets, err := readTickets(worktree)
	if err != nil {
		return shortCall{}, false, nil
	}
	spec, err := readSpec(worktree)
	if err != nil {
		return shortCall{}, false, nil
	}
	template, guidance, ok := prTemplate(skills)
	if !ok {
		return shortCall{}, false, nil
	}
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "%s\n\nThe template:\n%s\n\nThe guidance:\n%s\n\nTickets:\n", prBrief, template, guidance)
	for _, t := range tickets {
		fmt.Fprintf(&prompt, "- %s: %s\n", t.number, t.title)
	}
	fmt.Fprintf(&prompt, "\nSpec summary:\n%s\n\nDiff summary (git diff --stat %s..HEAD):\n%s\n\n%s\n", specSummary(spec), base, stat, prReplyFormat)
	return shortCall{stage: "deliver", name: "deliver-local", prompt: prompt.String(), maxTokens: prMaxTokens,
		check: func(reply string) bool { _, _, err := splitPR(reply); return err == nil }}, true, nil
}

// draftPRText has pr.md written, by a Local short call when the Router
// allows, else by the pr Skill on fast, and returns it with its report.
func draftPRText(ctx context.Context, config machineConfig, request StageRequest, options Options, runDir string, state *runState, redact func(string) string, base string) (string, string, error) {
	worktree := request.Directory
	short := newShortCalls(config, options, request, runDir, state, redact)
	done, err := prOnLocal(ctx, short, worktree, base)
	if err != nil {
		return "", "", err
	}
	if done {
		text, err := readPR(worktree)
		return text, short.report("deliver"), err
	}
	start := options.Clock.Now()
	run := request
	run.Stage, run.Slot, run.Cloud = "deliver", "fast", config.slot("fast")
	run.ConfigDirectory = filepath.Join(filepath.Dir(request.ConfigDirectory), "deliver")
	run.AllowedCommands = nil
	diff, err := plainDiff(ctx, worktree, base+"...HEAD")
	if err != nil {
		return "", "", err
	}
	head := fmt.Sprintf("Use /mattpocock-skills:pr to describe this branch's changes since the fixed point %s (the Run's base commit); "+
		"the diff is what HEAD adds to it: ", base)
	tail := fmt.Sprintf("\nThe approved Spec is %s.\nWrite the description to %s: the first line is \"# <title>\", then a blank line, then the body.",
		specPath(worktree), prPath(worktree))
	var diffFile stageDiff
	run.Prompt, diffFile = diffPrompt(head, fmt.Sprintf("`git diff %s...HEAD`", base), diff, tail, filepath.ToSlash(deliverDiffFile))
	turn, err := startWithDiff(ctx, options.Runner, run, diffFile)
	if recordErr := recordTurn(runDir, "deliver-001", turn, state, redact); recordErr != nil {
		return "", "", recordErr
	}
	if err != nil {
		return "", "", fmt.Errorf("deliver: %w", err)
	}
	text, err := readPR(worktree)
	if err != nil {
		// The model may have asked or refused instead of writing pr.md.
		return "", "", errors.Join(err, options.Terminal.Show(redact(turn.Text)+"\n"))
	}
	return text, short.report("deliver") + stageReport("deliver", "fast", 1, turn.Usage, options.Clock.Now().Sub(start)), nil
}

// deliverStage shows the diff summary and the PR description and, only on
// the developer's approval, pushes the Run's branch and has the Forge ensure
// a draft pull request. The Checkpoint follows the PR, so it can record the
// URL, and is pushed too.
func deliverStage(ctx context.Context, config machineConfig, request StageRequest, options Options, runDir string, state *runState, redact func(string) string) error {
	worktree := request.Directory
	slug := filepath.Base(worktree)
	branch := "perch/" + slug
	started, err := gitCommand(ctx, worktree, "log", "-1", "--format=%H", "--grep=^Perch-Checkpoint: start$")
	if err != nil {
		return err
	}
	if started == "" {
		return fmt.Errorf("deliver: no start Checkpoint")
	}
	base, err := gitCommand(ctx, worktree, "rev-parse", started+"^")
	if err != nil {
		return err
	}
	baseBranch, err := gitCommand(ctx, worktree, "log", "-1", "--format=%(trailers:key=Perch-Base,valueonly)", started)
	if err != nil {
		return err
	}
	if baseBranch == "" {
		return fmt.Errorf("deliver: the start Checkpoint records no base branch")
	}
	text, report, err := draftPRText(ctx, config, request, options, runDir, state, redact, base)
	if err != nil {
		return err
	}
	title, body, err := splitPR(text)
	if err != nil {
		return err
	}
	reviewed := filepath.ToSlash(prPath(worktree))
	onlyPR := func(file string) bool { return file == reviewed }
	if err := refuseUnreviewedChanges(ctx, worktree, "deliver", onlyPR); err != nil {
		return fmt.Errorf("%w (the PR-text call may write only pr.md)", err)
	}
	// pr.md is committed and pushed, so it must hold what the developer sees.
	if redacted := redact(text); redacted != text {
		if err := os.WriteFile(filepath.Join(worktree, prPath(worktree)), []byte(redacted), 0o644); err != nil {
			return fmt.Errorf("deliver: redact pr.md: %w", err)
		}
		text = redacted
	}
	stat, err := gitCommand(ctx, worktree, "diff", "--stat", base+"..HEAD")
	if err != nil {
		return err
	}
	instructions := fmt.Sprintf("/approve to push %s to %s and open a draft pull request into %s, or /quit to stop with nothing pushed.\n", branch, deliverRemote, baseBranch)
	question := fmt.Sprintf("Diff summary (%s..HEAD):\n%s\n\nPull request description (%s):\n%s\n", base, stat, reviewed, text)
	var pushed, committed bool
	deliver := func() (string, error) {
		if err := pushBranch(ctx, worktree, branch); err != nil {
			return "", err
		}
		pushed = true
		url, err := options.Forge.EnsureDraftPR(ctx, DraftPR{Directory: worktree, Remote: deliverRemote, Branch: branch, Base: baseBranch,
			Title: redact(title), Body: redact(body)})
		if err != nil {
			return "", fmt.Errorf("ensure a draft pull request: %w", err)
		}
		if !pullRequestURL(url) {
			return "", fmt.Errorf("the Forge returned no pull request URL: %q", url)
		}
		if !committed {
			// Projects often ignore .scratch; the approved description must
			// still be part of the Checkpoint.
			if _, err := gitCommand(ctx, worktree, "add", "--force", "--", prPath(worktree)); err != nil {
				return "", err
			}
			if err := checkpoint(ctx, worktree, "deliver", "Perch-PR: "+url); err != nil {
				return "", err
			}
			committed = true
		}
		return url, pushBranch(ctx, worktree, branch)
	}
	stateFile := filepath.Join(runDir, "state.json")
	for {
		shown := instructions
		if question != "" {
			shown = question + "\n" + instructions
		}
		state.Dialogue = append(state.Dialogue, exchange{Stage: "deliver", Question: shown})
		if err := saveState(stateFile, *state, redact); err != nil {
			return err
		}
		if err := options.Terminal.Show(redact(shown)); err != nil {
			return err
		}
		answer, err := options.Terminal.Answer(ctx)
		if err != nil {
			return fmt.Errorf("deliver input: %w", err)
		}
		state.Dialogue[len(state.Dialogue)-1].Answer = answer
		if err := saveState(stateFile, *state, redact); err != nil {
			return err
		}
		switch strings.TrimSpace(answer) {
		case "/approve":
		case "/quit":
			if committed {
				return fmt.Errorf("deliver stopped: the draft pull request exists and the deliver Checkpoint is committed, but %s on %s may lack it; work is kept at %s", branch, deliverRemote, worktree)
			}
			if pushed {
				return fmt.Errorf("deliver stopped: %s was pushed to %s, but no draft pull request was recorded; work is kept at %s", branch, deliverRemote, worktree)
			}
			return fmt.Errorf("deliver stopped without approval; nothing was pushed; work is kept at %s", worktree)
		default:
			if err := options.Terminal.Show(fmt.Sprintf("Not understood: %q.\n", redact(answer))); err != nil {
				return err
			}
			question = ""
			continue
		}
		if !committed {
			current, err := readPR(worktree)
			if err != nil {
				return err
			}
			if current != text {
				return fmt.Errorf("deliver: pr.md changed after it was shown; refusing to deliver unreviewed content")
			}
			if err := refuseUnreviewedChanges(ctx, worktree, "deliver", onlyPR); err != nil {
				return err
			}
		}
		url, err := deliver()
		if err != nil {
			if err := options.Terminal.Show("Delivery failed: " + redact(err.Error()) + "\n"); err != nil {
				return err
			}
			question = ""
			instructions = "/approve to retry the push and the draft pull request, or /quit.\n"
			continue
		}
		return options.Terminal.Show(report + fmt.Sprintf("Draft PR: %s\nCheckpoint: %s (deliver).\n", url, branch))
	}
}

func pullRequestURL(text string) bool {
	parsed, err := url.Parse(text)
	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != "" &&
		!strings.ContainsAny(text, " \t\r\n")
}

// pushBranch pushes the worktree's HEAD to the Run's branch on origin. It
// never forces, so it cannot overwrite a branch Perch didn't push.
func pushBranch(ctx context.Context, worktree, branch string) error {
	cmd := processCommand(ctx, "git", "push", "--quiet", deliverRemote, "HEAD:refs/heads/"+branch)
	cmd.Dir = worktree
	// Credential prompts would hang on a terminal Perch doesn't own.
	cmd.Env = append(gitEnvironment(), "GIT_TERMINAL_PROMPT=0")
	output := &limitedBuffer{limit: 16 << 10}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("push %s to %s: %w: %s", branch, deliverRemote, err, strings.TrimSpace(output.String()))
	}
	return nil
}
