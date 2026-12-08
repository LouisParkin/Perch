package perch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// gitIn runs git in dir for a test, with extra environment variables.
func gitIn(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s: %v", args, out, err)
	}
	return strings.TrimSpace(string(out))
}

func writeIn(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// future dates a commit after every other, so a date-ordered log lists it first.
var future = []string{"GIT_COMMITTER_DATE=2099-01-01T00:00:00Z", "GIT_AUTHOR_DATE=2099-01-01T00:00:00Z"}

// newRunRepo is a Project whose main branch ignores .scratch/, with a Run
// started on perch/<slug> and checked out in the same directory.
func newRunRepo(t *testing.T) (checkpoints, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "add-a-feature")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, nil, "init", "-q", "-b", "main")
	for _, setting := range [][]string{{"user.email", "dev@example.com"}, {"user.name", "Dev"}, {"commit.gpgsign", "false"}} {
		gitIn(t, dir, nil, "config", setting[0], setting[1])
	}
	writeIn(t, dir, ".gitignore", ".scratch/\n")
	writeIn(t, dir, "README.md", "A Project.\n")
	gitIn(t, dir, nil, "add", ".")
	gitIn(t, dir, nil, "commit", "-qm", "Initial")
	base := gitIn(t, dir, nil, "rev-parse", "HEAD")
	gitIn(t, dir, nil, "checkout", "-q", "-b", "perch/add-a-feature")
	c := worktreeCheckpoints(dir)
	if err := c.start(context.Background(), "Add a feature", "main"); err != nil {
		t.Fatal(err)
	}
	return c, base
}

