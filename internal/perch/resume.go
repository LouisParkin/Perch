package perch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// featureRun identifies one Run: its branch perch/<slug>, worktree and Run
// directory, and the description the model sees.
type featureRun struct {
	slug, worktree, runDir string
	description            string
	resumed                bool
}

func newFeatureRun(project, slug, description string, resumed bool) featureRun {
	return featureRun{slug: slug, description: description, resumed: resumed,
		worktree: filepath.Join(project, ".perch", "worktrees", slug),
		runDir:   filepath.Join(project, ".perch", "runs", slug)}
}

func slugFor(redacted string) (string, error) {
	slug := strings.Trim(slugSeparators.ReplaceAllString(strings.ToLower(redacted), "-"), "-")
	if slug == "" || len(slug) > 80 {
		return "", fmt.Errorf("feature description must yield a slug of 1-80 ASCII letters, digits or hyphens")
	}
	return slug, nil
}

// storedDescription reads the redacted description from the Run's start
// Checkpoint; exists reports whether the branch exists at all.
func storedDescription(ctx context.Context, project, slug string) (description string, exists bool, err error) {
	branch, err := gitCommand(ctx, project, "branch", "--list", "perch/"+slug)
	if err != nil || branch == "" {
		return "", false, err
	}
	_, description, err = runCheckpoints(ctx, project, "perch/"+slug)
	return description, true, err
}

// runCheckpoints reads the Checkpoints of the Run at ref and the description
// in its start Checkpoint. It follows first parents back to the nearest start
// Checkpoint only, because an earlier Run merged into the base carries
// trailers of its own.
func runCheckpoints(ctx context.Context, dir, ref string) (done map[string]bool, description string, err error) {
	out, err := gitCommand(ctx, dir, "log", "--first-parent",
		"--format=%x1e%(trailers:key=Perch-Checkpoint,valueonly)%x1f%(trailers:key=Perch-Description,valueonly)", ref)
	if err != nil {
		return nil, "", err
	}
	done = map[string]bool{}
	for _, commit := range strings.Split(out, "\x1e") {
		checkpoint, trailer, _ := strings.Cut(commit, "\x1f")
		if checkpoint = strings.TrimSpace(checkpoint); checkpoint == "" {
			continue
		}
		done[checkpoint] = true
		if checkpoint == "start" {
			if err := json.Unmarshal([]byte(strings.TrimSpace(trailer)), &description); err != nil {
				return nil, "", fmt.Errorf("read the Run identity of %s: %w", ref, err)
			}
			break
		}
	}
	return done, description, nil
}

// openFeature finds the Run a feature description names. An exact match
// resumes; a different description with the same slug, or a match that only
// holds after redaction, asks the developer, because the original requests
// can't be told apart without keeping the credentials.
func openFeature(ctx context.Context, options Options, project, description string, redact func(string) string) (featureRun, error) {
	redacted := redact(description)
	slug, err := slugFor(redacted)
	if err != nil {
		return featureRun{}, err
	}
	for n := 1; ; n++ {
		candidate := slug
		if n > 1 {
			candidate = fmt.Sprintf("%s-%d", slug, n)
		}
		stored, exists, err := storedDescription(ctx, project, candidate)
		if err != nil {
			return featureRun{}, err
		}
		run := newFeatureRun(project, candidate, description, exists)
		if !exists {
			return run, nil
		}
		if _, err := os.Stat(run.runDir); os.IsNotExist(err) {
			return featureRun{}, fmt.Errorf("branch perch/%s exists but no Run started it; Perch never adopts a branch it didn't create", candidate)
		}
		if stored == redacted && redacted == description {
			return run, nil
		}
		why := fmt.Sprintf("A Run perch/%s already exists for %q.", candidate, stored)
		if stored == redacted {
			why = fmt.Sprintf("A Run perch/%s matches this description only after credentials are redacted, so Perch can't tell whether it is the same request.", candidate)
		}
		choice, err := ask(ctx, options, why+"\nAnswer resume to continue that Run, or new to start another.\n", "resume", "new")
		if err != nil {
			return featureRun{}, err
		}
		if choice == "resume" {
			return run, nil
		}
	}
}

