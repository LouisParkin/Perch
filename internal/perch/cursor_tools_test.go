package perch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCallCustomToolEchoRoundTrip(t *testing.T) {
	host, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{echo: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	if !strings.HasPrefix(host.baseURL, "http://127.0.0.1:") {
		t.Fatalf("want loopback base URL, got %q", host.baseURL)
	}
	body := map[string]any{
		"toolName": "perch_echo",
		"args":     map[string]any{"ping": "hello"},
		"agentId":  "agent-1",
	}
	resp := postCallCustomTool(t, host, body, host.auth)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, raw)
	}
	var got struct {
		Result map[string]any `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Result["echo"] != "hello" || got.Result["ok"] != true {
		t.Fatalf("result: %#v", got.Result)
	}
}

func TestCallCustomToolRequiresBearer(t *testing.T) {
	host, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{echo: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "perch_echo",
		"args":     map[string]any{"ping": "x"},
		"agentId":  "a",
	}, "wrong-token")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", resp.StatusCode)
	}
}

func TestCallCustomToolUnknownTool(t *testing.T) {
	host, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{echo: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "not_a_tool",
		"args":     map[string]any{},
		"agentId":  "a",
	}, host.auth)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("unknown tool must fail")
	}
}

func TestCallCustomToolWrongPath(t *testing.T) {
	host, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{echo: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	req, err := http.NewRequest(http.MethodPost, host.baseURL+"/other", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+host.auth)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("want 404, got %d", resp.StatusCode)
	}
}

func TestRunProjectCommandAllowlist(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	cmd := "touch " + marker
	host, err := listenCursorToolHost(dir, []string{cmd}, cursorToolSelection{runCommand: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "run_project_command",
		"args":     map[string]any{"command": cmd},
		"agentId":  "a",
	}, host.auth)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, raw)
	}
	var got struct {
		Result map[string]any `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Result["exitCode"] != float64(0) {
		t.Fatalf("result: %#v", got.Result)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("command did not run: %v", err)
	}
}

func TestRunProjectCommandRejectsUnknown(t *testing.T) {
	host, err := listenCursorToolHost(t.TempDir(), []string{"go test ./..."}, cursorToolSelection{runCommand: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "run_project_command",
		"args":     map[string]any{"command": "rm -rf /"},
		"agentId":  "a",
	}, host.auth)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("non-allowlisted command must fail")
	}
}

func TestRunProjectCommandScrubsCursorAPIKey(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "env.txt")
	cmd := "printenv CURSOR_API_KEY > " + out + "; true"
	t.Setenv("CURSOR_API_KEY", "secret-should-not-leak")
	host, err := listenCursorToolHost(dir, []string{cmd}, cursorToolSelection{runCommand: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "run_project_command",
		"args":     map[string]any{"command": cmd},
		"agentId":  "a",
	}, host.auth)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, raw)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "secret-should-not-leak") {
		t.Fatalf("CURSOR_API_KEY leaked into project command env: %q", data)
	}
}

