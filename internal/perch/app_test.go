package perch_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

func TestFeatureGrillCheckpointsConfirmedDesignWithoutChangingCheckout(t *testing.T) {
	project, config := newProject(t, "true")
	write(t, filepath.Join(project, "personal.txt"), "uncommitted work\n")
	before := git(t, project, "rev-parse", "HEAD")
	runner := &replayRunner{t: t}
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: &specFixtureRunner{t: t, grill: runner}, Terminal: terminal,
		Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := git(t, project, "rev-parse", "HEAD"); got != before {
		t.Fatal("changed the developer's HEAD")
	}
	if got := read(t, filepath.Join(project, "personal.txt")); got != "uncommitted work\n" {
		t.Fatalf("changed personal work: %q", got)
	}
	if _, err := os.Stat(filepath.Join(project, "GLOSSARY.md")); !os.IsNotExist(err) {
		t.Fatal("design leaked into developer checkout")
	}
	worktree := filepath.Join(project, ".perch/worktrees/add-rate-limiting")
	if got := read(t, filepath.Join(worktree, "GLOSSARY.md")); !strings.Contains(got, "Rate limit") {
		t.Fatalf("missing design changes: %q", got)
	}
	history := git(t, project, "log", "--format=%B", "perch/add-rate-limiting")
	for _, trailer := range []string{"Perch-Checkpoint: start", "Perch-Checkpoint: grill"} {
		if !strings.Contains(history, trailer) {
			t.Fatalf("missing %s in %s", trailer, history)
		}
	}
	if got := git(t, worktree, "status", "--porcelain"); got != "" {
		t.Fatalf("worktree is not committed: %s", got)
	}
	if len(runner.requests) != 2 || runner.requests[0].Cloud.Model != "claude-opus-5-5" || runner.requests[0].Cloud.Auth != "api-key" ||
		runner.requests[0].Slot != "frontier" || runner.session != "fixture-session" {
		t.Fatalf("unexpected routing or continuation: %+v", runner)
	}
	if !strings.Contains(terminal.output.String(), "grill: frontier, 2 calls, 30 input tokens, 7 output tokens") {
		t.Fatalf("missing token report: %s", terminal.output.String())
	}
	if !strings.Contains(terminal.output.String(), "uncommitted") {
		t.Fatal("missing dirty-checkout warning")
	}
	transcript := read(t, filepath.Join(project, ".perch/runs/add-rate-limiting/grill-001.jsonl"))
	if !strings.Contains(transcript, `"session_id":"fixture-session"`) {
		t.Fatal("transcript was not saved")
	}
	var state struct {
		Dialogue []struct{ Question, Answer string }
	}
	if err := json.Unmarshal([]byte(read(t, filepath.Join(project, ".perch/runs/add-rate-limiting/state.json"))), &state); err != nil {
		t.Fatal(err)
	}
	if len(state.Dialogue) != 5 || state.Dialogue[0].Question != "Should the rate limit be global or per client?" ||
		state.Dialogue[0].Answer != "Use a per-client limit." || state.Dialogue[1].Answer != "/approve" {
		t.Fatalf("incomplete Q&A log: %+v", state)
	}
	if !strings.Contains(history, `Perch-Description: "Add rate limiting"`) {
		t.Fatal("Run identity is not recoverable from git")
	}
}

