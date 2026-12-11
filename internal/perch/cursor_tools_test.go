package perch

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCallCustomToolEchoRoundTrip(t *testing.T) {
	host, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{echo: true})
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
	host, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{echo: true})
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
	host, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{echo: true})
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
	host, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{echo: true})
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
	host, err := listenCursorToolHost(dir, []string{cmd}, cursorToolSelection{runCommand: true})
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
	host, err := listenCursorToolHost(t.TempDir(), []string{"go test ./..."}, cursorToolSelection{runCommand: true})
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
	host, err := listenCursorToolHost(dir, []string{cmd}, cursorToolSelection{runCommand: true})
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

	host, err := listenCursorToolHost(dir, nil, cursorToolSelection{gitStatus: true})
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

func TestProductionStagesHaveNoCustomTools(t *testing.T) {
	for _, stage := range []string{"rate", "spec", "grill", "plan"} {
		if !cursorStageTools(stage).empty() {
			t.Fatalf("%s must ship with an empty custom-tool catalog", stage)
		}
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
}

func TestBridgeSpawnPassesToolCallbackFlags(t *testing.T) {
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
	if !strings.Contains(args, "--tool-callback-url") {
		t.Fatalf("want --tool-callback-url in %q", args)
	}
	if !strings.Contains(args, "--tool-callback-auth-token") {
		t.Fatalf("want --tool-callback-auth-token in %q", args)
	}
	if !strings.Contains(args, "http://127.0.0.1:") {
		t.Fatalf("want loopback callback URL in %q", args)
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
	host, err := listenCursorToolHost(t.TempDir(), nil, cursorToolSelection{})
	if err != nil {
		t.Fatal(err)
	}
	if host != nil {
		host.Close()
		t.Fatal("empty selection must skip the host")
	}
}
