package perch

import (
	"context"
	"os"
	"strings"
	"testing"
)

// TestLiveCursorRate runs a real rate call against an externally started
// Cursor SDK bridge. Requires:
//
//	PERCH_LIVE_CURSOR=1
//	CURSOR_API_KEY
//	PERCH_LIVE_CURSOR_BRIDGE_TOKEN  (contents of the bridge ready authTokenFile)
//	optional PERCH_LIVE_CURSOR_URL  (default http://127.0.0.1:43581)
//
// Start the bridge yourself first, e.g.:
//
//	cursor-sdk-bridge --port 43581 --workspace <dir> --state-root <dir>
//
// It costs real plan usage. Skip it in normal CI.
func TestLiveCursorRate(t *testing.T) {
	if os.Getenv("PERCH_LIVE_CURSOR") != "1" {
		t.Skip("set PERCH_LIVE_CURSOR=1 and CURSOR_API_KEY to run")
	}
	token := os.Getenv("CURSOR_API_KEY")
	if token == "" {
		t.Fatal("CURSOR_API_KEY must be set")
	}
	bridgeAuth := os.Getenv("PERCH_LIVE_CURSOR_BRIDGE_TOKEN")
	if bridgeAuth == "" {
		t.Fatal("PERCH_LIVE_CURSOR_BRIDGE_TOKEN must be set to the bridge ready-line auth token")
	}
	baseURL := os.Getenv("PERCH_LIVE_CURSOR_URL")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:43581"
	}

	runner := &cursorRunner{
		baseURL:    baseURL,
		token:      token,
		bridgeAuth: bridgeAuth,
	}
	dir := t.TempDir()
	request := StageRequest{
		Stage:     "rate",
		Directory: dir,
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5", APIKeyEnv: "CURSOR_API_KEY"},
		Prompt: `Rate the single Ticket in the prompt for routing, using the
rubric given there. Reply with exactly one line, "easy: <reason>",
"medium: <reason>" or "hard: <reason>", and nothing else. Use no tools.

Ticket: Add a health check endpoint that returns 200 OK.
Rubric: easy = one file, no concurrency; medium = multiple files or moderate logic; hard = concurrency, security, or large refactor.`,
	}

	turn, err := runner.Start(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("text: %q", turn.Text)
	t.Logf("usage: %+v", turn.Usage)
	t.Logf("done: %v session: %s", turn.Done, turn.SessionID)
	if !turn.Done {
		t.Fatal("want Done=true")
	}
	if turn.Usage == (Usage{}) {
		t.Fatal("want non-empty usage")
	}
	line := strings.TrimSpace(strings.Split(turn.Text, "\n")[0])
	if !strings.HasPrefix(line, "easy:") && !strings.HasPrefix(line, "medium:") && !strings.HasPrefix(line, "hard:") {
		t.Fatalf("want easy|medium|hard rating line, got %q", line)
	}
}