func TestFeatureRedactsTranscriptsAnswersAndRunnerErrors(t *testing.T) {
	project, config := newProject(t, "true")
	secret := "sk-ant-test-private-value"
	runner := &failingRunner{secret: secret}
	terminal := &scriptedTerminal{answers: []string{`{"api_key":"answer-private-value"} Authorization: Bearer answer-bearer-value`}}
	err := perch.Execute(context.Background(), []string{"feature", "redaction"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err == nil || !strings.Contains(err.Error(), "runner failed") {
		t.Fatalf("expected runner failure: %v", err)
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(terminal.output.String(), secret) {
		t.Fatal("credential leaked to terminal")
	}
	dir := filepath.Join(project, ".perch/runs/redaction")
	for _, name := range []string{"grill-001.jsonl", "grill-002.jsonl", "state.json"} {
		data := read(t, filepath.Join(dir, name))
		for _, value := range []string{secret, "other-private-value", "AKIAIOSFODNN7EXAMPLE",
			"nested-private-value", "bearer-private-value", "answer-private-value", "answer-bearer-value"} {
			if strings.Contains(data, value) {
				t.Fatalf("%s leaked a credential", name)
			}
		}
		if name != "grill-002.jsonl" && !json.Valid([]byte(data)) {
			t.Fatalf("%s is no longer valid JSON", name)
		}
	}
	if strings.Contains(git(t, project, "log", "--format=%B", "perch/redaction"), "Perch-Checkpoint: grill") {
		t.Fatal("failed turn got a grill Checkpoint")
	}
}

type failingRunner struct{ secret, extra string }

func (r *failingRunner) Start(context.Context, perch.StageRequest) (perch.Turn, error) {
	transcript, _ := json.Marshal(map[string]string{
		"text": r.secret, "api_key": "other-private-value", "aws": "AKIAIOSFODNN7EXAMPLE",
		"embedded": `{"api_key":"nested-private-value"}`, "header": "Authorization: Bearer bearer-private-value",
		"extra": r.extra,
	})
	return perch.Turn{Text: "Question " + r.secret, Done: true, SessionID: "redaction",
		Transcript: transcript}, nil
}

func (r *failingRunner) Continue(context.Context, perch.StageRequest, string, string) (perch.Turn, error) {
	return perch.Turn{Transcript: []byte(r.secret)}, fmt.Errorf("runner failed: %s", r.secret)
}

func TestFeatureRedactsCredentialAssignmentsAndHeaders(t *testing.T) {
	for _, tt := range []struct {
		name, text string
		secrets    []string
		redacted   string
	}{
		{"AWS assignments", "aws_secret_access_key=profile-private-value AWS_SESSION_TOKEN=profile-session-value",
			[]string{"profile-private-value", "profile-session-value"}, ""},
		{"quoted password", `password="correct horse battery staple" token='a long \'quoted\' token'`,
			[]string{"correct", "horse", "battery", "staple", "long", "quoted"}, ""},
		{"JSON headers", `{"headers":{"x-api-key":"service-private-value","X-Amz-Security-Token":"header-session-value"}}`,
			[]string{"service-private-value", "header-session-value"}, ""},
		{"escaped JSON in source", `payload := "{\"password\":\"escaped-private-value\",\"token\":\"long \\\"quoted\\\" value\"}"`,
			[]string{"escaped-private-value", "long", "quoted", "value"}, `payload := "{\"password\":\"[REDACTED]\",\"token\":\"[REDACTED]\"}"`},
		{"escaped assignments", `password=\"escaped-private-value\" token=\'long \\\'quoted\\\' value\' secret=\"C:\\\\private\\\\\"`,
			[]string{"escaped-private-value", "long", "quoted", "value", "private"}, `password=\"[REDACTED]\" token=\'[REDACTED]\' secret=\"[REDACTED]\"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project, config := newProject(t, "true")
			err := perch.Execute(context.Background(), []string{"feature", "credential redaction"}, perch.Options{
				Directory: project, ConfigFile: config, Runner: &failingRunner{secret: "synthetic-failure", extra: tt.text},
				Terminal: &scriptedTerminal{answers: []string{tt.text}}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
			})
			if err == nil {
				t.Fatal("expected synthetic failure after the answer")
			}
			for _, file := range []string{"state.json", "grill-001.jsonl"} {
				text := read(t, filepath.Join(project, ".perch/runs/credential-redaction", file))
				for _, secret := range tt.secrets {
					if strings.Contains(text, secret) {
						t.Fatalf("%s retained a credential fragment", file)
					}
				}
				if !json.Valid([]byte(text)) {
					t.Fatalf("%s is not valid JSON", file)
				}
				if tt.redacted != "" {
					var saved struct {
						Extra    string
						Dialogue []struct{ Answer string }
					}
					if err := json.Unmarshal([]byte(text), &saved); err != nil {
						t.Fatal(err)
					}
					got := saved.Extra
					if file == "state.json" {
						got = saved.Dialogue[0].Answer
					}
					if got != tt.redacted {
						t.Fatalf("%s did not preserve the escaped delimiters", file)
					}
				}
			}
		})
	}
}

func TestFeatureRedactsDescriptionBeforeNamingRun(t *testing.T) {
	for _, tt := range []struct{ name, secret string }{
		{"token prefix", "sk-ant-private-example"},
		{"configured credential", "configured-private-value"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			secret := tt.secret
			project, config := newProject(t, "true")
			t.Setenv("PERCH_TEST_API_KEY", "configured-private-value")
			terminal := &scriptedTerminal{answers: []string{"/approve", "/approve", "/approve", "/approve"}}
			err := perch.Execute(context.Background(), []string{"feature", "rotate " + secret}, perch.Options{
				Directory: project, ConfigFile: config, Runner: &specFixtureRunner{t: t, grill: &replayRunner{t: t}},
				Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := git(t, project, "branch", "--format=%(refname:short)", "--list", "perch/*"); got != "perch/rotate-redacted" {
				t.Fatal("Run branch was not derived from the redacted description")
			}
			if strings.Contains(terminal.output.String(), secret) {
				t.Fatal("Run identifier exposed a credential in terminal output")
			}
			if err := filepath.WalkDir(filepath.Join(project, ".perch"), func(path string, _ fs.DirEntry, err error) error {
				if strings.Contains(path, secret) {
					t.Error("Run identifier exposed a credential in a filesystem path")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			history := git(t, project, "log", "--format=%B", "perch/rotate-redacted")
			if !strings.Contains(history, `Perch-Description: "rotate [REDACTED]"`) || strings.Contains(history, secret) {
				t.Fatal("Run identity was not redacted consistently")
			}
		})
	}
}

func TestPreflightRunsCommittedTestsWithoutUncommittedFiles(t *testing.T) {
	project, config := newProject(t, "test -f passes")
	write(t, filepath.Join(project, "passes"), "only in developer checkout")
	terminal := &scriptedTerminal{}
	runner := &replayRunner{t: t}
	err := perch.Execute(context.Background(), []string{"feature", "must not start"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err == nil || !strings.Contains(err.Error(), "tests failed on base commit") {
		t.Fatalf("expected base-commit preflight failure: %v", err)
	}
	if len(runner.requests) != 0 {
		t.Fatal("model called despite failed preflight")
	}
	if got := git(t, project, "branch", "--list", "perch/*"); got != "" {
		t.Fatalf("Run branch created before preflight passed: %s", got)
	}
	if _, err := os.Stat(filepath.Join(project, ".perch/runs")); !os.IsNotExist(err) {
		t.Fatal("Run was started despite failing tests")
	}
}

func TestFeatureAcceptsEditorAnswersThroughTerminal(t *testing.T) {
	project, config := newProject(t, "true")
	editor := filepath.Join(t.TempDir(), "editor")
	write(t, editor, "#!/bin/sh\nprintf 'Use a per-client limit.' > \"$1\"\n")
	if err := os.Chmod(editor, 0700); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	terminal := perch.NewConsole(strings.NewReader("/edit\n/approve\n/approve\n/approve\n/approve\n"), &output, editor)
	err := perch.Execute(context.Background(), []string{"feature", "editor answers"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: &specFixtureRunner{t: t, grill: &replayRunner{t: t}},
		Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(git(t, project, "log", "--format=%B", "perch/editor-answers"), "Perch-Checkpoint: grill") {
		t.Fatal("editor answer did not reach confirmed grill")
	}
}

func TestFeatureRefusesUnsafeRunStorage(t *testing.T) {
	for _, kind := range []string{"not ignored", "uncommitted ignore removal", "probe-only rule", "uncommitted probe-only rule", "uncommitted ignore addition", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			project, config := newProject(t, "true")
			switch kind {
			case "not ignored", "uncommitted ignore addition":
				write(t, filepath.Join(project, ".gitignore"), "")
				git(t, project, "add", ".gitignore")
				git(t, project, "commit", "-qm", "Remove ignore")
				git(t, project, "push", "-q", "origin", "HEAD")
				if kind == "uncommitted ignore addition" {
					write(t, filepath.Join(project, ".gitignore"), ".perch/\n")
				}
			case "uncommitted ignore removal":
				write(t, filepath.Join(project, ".gitignore"), "")
			case "probe-only rule", "uncommitted probe-only rule":
				write(t, filepath.Join(project, ".gitignore"), ".perch/runs/probe\n")
				if kind == "probe-only rule" {
					git(t, project, "add", ".gitignore")
					git(t, project, "commit", "-qm", "Ignore only the probe")
					git(t, project, "push", "-q", "origin", "HEAD")
				}
			case "symlink":
				if err := os.Symlink(t.TempDir(), filepath.Join(project, ".perch")); err != nil {
					t.Fatal(err)
				}
			}
			before := git(t, project, "status", "--porcelain")
			runner := &replayRunner{t: t}
			err := perch.Execute(context.Background(), []string{"feature", "unsafe storage"}, perch.Options{
				Directory: project, ConfigFile: config, Runner: runner,
				Terminal: &scriptedTerminal{answers: []string{"/approve"}}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
			})
			if err == nil || len(runner.requests) != 0 {
				t.Fatalf("unsafe storage should stop before calling the model: %v", err)
			}
			if got := git(t, project, "status", "--porcelain"); got != before {
				t.Fatal("unsafe storage check changed the developer's checkout")
			}
			if _, err := os.Stat(filepath.Join(project, ".perch/runs")); !os.IsNotExist(err) {
				t.Fatal("unsafe storage check created Run files")
			}
			if got := git(t, project, "branch", "--list", "perch/*"); got != "" {
				t.Fatal("unsafe storage check created a Run branch")
			}
		})
	}
}

func TestFeatureRemovesPrivateClaudeSessionFilesOnFailure(t *testing.T) {
	project, config := newProject(t, "true")
	runner := &privateSessionRunner{t: t}
	err := perch.Execute(context.Background(), []string{"feature", "private session"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner,
		Terminal: &scriptedTerminal{}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err == nil {
		t.Fatal("expected interrupted runner error")
	}
	if _, err := os.Stat(filepath.Join(project, ".perch/runs/private-session/claude")); !os.IsNotExist(err) {
		t.Fatal("raw Claude session files were retained")
	}
}

func TestFeatureRejectsAmbiguousMachineConfiguration(t *testing.T) {
	for _, tt := range []struct{ name, replace, with, want string }{
		{"unknown credential field", "auth = \"api-key\"", "auth = \"api-key\"\napi_key = \"not-a-reference\"", "machine config"},
		{"model alias", "claude-opus-5-5", "opus", "exact model"},
		{"best alias", "claude-opus-5-5", "best", "exact model"},
		{"fable alias", "claude-opus-5-5", "fable", "exact model"},
		{"planning alias", "claude-opus-5-5", "opusplan", "exact model"},
		{"context alias", "claude-opus-5-5", "sonnet[1m]", "exact model"},
		{"invalid credential reference", "PERCH_TEST_API_KEY", "not-an-env-name", "environment variable name"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project, config := newProject(t, "true")
			write(t, config, strings.ReplaceAll(read(t, config), tt.replace, tt.with))
			err := perch.Execute(context.Background(), []string{"feature", "config"}, perch.Options{
				Directory: project, ConfigFile: config, Runner: &replayRunner{t: t},
				Terminal: &scriptedTerminal{answers: []string{"/approve"}}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want %q, got %v", tt.want, err)
			}
		})
	}
}

func TestFeatureKeepsTestCommandsInProjectConfig(t *testing.T) {
	project, config := newProject(t, "true")
	write(t, config, read(t, config)+"\n[commands]\ntest = \"true\"\n")
	err := perch.Execute(context.Background(), []string{"feature", "project commands"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: &replayRunner{t: t},
		Terminal: &scriptedTerminal{answers: []string{"/approve"}}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err == nil || !strings.Contains(err.Error(), "machine config") {
		t.Fatalf("machine-level test command should be rejected: %v", err)
	}
}

// bedrockPrices prices a Bedrock slot, which has no built-in price.
const bedrockPrices = "input_price = 1.0\noutput_price = 1.0\n"

func TestFeatureBedrockAcceptsProfileOrRegion(t *testing.T) {
	for _, tt := range []struct{ name, config, profile, region string }{
		{"profile", `profile = "named-profile"`, "named-profile", ""},
		{"region", `region = "eu-west-1"`, "default", "eu-west-1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project, config := newProject(t, "true")
			write(t, config, "[cloud]\nauth = \"bedrock\"\n"+tt.config+
				"\n[slots.frontier]\nmodel = \"eu.anthropic.claude-opus-5-5\"\n"+bedrockPrices+
				"[slots.workhorse]\nmodel = \"eu.anthropic.claude-sonnet-5-5\"\n"+bedrockPrices+
				"[slots.fast]\nmodel = \"eu.anthropic.claude-haiku-5-5\"\n"+bedrockPrices+"[skills]\ndirectory = \"/fixture/skills\"\n")
			runner := &replayRunner{t: t}
			err := perch.Execute(context.Background(), []string{"feature", "bedrock credentials"}, perch.Options{
				Directory: project, ConfigFile: config, Runner: &specFixtureRunner{t: t, grill: runner},
				Terminal: &scriptedTerminal{answers: []string{"/approve", "/approve", "/approve", "/approve"}}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
			})
			if err != nil {
				t.Fatal(err)
			}
			if runner.requests[0].Cloud.Profile != tt.profile || runner.requests[0].Cloud.Region != tt.region ||
				runner.requests[0].Cloud.Auth != "bedrock" {
				t.Fatalf("incorrect credential source: %+v", runner.requests[0].Cloud)
			}
		})
	}
}

func TestFeatureCancellationStopsPreflightChildren(t *testing.T) {
	childFile := filepath.Join(t.TempDir(), "child.pid")
	project, config := newProject(t, fmt.Sprintf("sleep 30 & echo $! > %q; wait", childFile))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- perch.Execute(ctx, []string{"feature", "cancel preflight"}, perch.Options{
			Directory: project, ConfigFile: config, Runner: &replayRunner{t: t},
			Terminal: &scriptedTerminal{}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
		})
	}()
	deadline := time.Now().Add(5 * time.Second)
	var pid int
	for pid == 0 && time.Now().Before(deadline) {
		if data, err := os.ReadFile(childFile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("preflight child did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled preflight succeeded")
		}
	case <-time.After(time.Second):
		t.Error("preflight descendants kept the cancelled command running")
		process, _ := os.FindProcess(pid)
		_ = process.Kill()
		<-done
	}
	if len(strings.Split(git(t, project, "worktree", "list", "--porcelain"), "worktree ")) != 2 {
		t.Fatal("cancelled preflight left a temporary worktree")
	}
}

func TestFeatureCancellationStopsGitHooks(t *testing.T) {
	for _, hook := range []string{"post-checkout", "pre-commit"} {
		t.Run(hook, func(t *testing.T) {
			project, config := newProject(t, "true")
			childFile := filepath.Join(t.TempDir(), "hook-child.pid")
			hookFile := filepath.Join(project, ".git/hooks", hook)
			write(t, hookFile, fmt.Sprintf("#!/bin/sh\nsleep 30 &\necho $! > %q\nwait\n", childFile))
			if err := os.Chmod(hookFile, 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- perch.Execute(ctx, []string{"feature", "cancel hook"}, perch.Options{
					Directory: project, ConfigFile: config, Runner: &replayRunner{t: t},
					Terminal: &scriptedTerminal{}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
				})
			}()
			deadline := time.Now().Add(5 * time.Second)
			var pid int
			for pid == 0 && time.Now().Before(deadline) {
				if data, err := os.ReadFile(childFile); err == nil {
					pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
				}
				time.Sleep(10 * time.Millisecond)
			}
			if pid == 0 {
				t.Fatal("Git hook child did not start")
			}
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("cancelled Git hook succeeded")
				}
			case <-time.After(time.Second):
				t.Error("Git hook descendants kept the cancelled command running")
				process, _ := os.FindProcess(pid)
				_ = process.Kill()
				<-done
			}
			for _, line := range strings.Split(git(t, project, "worktree", "list", "--porcelain"), "\n") {
				worktree := strings.TrimPrefix(line, "worktree ")
				if strings.HasPrefix(line, "worktree ") && worktree != project && !strings.HasPrefix(worktree, project+string(os.PathSeparator)) {
					t.Fatal("cancelled Git hook left a temporary preflight worktree")
				}
			}
		})
	}
}

type privateSessionRunner struct {
	replayRunner
	t *testing.T
}

func (r *privateSessionRunner) Start(_ context.Context, req perch.StageRequest) (perch.Turn, error) {
	write(r.t, filepath.Join(req.ConfigDirectory, "projects/raw.jsonl"), `{"api_key":"private-session-key"}`)
	return perch.Turn{}, fmt.Errorf("interrupted runner")
}

type replayRunner struct {
	t        *testing.T
	requests []perch.StageRequest
	session  string
}

func (r *replayRunner) Start(_ context.Context, req perch.StageRequest) (perch.Turn, error) {
	if turn, ok := fixturePlanTurn(r.t, req); ok {
		return turn, nil
	}
	return r.replay(req, 1)
}

func (r *replayRunner) Continue(_ context.Context, req perch.StageRequest, session, answer string) (perch.Turn, error) {
	r.session = session
	if answer != "Use a per-client limit." {
		r.t.Fatalf("lost terminal answer: %q", answer)
	}
	return r.replay(req, 2)
}

func (r *replayRunner) replay(req perch.StageRequest, n int) (perch.Turn, error) {
	r.requests = append(r.requests, req)
	path := fmt.Sprintf("../../testdata/fixtures/grill/turn-%d.jsonl", n)
	data, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatal(err)
	}
	var result struct {
		Result    string      `json:"result"`
		SessionID string      `json:"session_id"`
		Usage     perch.Usage `json:"usage"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		r.t.Fatal(err)
	}
	if n == 2 {
		patch, err := filepath.Abs("../../testdata/fixtures/grill/design.patch")
		if err != nil {
			r.t.Fatal(err)
		}
		git(r.t, req.Directory, "apply", patch)
	}
	return perch.Turn{
		Text: result.Result, SessionID: result.SessionID, Done: true,
		Usage: result.Usage, Transcript: data,
	}, nil
}

type scriptedTerminal struct {
	answers      []string
	output       strings.Builder
	beforeAnswer func()
}

func (s *scriptedTerminal) Show(text string) error {
	s.output.WriteString(text)
	return nil
}

func (s *scriptedTerminal) Answer(context.Context) (string, error) {
	if s.beforeAnswer != nil {
		s.beforeAnswer()
	}
	if len(s.answers) == 0 {
		return "", fmt.Errorf("no scripted answers left")
	}
	answer := s.answers[0]
	s.answers = s.answers[1:]
	return answer, nil
}

type fixedClock struct{}

func (fixedClock) Now() time.Time { return time.Unix(100, 0) }

func newProject(t *testing.T, testCommand string) (string, string) {
	t.Helper()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	git(t, project, "init", "-q")
	git(t, project, "config", "user.name", "Perch Test")
	git(t, project, "config", "user.email", "perch@example.invalid")
	// Keep test repositories independent of the developer's global Git config.
	git(t, project, "config", "core.autocrlf", "false")
	git(t, project, "config", "commit.gpgsign", "false")
	write(t, filepath.Join(project, ".gitignore"), ".perch/\n")
	write(t, filepath.Join(project, ".perch.toml"), fmt.Sprintf("[commands]\ntest = %q\n", testCommand))
	write(t, filepath.Join(project, "README.md"), "A sample Project.\n")
	git(t, project, "add", ".")
	git(t, project, "commit", "-qm", "Initial Project")
	// deliver pushes to origin; a bare repository stands in for the Forge's.
	remote := filepath.Join(root, "remote.git")
	git(t, root, "init", "-q", "--bare", remote)
	git(t, project, "remote", "add", "origin", remote)
	git(t, project, "push", "-q", "origin", "HEAD")
	config := filepath.Join(root, "config.toml")
	write(t, config, "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_TEST_API_KEY\"\n[slots.frontier]\nmodel = \"claude-opus-5-5\"\n[skills]\ndirectory = \"/fixture/skills\"\n")
	t.Setenv("PERCH_TEST_API_KEY", "sk-ant-test-private-value")
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	return project, config
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s: %v", args, out, err)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestFeatureRedactsTheAWSAccessKeyIDFromTheEnvironment(t *testing.T) {
	project, config := newProject(t, "true")
	t.Setenv("AWS_ACCESS_KEY_ID", "plain-access-id-value")
	err := perch.Execute(context.Background(), []string{"feature", "credential redaction"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: &failingRunner{secret: "synthetic-failure"},
		Terminal: &scriptedTerminal{answers: []string{"the id is plain-access-id-value"}}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err == nil {
		t.Fatal("expected synthetic failure after the answer")
	}
	if strings.Contains(read(t, filepath.Join(project, ".perch/runs/credential-redaction/state.json")), "plain-access-id-value") {
		t.Fatal("state.json retained the AWS access key id")
	}
}