func mustRead(t *testing.T, c checkpoints) history {
	t.Helper()
	h, err := c.read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func head(t *testing.T, dir string) string {
	t.Helper()
	return gitIn(t, dir, nil, "rev-parse", "HEAD")
}

// otherRun commits another Run's start and plan Checkpoints on branch, from
// main, dated after this Run's.
func otherRun(t *testing.T, dir, branch string) string {
	t.Helper()
	gitIn(t, dir, nil, "checkout", "-q", "-b", branch, "main")
	writeIn(t, dir, branch+".txt", "another Run\n")
	gitIn(t, dir, nil, "add", branch+".txt")
	gitIn(t, dir, future, "commit", "-qm", "Perch: start\n\nPerch-Checkpoint: start\nPerch-Description: \"Other\"\nPerch-Base: elsewhere")
	gitIn(t, dir, future, "commit", "-q", "--allow-empty", "-m", "Perch: plan\n\nPerch-Checkpoint: plan")
	return head(t, dir)
}

func TestCheckpointsReadOnlyThisRunsFirstParentHistory(t *testing.T) {
	ctx := context.Background()
	c, _ := newRunRepo(t)
	dir := c.dir
	// An earlier Run, merged into main before this Run started from it.
	gitIn(t, dir, nil, "checkout", "-q", "main")
	earlier := otherRun(t, dir, "earlier-run")
	gitIn(t, dir, nil, "checkout", "-q", "main")
	gitIn(t, dir, nil, "merge", "-q", "--no-ff", "-m", "Merge the earlier Run", "earlier-run")
	base := head(t, dir)
	gitIn(t, dir, nil, "checkout", "-q", "-b", "perch/second", "main")
	c = branchCheckpoints(dir, "second")
	if err := worktreeCheckpoints(dir).start(ctx, "Add a second feature", "main"); err != nil {
		t.Fatal(err)
	}
	start := head(t, dir)
	if err := worktreeCheckpoints(dir).mark(ctx, "plan"); err != nil {
		t.Fatal(err)
	}
	plan := head(t, dir)
	// Another Run, merged into this Run's branch.
	merged := otherRun(t, dir, "other-run")
	gitIn(t, dir, nil, "checkout", "-q", "perch/second")
	gitIn(t, dir, nil, "merge", "-q", "--no-ff", "-m", "Merge another Run", "other-run")
	merge := head(t, dir)
	gitIn(t, dir, nil, "checkout", "-q", "main")

	h := mustRead(t, c)

	if h.Start != start || h.Base != base || h.BaseBranch != "main" || h.Description != "Add a second feature" {
		t.Fatalf("want this Run's start %s on base %s from main, got %+v", start, base, h)
	}
	if got := h.commit("plan"); got != plan || got == merged || got == earlier {
		t.Fatalf("want this Run's plan Checkpoint %s, got %s", plan, got)
	}
	if h.Last != plan || !slices.Equal(h.Foreign, []string{merge}) {
		t.Fatalf("want the merge as the one foreign commit after %s, got Last %s, Foreign %v", plan, h.Last, h.Foreign)
	}
	if h.done("grill") || !h.done("plan") || !h.done("start") {
		t.Fatalf("wrong Stages done: %+v", h)
	}
}

func TestCheckpointsKeptCommitsMoveLastButMarkNothingDone(t *testing.T) {
	ctx := context.Background()
	c, _ := newRunRepo(t)
	for _, stage := range []string{"implement/01", "implement/01"} {
		writeIn(t, c.dir, "limiter.go", "attempt "+stage+head(t, c.dir)+"\n")
		if err := c.mark(ctx, stage); err != nil {
			t.Fatal(err)
		}
	}
	implemented := head(t, c.dir)
	writeIn(t, c.dir, "notes.txt", "by hand\n")
	gitIn(t, c.dir, nil, "add", "notes.txt")
	gitIn(t, c.dir, nil, "commit", "-qm", "Developer commit")
	developer := head(t, c.dir)
	if err := c.keep(ctx); err != nil {
		t.Fatal(err)
	}
	kept := head(t, c.dir)

	h := mustRead(t, c)

	if h.commit("implement/01") != implemented {
		t.Fatalf("want the newest implement/01 Checkpoint %s, got %s", implemented, h.commit("implement/01"))
	}
	if h.Last != kept || len(h.Foreign) != 0 {
		t.Fatalf("want the Kept commit %s as Last with nothing foreign, got %s and %v", kept, h.Last, h.Foreign)
	}
	if h.done("developer changes") || h.done("") || h.commit("implement/01") == developer {
		t.Fatalf("a Kept commit counted as a Checkpoint: %+v", h)
	}
}

func TestCheckpointsReadFailsWithoutARunIdentity(t *testing.T) {
	for _, tt := range []struct {
		name    string
		prepare func(t *testing.T, dir string) checkpoints
		want    string
	}{
		{"git failure", func(t *testing.T, dir string) checkpoints { return branchCheckpoints(dir, "missing") }, "git log"},
		{"no start Checkpoint", func(t *testing.T, dir string) checkpoints {
			gitIn(t, dir, nil, "checkout", "-q", "-b", "perch/foreign", "main")
			gitIn(t, dir, nil, "commit", "-q", "--allow-empty", "-m", "Perch: plan\n\nPerch-Checkpoint: plan")
			return branchCheckpoints(dir, "foreign")
		}, "no start Checkpoint"},
		{"start merged in only", func(t *testing.T, dir string) checkpoints {
			gitIn(t, dir, nil, "checkout", "-q", "-b", "perch/merged", "main")
			gitIn(t, dir, nil, "merge", "-q", "--no-ff", "-m", "Merge a Run", "perch/add-a-feature")
			return branchCheckpoints(dir, "merged")
		}, "no start Checkpoint"},
		{"bad description", func(t *testing.T, dir string) checkpoints {
			gitIn(t, dir, nil, "checkout", "-q", "-b", "perch/bad", "main")
			gitIn(t, dir, nil, "commit", "-q", "--allow-empty", "-m", "Perch: start\n\nPerch-Checkpoint: start\nPerch-Description: not json")
			return branchCheckpoints(dir, "bad")
		}, "read the Run identity of perch/bad"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newRunRepo(t)
			_, err := tt.prepare(t, c.dir).read(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want an error containing %q, got %v", tt.want, err)
			}
		})
	}
}

// worktreeState is HEAD and the staged files.
func worktreeState(t *testing.T, c checkpoints) string {
	t.Helper()
	return head(t, c.dir) + "\n" + gitIn(t, c.dir, nil, "diff", "--cached", "--name-only")
}

