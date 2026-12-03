package perch_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LouisParkin/Perch/internal/perch"
)

func TestFeatureSpecShowsArtifactAndCheckpointsApproval(t *testing.T) {
	project, config := newProject(t, "true")
	before := git(t, project, "rev-parse", "HEAD")
	runner := &specFixtureRunner{t: t, grill: &replayRunner{t: t}}
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(runner.requests) != 1 {
		t.Fatalf("want one frontier Spec call after grill, got %d", len(runner.requests))
	}
	request := runner.requests[0]
	if request.Slot != "frontier" || request.Cloud.Model != "claude-opus-5-5" {
		t.Fatalf("wrong Spec routing: %+v", request)
	}
	for _, want := range []string{"mattpocock-skills:to-spec", ".scratch/add-rate-limiting/spec.md",
		"Add rate limiting", "Should the rate limit be global or per client?", "Use a per-client limit."} {
		if !strings.Contains(request.Prompt, want) {
			t.Fatalf("Spec lost approved grill context %q", want)
		}
	}
	spec := git(t, project, "show", "perch/add-rate-limiting:.scratch/add-rate-limiting/spec.md")
	if !strings.Contains(spec, "## Test seams") || !strings.Contains(terminal.output.String(), spec) {
		t.Fatal("developer was not shown the committed Spec")
	}
	history := git(t, project, "log", "--format=%B", "perch/add-rate-limiting")
	for _, stage := range []string{"start", "grill", "spec"} {
		if !strings.Contains(history, "Perch-Checkpoint: "+stage) {
			t.Fatalf("missing %s Checkpoint: %s", stage, history)
		}
	}
	if got := git(t, project, "rev-parse", "HEAD"); got != before {
		t.Fatal("Spec changed the developer's HEAD")
	}
	if got := git(t, project, "status", "--porcelain"); got != "" {
		t.Fatalf("Spec changed the developer checkout: %s", got)
	}
	if got := git(t, request.Directory, "status", "--porcelain"); got != "" {
		t.Fatalf("approved Spec was not committed: %s", got)
	}
	if !strings.Contains(terminal.output.String(), "spec: frontier, 1 call, 40 input tokens, 12 output tokens") {
		t.Fatalf("missing separate Spec report: %s", terminal.output.String())
	}
}

func TestFeatureSpecRevisesUntilApproved(t *testing.T) {
	project, config := newProject(t, "true")
	changes := []string{"Require Retry-After.", "Test Retry-After at the HTTP seam."}
	runner := &specFixtureRunner{t: t, grill: &replayRunner{t: t}, after: func(request perch.StageRequest, _ int) {
		if !strings.Contains(git(t, request.Directory, "log", "-1", "--format=%B"), "Perch-Checkpoint: grill") {
			t.Fatal("Spec was checkpointed before approval")
		}
	}}
	terminal := &scriptedTerminal{answers: []string{"/approve", changes[0], changes[1], "/approve", "/approve", "/approve"}}
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(runner.answers, changes) {
		t.Fatalf("lost revision requests: %q", runner.answers)
	}
	spec := git(t, project, "show", "perch/add-rate-limiting:.scratch/add-rate-limiting/spec.md")
	if !strings.Contains(spec, "Assert that Retry-After states the seconds") {
		t.Fatal("did not commit the final revision")
	}
	for _, text := range []string{"Return 429 when", "Return 429 with Retry-After", "Assert that Retry-After states"} {
		if !strings.Contains(terminal.output.String(), text) {
			t.Fatalf("revision was not shown: %q", text)
		}
	}
	var state struct {
		Dialogue []struct{ Stage, Question, Answer string }
	}
	run := filepath.Join(project, ".perch/runs/add-rate-limiting")
	if err := json.Unmarshal([]byte(read(t, filepath.Join(run, "state.json"))), &state); err != nil {
		t.Fatal(err)
	}
	if len(state.Dialogue) != 6 || state.Dialogue[0].Stage != "grill" || state.Dialogue[4].Stage != "plan" || state.Dialogue[5].Stage != "deliver" ||
		state.Dialogue[1].Stage != "spec" || state.Dialogue[1].Answer != changes[0] ||
		state.Dialogue[2].Answer != changes[1] || state.Dialogue[3].Answer != "/approve" ||
		!strings.Contains(state.Dialogue[3].Question, "Assert that Retry-After states") {
		t.Fatalf("cannot recover the Spec approval dialogue: %+v", state)
	}
	for _, name := range []string{"grill-001.jsonl", "spec-001.jsonl", "spec-002.jsonl", "spec-003.jsonl"} {
		if !json.Valid([]byte(read(t, filepath.Join(run, name)))) {
			t.Fatalf("invalid saved transcript: %s", name)
		}
	}
}

