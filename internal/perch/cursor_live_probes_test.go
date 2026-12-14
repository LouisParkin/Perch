package perch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