// assertNotMarked fails if mark committed or staged anything.
func assertNotMarked(t *testing.T, c checkpoints, before string) {
	t.Helper()
	if got := worktreeState(t, c); got != before {
		t.Fatalf("a refused Checkpoint committed or staged files: was\n%s\nnow\n%s", before, got)
	}
}

func TestCheckpointsMarkRefusesAnApprovedArtefactEditedAfterItWasShown(t *testing.T) {
	c, _ := newRunRepo(t)
	spec := c.scratch("spec.md")
	writeIn(t, c.dir, spec, "# Spec\n\nEdited after it was shown.\n")
	before := worktreeState(t, c)

	err := c.mark(context.Background(), "spec", approved(spec, "# Spec\n"))

	if err == nil || !strings.Contains(err.Error(), "spec: "+spec+" changed after it was shown") {
		t.Fatalf("want the edited Spec refused, got %v", err)
	}
	assertNotMarked(t, c, before)
}

func TestCheckpointsMarkRefusesChangesBesideItsArtefacts(t *testing.T) {
	for _, tt := range []struct {
		name, want string
		change     func(t *testing.T, dir string)
	}{
		{"new file", "internal/limiter.go", func(t *testing.T, dir string) { writeIn(t, dir, "internal/limiter.go", "package limiter\n") }},
		{"edited tracked file", "README.md", func(t *testing.T, dir string) { writeIn(t, dir, "README.md", "Rewritten.\n") }},
		{"deleted tracked file", "README.md", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "README.md")); err != nil {
				t.Fatal(err)
			}
		}},
		{"source renamed onto the artefact", "docs/draft.md", func(t *testing.T, dir string) {
			writeIn(t, dir, "docs/draft.md", "# Spec\n")
			gitIn(t, dir, nil, "add", "docs/draft.md")
			gitIn(t, dir, nil, "commit", "-qm", "Add a draft")
			gitIn(t, dir, nil, "mv", "--force", "docs/draft.md", ".scratch/add-a-feature/spec.md")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newRunRepo(t)
			spec := c.scratch("spec.md")
			writeIn(t, c.dir, spec, "# Spec\n")
			tt.change(t, c.dir)
			before := worktreeState(t, c)

			err := c.mark(context.Background(), "spec", approved(spec, "# Spec\n"))

			if err == nil || !strings.Contains(err.Error(), "spec: refusing to checkpoint changes the developer did not review: "+tt.want) {
				t.Fatalf("want a refusal naming %s, got %v", tt.want, err)
			}
			assertNotMarked(t, c, before)
		})
	}
}

func TestCheckpointsMarkCommitsOnlyItsIgnoredArtefacts(t *testing.T) {
	c, _ := newRunRepo(t)
	findings := c.scratch("review-standards.md")
	writeIn(t, c.dir, findings, "## Standards\n\nNo findings.\n")
	writeIn(t, c.dir, c.scratch("stray.md"), "ignored and not an artefact\n")
	before := head(t, c.dir)

	if err := c.mark(context.Background(), "review", written(findings)); err != nil {
		t.Fatal(err)
	}

	if got := gitIn(t, c.dir, nil, "diff", "--name-only", before, "HEAD"); got != findings {
		t.Fatalf("want the Checkpoint to hold only %s, got:\n%s", findings, got)
	}
	if !mustRead(t, c).done("review") {
		t.Fatal("no review Checkpoint")
	}
}

func TestCheckpointsMarkReadsNoGitWarningAsAnUnreviewedFile(t *testing.T) {
	c, _ := newRunRepo(t)
	ticket := c.scratch("issues/01-a.md")
	writeIn(t, c.dir, ticket, "# 01: Older\n")
	gitIn(t, c.dir, nil, "add", "--force", ticket)
	gitIn(t, c.dir, nil, "commit", "-qm", "Track an earlier Ticket")
	// With core.autocrlf, git diff warns about the rewritten Ticket on stderr.
	gitIn(t, c.dir, nil, "config", "core.autocrlf", "true")
	writeIn(t, c.dir, ticket, "# 01: A\n")

	if err := c.mark(context.Background(), "plan", approved(ticket, "# 01: A\n")); err != nil {
		t.Fatal(err)
	}
}

