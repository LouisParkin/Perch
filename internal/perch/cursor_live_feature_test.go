package perch_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

// TestLiveCursorFeatureEndToEnd is the Cursor Cloud counterpart of
// TestLiveFeatureEndToEnd (#123). It needs PERCH_LIVE_CURSOR=1, CURSOR_API_KEY,
// pinned Skills, slot models, and an absolute capture directory. Probes that
// only set PERCH_LIVE_CURSOR=1 stay skipped here when capture/models are unset.
func TestLiveCursorFeatureEndToEnd(t *testing.T) {
	if os.Getenv("PERCH_LIVE_CURSOR") != "1" {
		t.Skip("set PERCH_LIVE_CURSOR=1 and CURSOR_API_KEY to run")
	}
	if os.Getenv("CURSOR_API_KEY") == "" {
		t.Fatal("CURSOR_API_KEY must be set")
	}
	skills := os.Getenv("PERCH_LIVE_CURSOR_SKILLS")
	if skills == "" {
		skills = os.Getenv("PERCH_LIVE_SKILLS")
	}
	capture := os.Getenv("PERCH_LIVE_CAPTURE")
	frontier := envOr(t, "PERCH_LIVE_CURSOR_MODEL", "composer-2.5")
	workhorse := envOr(t, "PERCH_LIVE_CURSOR_WORKHORSE_MODEL", "composer-2.5")
	fast := envOr(t, "PERCH_LIVE_CURSOR_FAST_MODEL", "composer-2.5")
	if skills == "" || !filepath.IsAbs(capture) {
		t.Fatal("set PERCH_LIVE_CURSOR_SKILLS (or PERCH_LIVE_SKILLS) and an absolute PERCH_LIVE_CAPTURE directory")
	}
	if got := git(t, skills, "rev-parse", "HEAD"); got != "255351f0a1d3a3a1b6fcf87200c1110f5e8c5777" {
		t.Fatal("live check requires the pinned Skills commit")
	}
	if err := os.Mkdir(capture, 0700); err != nil {
		t.Fatal("capture directory must not already exist:", err)
	}
	project := filepath.Join(t.TempDir(), "project")
	cmd := exec.Command("git", "clone", "--quiet", "https://github.com/LouisParkin/perch-demo-api.git", project)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone public demo Project: %v: %s", err, output)
	}
	git(t, project, "reset", "-q", "--hard", "01eba20143ab01aaf6217ce6632c73cc462b9abe")
	sourceCommit := git(t, project, "rev-parse", "HEAD")
	t.Cleanup(func() {
		runs := filepath.Join(project, ".perch", "runs")
		_ = filepath.WalkDir(runs, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !(strings.HasSuffix(path, ".jsonl") || strings.HasSuffix(path, "state.json")) {
				return err
			}
			rel, _ := filepath.Rel(runs, path)
			if data, err := os.ReadFile(path); err == nil {
				_ = os.MkdirAll(filepath.Dir(filepath.Join(capture, "run", rel)), 0700)
				_ = os.WriteFile(filepath.Join(capture, "run", rel), data, 0600)
			}
			return nil
		})
	})
	deliver := os.Getenv("PERCH_LIVE_DELIVER") == "1"
	var forge perch.Forge = &recordingForge{t: t}
	if deliver {
		git(t, project, "remote", "set-url", "origin", "git@github.com:LouisParkin/perch-demo-api.git")
		git(t, project, "checkout", "-q", "-b", fmt.Sprintf("perch-live-cursor-%d", time.Now().Unix()))
		forge = &perch.GitHubForge{}
	} else {
		remote := filepath.Join(t.TempDir(), "remote.git")
		git(t, project, "init", "-q", "--bare", remote)
		git(t, project, "remote", "set-url", "origin", remote)
	}
	git(t, project, "config", "user.name", "Perch Acceptance")
	git(t, project, "config", "user.email", "perch@example.invalid")

	config := filepath.Join(t.TempDir(), "config.toml")
	spendingCap := os.Getenv("PERCH_LIVE_CAP")
	if spendingCap == "" {
		spendingCap = "5"
	}
	// Built-in Cursor list prices cover composer-2.5; slot prices stay unset.
	write(t, config, fmt.Sprintf("[cloud]\nauth = \"cursor-api-key\"\n[budget]\ncap = %s\n"+
		"[slots.frontier]\nmodel = %q\n"+
		"[slots.workhorse]\nmodel = %q\n"+
		"[slots.fast]\nmodel = %q\nfast = true\n[skills]\ndirectory = %q\n",
		spendingCap, frontier, workhorse, fast, skills))
	local := os.Getenv("PERCH_LIVE_LOCAL") == "1"
	var colibri perch.Colibri
	if local {
		write(t, config, read(t, config)+liveLocalConfig)
		colibri = &perch.ColiCLI{}
	}
	var setup strings.Builder
	if err := perch.Execute(context.Background(), []string{"init"}, perch.Options{
		Directory: project, ConfigFile: config, Machine: &perch.OfficialInstaller{}, Colibri: colibri,
		Terminal: perch.NewConsole(strings.NewReader("\n\n\nyes\n"), &setup, ""), Clock: perch.WallClock{},
	}); err != nil {
		t.Fatalf("live perch init failed: %v\n%s", err, setup.String())
	}
	t.Log(setup.String())
	for _, want := range []string{"Claude Code: ", "Cloud credentials: ", "Cursor API key", "accepted", "Project: set up and committed on"} {
		if !strings.Contains(setup.String(), want) {
			t.Fatalf("live perch init output lacks %q:\n%s", want, setup.String())
		}
	}
	if got := git(t, project, "log", "-1", "--format=%s"); got != "Perch: Project setup" {
		t.Fatalf("perch init made no Project setup commit, HEAD is %q", got)
	}
	git(t, project, "push", "-q", "-u", "origin", "HEAD")
	base := git(t, project, "rev-parse", "HEAD")
	answer := "Use the direct client IP, with no trust in forwarded headers. Use an in-memory fixed window of 60 requests per minute per client for the existing Visit route GET /{code} only. Keep POST /links, GET /links/{code} and /health unrestricted. Return a JSON 429 error with Retry-After on excess requests; a rejected request must not count as a Visit. Start each client's window at its first request. Expire idle entries and cap tracked clients at 10000; evict expired entries first, otherwise reject a new client with 429 rather than losing a live counter. No distributed storage, authentication or new dependencies. This is design only, not implementation. Record Rate limit in GLOSSARY.md and an ADR explaining per-client versus global limiting and the fixed-window tradeoff. These answers settle the scope; summarize our shared understanding after writing those design records."
	editor := filepath.Join(t.TempDir(), "editor")
	write(t, editor, "#!/bin/sh\nprintf '%s' '"+strings.ReplaceAll(answer, "'", "'\\''")+"' > \"$1\"\n")
	if err := os.Chmod(editor, 0700); err != nil {
		t.Fatal(err)
	}
	var grillOut strings.Builder
	runner := &liveRecorder{t: t, runner: perch.Runner(), capture: capture, tree: base + "^{tree}", base: base, tolerateNonJSON: true}
	const revision = "Make the HTTP test seams explicitly cover independent client limits, Retry-After, and rejected requests not incrementing Visits. Retain the agreed scope."
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Minute)
	defer cancel()
	first, interrupt := context.WithCancel(ctx)
	runner.interrupt = interrupt
	err := perch.Execute(first, []string{"feature", "add per-client rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner,
		// Extra /approve lines cover grill/spec/plan turns that ask more than the
		// Bedrock fixture path (Cursor often inserts an extra confirmation).
		Terminal: perch.NewConsole(strings.NewReader("/edit\n/approve\n"+revision+"\n/approve\n/approve\n/approve\n/approve\n/approve\n"), &grillOut, editor), Clock: perch.WallClock{},
		Forge: forge, Colibri: colibri,
	})
	if err == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
		t.Fatalf("live Run was not interrupted at implement: %v\n%s", err, grillOut.String())
	}
	resume := &liveResumeTerminal{deliver: deliver}
	err = perch.Execute(ctx, []string{"resume"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner,
		Terminal: resume, Clock: perch.WallClock{},
		Forge: forge, Colibri: colibri,
	})
	output := grillOut.String() + resume.output.String()
	t.Log(output)
	if n := resume.markDoneTickets(); n > 1 {
		t.Fatalf("Cursor live had mark-done on %d Tickets (unchanged worktree); want at most one", n)
	}
	if deliver {
		if err != nil {
			t.Fatalf("live Run did not deliver: %v", err)
		}
		if !regexp.MustCompile(`https://github\.com/LouisParkin/perch-demo-api/pull/\d+`).MatchString(output) {
			t.Fatal("live Run reported no draft PR")
		}
	} else {
		if err == nil || !strings.Contains(err.Error(), "deliver stopped without approval") {
			t.Fatalf("live Run did not stop at deliver: %v\n%s", err, output)
		}
		if git(t, project, "ls-remote", "origin", "refs/heads/perch/*") != "" {
			t.Fatal("live Run delivered without approval")
		}
	}
	if local {
		if !regexp.MustCompile(`\w+: local \S+, [1-9]\d* calls?`).MatchString(output) {
			t.Fatal("live Run on the Local endpoint shows no Local/Cloud split")
		}
		if deliver && regexp.MustCompile(`Avoided spend: \$0\.0000`).MatchString(output) {
			t.Fatal("live Run on the Local endpoint reports no avoided spend")
		}
	}
	for _, want := range []string{"Resuming Run perch/add-per-client-rate-limiting", "Run report:", "Cloud cost: $", "Avoided spend: $"} {
		if !strings.Contains(output, want) && (deliver || want == "Resuming Run perch/add-per-client-rate-limiting") {
			t.Fatalf("live Run output lacks %q", want)
		}
	}
	if got := git(t, project, "rev-parse", "HEAD"); got != base {
		t.Fatal("live Run changed the developer checkout")
	}
	if got := git(t, project, "status", "--porcelain"); got != "" {
		t.Fatal("live Run changed files in the developer checkout")
	}
	worktree := filepath.Join(project, ".perch/worktrees/add-per-client-rate-limiting")
	changed := git(t, worktree, "diff", "--name-only", base, "HEAD")
	if !strings.Contains(changed, "GLOSSARY.md") || !strings.Contains(changed, "docs/adr/") {
		t.Fatalf("live grill did not record both design artifacts: %s", changed)
	}
	stages := []string{"grill", "spec", "plan", "review", "fix"}
	tickets, err := filepath.Glob(filepath.Join(worktree, ".scratch/add-per-client-rate-limiting/issues/[0-9][0-9]-*.md"))
	if err != nil || len(tickets) == 0 {
		t.Fatalf("live plan wrote no Tickets: %v", err)
	}
	for _, ticket := range tickets {
		stages = append(stages, "implement/"+filepath.Base(ticket)[:2])
	}
	if deliver {
		stages = append(stages, "deliver")
	}
	for _, stage := range stages {
		if !strings.Contains(git(t, worktree, "log", "--format=%B"), "Perch-Checkpoint: "+stage) {
			t.Fatalf("live %s was not checkpointed", stage)
		}
	}
	spec := git(t, worktree, "show", "HEAD:.scratch/add-per-client-rate-limiting/spec.md")
	if !strings.Contains(spec, "Retry-After") || !strings.Contains(output, spec) {
		t.Fatal("live revised Spec was not shown and committed")
	}
	metadata, err := json.MarshalIndent(map[string]any{
		"description": "add per-client rate limiting (cursor)", "answers": []string{answer, "/approve", revision, "/approve", "/approve", "(interrupted, resumed)", strings.Join(resume.answers, ", ")},
		"source_repo": "LouisParkin/perch-demo-api", "source_commit": sourceCommit,
		"auth": "cursor-api-key", "model": frontier, "workhorse": workhorse, "fast": fast,
		"turns": runner.calls, "output": output,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(capture, "recording.json"), string(metadata))
}

