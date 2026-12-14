package perch

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSupportedCursorStage(t *testing.T) {
	for _, stage := range []string{"rate", "spec", "grill", "plan", "implement", "fix", "review-standards", "review-spec", "deliver"} {
		if err := supportedCursorStage(stage); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
	}
	if err := supportedCursorStage("prototype"); err == nil {
		t.Fatal("unknown Stage must stay refused")
	}
}

func TestCursorSteeringUsesBareSkillNames(t *testing.T) {
	for _, stage := range []string{"spec", "grill", "plan", "implement", "review-standards", "review-spec", "deliver"} {
		got := cursorSteering(stage)
		if strings.Contains(got, "mattpocock-skills:") {
			t.Fatalf("%s: Cursor steering must use bare Skill names, got %q", stage, got)
		}
	}
	if !strings.Contains(cursorSteering("spec"), "to-spec") {
		t.Fatal("want to-spec in spec steering")
	}
	if !strings.Contains(cursorSteering("grill"), "grilling") {
		t.Fatal("want grilling in grill steering")
	}
	if !strings.Contains(cursorSteering("plan"), "to-tickets") {
		t.Fatal("want to-tickets in plan steering")
	}
	if !strings.Contains(cursorSteering("implement"), "tdd") {
		t.Fatal("want tdd in implement steering")
	}
	if !strings.Contains(cursorSteering("review-standards"), "code-review") {
		t.Fatal("want code-review in review-standards steering")
	}
	if !strings.Contains(cursorSteering("review-standards"), "write_findings") {
		t.Fatal("want write_findings in review Cursor steering")
	}
	deliver := cursorSteering("deliver")
	if !strings.Contains(deliver, "write_pr_text") || !strings.Contains(deliver, "pr") {
		t.Fatalf("want write_pr_text and pr Skill in deliver Cursor steering, got %q", deliver)
	}
	if strings.Count(deliver, `# <title>`) != 1 {
		t.Fatalf("deliver steering must state the title format once, got %q", deliver)
	}
}

func TestGrillAndPlanCreateAgentTools(t *testing.T) {
	for _, stage := range []string{"grill", "plan"} {
		t.Run(stage, func(t *testing.T) {
			var received json.RawMessage
			bridge := newFakeBridge(t)
			bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
			srv := httptest.NewServer(&captureHandler{bridge: bridge, captured: &received})
			defer srv.Close()
			runner := fakeCursor(srv.URL, "k", "k")
			_, err := runner.Start(context.Background(), StageRequest{
				Stage:           stage,
				Directory:       t.TempDir(),
				ConfigDirectory: t.TempDir(),
				SkillsDirectory: writeMinimalSkillsPin(t),
				Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
				Prompt:          stage + " prompt",
			})
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				Options struct {
					Tools struct {
						Names []string `json:"names"`
					} `json:"tools"`
				} `json:"options"`
			}
			if err := json.Unmarshal(received, &body); err != nil {
				t.Fatal(err)
			}
			want := []string{"read", "grep", "glob", "ls", "edit"}
			if len(body.Options.Tools.Names) != len(want) {
				t.Fatalf("tools: got %v", body.Options.Tools.Names)
			}
			for i, name := range want {
				if body.Options.Tools.Names[i] != name {
					t.Fatalf("tools[%d]=%q", i, body.Options.Tools.Names[i])
				}
			}
		})
	}
}

func TestSpecCreateAgentTools(t *testing.T) {
	var received json.RawMessage
	bridge := newFakeBridge(t)
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(&captureHandler{bridge: bridge, captured: &received})
	defer srv.Close()

	home := t.TempDir()
	skills := writeMinimalSkillsPin(t)
	runner := fakeCursor(srv.URL, "k", "k")
	request := StageRequest{
		Stage:           "spec",
		Directory:       t.TempDir(),
		ConfigDirectory: home,
		SkillsDirectory: skills,
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:          "Write the Spec.",
	}
	if _, err := runner.Start(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Options struct {
			Tools struct {
				Names []string `json:"names"`
			} `json:"tools"`
		} `json:"options"`
	}
	if err := json.Unmarshal(received, &body); err != nil {
		t.Fatal(err)
	}
	want := []string{"read", "grep", "glob", "ls", "edit"}
	if len(body.Options.Tools.Names) != len(want) {
		t.Fatalf("tools: got %v, want %v", body.Options.Tools.Names, want)
	}
	for i, name := range want {
		if body.Options.Tools.Names[i] != name {
			t.Fatalf("tools[%d]=%q, want %q", i, body.Options.Tools.Names[i], name)
		}
	}
}

