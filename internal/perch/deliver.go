package perch

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// deliverRemote is where deliver pushes the Run's branch: always the
// Project's origin remote.
const deliverRemote = "origin"

const maxPRBytes = 64 << 10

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

// draftPRText has the pr Skill write pr.md on fast and returns it with its
// report line. It is the only Cloud call in deliver, so the light Tier can
// replace it with a Local short call.
func draftPRText(ctx context.Context, config machineConfig, request StageRequest, options Options, runDir string, state *runState, redact func(string) string, base string) (string, string, error) {
	worktree := request.Directory
	start := options.Clock.Now()
	run := request
	run.Stage, run.Slot, run.Cloud = "deliver", "fast", config.slot("fast")
	run.ConfigDirectory = filepath.Join(filepath.Dir(request.ConfigDirectory), "deliver")
	run.AllowedCommands = nil
	run.Prompt = fmt.Sprintf("Use /mattpocock-skills:pr to describe this branch's changes since the fixed point %s (the Run's base commit), "+
		"so the diff is `git diff %s...HEAD`.\nThe approved Spec is %s.\n"+
		"Write the description to %s: the first line is \"# <title>\", then a blank line, then the body.",
		base, base, specPath(worktree), prPath(worktree))
	turn, err := options.Runner.Start(ctx, run)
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
	return text, stageReport("deliver", "fast", 1, turn.Usage, options.Clock.Now().Sub(start)), nil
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