// findRun resolves `perch resume [<run>]` to a Run directory.
func findRun(ctx context.Context, project string, names []string) (featureRun, error) {
	if len(names) == 0 {
		entries, err := os.ReadDir(filepath.Join(project, ".perch", "runs"))
		if err != nil && !os.IsNotExist(err) {
			return featureRun{}, err
		}
		for _, entry := range entries {
			if entry.IsDir() {
				names = append(names, entry.Name())
			}
		}
		sort.Strings(names)
		if len(names) != 1 {
			return featureRun{}, fmt.Errorf("perch resume needs one Run; found %d: %s", len(names), strings.Join(names, ", "))
		}
	}
	slug := names[0]
	if _, err := slugFor(slug); err != nil || slug != strings.ToLower(slug) {
		return featureRun{}, fmt.Errorf("unknown Run %q", slug)
	}
	stored, exists, err := storedDescription(ctx, project, slug)
	if err != nil {
		return featureRun{}, err
	}
	run := newFeatureRun(project, slug, stored, true)
	if _, statErr := os.Stat(run.runDir); !exists || statErr != nil {
		return featureRun{}, fmt.Errorf("unknown Run %q", slug)
	}
	return run, nil
}

// lockRun holds an exclusive lock on the Run for this process. flock is
// released by the kernel when the process dies, so a crash leaves no stale lock.
func lockRun(runDir string) (func(), error) {
	file, err := os.OpenFile(filepath.Join(runDir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, fmt.Errorf("another perch process is running Run %s", filepath.Base(runDir))
	}
	return func() { file.Close() }, nil
}

// ask shows a question until the answer is one of the choices.
func ask(ctx context.Context, options Options, question string, choices ...string) (string, error) {
	for {
		if err := options.Terminal.Show(question); err != nil {
			return "", err
		}
		answer, err := options.Terminal.Answer(ctx)
		if err != nil {
			return "", err
		}
		answer = strings.TrimSpace(answer)
		for _, choice := range choices {
			if answer == choice {
				return choice, nil
			}
		}
		if err := options.Terminal.Show(fmt.Sprintf("Not understood: %q.\n", answer)); err != nil {
			return "", err
		}
	}
}

// reconcileWorktree asks the developer about anything in the worktree that
// Perch didn't checkpoint: uncommitted changes, or commits after the last
// Checkpoint. Nothing is discarded without an answer.
func reconcileWorktree(ctx context.Context, options Options, worktree string) error {
	// First-parent only: a merge into the Run branch can bring in another
	// Run's Checkpoints, which are not this Run's progress (ADR-0005).
	log, err := gitCommand(ctx, worktree, "log", "--first-parent", "--format=%H %(trailers:key=Perch-Checkpoint,valueonly,separator=%x2C)%(trailers:key=Perch-Kept,valueonly,separator=%x2C)")
	if err != nil {
		return err
	}
	var last string
	var foreign []string
	for _, line := range strings.Split(log, "\n") {
		hash, trailers, _ := strings.Cut(line, " ")
		if strings.TrimSpace(trailers) != "" {
			last = hash
			break
		}
		foreign = append(foreign, hash[:12])
	}
	if last == "" {
		return fmt.Errorf("resume: no Checkpoint on the Run's branch")
	}
	status, err := gitCommand(ctx, worktree, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if status == "" && len(foreign) == 0 {
		return nil
	}
	var b strings.Builder
	b.WriteString("The worktree has changes Perch didn't checkpoint:\n")
	if status != "" {
		b.WriteString("Uncommitted:\n" + status + "\n")
	}
	if len(foreign) > 0 {
		b.WriteString("Commits after the last Checkpoint: " + strings.Join(foreign, ", ") + "\n")
	}
	b.WriteString("Answer keep to continue on top of them, or discard to reset to the last Checkpoint.\n")
	choice, err := ask(ctx, options, b.String(), "keep", "discard")
	if err != nil {
		return fmt.Errorf("resume: %w", err)
	}
	if choice == "discard" {
		return resetToCheckpoint(ctx, worktree, last)
	}
	if _, err := gitCommand(ctx, worktree, "add", "--all"); err != nil {
		return err
	}
	_, err = gitCommand(ctx, worktree, "commit", "--allow-empty", "-m", "Perch: keep developer changes\n\nPerch-Kept: developer changes")
	return err
}

// answersSoFar is appended to a rerun interactive Stage's prompt so the
// developer isn't asked again what they already answered.
func answersSoFar(state runState, stage string) string {
	answers := answered(state, stage)
	if len(answers) == 0 {
		return ""
	}
	data, err := json.MarshalIndent(answers, "", "  ")
	if err != nil {
		return ""
	}
	return "\n\nThe Run was interrupted. Answers so far:\n" + string(data)
}

// answered lists the Stage's questions that have an answer, in order.
func answered(state runState, stage string) []exchange {
	var answers []exchange
	for _, e := range state.Dialogue {
		if e.Stage == stage && e.Answer != "" {
			answers = append(answers, e)
		}
	}
	return answers
}
