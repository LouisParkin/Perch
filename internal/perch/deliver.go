package perch

import (
	"context"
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

// readPR reads the model-written pr.md as readSpec reads the Spec.
func readPR(worktree string) (string, error) {
	path := worktreeCheckpoints(worktree).scratch("pr.md")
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

// prCall writes pr.md from one Perch-built short prompt.
func prCall(ctx context.Context, skills, worktree, base string) (shortCall, bool, error) {
	stat, err := gitStdout(ctx, worktree, "diff", "--no-ext-diff", "--stat", base+"..HEAD")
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
		check: func(reply string) bool { _, _, err := splitPR(reply); return err == nil },
		write: func(reply string) error {
			if err := os.WriteFile(filepath.Join(worktree, worktreeCheckpoints(worktree).scratch("pr.md")), []byte(strings.TrimSpace(reply)+"\n"), 0o644); err != nil {
				return fmt.Errorf("deliver: write pr.md: %w", err)
			}
			return nil
		}}, true, nil
}

// draftPRText has pr.md written, by a Local short call when the Router
// allows, else by the pr Skill on fast, and returns it with its report.
func draftPRText(ctx context.Context, s *stages, base string) (string, string, error) {
	worktree := s.worktree()
	diff, err := plainDiff(ctx, worktree, base+"...HEAD")
	if err != nil {
		return "", "", err
	}
	head := fmt.Sprintf("Use /mattpocock-skills:pr to describe this branch's changes since the fixed point %s (the Run's base commit); "+
		"the diff is what HEAD adds to it: ", base)
	tail := fmt.Sprintf("\nThe approved Spec is %s.\nWrite the description to %s: the first line is \"# <title>\", then a blank line, then the body.",
		worktreeCheckpoints(worktree).scratch("spec.md"), worktreeCheckpoints(worktree).scratch("pr.md"))
	k := Skill{Stage: "deliver",
		StandIn: func(ctx context.Context) (shortCall, bool, error) {
			return prCall(ctx, s.base.SkillsDirectory, worktree, base)
		},
		Check: func(context.Context, Turn) error { _, err := readPR(worktree); return err }}
	k.Prompt, k.Diff = diffPrompt(head, fmt.Sprintf("`git diff %s...HEAD`", base), diff, tail, filepath.ToSlash(deliverDiffFile))
	if _, err := s.Run(ctx, k); err != nil {
		return "", "", err
	}
	text, err := readPR(worktree)
	return text, s.ledger.Report(Scope{Stage: "deliver"}).Lines, err
}

// deliverStage shows the diff summary and the PR description and, only on
// the developer's approval, pushes the Run's branch and has the Forge ensure
// a draft pull request. The Checkpoint follows the PR, so it can record the
// URL, and is pushed too.
func deliverStage(ctx context.Context, s *stages, questions *questionLog) error {
	worktree, options, redact := s.worktree(), s.options, s.redact
	slug := filepath.Base(worktree)
	branch := "perch/" + slug
	record := worktreeCheckpoints(worktree)
	h, err := record.read(ctx)
	if err != nil {
		return err
	}
	base, baseBranch := h.Base, h.BaseBranch
	if baseBranch == "" {
		return fmt.Errorf("deliver: the start Checkpoint records no base branch")
	}
	text, report, err := draftPRText(ctx, s, base)
	if err != nil {
		return err
	}
	title, body, err := splitPR(text)
	if err != nil {
		return err
	}
	reviewed := record.scratch("pr.md")
	if err := record.verify(ctx, "deliver", written(reviewed)); err != nil {
		return fmt.Errorf("%w (the PR-text call may write only pr.md)", err)
	}
	// pr.md is committed and pushed, so it must hold what the developer sees.
	if published := defuseMentions(redact(text)); published != text {
		if err := os.WriteFile(filepath.Join(worktree, reviewed), []byte(published), 0o644); err != nil {
			return fmt.Errorf("deliver: rewrite pr.md: %w", err)
		}
		text = published
	}
	stat, err := gitStdout(ctx, worktree, "diff", "--no-ext-diff", "--stat", base+"..HEAD")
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
			Title: defuseMentions(redact(title)), Body: defuseMentions(redact(body))})
		if err != nil {
			return "", fmt.Errorf("ensure a draft pull request: %w", err)
		}
		if !pullRequestURL(url) {
			return "", fmt.Errorf("the Forge returned no pull request URL: %q", url)
		}
		if !committed {
			if err := record.delivered(ctx, url, approved(reviewed, text)); err != nil {
				return "", err
			}
			committed = true
		}
		return url, pushBranch(ctx, worktree, branch)
	}
	for {
		shown := instructions
		if question != "" {
			shown = question + "\n" + instructions
		}
		answer, err := Ask(ctx, questions, Question{Stage: "deliver", Ask: shown}, OneOf("/approve", "/quit"))
		if err != nil {
			return err
		}
		if answer == "/quit" {
			if committed {
				return fmt.Errorf("deliver stopped: the draft pull request exists and the deliver Checkpoint is committed, but %s on %s may lack it; work is kept at %s", branch, deliverRemote, worktree)
			}
			if pushed {
				return fmt.Errorf("deliver stopped: %s was pushed to %s, but no draft pull request was recorded; work is kept at %s", branch, deliverRemote, worktree)
			}
			return fmt.Errorf("deliver stopped without approval; nothing was pushed; work is kept at %s", worktree)
		}
		if !committed {
			if err := record.verify(ctx, "deliver", approved(reviewed, text)); err != nil {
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
	cmd := gitProcess(ctx, worktree, "push", "--quiet", deliverRemote, "HEAD:refs/heads/"+branch)
	// Credential prompts would hang on a terminal Perch doesn't own.
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0")
	output := &limitedBuffer{limit: 16 << 10}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("push %s to %s: %w: %s", branch, deliverRemote, err, strings.TrimSpace(output.String()))
	}
	return nil
}
