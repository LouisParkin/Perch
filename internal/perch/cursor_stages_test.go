package perch

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSupportedCursorStage(t *testing.T) {
	if err := supportedCursorStage("rate"); err != nil {
		t.Fatal(err)
	}
	if err := supportedCursorStage("spec"); err != nil {
		t.Fatal(err)
	}
	if err := supportedCursorStage("grill"); err == nil {
		t.Fatal("grill must stay locked")
	}
	if err := supportedCursorStage("implement"); err == nil {
		t.Fatal("implement must stay locked")
	}
}

func TestCursorSteeringUsesBareSkillNames(t *testing.T) {
	got := cursorSteering("spec")
	if strings.Contains(got, "mattpocock-skills:") {
		t.Fatalf("Cursor steering must use bare Skill names, got %q", got)
	}
	if !strings.Contains(got, "to-spec") {
		t.Fatalf("want to-spec in steering, got %q", got)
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

func TestPrepareCursorHOMEWritesHooks(t *testing.T) {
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
	hooksPath := filepath.Join(home, ".cursor", "hooks.json")
	data, err := os.ReadFile(hooksPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "failClosed") || !strings.Contains(string(data), "preToolUse") {
		t.Fatalf("hooks.json missing failClosed preToolUse: %s", data)
	}
	if !strings.Contains(string(data), "beforeReadFile") {
		t.Fatalf("hooks.json missing beforeReadFile: %s", data)
	}
	if !strings.Contains(string(data), "hook cursor-guard") {
		t.Fatalf("hooks.json must invoke perch hook cursor-guard: %s", data)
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

func TestCursorHookGuardDeniesOutsideWorktree(t *testing.T) {
	home := t.TempDir()
	worktree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".cursor", "perch-worktree"), []byte(worktree), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.env")
	if err := os.WriteFile(outside, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	perm, err := cursorHookGuard(home, map[string]any{
		"tool_name":  "Read",
		"file_path":  outside,
		"tool_input": map[string]any{"path": outside},
	})
	if err != nil {
		t.Fatal(err)
	}
	if perm != "deny" {
		t.Fatalf("want deny outside worktree, got %q", perm)
	}
	inside := filepath.Join(worktree, "docs", "spec.md")
	if err := os.MkdirAll(filepath.Dir(inside), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inside, []byte("# Spec\n"), 0600); err != nil {
		t.Fatal(err)
	}
	perm, err = cursorHookGuard(home, map[string]any{
		"tool_name":  "Edit",
		"tool_input": map[string]any{"path": inside},
	})
	if err != nil {
		t.Fatal(err)
	}
	if perm != "allow" {
		t.Fatalf("want allow inside worktree, got %q", perm)
	}
	envPath := filepath.Join(worktree, ".env")
	if err := os.WriteFile(envPath, []byte("SECRET=1"), 0600); err != nil {
		t.Fatal(err)
	}
	perm, err = cursorHookGuard(home, map[string]any{
		"file_path": envPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if perm != "deny" {
		t.Fatalf("want deny .env, got %q", perm)
	}
}

func TestBridgeCommandArgsIncludeJSONLStore(t *testing.T) {
	args := bridgeCommandArgs("/work", "/state", "/state/jsonl")
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--local-store") || !strings.Contains(joined, `"type":"jsonl"`) {
		t.Fatalf("want JSONL local-store, got %v", args)
	}
	if !strings.Contains(joined, "/state/jsonl") {
		t.Fatalf("want jsonl rootDir, got %v", args)
	}
}

func writeMinimalSkillsPin(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".claude-plugin"), 0700); err != nil {
		t.Fatal(err)
	}
	manifest := `{"skills":["skills/to-spec"]}`
	if err := os.WriteFile(filepath.Join(root, ".claude-plugin", "plugin.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(root, "skills", "to-spec")
	if err := os.MkdirAll(skill, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: to-spec\n---\n# to-spec\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return root
}