func TestContinueCallsResumeAgent(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	var resumeBody, sendBody json.RawMessage
	var sawResume bool
	mux := http.NewServeMux()
	mux.HandleFunc("/sdk.v1.SdkBridgeControlService/GetVersion", bridge.handleGetVersion)
	mux.HandleFunc("/sdk.v1.SdkCursorService/Me", bridge.handleMe)
	mux.HandleFunc("/sdk.v1.SdkCursorService/ListModels", bridge.handleListModels)
	mux.HandleFunc("/sdk.v1.SdkAgentService/CreateAgent", bridge.handleCreateAgent)
	mux.HandleFunc("/sdk.v1.SdkAgentService/ResumeAgent", func(w http.ResponseWriter, r *http.Request) {
		sawResume = true
		raw, _ := io.ReadAll(r.Body)
		resumeBody = raw
		bridge.handleResumeAgent(w, r, raw)
	})
	mux.HandleFunc("/sdk.v1.SdkAgentService/Send", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		sendBody = append(json.RawMessage(nil), raw...)
		r.Body = io.NopCloser(strings.NewReader(string(raw)))
		bridge.handleSend(w, r)
	})
	mux.HandleFunc("/sdk.v1.SdkAgentService/CancelRun", bridge.handleCancelRun)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	home := t.TempDir()
	skills := writeMinimalSkillsPin(t)
	runner := fakeCursor(srv.URL, "k", "k")
	request := StageRequest{
		Stage:           "spec",
		Directory:       t.TempDir(),
		ConfigDirectory: home,
		SkillsDirectory: skills,
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:          "Revise the Spec.",
	}
	turn, err := runner.Continue(context.Background(), request, bridge.agentID, "Add Test seams.")
	if err != nil {
		t.Fatal(err)
	}
	if !sawResume {
		t.Fatal("Continue must call ResumeAgent before Send")
	}
	if turn.SessionID != bridge.agentID {
		t.Fatalf("SessionID: %q", turn.SessionID)
	}
	var resume struct {
		AgentID string `json:"agentId"`
		Options struct {
			Tools struct {
				Names []string `json:"names"`
			} `json:"tools"`
		} `json:"options"`
	}
	if err := json.Unmarshal(resumeBody, &resume); err != nil {
		t.Fatal(err)
	}
	if resume.AgentID != bridge.agentID {
		t.Fatalf("ResumeAgent agentId: %q", resume.AgentID)
	}
	if len(resume.Options.Tools.Names) != 5 {
		t.Fatalf("ResumeAgent must re-pass tools, got %v", resume.Options.Tools.Names)
	}
	payload, ok := unwrapConnectJSON(sendBody)
	if !ok {
		t.Fatal("Send must be Connect-framed")
	}
	var send struct {
		Options struct {
			Model struct {
				ID string `json:"id"`
			} `json:"model"`
		} `json:"options"`
	}
	if err := json.Unmarshal(payload, &send); err != nil {
		t.Fatal(err)
	}
	if send.Options.Model.ID != "composer-2.5" {
		t.Fatalf("Send after resume needs explicit model, got %#v", send.Options.Model)
	}
}