func envOr(t *testing.T, key, fallback string) string {
	t.Helper()
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// liveResumeTerminal answers implement "changed nothing" pauses with mark done,
// then /quit (or /approve) at deliver. Cursor Runs hit the pause more often than
// the Bedrock fixture path.
type liveResumeTerminal struct {
	deliver bool
	last    string
	output  strings.Builder
	answers []string
	// markDoneByTicket records which Ticket numbers answered mark done.
	markDoneByTicket map[string]bool
}

func (t *liveResumeTerminal) Show(text string) error {
	t.last = text
	t.output.WriteString(text)
	return nil
}

func (t *liveResumeTerminal) Answer(context.Context) (string, error) {
	var answer string
	switch {
	case strings.Contains(t.last, "changed nothing"):
		answer = "mark done"
		if t.markDoneByTicket == nil {
			t.markDoneByTicket = map[string]bool{}
		}
		if i := strings.Index(t.last, "Ticket "); i >= 0 {
			rest := t.last[i+len("Ticket "):]
			id := strings.Fields(rest)
			if len(id) > 0 {
				t.markDoneByTicket[strings.TrimSuffix(id[0], ":")] = true
			}
		}
	case t.deliver:
		answer = "/approve"
	default:
		answer = "/quit"
	}
	t.answers = append(t.answers, answer)
	return answer, nil
}

func (t *liveResumeTerminal) markDoneTickets() int {
	return len(t.markDoneByTicket)
}