func TestFeatureSpecRefusesApprovalWithUnreviewedChanges(t *testing.T) {
	for _, tt := range []struct {
		name, file, content string
		deleted             bool
	}{
		{name: "new file", file: "internal/limiter.go", content: "package limiter\n"},
		{name: "edited tracked file", file: "README.md", content: "Rewritten while writing the Spec.\n"},
		{name: "deleted tracked file", file: "README.md", deleted: true},
		{name: "new file beside the Spec", file: ".scratch/add-rate-limiting/notes.md", content: "Unshown notes.\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project, config := newProject(t, "true")
			runner := &specFixtureRunner{t: t, grill: &replayRunner{t: t}, after: func(request perch.StageRequest, _ int) {
				if tt.deleted {
					if err := os.Remove(filepath.Join(request.Directory, tt.file)); err != nil {
						t.Fatal(err)
					}
					return
				}
				write(t, filepath.Join(request.Directory, tt.file), tt.content)
			}}
			err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
				Directory: project, ConfigFile: config, Runner: runner,
				Terminal: &scriptedTerminal{answers: []string{"/approve", "/approve", "/approve", "/approve"}}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
			})
			if err == nil || !strings.Contains(err.Error(), tt.file) {
				t.Fatalf("want refusal naming unreviewed %s, got %v", tt.file, err)
			}
			assertNoSpecCheckpoint(t, project, "add-rate-limiting")
		})
	}
}

func TestFeatureSpecRefusesApprovalThatHidesARenamedSource(t *testing.T) {
	project, config := newProject(t, "true")
	spec := "# Old draft\n\n## Test seams\nThe HTTP boundary.\n"
	write(t, filepath.Join(project, "docs/draft.md"), spec)
	git(t, project, "add", "docs/draft.md")
	git(t, project, "commit", "-qm", "Add a draft")
	git(t, project, "push", "-q", "origin", "HEAD")
	runner := &specFixtureRunner{t: t, grill: &replayRunner{t: t}, after: func(request perch.StageRequest, _ int) {
		if err := os.Remove(filepath.Join(request.Directory, ".scratch/add-rate-limiting/spec.md")); err != nil {
			t.Fatal(err)
		}
		git(t, request.Directory, "mv", "docs/draft.md", ".scratch/add-rate-limiting/spec.md")
	}}
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner,
		Terminal: &scriptedTerminal{answers: []string{"/approve", "/approve", "/approve", "/approve"}}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err == nil || !strings.Contains(err.Error(), "docs/draft.md") {
		t.Fatalf("want refusal naming the renamed source, got %v", err)
	}
	assertNoSpecCheckpoint(t, project, "add-rate-limiting")
}

func TestFeatureSpecAcceptsTestSeamsContent(t *testing.T) {
	for _, test := range []struct{ name, spec string }{
		{"fenced scenario", "# Feature\n\n## Test seams\n\n```gherkin\nScenario: the HTTP boundary returns 429\n```\n"},
		{"setext heading", "# Feature\n\nTest seams\n----------\nThe HTTP boundary returns 429.\n"},
		{"visible text after a comment", "# Feature\n\n## Test seams\n<!-- note --> The HTTP handler returns 429.\n"},
		{"indented comment before text", "# Feature\n\n## Test seams\n  <!-- x -->\nThe HTTP handler returns 429.\n"},
		{"empty comment before text", "# Feature\n\n<!-->\n## Test seams\nThe HTTP handler returns 429.\n"},
		{"CRLF setext heading", "# Feature\r\n\r\nTest seams\r\n----------\r\nThe HTTP boundary returns 429.\r\n"},
		{"comment-only code block", "# Feature\n\n## Test seams\n```html\n<!-- x -->\n```\n"},
		{"multi-line setext heading", "# Feature\n\nTest\nseams\n---\nThe HTTP boundary returns 429.\n"},
		{"heading with markup", "# Feature\n\n## **Test** `seams`\nThe HTTP boundary returns 429.\n"},
		{"heading with extra spaces", "# Feature\n\n## Test  seams\nThe HTTP boundary returns 429.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			project, config := newProject(t, "true")
			runner := &specFixtureRunner{t: t, grill: &replayRunner{t: t}, after: func(request perch.StageRequest, _ int) {
				write(t, filepath.Join(request.Directory, ".scratch/add-rate-limiting/spec.md"), test.spec)
			}}
			err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
				Directory: project, ConfigFile: config, Runner: runner,
				Terminal: &scriptedTerminal{answers: []string{"/approve", "/approve", "/approve", "/approve"}}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
			})
			if err != nil {
				t.Fatalf("Spec has test-seams content: %v", err)
			}
			if !strings.Contains(git(t, project, "log", "--format=%B", "perch/add-rate-limiting"), "Perch-Checkpoint: spec") ||
				git(t, project, "show", "perch/add-rate-limiting:.scratch/add-rate-limiting/spec.md") != strings.TrimSpace(test.spec) {
				t.Fatal("approved Spec was not checkpointed")
			}
		})
	}
}

