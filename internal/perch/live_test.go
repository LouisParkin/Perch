package perch_test

import (
	"bytes"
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

// liveLocalConfig is the managed Local section for paid live checks. Eight
// minutes lets a light-Tier laptop whose prefill is tens of tok/s still fit
// the demo Ticket ratings, including a long approved Spec; the product
// default remains 60s.
const liveLocalConfig = "[local]\ntime_budget = \"8m\"\n"

// This paid acceptance check runs every Stage, is interrupted before implement
// and resumed. With PERCH_LIVE_DELIVER=1 it pushes a throwaway base branch and
// the Run to LouisParkin/perch-demo-api and opens a real draft PR; otherwise it
// delivers to a local bare remote and stops at the deliver approval.
func TestLiveFeatureEndToEnd(t *testing.T) {
	if os.Getenv("PERCH_LIVE") != "1" {
		t.Skip("set PERCH_LIVE=1 to make paid Bedrock calls")
	}
	skills, model, capture := os.Getenv("PERCH_LIVE_SKILLS"), os.Getenv("PERCH_LIVE_MODEL"), os.Getenv("PERCH_LIVE_CAPTURE")
	if skills == "" || model == "" || !filepath.IsAbs(capture) {
		t.Fatal("set PERCH_LIVE_SKILLS, PERCH_LIVE_MODEL and an absolute PERCH_LIVE_CAPTURE directory")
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
	// Pinned to the demo's last commit before its own Perch setup commit, so perch
	// init still makes the setup commit and later demo merges can't change the check.
	git(t, project, "reset", "-q", "--hard", "01eba20143ab01aaf6217ce6632c73cc462b9abe")
	sourceCommit := git(t, project, "rev-parse", "HEAD")
	// Keep the Run's own redacted transcripts and state, so a failed live Run
	// can be diagnosed after the temporary Project is gone.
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
		// A throwaway base branch keeps the demo repository's main untouched.
		git(t, project, "remote", "set-url", "origin", "git@github.com:LouisParkin/perch-demo-api.git")
		git(t, project, "checkout", "-q", "-b", fmt.Sprintf("perch-live-%d", time.Now().Unix()))
		forge = &perch.GitHubForge{}
	} else {
		remote := filepath.Join(t.TempDir(), "remote.git")
		git(t, project, "init", "-q", "--bare", remote)
		git(t, project, "remote", "set-url", "origin", remote)
	}
	git(t, project, "config", "user.name", "Perch Acceptance")
	git(t, project, "config", "user.email", "perch@example.invalid")

	config := filepath.Join(t.TempDir(), "config.toml")
	profile := os.Getenv("AWS_PROFILE")
	if profile == "" {
		profile = "default"
	}
	workhorse, fast := os.Getenv("PERCH_LIVE_WORKHORSE_MODEL"), os.Getenv("PERCH_LIVE_FAST_MODEL")
	if workhorse == "" || fast == "" {
		t.Fatal("set PERCH_LIVE_WORKHORSE_MODEL and PERCH_LIVE_FAST_MODEL; Bedrock must configure every slot")
	}
	spendingCap := os.Getenv("PERCH_LIVE_CAP")
	if spendingCap == "" {
		spendingCap = "5"
	}
	// Anthropic first-party list prices (USD per million tokens); Bedrock bills separately.
	write(t, config, fmt.Sprintf("[cloud]\nauth = \"bedrock\"\nprofile = %q\n[budget]\ncap = %s\n"+
		"[slots.frontier]\nmodel = %q\ninput_price = 4.0\noutput_price = 20.0\n"+
		"[slots.workhorse]\nmodel = %q\ninput_price = 2.0\noutput_price = 10.0\n"+
		"[slots.fast]\nmodel = %q\ninput_price = 0.1\noutput_price = 0.5\n[skills]\ndirectory = %q\n",
		profile, spendingCap, model, workhorse, fast, skills))
	// PERCH_LIVE_LOCAL=1 routes the light or full Tier's work to the managed
	// colibri that perch init installed and measured on this machine.
	local := os.Getenv("PERCH_LIVE_LOCAL") == "1"
	var colibri perch.Colibri
	if local {
		write(t, config, read(t, config)+liveLocalConfig)
		colibri = &perch.ColiCLI{}
	}
	// perch init sets up the machine and the Project for real: Claude Code,
	// the pinned Skills, Cloud credentials, the Local endpoint when configured,
	// and the Project setup commit. Enter accepts each detected command.
	var setup strings.Builder
	if err := perch.Execute(context.Background(), []string{"init"}, perch.Options{
		Directory: project, ConfigFile: config, Machine: &perch.OfficialInstaller{}, Colibri: colibri,
		Terminal: perch.NewConsole(strings.NewReader("\n\n\nyes\n"), &setup, ""), Clock: perch.WallClock{},
	}); err != nil {
		t.Fatalf("live perch init failed: %v\n%s", err, setup.String())
	}
	t.Log(setup.String())
	for _, want := range []string{"Claude Code: ", "Cloud credentials: ", "authenticated", "Project: set up and committed on"} {
		if !strings.Contains(setup.String(), want) {
			t.Fatalf("live perch init output lacks %q:\n%s", want, setup.String())
		}
	}
	if got := git(t, project, "log", "-1", "--format=%s"); got != "Perch: Project setup" {
		t.Fatalf("perch init made no Project setup commit, HEAD is %q", got)
	}
	// A Run refuses to start unless its base commit is on origin's base branch.
	git(t, project, "push", "-q", "-u", "origin", "HEAD")
	base := git(t, project, "rev-parse", "HEAD")
	answer := "Use the direct client IP, with no trust in forwarded headers. Use an in-memory fixed window of 60 requests per minute per client for the existing Visit route GET /{code} only. Keep POST /links, GET /links/{code} and /health unrestricted. Return a JSON 429 error with Retry-After on excess requests; a rejected request must not count as a Visit. Start each client's window at its first request. Expire idle entries and cap tracked clients at 10000; evict expired entries first, otherwise reject a new client with 429 rather than losing a live counter. No distributed storage, authentication or new dependencies. This is design only, not implementation. Record Rate limit in GLOSSARY.md and an ADR explaining per-client versus global limiting and the fixed-window tradeoff. These answers settle the scope; summarize our shared understanding after writing those design records."
	editor := filepath.Join(t.TempDir(), "editor")
	write(t, editor, "#!/bin/sh\nprintf '%s' '"+strings.ReplaceAll(answer, "'", "'\\''")+"' > \"$1\"\n")
	if err := os.Chmod(editor, 0700); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	runner := &liveRecorder{t: t, runner: &perch.ClaudeRunner{}, capture: capture, tree: base + "^{tree}", base: base}
	const revision = "Make the HTTP test seams explicitly cover independent client limits, Retry-After, and rejected requests not incrementing Visits. Retain the agreed scope."
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Minute)
	defer cancel()
	// The deliberate interruption: the Run is cancelled as its first implement
	// Attempt starts, like a Ctrl-C, and a new perch process resumes it.
	first, interrupt := context.WithCancel(ctx)
	runner.interrupt = interrupt
	err := perch.Execute(first, []string{"feature", "add per-client rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner,
		Terminal: perch.NewConsole(strings.NewReader("/edit\n/approve\n"+revision+"\n/approve\n/approve\n"), &output, editor), Clock: perch.WallClock{},
		Forge: forge, Colibri: colibri,
	})
	// Execute returns redacted errors as plain text, so compare the message.
	if err == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
		t.Fatalf("live Run was not interrupted at implement: %v\n%s", err, output.String())
	}
	approval := "/quit\n"
	if deliver {
		approval = "/approve\n"
	}
	err = perch.Execute(ctx, []string{"resume"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner,
		Terminal: perch.NewConsole(strings.NewReader(approval), &output, editor), Clock: perch.WallClock{},
		Forge: forge, Colibri: colibri,
	})
	t.Log(output.String())
	if deliver {
		if err != nil {
			t.Fatalf("live Run did not deliver: %v", err)
		}
		if !regexp.MustCompile(`https://github\.com/LouisParkin/perch-demo-api/pull/\d+`).MatchString(output.String()) {
			t.Fatal("live Run reported no draft PR")
		}
	} else {
		if err == nil || !strings.Contains(err.Error(), "deliver stopped without approval") {
			t.Fatalf("live Run did not stop at deliver: %v", err)
		}
		if git(t, project, "ls-remote", "origin", "refs/heads/perch/*") != "" {
			t.Fatal("live Run delivered without approval")
		}
	}
	if local {
		// Each Stage report names its route, so the split shows even when the
		// Run stops at deliver before the final report.
		if !regexp.MustCompile(`\w+: local \S+, [1-9]\d* calls?`).MatchString(output.String()) {
			t.Fatal("live Run on the Local endpoint shows no Local/Cloud split")
		}
		if deliver && regexp.MustCompile(`Avoided spend: \$0\.0000`).MatchString(output.String()) {
			t.Fatal("live Run on the Local endpoint reports no avoided spend")
		}
	}
	for _, want := range []string{"Resuming Run perch/add-per-client-rate-limiting", "Run report:", "Cloud cost: $", "Avoided spend: $"} {
		if !strings.Contains(output.String(), want) && (deliver || want == "Resuming Run perch/add-per-client-rate-limiting") {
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
	// One implement Checkpoint per planned Ticket, so a resume that skipped a
	// Ticket fails here.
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
	if !strings.Contains(spec, "Retry-After") || !strings.Contains(output.String(), spec) {
		t.Fatal("live revised Spec was not shown and committed")
	}
	metadata, err := json.MarshalIndent(map[string]any{
		"description": "add per-client rate limiting", "answers": []string{answer, "/approve", revision, "/approve", "/approve", "(interrupted, resumed)", strings.TrimSpace(approval)},
		"source_repo": "LouisParkin/perch-demo-api", "source_commit": sourceCommit,
		"model": model, "turns": runner.calls, "output": output.String(),
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	// Any quoted model ARN, in the model or an error in the output, carries
	// the AWS account ID.
	write(t, filepath.Join(capture, "recording.json"), regexp.MustCompile(`:[0-9]{12}:`).ReplaceAllString(string(metadata), ":000000000000:"))
}

type liveRecorder struct {
	t      *testing.T
	runner perch.StageRunner
	// interrupt, when set, cancels the Run as the first implement Attempt starts.
	interrupt func()
	capture   string
	tree      string
	base      string
	calls     int
	// tolerateNonJSON skips transcript lines that are not Claude Code NDJSON
	// (Cursor Connect frames). Leave false for the Bedrock live check.
	tolerateNonJSON bool
}

func (r *liveRecorder) Start(ctx context.Context, request perch.StageRequest) (perch.Turn, error) {
	if request.Stage == "implement" && r.interrupt != nil {
		r.interrupt()
		r.interrupt = nil
		return perch.Turn{}, context.Canceled
	}
	turn, err := r.runner.Start(ctx, request)
	r.record(request, turn)
	return turn, err
}

func (r *liveRecorder) Continue(ctx context.Context, request perch.StageRequest, session, answer string) (perch.Turn, error) {
	turn, err := r.runner.Continue(ctx, request, session, answer)
	r.record(request, turn)
	return turn, err
}

func (r *liveRecorder) record(request perch.StageRequest, turn perch.Turn) {
	r.calls++
	var events bytes.Buffer
	for _, line := range bytes.Split(turn.Transcript, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal(line, &event); err != nil {
			if r.tolerateNonJSON {
				// Cursor Connect frames are not Claude Code NDJSON; keep patches only.
				continue
			}
			r.t.Fatal(err)
		}
		// Keep the actual init/result contract, not upstream Skill text or tool bodies.
		if event["type"] != "result" && !(event["type"] == "system" && event["subtype"] == "init") {
			continue
		}
		for _, key := range []string{"messaging_socket_path", "memory_paths", "original_cwd"} {
			delete(event, key)
		}
		data, err := json.Marshal(event)
		if err != nil {
			r.t.Fatal(err)
		}
		text := strings.NewReplacer(request.Directory, "/fixture/project",
			request.ConfigDirectory, "/fixture/claude", request.SkillsDirectory, "/fixture/skills").Replace(string(data))
		text = regexp.MustCompile(`:[0-9]{12}:`).ReplaceAllString(text, ":000000000000:")
		events.WriteString(text)
		events.WriteByte('\n')
	}
	write(r.t, filepath.Join(r.capture, fmt.Sprintf("turn-%d.jsonl", r.calls)), events.String())
	git(r.t, request.Directory, "add", "--all")
	tree := git(r.t, request.Directory, "write-tree")
	patch := git(r.t, request.Directory, "diff", "--binary", r.tree, tree)
	write(r.t, filepath.Join(r.capture, fmt.Sprintf("turn-%d.patch", r.calls)), patch+"\n")
	write(r.t, filepath.Join(r.capture, fmt.Sprintf("turn-%d.stage", r.calls)), request.Stage+"\n")
	for _, path := range strings.Split(git(r.t, request.Directory, "diff", "--name-only", r.base, tree), "\n") {
		if path == "" || git(r.t, request.Directory, "ls-tree", "--name-only", r.base, "--", path) == "" {
			continue
		}
		cmd := exec.Command("git", "show", r.base+":"+path)
		cmd.Dir = request.Directory
		content, err := cmd.Output()
		if err != nil {
			r.t.Fatal(err)
		}
		write(r.t, filepath.Join(r.capture, "base", path), string(content))
	}
	r.tree = tree
}
