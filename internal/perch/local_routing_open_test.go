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