func TestFeatureSpecShowsModelReplyWhenNoSpecIsWritten(t *testing.T) {
	project, config := newProject(t, "true")
	runner := &specFixtureRunner{t: t, grill: &replayRunner{t: t}, after: func(request perch.StageRequest, _ int) {
		if err := os.Remove(filepath.Join(request.Directory, ".scratch/add-rate-limiting/spec.md")); err != nil {
			t.Fatal(err)
		}
	}}
	terminal := &scriptedTerminal{answers: []string{"/approve"}}
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err == nil || !strings.Contains(err.Error(), "read Spec") {
		t.Fatalf("want missing Spec error, got %v", err)
	}
	if !strings.Contains(terminal.output.String(), "The Spec is ready for review.") {
		t.Fatalf("developer never saw the model's reply: %s", terminal.output.String())
	}
	assertNoSpecCheckpoint(t, project, "add-rate-limiting")
}

func TestFeatureSpecRejectsInvalidArtifacts(t *testing.T) {
	for _, tt := range []struct{ name, content, want string }{
		{"missing", "", "read Spec"},
		{"no seams", "# Feature\n\nA complete Spec without agreed tests.\n", "test-seams section"},
		{"prose only", "# Feature\n\nMention ## Test seams in prose.\n", "test-seams section"},
		{"fenced heading", "# Feature\n\n```markdown\n## Test seams\nExample only.\n```\n", "test-seams section"},
		{"empty seams", "# Feature\n\n## Test seams\n\n## Out of scope\nNothing else.\n", "test-seams section"},
		{"comment-only seams", "# Feature\n\n## Test seams\n<!-- TODO -->\n\n## Out of scope\nNothing else.\n", "test-seams section"},
		{"commented-out heading", "# Feature\n\n<!--\n## Test seams\nDraft only.\n-->\n", "test-seams section"},
		{"empty fence", "# Feature\n\n## Test seams\n```\n```\n", "test-seams section"},
		{"heading inside a comment block", "# Feature\n\n<!-- x --> ## Test seams\nDraft only.\n", "test-seams section"},
		{"setext heading only", "# Feature\n\n## Test seams\nOut of scope\n---\nNothing else.\n", "test-seams section"},
		{"thematic breaks only", "# Feature\n\n## Test seams\n***\n- - -\n\n## Next\nNothing else.\n", "test-seams section"},
		{"empty heading only", "# Feature\n\n## Test seams\n###\n", "test-seams section"},
		{"indented code above a break", "# Feature\n\n    Test seams\n---\nNot a section.\n", "test-seams section"},
		{"setext heading with an inline comment", "# Feature\n\n## Test seams\nOut of\nscope <!-- x -->\n---\nNothing else.\n", "test-seams section"},
		{"CRLF setext heading only", "# Feature\r\n\r\n## Test seams\r\nOut of scope\r\n---\r\nNothing else.\r\n", "test-seams section"},
		{"link reference definition only", "# Feature\n\n## Test seams\n[a]: http://example.invalid\n", "test-seams section"},
		{"empty HTML only", "# Feature\n\n## Test seams\n<div></div>\n\n<span></span>\n\n<?x?>\n\n<![CDATA[]]>\n", "test-seams section"},
		{"oversized", "# Feature\n\n## Test seams\nThe HTTP handler returns 429.\n" + strings.Repeat("[a](", 80<<10), "larger than"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project, config := newProject(t, "true")
			runner := &specFixtureRunner{t: t, grill: &replayRunner{t: t}, after: func(request perch.StageRequest, _ int) {
				path := filepath.Join(request.Directory, ".scratch/add-rate-limiting/spec.md")
				if tt.content == "" {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				} else {
					write(t, path, tt.content)
				}
			}}
			err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
				Directory: project, ConfigFile: config, Runner: runner,
				Terminal: &scriptedTerminal{answers: []string{"/approve", "/approve", "/approve", "/approve"}}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want invalid Spec error containing %q, got %v", tt.want, err)
			}
			assertNoSpecCheckpoint(t, project, "add-rate-limiting")
		})
	}
}

