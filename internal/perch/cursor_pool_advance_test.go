package perch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdvanceCursorPoolStickyAndExhaust(t *testing.T) {
	t.Setenv("CURSOR_API_KEY", "k")
	file := writeTestConfig(t, `[cloud]
auth = "cursor-api-key"
api_key_env = "CURSOR_API_KEY"

[slots.frontier]
models = ["composer-2.5", "grok-4.7"]
`)
	config, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	state := &runState{}
	if got := resolveCursorSlot(config, state, "frontier").Model; got != "composer-2.5" {
		t.Fatalf("head: %q", got)
	}
	if err := advanceCursorPool(config, state, "frontier"); err != nil {
		t.Fatal(err)
	}
	if state.CursorPools["frontier"] != 1 {
		t.Fatalf("sticky index: %v", state.CursorPools)
	}
	if got := resolveCursorSlot(config, state, "frontier").Model; got != "grok-4.7" {
		t.Fatalf("after advance: %q", got)
	}
	if err := advanceCursorPool(config, state, "frontier"); !errors.Is(err, errCursorPoolExhausted) {
		t.Fatalf("want exhausted, got %v", err)
	}
}

func TestCursorPoolAdvanceSignal(t *testing.T) {
	if !cursorPoolAdvanceSignal(errors.New("USAGE_LIMIT_EXCEEDED for model")) {
		t.Fatal("want usage limit to advance")
	}
	if !cursorPoolAdvanceSignal(errors.New("connect: 429 Too Many Requests")) {
		t.Fatal("want 429 to advance")
	}
	if cursorPoolAdvanceSignal(errors.New("cursor turn failed: something broke")) {
		t.Fatal("generic ERROR must not advance")
	}
}