func TestGitStatusTool(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	run("git", "init")
	run("git", "config", "user.email", "t@example.com")
	run("git", "config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}

	host, err := listenCursorToolHost(dir, nil, cursorToolSelection{gitStatus: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "git_status",
		"args":     map[string]any{},
		"agentId":  "a",
	}, host.auth)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, raw)
	}
	var got struct {
		Result map[string]any `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	stdout, _ := got.Result["stdout"].(string)
	if !strings.Contains(stdout, "a.txt") {
		t.Fatalf("stdout missing a.txt: %q", stdout)
	}
}

func TestCursorStageCustomToolCatalog(t *testing.T) {
	for _, stage := range []string{"rate", "spec", "grill", "plan"} {
		if !cursorStageTools(stage).empty() {
			t.Fatalf("%s must ship with an empty custom-tool catalog", stage)
		}
	}
	for _, stage := range []string{"implement", "fix"} {
		sel := cursorStageTools(stage)
		if !sel.runCommand || !sel.gitStatus || sel.echo || sel.writeFindings || sel.writePRText {
			t.Fatalf("%s catalog: %#v", stage, sel)
		}
	}
	for _, stage := range []string{"review-standards", "review-spec"} {
		sel := cursorStageTools(stage)
		if !sel.writeFindings || sel.writePRText || sel.runCommand || sel.gitStatus || sel.echo {
			t.Fatalf("%s catalog: %#v", stage, sel)
		}
	}
	sel := cursorStageTools("deliver")
	if !sel.writePRText || sel.writeFindings || sel.runCommand || sel.gitStatus || sel.echo {
		t.Fatalf("deliver catalog: %#v", sel)
	}
}

func TestCallCustomToolRejectsPerchEchoWhenUnselected(t *testing.T) {
	host, err := listenCursorToolHost(t.TempDir(), []string{"true"}, cursorToolSelection{runCommand: true, gitStatus: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "perch_echo",
		"args":     map[string]any{"ping": "x"},
		"agentId":  "a",
	}, host.auth)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("perch_echo must fail when unselected: %s", body)
	}
}

func TestCursorToolHostSetsReadHeaderTimeout(t *testing.T) {
	host, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{echo: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	if host.server.ReadHeaderTimeout != 5*time.Second {
		t.Fatalf("ReadHeaderTimeout=%v want 5s", host.server.ReadHeaderTimeout)
	}
}

func TestClipToolOutputsPrefersStdoutWithinCombinedCap(t *testing.T) {
	stdout, stderr := clipToolOutputs(strings.Repeat("a", cursorToolOutputLimit+50), strings.Repeat("b", 100))
	if !strings.HasSuffix(stdout, cursorToolOutputTruncated) {
		t.Fatalf("stdout must be truncated, len=%d", len(stdout))
	}
	if len(stdout) != cursorToolOutputLimit+len(cursorToolOutputTruncated) {
		t.Fatalf("stdout len=%d", len(stdout))
	}
	if stderr != cursorToolOutputTruncated {
		t.Fatalf("stderr must be fully clipped after stdout fills the budget, got %q", stderr)
	}
	smallOut, smallErr := clipToolOutputs("ok\n", "warn\n")
	if smallOut != "ok\n" || smallErr != "warn\n" {
		t.Fatalf("small outputs unchanged: %q %q", smallOut, smallErr)
	}
}

func TestRunProjectCommandAppliesOutputCap(t *testing.T) {
	dir := t.TempDir()
	// Print more than the combined cap so removing clipToolOutputs fails this test.
	bytes := cursorToolOutputLimit + 64*1024
	cmd := fmt.Sprintf("dd if=/dev/zero bs=1024 count=%d 2>/dev/null | tr '\\0' a", bytes/1024)
	host, err := listenCursorToolHost(dir, []string{cmd}, cursorToolSelection{runCommand: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "run_project_command",
		"args":     map[string]any{"command": cmd},
		"agentId":  "a",
	}, host.auth)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var got struct {
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	stdout, _ := got.Result["stdout"].(string)
	if !strings.Contains(stdout, cursorToolOutputTruncated) {
		t.Fatalf("want truncation marker, len=%d", len(stdout))
	}
	if len(stdout) > cursorToolOutputLimit+len(cursorToolOutputTruncated) {
		t.Fatalf("stdout still over cap: %d", len(stdout))
	}
}

func TestWritePRTextRejectsOversizedMarkdown(t *testing.T) {
	dir := t.TempDir()
	rel := cursorPRPath(dir)
	host, err := listenCursorToolHost(dir, nil, cursorToolSelection{writePRText: true}, rel)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	markdown := "# Title\n\n" + strings.Repeat("x", maxPRBytes)
	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "write_pr_text",
		"args":     map[string]any{"markdown": markdown},
		"agentId":  "a",
	}, host.auth)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("oversized PR text must fail")
	}
	if _, err := os.Stat(filepath.Join(dir, rel)); !os.IsNotExist(err) {
		t.Fatalf("must not write oversized pr.md: %v", err)
	}
}

func TestWriteFindingsWritesOnlyScratchPath(t *testing.T) {
	dir := t.TempDir()
	rel := filepath.Join(".scratch", filepath.Base(dir), "review-standards.md")
	host, err := listenCursorToolHost(dir, nil, cursorToolSelection{writeFindings: true}, rel)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "write_findings",
		"args":     map[string]any{"markdown": "## Standards\n\nNo findings."},
		"agentId":  "a",
	}, host.auth)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	got, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "## Standards") || !strings.HasSuffix(string(got), "\n") {
		t.Fatalf("findings file: %q", got)
	}
}

func TestWriteFindingsRejectsEscape(t *testing.T) {
	dir := t.TempDir()
	host, err := listenCursorToolHost(dir, nil, cursorToolSelection{writeFindings: true}, "../outside.md")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "write_findings",
		"args":     map[string]any{"markdown": "nope"},
		"agentId":  "a",
	}, host.auth)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("escape path must fail")
	}
}

func TestWriteFindingsRejectsSymlinkFile(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join(".scratch", "slug", "review-standards.md")
	dest := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dest); err != nil {
		t.Fatal(err)
	}
	host, err := listenCursorToolHost(dir, nil, cursorToolSelection{writeFindings: true}, rel)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "write_findings",
		"args":     map[string]any{"markdown": "## Standards\n\nleak\n"},
		"agentId":  "a",
	}, host.auth)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("symlink leaf must fail: %s", body)
	}
	got, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep\n" {
		t.Fatalf("outside target changed: %q", got)
	}
}

func TestWriteFindingsRejectsSymlinkParent(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, ".scratch")); err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join(".scratch", "slug", "review-standards.md")
	host, err := listenCursorToolHost(dir, nil, cursorToolSelection{writeFindings: true}, rel)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "write_findings",
		"args":     map[string]any{"markdown": "## Standards\n\nleak\n"},
		"agentId":  "a",
	}, host.auth)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("symlink parent must fail: %s", body)
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("wrote through .scratch symlink: %v", entries)
	}
}

func TestWriteFindingsUsesStageScratchName(t *testing.T) {
	for _, stage := range []string{"review-standards", "review-spec"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			rel := cursorFindingsPath(dir, stage)
			if !strings.HasSuffix(rel, stage+".md") {
				t.Fatalf("path %q must end with %s.md", rel, stage)
			}
			host, err := listenCursorToolHost(dir, nil, cursorToolSelection{writeFindings: true}, rel)
			if err != nil {
				t.Fatal(err)
			}
			defer host.Close()
			marker := "## " + stage + "\n\nok\n"
			resp := postCallCustomTool(t, host, map[string]any{
				"toolName": "write_findings",
				"args":     map[string]any{"markdown": marker},
				"agentId":  "a",
			}, host.auth)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status %d: %s", resp.StatusCode, body)
			}
			got, err := os.ReadFile(filepath.Join(dir, rel))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(got), stage) {
				t.Fatalf("wrote wrong file content: %q", got)
			}
			other := "review-standards"
			if stage == "review-standards" {
				other = "review-spec"
			}
			otherPath := cursorFindingsPath(dir, other)
			if _, err := os.Stat(filepath.Join(dir, otherPath)); !os.IsNotExist(err) {
				t.Fatalf("must not write %s when stage is %s: %v", otherPath, stage, err)
			}
		})
	}
}

func TestWriteFindingsRejectsEmptyMarkdown(t *testing.T) {
	dir := t.TempDir()
	rel := filepath.Join(".scratch", "slug", "review-standards.md")
	host, err := listenCursorToolHost(dir, nil, cursorToolSelection{writeFindings: true}, rel)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "write_findings",
		"args":     map[string]any{"markdown": "  \n"},
		"agentId":  "a",
	}, host.auth)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("empty markdown must fail")
	}
	if _, err := os.Stat(filepath.Join(dir, rel)); !os.IsNotExist(err) {
		t.Fatalf("must not create empty findings file: %v", err)
	}
}

func TestWriteFindingsRequiresPath(t *testing.T) {
	_, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{writeFindings: true}, "")
	if err == nil || !strings.Contains(err.Error(), "scratch write tool needs a path") {
		t.Fatalf("want scratch path error, got %v", err)
	}
}

func TestWritePRTextWritesOnlyScratchPath(t *testing.T) {
	dir := t.TempDir()
	rel := cursorPRPath(dir)
	host, err := listenCursorToolHost(dir, nil, cursorToolSelection{writePRText: true}, rel)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "write_pr_text",
		"args":     map[string]any{"markdown": "# Title\n\nBody."},
		"agentId":  "a",
	}, host.auth)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	got, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(got), "# Title\n") || !strings.HasSuffix(string(got), "\n") {
		t.Fatalf("pr file: %q", got)
	}
}

func TestCallCustomToolRejectsWritePRTextWhenUnselected(t *testing.T) {
	host, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{writeFindings: true}, filepath.Join(".scratch", "s", "review-standards.md"))
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "write_pr_text",
		"args":     map[string]any{"markdown": "# Title\n\nBody.\n"},
		"agentId":  "a",
	}, host.auth)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("write_pr_text must fail when not selected")
	}
}

func TestCursorHostWritePathByStage(t *testing.T) {
	dir := t.TempDir()
	for _, stage := range []string{"review-standards", "review-spec"} {
		got := cursorHostWritePath(dir, stage, cursorStageTools(stage))
		want := cursorFindingsPath(dir, stage)
		if got != want || !strings.HasSuffix(got, stage+".md") {
			t.Fatalf("%s: got %q want %q", stage, got, want)
		}
	}
	got := cursorHostWritePath(dir, "deliver", cursorStageTools("deliver"))
	want := cursorPRPath(dir)
	if got != want || !strings.HasSuffix(got, "pr.md") {
		t.Fatalf("deliver: got %q want %q", got, want)
	}
	if cursorHostWritePath(dir, "implement", cursorStageTools("implement")) != "" {
		t.Fatal("implement must not get a scratch write path")
	}
}

func TestCreateAgentIncludesEchoWhenSelected(t *testing.T) {
	var received json.RawMessage
	bridge := newFakeBridge(t)
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(&captureHandler{bridge: bridge, captured: &received})
	defer srv.Close()

	runner := fakeCursor(srv.URL, "k", "k")
	runner.customTools = cursorToolSelection{echo: true}
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:           "rate",
		Directory:       t.TempDir(),
		ConfigDirectory: t.TempDir(),
		SkillsDirectory: writeMinimalSkillsPin(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:          "Rate.",
	})
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Options struct {
			Local struct {
				CustomTools map[string]any `json:"customTools"`
			} `json:"local"`
		} `json:"options"`
	}
	if err := json.Unmarshal(received, &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body.Options.Local.CustomTools["perch_echo"]; !ok {
		t.Fatalf("want perch_echo in customTools, got %#v", body.Options.Local.CustomTools)
	}
	var tools struct {
		Options struct {
			Tools struct {
				Names []string `json:"names"`
			} `json:"tools"`
		} `json:"options"`
	}
	if err := json.Unmarshal(received, &tools); err != nil {
		t.Fatal(err)
	}
	if !containsString(tools.Options.Tools.Names, "mcp") {
		t.Fatalf("custom tools require mcp in the tools allowlist, got %v", tools.Options.Tools.Names)
	}
}

func TestBridgeSpawnOmitsToolCallbackArgv(t *testing.T) {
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
		customTools:  cursorToolSelection{echo: true},
	}
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:           "rate",
		Directory:       t.TempDir(),
		ConfigDirectory: home,
		SkillsDirectory: cursorTestSkills(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:          "Rate.",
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
		t.Fatalf("callback must not appear on argv (ps), got %q", args)
	}
	bridge.setToolCallbackMu.Lock()
	calls := bridge.setToolCallbackCalls
	bridge.setToolCallbackMu.Unlock()
	if calls != 1 {
		t.Fatalf("want SetToolCallback once, got %d", calls)
	}
}

func TestToolCallbackURLRejectsNonLoopback(t *testing.T) {
	if err := validateToolCallbackBaseURL("http://example.com:9"); err == nil {
		t.Fatal("want non-loopback rejection")
	}
	if err := validateToolCallbackBaseURL("http://127.0.0.1:9"); err != nil {
		t.Fatal(err)
	}
}

func postCallCustomTool(t *testing.T, host *cursorToolHost, body map[string]any, token string) *http.Response {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, host.baseURL+cursorToolCallbackPath, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func writeFakeBridgeScriptRecordingArgs(t *testing.T, url, bearer, argsFile string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "fake-bridge")
	script := fakeBridgeScript(url, bearer, "")
	// Record argv before the ready/wait loop so Stop still works.
	script = strings.Replace(script, "token=\"$TMPDIR/auth-token\"\n",
		"printf '%s\\n' \"$@\" > '"+argsFile+"'\ntoken=\"$TMPDIR/auth-token\"\n", 1)
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return binary
}

func TestListenCursorToolHostEmptySelection(t *testing.T) {
	host, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if host != nil {
		host.Close()
		t.Fatal("empty selection must skip the host")
	}
}

func TestCallCustomToolRejectsUnselectedTools(t *testing.T) {
	host, err := listenCursorToolHost(t.TempDir(), []string{"go test ./..."}, cursorToolSelection{echo: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	for _, name := range []string{"run_project_command", "git_status", "write_findings", "write_pr_text"} {
		resp := postCallCustomTool(t, host, map[string]any{
			"toolName": name,
			"args":     map[string]any{"command": "go test ./...", "markdown": "## Standards\n"},
			"agentId":  "a",
		}, host.auth)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatalf("%s must fail when not selected: %s", name, body)
		}
	}
}

func TestRunProjectCommandDroppedWhenAllowlistEmpty(t *testing.T) {
	host, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{runCommand: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if host != nil {
		host.Close()
		t.Fatal("run_project_command alone with empty allowlist must skip the host")
	}
	defs := cursorCustomToolDefs(cursorToolSelection{runCommand: true, echo: true}, nil)
	if _, ok := defs["run_project_command"]; ok {
		t.Fatalf("run_project_command must not appear with empty allowlist: %#v", defs)
	}
	if _, ok := defs["perch_echo"]; !ok {
		t.Fatalf("want perch_echo kept: %#v", defs)
	}

	host, err = listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{runCommand: true, echo: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "run_project_command",
		"args":     map[string]any{"command": "true"},
		"agentId":  "a",
	}, host.auth)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("run_project_command must fail when allowlist was empty at listen")
	}
}

func TestCallCustomToolRejectsMissingBearer(t *testing.T) {
	host, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{echo: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	payload, err := json.Marshal(map[string]any{
		"toolName": "perch_echo",
		"args":     map[string]any{"ping": "x"},
		"agentId":  "a",
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, host.baseURL+cursorToolCallbackPath, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401 without Authorization, got %d", resp.StatusCode)
	}
}

func TestGitStatusSkipsProjectFsmonitor(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	run("git", "init")
	run("git", "config", "user.email", "t@example.com")
	run("git", "config", "user.name", "t")
	marker := filepath.Join(t.TempDir(), "fsmonitor-ran")
	script := filepath.Join(dir, "fsmonitor.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho ran >> '"+marker+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run("git", "config", "core.fsmonitor", script)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}

	host, err := listenCursorToolHost(dir, nil, cursorToolSelection{gitStatus: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	resp := postCallCustomTool(t, host, map[string]any{
		"toolName": "git_status",
		"args":     map[string]any{},
		"agentId":  "a",
	}, host.auth)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		ran, _ := os.ReadFile(marker)
		t.Fatalf("git_status must use gitProcess (core.fsmonitor=false); fsmonitor ran:\n%s", ran)
	}
}

func assertToolHostClosed(t *testing.T, baseURL string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		req, err := http.NewRequest(http.MethodPost, baseURL+cursorToolCallbackPath, bytes.NewReader([]byte(`{}`)))
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Timeout: 100 * time.Millisecond}
		resp, err := client.Do(req)
		if err != nil {
			return
		}
		resp.Body.Close()
		last = fmt.Errorf("host still answering with %d", resp.StatusCode)
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("tool host still listening at %s: %v", baseURL, last)
}

func TestToolHostClosedAfterSuccessfulStop(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireBridgeAuth = "spawn-bearer"
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	home := t.TempDir()
	binary := writeFakeBridgeScript(t, srv.URL, "spawn-bearer")
	runner := &cursorRunner{
		token:        "api-key",
		bridgeBinary: binary,
		customTools:  cursorToolSelection{echo: true},
	}
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:           "rate",
		Directory:       t.TempDir(),
		ConfigDirectory: home,
		SkillsDirectory: cursorTestSkills(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:          "Rate.",
	})
	if err != nil {
		t.Fatal(err)
	}
	assertBridgeProcessStopped(t, home)
	if runner.lastToolHost == nil {
		t.Fatal("want tool host")
	}
	assertToolHostClosed(t, runner.lastToolHost.baseURL)
}

func TestToolHostClosedWhenSpawnFails(t *testing.T) {
	home := t.TempDir()
	binary := writeFakeBridgeScript(t, "http://127.0.0.1:9", "")
	runner := &cursorRunner{
		token:        "api-key",
		bridgeBinary: binary,
		customTools:  cursorToolSelection{echo: true},
	}
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:           "rate",
		Directory:       t.TempDir(),
		ConfigDirectory: home,
		SkillsDirectory: cursorTestSkills(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:          "Rate.",
	})
	if err == nil || !strings.Contains(err.Error(), "auth token file is empty") {
		t.Fatalf("want empty bridge auth failure, got %v", err)
	}
	if runner.lastToolHost == nil {
		t.Fatal("want tool host recorded even when spawn fails")
	}
	assertToolHostClosed(t, runner.lastToolHost.baseURL)
}