func TestFeatureSpecCommitsAnIgnoredScratchArtifact(t *testing.T) {
	project, config := newProject(t, "true")
	write(t, filepath.Join(project, ".gitignore"), ".perch/\n.scratch/\n")
	git(t, project, "add", ".gitignore")
	git(t, project, "commit", "-qm", "Ignore scratch files")
	git(t, project, "push", "-q", "origin", "HEAD")
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: &specFixtureRunner{t: t, grill: &replayRunner{t: t}},
		Terminal: &scriptedTerminal{answers: []string{"/approve", "/approve", "/approve", "/approve"}}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(git(t, project, "show", "perch/add-rate-limiting:.scratch/add-rate-limiting/spec.md"), "## Test seams") {
		t.Fatal("Spec Checkpoint omitted the ignored artifact")
	}
}

func TestFeatureSpecRejectsSymlinkedArtifacts(t *testing.T) {
	for _, relative := range []string{".scratch", ".scratch/add-rate-limiting", ".scratch/add-rate-limiting/spec.md"} {
		t.Run(relative, func(t *testing.T) {
			project, config := newProject(t, "true")
			outside := filepath.Join(t.TempDir(), "outside")
			runner := &specFixtureRunner{t: t, grill: &replayRunner{t: t}, after: func(request perch.StageRequest, _ int) {
				path := filepath.Join(request.Directory, relative)
				if err := os.Rename(path, outside); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, path); err != nil {
					t.Fatal(err)
				}
			}}
			err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
				Directory: project, ConfigFile: config, Runner: runner,
				Terminal: &scriptedTerminal{answers: []string{"/approve", "/approve", "/approve", "/approve"}}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
			})
			if err == nil || !strings.Contains(err.Error(), "symlink") {
				t.Fatalf("want confined Spec read, got %v", err)
			}
			assertNoSpecCheckpoint(t, project, "add-rate-limiting")
		})
	}
}

func TestFeatureSpecRejectsChangesAfterDisplay(t *testing.T) {
	project, config := newProject(t, "true")
	path := filepath.Join(project, ".perch/worktrees/add-rate-limiting/.scratch/add-rate-limiting/spec.md")
	terminal := &scriptedTerminal{answers: []string{"/approve", "/approve"}}
	terminal.beforeAnswer = func() {
		if len(terminal.answers) == 1 {
			write(t, path, read(t, path)+"\nThis change was not shown to the developer.\n")
		}
	}
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: &specFixtureRunner{t: t, grill: &replayRunner{t: t}},
		Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err == nil || !strings.Contains(err.Error(), "changed after") {
		t.Fatalf("must not checkpoint a different Spec than the one shown: %v", err)
	}
	assertNoSpecCheckpoint(t, project, "add-rate-limiting")
}

func TestFeatureSpecStopsWithoutApproval(t *testing.T) {
	for _, tt := range []struct {
		name, want string
		answers    []string
	}{
		{"quit", "spec stopped without approval", []string{"/approve", "/quit"}},
		{"end of input", "spec input", []string{"/approve"}},
		{"invalid revision", "test-seams section", []string{"/approve", "Remove the test section.", "/approve"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project, config := newProject(t, "true")
			runner := &specFixtureRunner{t: t, grill: &replayRunner{t: t}, after: func(request perch.StageRequest, n int) {
				if n == 2 {
					write(t, filepath.Join(request.Directory, ".scratch/add-rate-limiting/spec.md"), "# Invalid revision\n")
				}
			}}
			err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
				Directory: project, ConfigFile: config, Runner: runner,
				Terminal: &scriptedTerminal{answers: tt.answers}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want %q, got %v", tt.want, err)
			}
			assertNoSpecCheckpoint(t, project, "add-rate-limiting")
		})
	}
}