func TestPrepareCursorHOMEWritesFailClosedHooks(t *testing.T) {
	home := t.TempDir()
	worktree := t.TempDir()
	skills := writeMinimalSkillsPin(t)
	if err := prepareCursorHOME(StageRequest{
		Stage:           "spec",
		Directory:       worktree,
		ConfigDirectory: home,
		SkillsDirectory: skills,
	}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, ".cursor", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var hooks struct {
		Hooks map[string][]struct {
			Matcher    string `json:"matcher"`
			FailClosed bool   `json:"failClosed"`
			Command    string `json:"command"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &hooks); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"preToolUse", "beforeReadFile"} {
		entries := hooks.Hooks[event]
		if len(entries) != 1 {
			t.Fatalf("%s: want 1 hook, got %d", event, len(entries))
		}
		if !entries[0].FailClosed {
			t.Fatalf("%s must set failClosed", event)
		}
		if !strings.Contains(entries[0].Command, "hook cursor-guard") {
			t.Fatalf("%s command: %q", event, entries[0].Command)
		}
		if event == "preToolUse" && entries[0].Matcher != "" {
			t.Fatalf("preToolUse matcher must be empty so every tool is guarded, got %q", entries[0].Matcher)
		}
	}
	marker, err := os.ReadFile(filepath.Join(home, ".cursor", "perch-worktree"))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(string(marker)) != filepath.Clean(worktree) {
		t.Fatalf("worktree marker: %q want %q", marker, worktree)
	}
	if _, err := os.Stat(filepath.Join(home, "state", "jsonl")); err != nil {
		t.Fatalf("jsonl store dir: %v", err)
	}
}

func TestCursorHookGuardDeniesUnknownPathFieldsAndNestedSecrets(t *testing.T) {
	home := t.TempDir()
	worktree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".cursor", "perch-worktree"), []byte(worktree), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(worktree, "link")
	if err := os.Symlink("/etc/passwd", link); err != nil {
		t.Fatal(err)
	}
	nestedGit := filepath.Join(worktree, "sub", ".git", "config")
	if err := os.MkdirAll(filepath.Dir(nestedGit), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nestedGit, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	nestedSSH := filepath.Join(worktree, "sub", ".ssh", "id_rsa")
	if err := os.MkdirAll(filepath.Dir(nestedSSH), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nestedSSH, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(worktree, "docs", "spec.md")
	if err := os.MkdirAll(filepath.Dir(inside), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inside, []byte("# Spec\n"), 0600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		event map[string]any
		want  string
	}{
		{"target_file outside", map[string]any{"tool_name": "Read", "tool_input": map[string]any{"target_file": "/etc/passwd"}}, "deny"},
		{"target_directory outside", map[string]any{"tool_name": "Grep", "tool_input": map[string]any{"target_directory": "/home"}}, "deny"},
		{"glob_pattern outside", map[string]any{"tool_name": "Glob", "tool_input": map[string]any{"glob_pattern": "/home/**/id_*"}}, "deny"},
		{"pattern abs glob", map[string]any{"tool_name": "Glob", "tool_input": map[string]any{"pattern": "/home/**/id_*"}}, "deny"},
		{"pattern parent glob", map[string]any{"tool_name": "Glob", "tool_input": map[string]any{"pattern": "../../../**/*.pem"}}, "deny"},
		{"pattern tilde glob", map[string]any{"tool_name": "Glob", "tool_input": map[string]any{"pattern": "~/.ssh/*"}}, "deny"},
		{"grep relative pattern ok", map[string]any{"tool_name": "Grep", "tool_input": map[string]any{"pattern": "package main", "path": inside}}, "allow"},
		{"symlink to outside", map[string]any{"tool_name": "Read", "tool_input": map[string]any{"path": link}}, "deny"},
		{"nested .git", map[string]any{"tool_name": "Edit", "tool_input": map[string]any{"path": nestedGit}}, "deny"},
		{"nested .ssh", map[string]any{"tool_name": "Read", "tool_input": map[string]any{"path": nestedSSH}}, "deny"},
		{"file_path outside only", map[string]any{"tool_name": "Read", "file_path": filepath.Join(t.TempDir(), "x")}, "deny"},
		{"allow inside", map[string]any{"tool_name": "Edit", "tool_input": map[string]any{"path": inside}}, "allow"},
		{"pathless allow", map[string]any{"tool_name": "LS", "tool_input": map[string]any{}}, "allow"},
		{"relative resolved to worktree", map[string]any{"tool_name": "Read", "cwd": worktree, "tool_input": map[string]any{"path": "docs/spec.md"}}, "allow"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			perm, err := cursorHookGuard(home, tt.event)
			if err != nil {
				t.Fatal(err)
			}
			if perm != tt.want {
				t.Fatalf("got %q, want %q", perm, tt.want)
			}
			out, err := runCursorHookGuard(home, mustJSON(t, tt.event))
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Permission string `json:"permission"`
			}
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatal(err)
			}
			if got.Permission != tt.want {
				t.Fatalf("runCursorHookGuard got %q, want %q", got.Permission, tt.want)
			}
		})
	}
}

func TestCursorHookGuardAllowsPerchWorktreeLayout(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	worktree := filepath.Join(project, ".perch", "worktrees", "feat-slug")
	if err := os.MkdirAll(worktree, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".cursor", "perch-worktree"), []byte(worktree), 0600); err != nil {
		t.Fatal(err)
	}
	readme := filepath.Join(worktree, "README.md")
	if err := os.WriteFile(readme, []byte("# hi\n"), 0600); err != nil {
		t.Fatal(err)
	}
	spec := filepath.Join(worktree, ".scratch", "x", "spec.md")
	if err := os.MkdirAll(filepath.Dir(spec), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spec, []byte("# Spec\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name  string
		event map[string]any
		want  string
	}{
		{"readme abs", map[string]any{"tool_input": map[string]any{"path": readme}}, "allow"},
		{"readme relative", map[string]any{"cwd": worktree, "tool_input": map[string]any{"path": "./README.md"}}, "allow"},
		{"spec.md", map[string]any{"tool_input": map[string]any{"path": spec}}, "allow"},
		{"nested git still denied", map[string]any{"tool_input": map[string]any{"path": filepath.Join(worktree, ".git", "config")}}, "deny"},
		{"outside still denied", map[string]any{"tool_input": map[string]any{"target_file": "/etc/passwd"}}, "deny"},
		{"env file denied", map[string]any{"tool_input": map[string]any{"path": filepath.Join(worktree, ".env.local")}}, "deny"},
		{"edit old_string slash not a path", map[string]any{"tool_input": map[string]any{
			"path": filepath.Join(worktree, "README.md"), "old_string": "// copyright", "new_string": "// (c)",
		}}, "allow"},
		{"tilde home denied", map[string]any{"tool_input": map[string]any{"path": "~/.cursor/auth"}}, "deny"},
		{"tilde tmp token denied", map[string]any{"tool_input": map[string]any{"path": "~/tmp/token"}}, "deny"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if strings.Contains(tt.name, "git") {
				if err := os.MkdirAll(filepath.Join(worktree, ".git"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(worktree, ".git", "config"), []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if strings.Contains(tt.name, "env") {
				if err := os.WriteFile(filepath.Join(worktree, ".env.local"), []byte("S=1"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			perm, err := cursorHookGuard(home, tt.event)
			if err != nil {
				t.Fatal(err)
			}
			if perm != tt.want {
				t.Fatalf("got %q, want %q", perm, tt.want)
			}
		})
	}
}

func TestCursorHookGuardTildeDenyIsNecessary(t *testing.T) {
	// Without homePathLiteral, ~/tmp/token joins under the worktree as a
	// literal "~" segment and would be allowed. This case must stay denied.
	home := t.TempDir()
	worktree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".cursor", "perch-worktree"), []byte(worktree), 0600); err != nil {
		t.Fatal(err)
	}
	if !homePathLiteral("~/tmp/token") {
		t.Fatal("~/tmp/token must be a homePathLiteral")
	}
	perm, err := cursorHookGuard(home, map[string]any{"tool_input": map[string]any{"path": "~/tmp/token"}})
	if err != nil {
		t.Fatal(err)
	}
	if perm != "deny" {
		t.Fatalf("got %q, want deny", perm)
	}
	// Joining without the tilde rule would land inside the worktree.
	joined := filepath.Join(worktree, "~/tmp/token")
	if !pathInside(worktree, filepath.Clean(joined)) {
		t.Fatal("sanity: literal ~ join stays inside worktree")
	}
}

func TestCursorHookGuardFailsClosed(t *testing.T) {
	home := t.TempDir()
	worktree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".cursor", "perch-worktree"), []byte(worktree), 0600); err != nil {
		t.Fatal(err)
	}
	perm, err := cursorHookGuard(t.TempDir(), map[string]any{"tool_input": map[string]any{"path": "x"}})
	if err == nil || perm != "deny" {
		t.Fatalf("missing marker: want deny+error, got %q %v", perm, err)
	}
	out, err := runCursorHookGuard(t.TempDir(), []byte(`{"tool_input":{"path":"x"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"deny"`) {
		t.Fatalf("runCursorHookGuard on missing marker: %s", out)
	}
	for _, name := range []string{".git", ".perch", ".cursor"} {
		path := filepath.Join(worktree, name, "x")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		perm, err := cursorHookGuard(home, map[string]any{"tool_input": map[string]any{"path": path}})
		if err != nil {
			t.Fatal(err)
		}
		if perm != "deny" {
			t.Fatalf("%s: want deny, got %q", name, perm)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestBridgeCommandArgsIncludeJSONLStore(t *testing.T) {
	args := bridgeCommandArgs("/work", "/state", "/state/jsonl", "", "")
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--local-store") || !strings.Contains(joined, `"type":"jsonl"`) {
		t.Fatalf("want JSONL local-store, got %v", args)
	}
	if !strings.Contains(joined, "/state/jsonl") {
		t.Fatalf("want jsonl rootDir, got %v", args)
	}
}

func TestBridgeCommandArgsIncludeToolCallback(t *testing.T) {
	args := bridgeCommandArgs("/work", "/state", "", "http://127.0.0.1:9", "tok")
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--tool-callback-url http://127.0.0.1:9") {
		t.Fatalf("want tool callback URL, got %v", args)
	}
	if !strings.Contains(joined, "--tool-callback-auth-token tok") {
		t.Fatalf("want tool callback auth, got %v", args)
	}
}

func TestImplementCreateAgentToolsAndCustomTools(t *testing.T) {
	var received json.RawMessage
	bridge := newFakeBridge(t)
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(&captureHandler{bridge: bridge, captured: &received})
	defer srv.Close()

	home := t.TempDir()
	runner := fakeCursor(srv.URL, "k", "k")
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:           "implement",
		Directory:       t.TempDir(),
		ConfigDirectory: home,
		SkillsDirectory: writeMinimalSkillsPin(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		AllowedCommands: []string{"go test ./..."},
		Prompt:          "Implement Ticket 01.",
	})
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Options struct {
			Tools struct {
				Names []string `json:"names"`
			} `json:"tools"`
			Local struct {
				CustomTools map[string]any `json:"customTools"`
			} `json:"local"`
		} `json:"options"`
	}
	if err := json.Unmarshal(received, &body); err != nil {
		t.Fatal(err)
	}
	want := []string{"read", "grep", "glob", "ls", "edit", "mcp"}
	if len(body.Options.Tools.Names) != len(want) {
		t.Fatalf("tools: got %v", body.Options.Tools.Names)
	}
	for i, name := range want {
		if body.Options.Tools.Names[i] != name {
			t.Fatalf("tools[%d]=%q", i, body.Options.Tools.Names[i])
		}
	}
	if _, ok := body.Options.Local.CustomTools["run_project_command"]; !ok {
		t.Fatalf("want run_project_command, got %#v", body.Options.Local.CustomTools)
	}
	if _, ok := body.Options.Local.CustomTools["git_status"]; !ok {
		t.Fatalf("want git_status, got %#v", body.Options.Local.CustomTools)
	}
	if _, ok := body.Options.Local.CustomTools["perch_echo"]; ok {
		t.Fatal("perch_echo must not appear on implement")
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor", "hooks.json")); err != nil {
		t.Fatalf("want fail-closed hooks for implement: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor", "skills", "tdd", "SKILL.md")); err != nil {
		t.Fatalf("want tdd skill for implement: %v", err)
	}
}

func TestReviewCreateAgentToolsAndWriteFindings(t *testing.T) {
	for _, stage := range []string{"review-standards", "review-spec"} {
		t.Run(stage, func(t *testing.T) {
			var received json.RawMessage
			bridge := newFakeBridge(t)
			bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
			srv := httptest.NewServer(&captureHandler{bridge: bridge, captured: &received})
			defer srv.Close()

			work := t.TempDir()
			home := t.TempDir()
			runner := fakeCursor(srv.URL, "k", "k")
			_, err := runner.Start(context.Background(), StageRequest{
				Stage:           stage,
				Directory:       work,
				ConfigDirectory: home,
				SkillsDirectory: writeMinimalSkillsPin(t),
				Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
				Prompt:          "Review.",
			})
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				Options struct {
					Tools struct {
						Names []string `json:"names"`
					} `json:"tools"`
					Local struct {
						CustomTools map[string]any `json:"customTools"`
					} `json:"local"`
				} `json:"options"`
			}
			if err := json.Unmarshal(received, &body); err != nil {
				t.Fatal(err)
			}
			want := []string{"read", "grep", "glob", "ls", "mcp"}
			if len(body.Options.Tools.Names) != len(want) {
				t.Fatalf("tools: got %v", body.Options.Tools.Names)
			}
			for i, name := range want {
				if body.Options.Tools.Names[i] != name {
					t.Fatalf("tools[%d]=%q", i, body.Options.Tools.Names[i])
				}
			}
			if _, ok := body.Options.Local.CustomTools["write_findings"]; !ok {
				t.Fatalf("want write_findings, got %#v", body.Options.Local.CustomTools)
			}
			if _, ok := body.Options.Local.CustomTools["run_project_command"]; ok {
				t.Fatal("review must not get run_project_command")
			}
			if containsString(body.Options.Tools.Names, "edit") {
				t.Fatal("review must not get edit")
			}
			if _, err := os.Stat(filepath.Join(home, ".cursor", "hooks.json")); err != nil {
				t.Fatalf("want hooks: %v", err)
			}
			if _, err := os.Stat(filepath.Join(home, ".cursor", "skills", "code-review", "SKILL.md")); err != nil {
				t.Fatalf("want code-review skill: %v", err)
			}
		})
	}
}

func TestDeliverCreateAgentToolsAndWritePRText(t *testing.T) {
	var received json.RawMessage
	bridge := newFakeBridge(t)
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(&captureHandler{bridge: bridge, captured: &received})
	defer srv.Close()

	work := t.TempDir()
	home := t.TempDir()
	runner := fakeCursor(srv.URL, "k", "k")
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:           "deliver",
		Directory:       work,
		ConfigDirectory: home,
		SkillsDirectory: writeMinimalSkillsPin(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:          "Deliver.",
	})
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Options struct {
			Tools struct {
				Names []string `json:"names"`
			} `json:"tools"`
			Local struct {
				CustomTools map[string]any `json:"customTools"`
			} `json:"local"`
		} `json:"options"`
	}
	if err := json.Unmarshal(received, &body); err != nil {
		t.Fatal(err)
	}
	want := []string{"read", "grep", "glob", "ls", "mcp"}
	if len(body.Options.Tools.Names) != len(want) {
		t.Fatalf("tools: got %v", body.Options.Tools.Names)
	}
	for i, name := range want {
		if body.Options.Tools.Names[i] != name {
			t.Fatalf("tools[%d]=%q", i, body.Options.Tools.Names[i])
		}
	}
	if _, ok := body.Options.Local.CustomTools["write_pr_text"]; !ok {
		t.Fatalf("want write_pr_text, got %#v", body.Options.Local.CustomTools)
	}
	if _, ok := body.Options.Local.CustomTools["write_findings"]; ok {
		t.Fatal("deliver must not get write_findings")
	}
	if containsString(body.Options.Tools.Names, "edit") {
		t.Fatal("deliver must not get edit")
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor", "hooks.json")); err != nil {
		t.Fatalf("want hooks: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor", "skills", "pr", "SKILL.md")); err != nil {
		t.Fatalf("want pr skill: %v", err)
	}
}

func TestRunnerWiresScratchWritePath(t *testing.T) {
	for _, tc := range []struct {
		stage  string
		suffix string
	}{
		{"review-standards", "review-standards.md"},
		{"review-spec", "review-spec.md"},
		{"deliver", "pr.md"},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			bridge := newFakeBridge(t)
			bridge.requireBridgeAuth = "spawn-bearer"
			bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
			srv := httptest.NewServer(bridge.handler())
			defer srv.Close()

			work := t.TempDir()
			home := t.TempDir()
			binary := writeFakeBridgeScript(t, srv.URL, "spawn-bearer")
			runner := &cursorRunner{token: "api-key", bridgeBinary: binary}
			_, err := runner.Start(context.Background(), StageRequest{
				Stage:           tc.stage,
				Directory:       work,
				ConfigDirectory: home,
				SkillsDirectory: writeMinimalSkillsPin(t),
				Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
				Prompt:          "Go.",
			})
			if err != nil {
				t.Fatal(err)
			}
			assertBridgeProcessStopped(t, home)
			if runner.lastToolHost == nil {
				t.Fatal("want tool host")
			}
			want := cursorHostWritePath(work, tc.stage, cursorStageTools(tc.stage))
			if runner.lastToolHost.writePath != want {
				t.Fatalf("writePath=%q want %q", runner.lastToolHost.writePath, want)
			}
			if !strings.HasSuffix(runner.lastToolHost.writePath, tc.suffix) {
				t.Fatalf("writePath %q must end with %s", runner.lastToolHost.writePath, tc.suffix)
			}
		})
	}
}

func TestFixCreateAgentToolsAndCustomTools(t *testing.T) {
	var received json.RawMessage
	bridge := newFakeBridge(t)
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(&captureHandler{bridge: bridge, captured: &received})
	defer srv.Close()

	home := t.TempDir()
	runner := fakeCursor(srv.URL, "k", "k")
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:           "fix",
		Directory:       t.TempDir(),
		ConfigDirectory: home,
		SkillsDirectory: writeMinimalSkillsPin(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		AllowedCommands: []string{"go test ./..."},
		Prompt:          "Fix findings.",
	})
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Options struct {
			Tools struct {
				Names []string `json:"names"`
			} `json:"tools"`
			Local struct {
				CustomTools map[string]any `json:"customTools"`
			} `json:"local"`
		} `json:"options"`
	}
	if err := json.Unmarshal(received, &body); err != nil {
		t.Fatal(err)
	}
	if !containsString(body.Options.Tools.Names, "mcp") {
		t.Fatalf("fix needs mcp with custom tools, got %v", body.Options.Tools.Names)
	}
	if _, ok := body.Options.Local.CustomTools["run_project_command"]; !ok {
		t.Fatalf("want run_project_command, got %#v", body.Options.Local.CustomTools)
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor", "hooks.json")); err != nil {
		t.Fatalf("want hooks for fix: %v", err)
	}
}

func TestImplementSpawnPassesToolCallback(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireBridgeAuth = "spawn-bearer"
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	home := t.TempDir()
	argsFile := filepath.Join(home, "bridge.args")
	binary := writeFakeBridgeScriptRecordingArgs(t, srv.URL, "spawn-bearer", argsFile)
	runner := &cursorRunner{
		token:        "api-key",
		bridgeBinary: binary,
	}
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:           "implement",
		Directory:       t.TempDir(),
		ConfigDirectory: home,
		SkillsDirectory: writeMinimalSkillsPin(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		AllowedCommands: []string{"true"},
		Prompt:          "Implement.",
	})
	if err != nil {
		t.Fatal(err)
	}
	assertBridgeProcessStopped(t, home)
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	args := string(raw)
	if strings.Contains(args, "--tool-callback-url") || strings.Contains(args, "--tool-callback-auth-token") {
		t.Fatalf("implement must not put tool callback on argv, got %q", args)
	}
	bridge.setToolCallbackMu.Lock()
	calls := bridge.setToolCallbackCalls
	callbackBody := append(json.RawMessage(nil), bridge.lastSetToolCallback...)
	bridge.setToolCallbackMu.Unlock()
	if calls != 1 {
		t.Fatalf("want one SetToolCallback, got %d", calls)
	}
	var cb struct {
		URL       string `json:"url"`
		AuthToken string `json:"authToken"`
	}
	if err := json.Unmarshal(callbackBody, &cb); err != nil {
		t.Fatal(err)
	}
	if cb.AuthToken == "" || !strings.HasPrefix(cb.URL, "http://127.0.0.1:") {
		t.Fatalf("SetToolCallback body: %#v", cb)
	}
	if runner.lastToolHost == nil || cb.AuthToken != runner.lastToolHost.auth {
		t.Fatalf("SetToolCallback authToken must match host bearer")
	}
}

func TestConnectFailsClosedOnSetToolCallbackError(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireBridgeAuth = "spawn-bearer"
	bridge.failSetToolCallback = "callback rejected"
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	home := t.TempDir()
	binary := writeFakeBridgeScript(t, srv.URL, "spawn-bearer")
	runner := &cursorRunner{token: "api-key", bridgeBinary: binary}
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:           "implement",
		Directory:       t.TempDir(),
		ConfigDirectory: home,
		SkillsDirectory: writeMinimalSkillsPin(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		AllowedCommands: []string{"true"},
		Prompt:          "Implement.",
	})
	if err == nil || !strings.Contains(err.Error(), "SetToolCallback") {
		t.Fatalf("want SetToolCallback failure, got %v", err)
	}
	assertBridgeProcessStopped(t, home)
}

func writeMinimalSkillsPin(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".claude-plugin"), 0700); err != nil {
		t.Fatal(err)
	}
	names := []string{"to-spec", "to-tickets", "grill-with-docs", "grilling", "domain-modeling", "tdd", "code-review", "pr"}
	var listed []string
	for _, name := range names {
		listed = append(listed, "skills/"+name)
		skill := filepath.Join(root, "skills", name)
		if err := os.MkdirAll(skill, 0700); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf("---\nname: %s\n---\n# %s\n", name, name)
		if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	manifest, err := json.Marshal(map[string]any{"skills": listed})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".claude-plugin", "plugin.json"), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	return root
}
