package perch_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

func TestRunStartSnapshotsEachLocalEndpointTier(t *testing.T) {
	clock := &steppedClock{now: time.Unix(100, 0)}
	general := newColibri(t, clock)
	general.model, general.context, general.prefill, general.decode = "qwen36-35b", 65536, 160, 8
	coder := newColibri(t, clock)
	coder.model, coder.context, coder.prefill, coder.decode = "qwen3-coder-30b", 131072, 2000, 50

	root := t.TempDir()
	config := filepath.Join(root, "config.toml")
	t.Setenv("PERCH_TEST_API_KEY", "sk-ant-test-private-value")
	write(t, config, leaseCloud+fmt.Sprintf(`
[local.endpoints.general]
mode = "external"
url = %q
allow_plain_http = true

[local.endpoints.coder]
mode = "external"
url = %q
allow_plain_http = true

[local.slots.general]
model = "qwen36-35b"
endpoint = "general"

[local.slots.coder]
model = "qwen3-coder-30b"
endpoint = "coder"
`, general.url, coder.url))

	terminal := &scriptedTerminal{}
	tier, err := perch.OpenRunTier(context.Background(), perch.Options{ConfigFile: config, Terminal: terminal, Clock: clock}, "")
	if tier != nil {
		t.Cleanup(func() { tier.Close(context.Background()) })
	}
	if err != nil {
		t.Fatal(err)
	}
	out := terminal.output.String()
	for _, want := range []string{
		`Local endpoint "general":`,
		`Local endpoint "coder":`,
		"Tier light",
		"Tier full",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("start output missing %q:\n%s", want, out)
		}
	}
	rGeneral := tier.Routing()
	rCoder := tier.RoutingImplement()
	if rGeneral.Tier != "light" || rCoder.Tier != "full" {
		t.Fatalf("want light general and full coder routing, got %+v / %+v", rGeneral, rCoder)
	}
	if !strings.Contains(tier.State(), `"local_endpoints"`) {
		t.Fatalf("state should snapshot each endpoint:\n%s", tier.State())
	}
}

func TestResumeAfterUnavailableLocalEndpointDoesNotReportLoss(t *testing.T) {
	// Unreachable external URL at start: legacy single Local → Local nil, Tier cloud-only.
	root := t.TempDir()
	config := filepath.Join(root, "config.toml")
	t.Setenv("PERCH_TEST_API_KEY", "sk-ant-test-private-value")
	write(t, config, leaseCloud+`
[local]
mode = "external"
url = "http://127.0.0.1:1"
allow_plain_http = true
`)
	terminal := &scriptedTerminal{}
	tier, err := perch.OpenRunTier(context.Background(), perch.Options{
		ConfigFile: config, Terminal: terminal, Clock: &steppedClock{now: time.Unix(100, 0)},
	}, "")
	if tier != nil {
		t.Cleanup(func() { tier.Close(context.Background()) })
	}
	if err != nil {
		t.Fatal(err)
	}
	state := tier.State()
	if strings.Contains(state, `"local":{`) && !strings.Contains(state, `"local":null`) {
		// Prefer nil Local; tolerate omitted field.
		if strings.Contains(state, `"model"`) || strings.Contains(state, `"unavailable"`) {
			t.Fatalf("unavailable start should leave Local unset, got:\n%s", state)
		}
	}
	terminal2 := &scriptedTerminal{}
	tier2, err := perch.OpenRunTier(context.Background(), perch.Options{
		ConfigFile: config, Terminal: terminal2, Clock: &steppedClock{now: time.Unix(200, 0)},
	}, state)
	if tier2 != nil {
		t.Cleanup(func() { tier2.Close(context.Background()) })
	}
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(terminal2.output.String(), "became unavailable") {
		t.Fatalf("resume must not report a loss for an endpoint never held:\n%s", terminal2.output.String())
	}
}

func TestLocalSlotRoutingUsesServedModelNotConfigModel(t *testing.T) {
	clock := &steppedClock{now: time.Unix(100, 0)}
	ep := newColibri(t, clock)
	ep.model, ep.context, ep.prefill, ep.decode = "qwen36-35b", 65536, 2000, 50

	root := t.TempDir()
	config := filepath.Join(root, "config.toml")
	t.Setenv("PERCH_TEST_API_KEY", "sk-ant-test-private-value")
	write(t, config, leaseCloud+fmt.Sprintf(`
[local.endpoints.box]
mode = "external"
url = %q
allow_plain_http = true

[local.slots.general]
model = "qwen36-35b"
endpoint = "box"

[local.slots.coder]
model = "qwen3-coder-30b"
endpoint = "box"
`, ep.url))

	terminal := &scriptedTerminal{}
	tier, err := perch.OpenRunTier(context.Background(), perch.Options{ConfigFile: config, Terminal: terminal, Clock: clock}, "")
	if tier != nil {
		t.Cleanup(func() { tier.Close(context.Background()) })
	}
	if err != nil {
		t.Fatal(err)
	}
	impl := tier.RoutingImplement()
	if impl.Model != "qwen36-35b" {
		t.Fatalf("want served model qwen36-35b for routing (#55), got %q", impl.Model)
	}
	if impl.Model == "qwen3-coder-30b" {
		t.Fatal("config coder model must not override the served model before managed swap exists")
	}
}