func TestFeatureSpecPersistsRedactedDialogueBeforeContinuing(t *testing.T) {
	project, config := newProject(t, "true")
	const secret = "sk-ant-spec-private-value"
	const change = "Explain why this example is invalid: " + secret
	run := filepath.Join(project, ".perch/runs/add-rate-limiting")
	runner := &specFixtureRunner{t: t, grill: &replayRunner{t: t}}
	runner.after = func(request perch.StageRequest, n int) {
		if n == 1 {
			path := filepath.Join(request.Directory, ".scratch/add-rate-limiting/spec.md")
			write(t, path, read(t, path)+"\nExample: "+secret+"\n")
		} else {
			state := read(t, filepath.Join(run, "state.json"))
			if strings.Contains(state, secret) || !strings.Contains(state, "Explain why this example is invalid: [REDACTED]") {
				t.Fatal("revision was not safely saved before continuing")
			}
			runner.failure = fmt.Errorf("interrupted Spec revision: %s", secret)
		}
	}
	terminal := &scriptedTerminal{answers: []string{"/approve", change}}
	terminal.beforeAnswer = func() {
		if len(terminal.answers) == 1 {
			state := read(t, filepath.Join(run, "state.json"))
			if strings.Contains(state, secret) || !strings.Contains(state, "Example: [REDACTED]") {
				t.Fatal("Spec was not safely saved before waiting for input")
			}
		}
	}
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err == nil || !strings.Contains(err.Error(), "interrupted Spec revision") || strings.Contains(err.Error(), secret) {
		t.Fatalf("expected redacted Spec failure, got %v", err)
	}
	if !slices.Equal(runner.answers, []string{change}) {
		t.Fatal("persistence redaction changed the developer's outbound request")
	}
	if strings.Contains(terminal.output.String(), secret) {
		t.Fatal("Spec display leaked a credential")
	}
	assertNoSpecCheckpoint(t, project, "add-rate-limiting")
}

type specFixtureRunner struct {
	t        *testing.T
	grill    perch.StageRunner
	requests []perch.StageRequest
	answers  []string
	after    func(perch.StageRequest, int)
	failure  error
}

func (r *specFixtureRunner) Start(ctx context.Context, request perch.StageRequest) (perch.Turn, error) {
	if request.Stage != "spec" {
		return r.grill.Start(ctx, request)
	}
	return r.replay(request)
}

func (r *specFixtureRunner) Continue(ctx context.Context, request perch.StageRequest, session, answer string) (perch.Turn, error) {
	if request.Stage != "spec" {
		return r.grill.Continue(ctx, request, session, answer)
	}
	if session != "spec-fixture-session" {
		return perch.Turn{}, fmt.Errorf("Spec revision did not continue its own session")
	}
	r.answers = append(r.answers, answer)
	return r.replay(request)
}

func (r *specFixtureRunner) replay(request perch.StageRequest) (perch.Turn, error) {
	r.requests = append(r.requests, request)
	n := len(r.requests)
	fixture := fmt.Sprintf("../../testdata/fixtures/spec/turn-%d", n)
	data := read(r.t, fixture+".jsonl")
	var result struct {
		Result    string
		SessionID string `json:"session_id"`
		Usage     perch.Usage
	}
	if err := json.Unmarshal([]byte(data), &result); err != nil {
		r.t.Fatal(err)
	}
	patch := strings.ReplaceAll(read(r.t, fixture+".patch"), "__slug__", filepath.Base(request.Directory))
	cmd := exec.Command("git", "apply", "-")
	cmd.Dir, cmd.Stdin = request.Directory, strings.NewReader(patch)
	if output, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("apply Spec patch: %v: %s", err, output)
	}
	write(r.t, filepath.Join(request.ConfigDirectory, "private-session"), "transient session")
	if r.after != nil {
		r.after(request, n)
	}
	return perch.Turn{Text: result.Result, SessionID: result.SessionID, Usage: result.Usage,
		Done: true, Transcript: []byte(data)}, r.failure
}

func assertNoSpecCheckpoint(t *testing.T, project, slug string) {
	t.Helper()
	history := git(t, project, "log", "--format=%B", "perch/"+slug)
	if !strings.Contains(history, "Perch-Checkpoint: grill") || strings.Contains(history, "Perch-Checkpoint: spec") {
		t.Fatalf("failed Spec must retain only the earlier Checkpoints: %s", history)
	}
	if _, err := os.Stat(filepath.Join(project, ".perch/runs", slug, "claude")); !os.IsNotExist(err) {
		t.Fatal("private Claude sessions survived the Run")
	}
}