func TestStagesRetriesCursorPoolOnAdvance(t *testing.T) {
	t.Setenv("CURSOR_API_KEY", "k")
	// rate on cloud-only routes to fast.
	file := writeTestConfig(t, `[cloud]
auth = "cursor-api-key"
api_key_env = "CURSOR_API_KEY"

[slots.frontier]
model = "claude-opus-5-5"

[slots.fast]
models = ["composer-2.5", "grok-4.7"]
`)
	config, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	f := newStageFixture(t, tierCloudOnly,
		answer{err: fmt.Errorf("%w: USAGE_LIMIT_EXCEEDED", errCursorPoolAdvance)},
		says(`easy: pool advanced`))
	f.config = config
	f.ledger.config = config
	f.stages.config = config

	text, err := f.stages.Short(context.Background(), shortCall{
		stage: "rate", name: "rate-pool", prompt: "Rate this.", maxTokens: 32,
		check: func(string) bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "pool advanced") {
		t.Fatalf("reply: %q", text)
	}
	if len(f.runner.calls) != 2 {
		t.Fatalf("want 2 runner calls, got %d", len(f.runner.calls))
	}
	if f.runner.calls[0].request.Cloud.Model != "composer-2.5" {
		t.Fatalf("first model: %q", f.runner.calls[0].request.Cloud.Model)
	}
	if f.runner.calls[1].request.Cloud.Model != "grok-4.7" {
		t.Fatalf("second model: %q", f.runner.calls[1].request.Cloud.Model)
	}
	if f.state.CursorPools["fast"] != 1 {
		t.Fatalf("sticky: %v", f.state.CursorPools)
	}
	// Each attempt is its own Charge: failed advance attempts still record usage.
	if f.state.Calls != 2 {
		t.Fatalf("want 2 ledger calls, got %d", f.state.Calls)
	}
	if f.state.Usage.Input != 20 || f.state.Usage.Output != 10 {
		t.Fatalf("want both attempts' usage (20/10), got %+v", f.state.Usage)
	}
	data, err := os.ReadFile(filepath.Join(f.runDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var disk runState
	if err := json.Unmarshal(data, &disk); err != nil {
		t.Fatal(err)
	}
	if disk.CursorPools["fast"] != 1 {
		t.Fatalf("state.json sticky after advance: %#v", disk.CursorPools)
	}
}

func TestStagesFailsClosedWhenCursorPoolExhausted(t *testing.T) {
	t.Setenv("CURSOR_API_KEY", "k")
	file := writeTestConfig(t, `[cloud]
auth = "cursor-api-key"
api_key_env = "CURSOR_API_KEY"

[slots.frontier]
model = "claude-opus-5-5"

[slots.fast]
models = ["composer-2.5"]
`)
	config, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	f := newStageFixture(t, tierCloudOnly,
		answer{err: fmt.Errorf("%w: USAGE_LIMIT_EXCEEDED", errCursorPoolAdvance)})
	f.config = config
	f.ledger.config = config
	f.stages.config = config

	_, err = f.stages.Short(context.Background(), shortCall{
		stage: "rate", name: "rate-pool", prompt: "Rate this.", maxTokens: 32,
		check: func(string) bool { return true },
	})
	if err == nil || !errors.Is(err, errCursorPoolExhausted) {
		t.Fatalf("want exhausted, got %v", err)
	}
}

func TestStagesDoesNotAdvancePoolOnSoftFailure(t *testing.T) {
	t.Setenv("CURSOR_API_KEY", "k")
	file := writeTestConfig(t, `[cloud]
auth = "cursor-api-key"
api_key_env = "CURSOR_API_KEY"

[slots.frontier]
model = "claude-opus-5-5"

[slots.fast]
models = ["composer-2.5", "grok-4.7"]
`)
	config, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	f := newStageFixture(t, tierCloudOnly, answer{err: errors.New("cursor turn failed: something broke")})
	f.config = config
	f.ledger.config = config
	f.stages.config = config

	_, err = f.stages.Short(context.Background(), shortCall{
		stage: "rate", name: "rate-pool", prompt: "Rate this.", maxTokens: 32,
		check: func(string) bool { return true },
	})
	if err == nil {
		t.Fatal("want soft failure")
	}
	if len(f.runner.calls) != 1 {
		t.Fatalf("want one call, got %d", len(f.runner.calls))
	}
	if f.state.CursorPools["fast"] != 0 && f.state.CursorPools != nil {
		t.Fatalf("sticky must not advance: %v", f.state.CursorPools)
	}
}

func TestWrapCursorPoolError(t *testing.T) {
	err := wrapCursorPoolError(errors.New("model_not_found: xyz"))
	if !errors.Is(err, errCursorPoolAdvance) {
		t.Fatalf("want advance wrap, got %v", err)
	}
	err = wrapCursorPoolError(errors.New("cursor turn failed: boom"))
	if errors.Is(err, errCursorPoolAdvance) {
		t.Fatal("soft error must not wrap as advance")
	}
}

func TestCursorPoolsRoundTripInRunState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	want := runState{CursorPools: map[string]int{"frontier": 1, "workhorse": 0}}
	if err := saveState(path, want, func(s string) string { return s }); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got runState
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.CursorPools["frontier"] != 1 || got.CursorPools["workhorse"] != 0 {
		t.Fatalf("CursorPools round-trip: %#v", got.CursorPools)
	}
}

func TestLedgerPricesStickyCursorPoolHead(t *testing.T) {
	t.Setenv("CURSOR_API_KEY", "k")
	file := writeTestConfig(t, `[cloud]
auth = "cursor-api-key"
api_key_env = "CURSOR_API_KEY"

[slots.frontier]
model = "claude-opus-5-5"

[slots.workhorse]
models = ["composer-2.5", "grok-4.7"]
`)
	config, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	state := &runState{CursorPools: map[string]int{"workhorse": 1}}
	f := &ledgerFixture{t: t, runDir: t.TempDir(), config: config, cap: 1000,
		clock: &ledgerClock{}, terminal: &scriptedTerminal{}}
	f.open(state)

	// grok-4.7: input=2, output=6 → 1M in + 100K out = 2.6
	_, err = f.ledger.Charge(context.Background(),
		Charge{Stage: "rate", Route: Route{Slot: "workhorse", Label: "workhorse"}, Short: true, Transcript: "rate-sticky"},
		func(float64) (Turn, error) {
			return Turn{Done: true, Usage: Usage{Input: 1_000_000, Output: 100_000}, Transcript: []byte(`{}`)}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if state.Cost < 2.59 || state.Cost > 2.61 {
		t.Fatalf("want grok-4.7 list price ~2.60, got %v", state.Cost)
	}
}