func TestCheckpointsMarkWithoutArtefactsCommitsTheWorktreeOrAnEmptyCheckpoint(t *testing.T) {
	ctx := context.Background()
	c, _ := newRunRepo(t)
	if err := c.mark(ctx, "grill"); err != nil {
		t.Fatal(err)
	}
	grill := head(t, c.dir)
	if changed := gitIn(t, c.dir, nil, "diff", "--name-only", grill+"^", grill); changed != "" {
		t.Fatalf("a clean worktree's Checkpoint changed files:\n%s", changed)
	}
	writeIn(t, c.dir, "limiter.go", "package limiter\n")

	if err := c.mark(ctx, "implement/01"); err != nil {
		t.Fatal(err)
	}

	if changed := gitIn(t, c.dir, nil, "diff", "--name-only", grill, "HEAD"); changed != "limiter.go" {
		t.Fatalf("want the implement Checkpoint to hold limiter.go, got:\n%s", changed)
	}
	if h := mustRead(t, c); h.commit("grill") != grill || h.commit("implement/01") != head(t, c.dir) {
		t.Fatalf("Checkpoints not recorded: %+v", h)
	}
}

// A Ticket can edit a tracked core.hooksPath directory, such as husky's
// .husky/, so Perch's own git commands must run nothing the Project configures.
func TestCheckpointsAndPushRunNoProjectHooksOrConfiguredPrograms(t *testing.T) {
	ctx := context.Background()
	c, _ := newRunRepo(t)
	marker := filepath.Join(t.TempDir(), "ran")
	script := "#!/bin/sh\necho \"$0\" >> '" + marker + "'\n"
	for _, name := range []string{"pre-commit", "prepare-commit-msg", "commit-msg", "post-commit", "pre-push",
		"post-checkout", "reference-transaction", "post-index-change", "fsmonitor", "diff"} {
		writeIn(t, c.dir, ".hooks/"+name, script)
		if err := os.Chmod(filepath.Join(c.dir, ".hooks", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, c.dir, nil, "add", ".hooks")
	gitIn(t, c.dir, nil, "commit", "-qm", "Add hooks")
	remote := filepath.Join(t.TempDir(), "origin.git")
	gitIn(t, c.dir, nil, "init", "-q", "--bare", remote)
	gitIn(t, c.dir, nil, "remote", "add", "origin", remote)
	for _, setting := range [][]string{{"core.hooksPath", ".hooks"}, {"core.fsmonitor", filepath.Join(c.dir, ".hooks/fsmonitor")},
		{"diff.external", filepath.Join(c.dir, ".hooks/diff")}, {"core.pager", filepath.Join(c.dir, ".hooks/diff")}} {
		gitIn(t, c.dir, nil, "config", setting[0], setting[1])
	}
	writeIn(t, c.dir, "limiter.go", "package limiter\n")

	if err := c.mark(ctx, "implement/01"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitStdout(ctx, c.dir, "status", "--porcelain"); err != nil {
		t.Fatal(err)
	}
	if _, err := plainDiff(ctx, c.dir, "HEAD^..HEAD"); err != nil {
		t.Fatal(err)
	}
	if err := pushBranch(ctx, c.dir, "perch/add-a-feature"); err != nil {
		t.Fatal(err)
	}

	if ran, err := os.ReadFile(marker); err == nil {
		t.Fatalf("Perch's git ran Project programs:\n%s", ran)
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestStartCommandsIgnoreAWorktreeFileTheStartCheckpointLacks(t *testing.T) {
	c, _ := newRunRepo(t)
	start := mustRead(t, c).Start
	writeIn(t, c.dir, ".perch.toml", "[commands]\ntest = \"true\"\n")

	if _, err := startCommands(context.Background(), c.dir, start); err == nil || !strings.Contains(err.Error(), "configure commands.test") {
		t.Fatalf("want the defaults, which lack a test command, got %v", err)
	}
	if _, err := startCommands(context.Background(), c.dir, "perch/no-such-run"); err == nil || strings.Contains(err.Error(), "configure commands.test") {
		t.Fatalf("want a git error for an unknown revision, not the defaults, got %v", err)
	}
}
