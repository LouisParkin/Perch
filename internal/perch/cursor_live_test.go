package perch

import (
	"context"
	"os"
	"testing"
)

// TestLiveCursorRate runs a real rate call against the Cursor backend.
// It requires PERCH_LIVE_CURSOR=1 and CURSOR_API_KEY set, and costs real
// tokens. Skip it in normal CI.
func TestLiveCursorRate(t *testing.T) {
	if os.Getenv("PERCH_LIVE_CURSOR") != "1" {
		t.Skip("set PERCH_LIVE_CURSOR=1 and CURSOR_API_KEY to run")
	}
	token := os.Getenv("CURSOR_API_KEY")
	if token == "" {
		t.Fatal("CURSOR_API_KEY must be set")
	}

	runner := &cursorRunner{
		baseURL: "http://127.0.0.1:43581",
		token:   token,
	}
	request := StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt: `<perch-steering>
Rate the single Ticket in the prompt for routing, using the
rubric given there. Reply with exactly one line, "easy: <reason>",
"medium: <reason>" or "hard: <reason>", and nothing else. Use no tools.
</perch-steering>

Ticket: Add a health check endpoint that returns 200 OK.
Rubric: easy = one file, no concurrency; medium = multiple files or moderate logic; hard = concurrency, security, or large refactor.`,
	}

	turn, err := runner.Start(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("text: %q", turn.Text)
	t.Logf("usage: %+v", turn.Usage)
	if !turn.Done {
		t.Fatal("want Done=true")
	}
}
