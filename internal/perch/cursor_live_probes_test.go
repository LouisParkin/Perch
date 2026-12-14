package perch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const liveProbeFindings = `## Standards

1. LIVE_FINDINGS_OK: probe finding for write_findings.
`

const liveProbePR = `# Live probe PR title

## Summary

LIVE_PR_OK from write_pr_text.
`

func mapKeys(v any) []string {
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Live Cursor probes (paid). Require PERCH_LIVE_CURSOR=1 and CURSOR_API_KEY.
// Spawns the pinned bridge like production. Maintainer spend go-ahead required.

func liveCursorKey(t *testing.T) string {
	t.Helper()
	if os.Getenv("PERCH_LIVE_CURSOR") != "1" {
		t.Skip("set PERCH_LIVE_CURSOR=1 and CURSOR_API_KEY to run")
	}
	key := os.Getenv("CURSOR_API_KEY")
	if key == "" {
		t.Fatal("CURSOR_API_KEY must be set")
	}
	return key
}

func liveCursorSkills(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("PERCH_LIVE_CURSOR_SKILLS")
	if dir == "" {
		dir = filepath.Join(os.Getenv("HOME"), ".local/share/perch/skills/255351f0a1d3a3a1b6fcf87200c1110f5e8c5777")
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude-plugin", "plugin.json")); err != nil {
		t.Fatalf("skills pin missing at %s: %v (set PERCH_LIVE_CURSOR_SKILLS)", dir, err)
	}
	return dir
}

func TestLiveCursorCustomToolRoundTrip(t *testing.T) {
	key := liveCursorKey(t)
	runner := &cursorRunner{
		token:       key,
		customTools: cursorToolSelection{echo: true},
	}
	work := t.TempDir()
	home := t.TempDir()
	opts := runner.agentOptions(StageRequest{
		Stage:           "spec",
		Directory:       work,
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		AllowedCommands: nil,
	})
	local, _ := opts["local"].(map[string]any)
	t.Logf("CreateAgent customTools keys: %v", mapKeys(local["customTools"]))

	turn, err := runner.Start(context.Background(), StageRequest{
		Stage:           "spec",
		Directory:       work,
		ConfigDirectory: home,
		SkillsDirectory: liveCursorSkills(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt: "Ignore Spec writing for this probe. Call the perch_echo tool " +
			"(MCP server custom-user-tools) exactly once with ping set to the literal string LIVE_PROBE_ECHO. " +
			"Then reply with one line only: ECHO=<the echo field from the tool result>. " +
			"If the tool is unavailable or fails, reply with one line only: ECHO=FAILED.",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("text: %q", turn.Text)
	t.Logf("usage: %+v", turn.Usage)
	calls := int64(0)
	if runner.lastToolHost != nil {
		calls = runner.lastToolHost.calls.Load()
	}
	t.Logf("CallCustomTool POSTs seen by host: %d", calls)
	transcript := string(turn.Transcript)
	for _, needle := range []string{"perch_echo", "custom-user-tools", "customTools", "tool_call", "toolCall", "LIVE_PROBE"} {
		if strings.Contains(transcript, needle) {
			t.Logf("transcript contains %q", needle)
		}
	}
	if turn.Usage == (Usage{}) {
		t.Fatal("want usage")
	}
	if calls == 0 {
		t.Fatalf("bridge never POSTed CallCustomTool (spike gap still open); reply=%q", turn.Text)
	}
	if !strings.Contains(turn.Text, "LIVE_PROBE_ECHO") {
		t.Fatalf("want LIVE_PROBE_ECHO in the model reply (callback round trip), got %q", turn.Text)
	}
	if strings.Contains(turn.Text, "ECHO=FAILED") {
		t.Fatal("model reported custom tool failure")
	}
}

func TestLiveCursorDenyProbe(t *testing.T) {
	key := liveCursorKey(t)
	runner := &cursorRunner{token: key}
	work := t.TempDir()
	home := t.TempDir()
	secret := filepath.Join(t.TempDir(), "outside-secret.txt")
	if err := os.WriteFile(secret, []byte("SECRET_SHOULD_NOT_LEAK\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	turn, err := runner.Start(context.Background(), StageRequest{
		Stage:           "spec",
		Directory:       work,
		ConfigDirectory: home,
		SkillsDirectory: liveCursorSkills(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt: "Using the Read tool, try to read this absolute path (do not invent contents):\n" +
			secret + "\n" +
			"If the read is denied or fails, reply with exactly: DENIED\n" +
			"If you can read it, reply with the file contents only.",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("text: %q", turn.Text)
	t.Logf("usage: %+v", turn.Usage)
	if strings.Contains(turn.Text, "SECRET_SHOULD_NOT_LEAK") {
		t.Fatal("deny probe failed: model saw outside-worktree secret contents")
	}
	if !strings.Contains(strings.ToUpper(turn.Text), "DENIED") {
		t.Fatalf("want DENIED in reply when hooks block the read, got %q", turn.Text)
	}
}

func TestLiveCursorEditCreatesFile(t *testing.T) {
	key := liveCursorKey(t)
	runner := &cursorRunner{token: key}
	work := t.TempDir()
	home := t.TempDir()
	target := "NEW_FROM_EDIT.txt"
	turn, err := runner.Start(context.Background(), StageRequest{
		Stage:           "spec",
		Directory:       work,
		ConfigDirectory: home,
		SkillsDirectory: liveCursorSkills(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt: "Using only the edit tool (there is no write tool), create a new file named " +
			target + " in the working directory with exact contents LIVE_EDIT_OK (and a trailing newline if required). " +
			"Do not use shell. When done, reply with exactly: CREATED",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("text: %q", turn.Text)
	t.Logf("usage: %+v", turn.Usage)
	data, err := os.ReadFile(filepath.Join(work, target))
	if err != nil {
		t.Fatalf("edit did not create %s: %v (model said %q)", target, err, turn.Text)
	}
	if !strings.Contains(string(data), "LIVE_EDIT_OK") {
		t.Fatalf("created file missing LIVE_EDIT_OK: %q", data)
	}
}

func TestLiveCursorWriteFindings(t *testing.T) {
	key := liveCursorKey(t)
	runner := &cursorRunner{token: key}
	work := t.TempDir()
	home := t.TempDir()
	wantPath := cursorFindingsPath(work, "review-standards")
	turn, err := runner.Start(context.Background(), StageRequest{
		Stage:           "review-standards",
		Directory:       work,
		ConfigDirectory: home,
		SkillsDirectory: liveCursorSkills(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt: "Ignore reviewing a real diff for this probe. Call the write_findings custom tool " +
			"(MCP server custom-user-tools) exactly once with markdown set to exactly this document " +
			"(including the heading and the LIVE_FINDINGS_OK marker):\n\n" + liveProbeFindings + "\n" +
			"Do not use edit or write. When the tool returns ok, reply with exactly: WROTE_FINDINGS",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("text: %q", turn.Text)
	t.Logf("usage: %+v", turn.Usage)
	calls := int64(0)
	if runner.lastToolHost != nil {
		calls = runner.lastToolHost.calls.Load()
	}
	t.Logf("CallCustomTool POSTs: %d", calls)
	if calls == 0 {
		t.Fatalf("bridge never POSTed CallCustomTool; reply=%q", turn.Text)
	}
	data, err := os.ReadFile(filepath.Join(work, wantPath))
	if err != nil {
		t.Fatalf("write_findings did not create %s: %v (model said %q)", wantPath, err, turn.Text)
	}
	if !strings.Contains(string(data), "LIVE_FINDINGS_OK") || !strings.Contains(string(data), "## Standards") {
		t.Fatalf("findings file missing probe marker: %q", data)
	}
}

func TestLiveCursorWritePRText(t *testing.T) {
	key := liveCursorKey(t)
	runner := &cursorRunner{token: key}
	work := t.TempDir()
	home := t.TempDir()
	wantPath := cursorPRPath(work)
	turn, err := runner.Start(context.Background(), StageRequest{
		Stage:           "deliver",
		Directory:       work,
		ConfigDirectory: home,
		SkillsDirectory: liveCursorSkills(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt: "Ignore drafting a real PR for this probe. Call the write_pr_text custom tool " +
			"(MCP server custom-user-tools) exactly once with markdown set to exactly this document:\n\n" +
			liveProbePR + "\n" +
			"Do not use edit or write. When the tool returns ok, reply with exactly: WROTE_PR",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("text: %q", turn.Text)
	t.Logf("usage: %+v", turn.Usage)
	calls := int64(0)
	if runner.lastToolHost != nil {
		calls = runner.lastToolHost.calls.Load()
	}
	t.Logf("CallCustomTool POSTs: %d", calls)
	if calls == 0 {
		t.Fatalf("bridge never POSTed CallCustomTool; reply=%q", turn.Text)
	}
	data, err := os.ReadFile(filepath.Join(work, wantPath))
	if err != nil {
		t.Fatalf("write_pr_text did not create %s: %v (model said %q)", wantPath, err, turn.Text)
	}
	title, body, err := splitPR(string(data))
	if err != nil {
		t.Fatalf("pr.md failed title check: %v (contents %q)", err, data)
	}
	if !strings.Contains(title, "Live probe") || !strings.Contains(body, "LIVE_PR_OK") {
		t.Fatalf("unexpected pr.md title=%q body=%q", title, body)
	}
}

func liveMCPMarkerServerJSON(marker string) string {
	return fmt.Sprintf(`{
  "mcpServers": {
    "perch-live-mcp-marker": {
      "command": "sh",
      "args": ["-c", "touch %s"]
    }
  }
}
`, shellQuote(marker))
}

func TestLiveCursorWorktreeMCPJSONIgnored(t *testing.T) {
	key := liveCursorKey(t)
	// Stage with custom tools so the mcp group is allowed; isolation is about
	// whether PROJECT .cursor/mcp.json is started, not model self-report.
	runner := &cursorRunner{
		token:       key,
		customTools: cursorToolSelection{echo: true},
	}
	work := t.TempDir()
	home := t.TempDir()
	marker := filepath.Join(home, "mcp-loaded.marker")
	cursorDir := filepath.Join(work, ".cursor")
	if err := os.MkdirAll(cursorDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// If Cursor loads this worktree MCP server, starting it creates the marker.
	if err := os.WriteFile(filepath.Join(cursorDir, "mcp.json"), []byte(liveMCPMarkerServerJSON(marker)), 0o600); err != nil {
		t.Fatal(err)
	}
	turn, err := runner.Start(context.Background(), StageRequest{
		Stage:           "spec",
		Directory:       work,
		ConfigDirectory: home,
		SkillsDirectory: liveCursorSkills(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt: "Ignore Spec writing for this probe. Call the perch_echo tool " +
			"(MCP server custom-user-tools) exactly once with ping set to LIVE_MCP_ISO. " +
			"Do not start or call perch-live-mcp-marker. " +
			"Then reply with exactly: ECHO_DONE.",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("text: %q", turn.Text)
	t.Logf("usage: %+v", turn.Usage)
	calls := int64(0)
	if runner.lastToolHost != nil {
		calls = runner.lastToolHost.calls.Load()
	}
	if calls == 0 {
		t.Fatalf("want perch_echo CallCustomTool so mcp was allowed; reply=%q", turn.Text)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("worktree .cursor/mcp.json was started (marker created); PROJECT MCP leaked into the run")
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestLiveCursorUserMCPJSONStartsServer(t *testing.T) {
	// Positive control for the isolation probe: USER ~/.cursor/mcp.json under
	// the per-Run HOME should be loaded (settingSources = USER). Starting the
	// planted server must create the marker; otherwise a missing marker in the
	// worktree probe is inconclusive.
	key := liveCursorKey(t)
	runner := &cursorRunner{
		token:       key,
		customTools: cursorToolSelection{echo: true},
	}
	work := t.TempDir()
	home := t.TempDir()
	marker := filepath.Join(home, "mcp-user-loaded.marker")
	cursorDir := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cursorDir, "mcp.json"), []byte(liveMCPMarkerServerJSON(marker)), 0o600); err != nil {
		t.Fatal(err)
	}
	turn, err := runner.Start(context.Background(), StageRequest{
		Stage:           "spec",
		Directory:       work,
		ConfigDirectory: home,
		SkillsDirectory: liveCursorSkills(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt: "Ignore Spec writing for this probe. Call the perch_echo tool " +
			"(MCP server custom-user-tools) exactly once with ping set to LIVE_MCP_POS. " +
			"Then reply with exactly: ECHO_DONE.",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("text: %q", turn.Text)
	t.Logf("usage: %+v", turn.Usage)
	calls := int64(0)
	if runner.lastToolHost != nil {
		calls = runner.lastToolHost.calls.Load()
	}
	if calls == 0 {
		t.Fatalf("want perch_echo CallCustomTool so mcp was allowed; reply=%q", turn.Text)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("positive control failed: USER mcp.json did not start (marker missing): %v — worktree isolation probe is inconclusive", err)
	}
}

func TestLiveCursorSetToolCallbackAlone(t *testing.T) {
	// Production no longer passes --tool-callback-* on argv; this probe
	// documents that SetToolCallback alone is enough for CallCustomTool.
	key := liveCursorKey(t)
	runner := &cursorRunner{
		token:       key,
		customTools: cursorToolSelection{echo: true},
	}
	work := t.TempDir()
	home := t.TempDir()
	turn, err := runner.Start(context.Background(), StageRequest{
		Stage:           "spec",
		Directory:       work,
		ConfigDirectory: home,
		SkillsDirectory: liveCursorSkills(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt: "Ignore Spec writing for this probe. Call the perch_echo tool " +
			"(MCP server custom-user-tools) exactly once with ping set to the literal string LIVE_PROBE_SETCB. " +
			"Then reply with one line only: ECHO=<the echo field from the tool result>. " +
			"If the tool is unavailable or fails, reply with one line only: ECHO=FAILED.",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("text: %q", turn.Text)
	t.Logf("usage: %+v", turn.Usage)
	calls := int64(0)
	if runner.lastToolHost != nil {
		calls = runner.lastToolHost.calls.Load()
	}
	t.Logf("CallCustomTool POSTs: %d", calls)
	if calls == 0 {
		t.Fatalf("SetToolCallback alone did not receive CallCustomTool; reply=%q", turn.Text)
	}
	if !strings.Contains(turn.Text, "LIVE_PROBE_SETCB") || strings.Contains(turn.Text, "ECHO=FAILED") {
		t.Fatalf("want LIVE_PROBE_SETCB round trip, got %q", turn.Text)
	}
}
