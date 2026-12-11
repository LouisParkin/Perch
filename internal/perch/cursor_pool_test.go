package perch

import (
	"strings"
	"testing"
)

func TestLoadConfigAcceptsCursorModelsPool(t *testing.T) {
	t.Setenv("CURSOR_API_KEY", "k")
	file := writeTestConfig(t, `[cloud]
auth = "cursor-api-key"
api_key_env = "CURSOR_API_KEY"

[slots.frontier]
models = ["grok-4.7", "claude-opus-5-5"]

[slots.workhorse]
model = "composer-2.5"

[slots.fast]
models = ["composer-2.5"]
fast = true
`)
	config, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := config.slotPool("frontier"); len(got) != 2 || got[0] != "grok-4.7" || got[1] != "claude-opus-5-5" {
		t.Fatalf("frontier pool: %v", got)
	}
	if got := config.slot("frontier").Model; got != "grok-4.7" {
		t.Fatalf("frontier head: %q", got)
	}
	if got := config.slot("workhorse").Model; got != "composer-2.5" {
		t.Fatalf("workhorse: %q", got)
	}
	fast := config.slot("fast")
	if fast.Model != "composer-2.5" || !fast.Fast {
		t.Fatalf("fast: %+v", fast)
	}
}

func TestLoadConfigRejectsCursorAutoInPool(t *testing.T) {
	t.Setenv("CURSOR_API_KEY", "k")
	file := writeTestConfig(t, `[cloud]
auth = "cursor-api-key"
api_key_env = "CURSOR_API_KEY"

[slots.frontier]
models = ["composer-2.5", "auto"]
`)
	_, err := loadConfig(file)
	if err == nil || !strings.Contains(err.Error(), "auto") {
		t.Fatalf("want auto rejected, got %v", err)
	}
}

func TestLoadConfigRejectsEmptyCursorPool(t *testing.T) {
	t.Setenv("CURSOR_API_KEY", "k")
	file := writeTestConfig(t, `[cloud]
auth = "cursor-api-key"
api_key_env = "CURSOR_API_KEY"

[slots.frontier]
models = []
`)
	_, err := loadConfig(file)
	if err == nil || !strings.Contains(err.Error(), "frontier") {
		t.Fatalf("want empty pool rejected, got %v", err)
	}
}

func TestLoadConfigRejectsModelsOnAPIKeyAuth(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "k")
	file := writeTestConfig(t, `[cloud]
auth = "api-key"
api_key_env = "ANTHROPIC_API_KEY"

[slots.frontier]
model = "claude-opus-5-5"
models = ["claude-opus-5-5", "claude-sonnet-5-5"]
`)
	_, err := loadConfig(file)
	if err == nil || !strings.Contains(err.Error(), "models") {
		t.Fatalf("want models rejected for api-key, got %v", err)
	}
}

func TestSlotAtUsesStickyIndex(t *testing.T) {
	t.Setenv("CURSOR_API_KEY", "k")
	file := writeTestConfig(t, `[cloud]
auth = "cursor-api-key"
api_key_env = "CURSOR_API_KEY"

[slots.frontier]
models = ["grok-4.7", "claude-opus-5-5"]
`)
	config, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := config.slotAt("frontier", 1).Model; got != "claude-opus-5-5" {
		t.Fatalf("sticky head: %q", got)
	}
}

func TestRequirePricesCoversEveryCursorPoolMember(t *testing.T) {
	t.Setenv("CURSOR_API_KEY", "k")
	file := writeTestConfig(t, `[cloud]
auth = "cursor-api-key"
api_key_env = "CURSOR_API_KEY"

[slots.frontier]
models = ["composer-2.5", "unknown-cursor-model"]
`)
	config, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	err = config.requirePrices()
	if err == nil || !strings.Contains(err.Error(), "unknown-cursor-model") && !strings.Contains(err.Error(), "input_price") {
		t.Fatalf("want unpriced pool member reported, got %v", err)
	}
}
