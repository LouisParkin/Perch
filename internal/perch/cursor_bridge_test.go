package perch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyBridgeArchiveSHA256RejectsWrongDigest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bridge.tar.gz")
	if err := os.WriteFile(path, []byte("not-the-pinned-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("the-real-pin"))
	pin := BridgeRelease{
		URL: "https://example.test/sdk-bridge/releases/download",
		Tag: "v1.5.5",
		Assets: map[string]string{
			"linux-x64": hex.EncodeToString(sum[:]),
		},
	}
	err := verifyBridgeArchiveSHA256(path, pin, "linux-x64")
	if err == nil || !strings.Contains(err.Error(), "does not match the pinned") {
		t.Fatalf("want SHA256 mismatch, got %v", err)
	}
}

func TestVerifyBridgeArchiveSHA256AcceptsPinnedDigest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bridge.tar.gz")
	body := []byte("pinned-bridge-archive")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	pin := BridgeRelease{
		Tag: "v1.5.5",
		Assets: map[string]string{
			"linux-x64": hex.EncodeToString(sum[:]),
		},
	}
	if err := verifyBridgeArchiveSHA256(path, pin, "linux-x64"); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyBridgeArchiveSHA256RejectsEmptyPin(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bridge.tar.gz")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	pin := BridgeRelease{Tag: "v1.5.5", Assets: map[string]string{"linux-x64": ""}}
	err := verifyBridgeArchiveSHA256(path, pin, "linux-x64")
	if err == nil || !strings.Contains(err.Error(), "no SHA256 pin") {
		t.Fatalf("want empty-pin failure, got %v", err)
	}
}

func TestParseBridgeReadyLineRejectsMissingAuthTokenFile(t *testing.T) {
	line := `cursor-sdk-bridge ready {"schemaVersion":1,"transport":"tcp","protocol":"connect","url":"http://127.0.0.1:1"}`
	_, err := parseBridgeReadyLine(line)
	if err == nil || !strings.Contains(err.Error(), "authTokenFile") {
		t.Fatalf("want authTokenFile error, got %v", err)
	}
}

func TestParseBridgeReadyLineRejectsWrongSchema(t *testing.T) {
	line := `cursor-sdk-bridge ready {"schemaVersion":2,"transport":"tcp","protocol":"connect","url":"http://127.0.0.1:1"}`
	_, err := parseBridgeReadyLine(line)
	if err == nil || !strings.Contains(err.Error(), "schemaVersion") {
		t.Fatalf("want schemaVersion error, got %v", err)
	}
}

func TestParseBridgeReadyLineRejectsWrongTransportOrProtocol(t *testing.T) {
	for _, line := range []string{
		`cursor-sdk-bridge ready {"schemaVersion":1,"transport":"unix","protocol":"connect","url":"http://127.0.0.1:1"}`,
		`cursor-sdk-bridge ready {"schemaVersion":1,"transport":"tcp","protocol":"grpc","url":"http://127.0.0.1:1"}`,
	} {
		_, err := parseBridgeReadyLine(line)
		if err == nil {
			t.Fatalf("want transport/protocol error for %s", line)
		}
	}
}

func TestParseBridgeReadyLineAcceptsFixture(t *testing.T) {
	data, err := os.ReadFile("../../testdata/fixtures/cursor-spike/ready.json")
	if err != nil {
		t.Fatal(err)
	}
	line := bridgeReadyPrefix + string(data)
	ready, err := parseBridgeReadyLine(line)
	if err != nil {
		t.Fatal(err)
	}
	if ready.URL != "http://127.0.0.1:43581" {
		t.Fatalf("want spike URL, got %q", ready.URL)
	}
}

func TestBridgeEnvIsExactAllowlist(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"LANG=C.UTF-8",
		"TERM=xterm",
		"HOME=/developer/home",
		"TMPDIR=/developer/tmp",
		"CURSOR_API_KEY=parent-key",
		"CURSOR_TRACE=1",
		"ANTHROPIC_API_KEY=sk-ant",
		"ANTHROPIC_BASE_URL=http://evil",
		"CLAUDE_CONFIG_DIR=/developer/claude",
		"CLAUDECODE=1",
		"SECRET=keep-out",
	}
	got := bridgeEnv(base, "/run/home", "/run/tmp", "stage-key")
	want := []string{
		"PATH=/usr/bin",
		"LANG=C.UTF-8",
		"TERM=xterm",
		"HOME=/run/home",
		"TMPDIR=/run/tmp",
		"CURSOR_API_KEY=stage-key",
		"CURSOR_SDK_CLIENT_LANGUAGE=go",
	}
	if len(got) != len(want) {
		t.Fatalf("want %d entries, got %d: %v", len(want), len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("entry %d: want %q, got %q", i, want[i], got[i])
		}
	}
	joined := strings.Join(got, "\n")
	for _, banned := range []string{"ANTHROPIC_", "CLAUDE", "SECRET=", "parent-key", "CURSOR_TRACE"} {
		if strings.Contains(joined, banned) {
			t.Fatalf("env leaked %q: %v", banned, got)
		}
	}
}

func TestBridgeCommandArgsWireWorkspaceAndState(t *testing.T) {
	args := bridgeCommandArgs("/work", "/state", "", "", "")
	if len(args) != 4 || args[0] != "--workspace" || args[1] != "/work" ||
		args[2] != "--state-root" || args[3] != "/state" {
		t.Fatalf("unexpected args: %v", args)
	}
}

type fakeProbeRPC struct {
	version    bridgeVersionInfo
	versionErr error
	meErr      error
	models     []bridgeModel
	modelsErr  error
}

func (f *fakeProbeRPC) getVersion(context.Context) (bridgeVersionInfo, error) {
	return f.version, f.versionErr
}
func (f *fakeProbeRPC) me(context.Context, string) error { return f.meErr }
func (f *fakeProbeRPC) listModels(context.Context, string) ([]bridgeModel, error) {
	return f.models, f.modelsErr
}

func TestProbeBridgeStartupRejectsWrongProtocol(t *testing.T) {
	client := &fakeProbeRPC{
		version: bridgeVersionInfo{ProtocolVersion: "sdk.v0", Capabilities: []string{bridgeCapabilityCreate}},
	}
	err := probeBridgeStartup(context.Background(), client, "k", nil)
	if err == nil || !strings.Contains(err.Error(), "protocol") {
		t.Fatalf("want protocol error, got %v", err)
	}
}

func TestProbeBridgeStartupRejectsMissingCapability(t *testing.T) {
	client := &fakeProbeRPC{
		version: bridgeVersionInfo{ProtocolVersion: bridgeProtocolVersion, Capabilities: []string{"run.observe"}},
	}
	err := probeBridgeStartup(context.Background(), client, "k", nil)
	if err == nil || !strings.Contains(err.Error(), bridgeCapabilityCreate) {
		t.Fatalf("want missing capability error, got %v", err)
	}
}

func TestProbeBridgeStartupRejectsUnauthorizedMe(t *testing.T) {
	client := &fakeProbeRPC{
		version: bridgeVersionInfo{ProtocolVersion: bridgeProtocolVersion, Capabilities: []string{bridgeCapabilityCreate}},
		meErr:   errors.New("unauthorized"),
	}
	err := probeBridgeStartup(context.Background(), client, "k", nil)
	if err == nil || !strings.Contains(err.Error(), "Me") {
		t.Fatalf("want Me error, got %v", err)
	}
}

func TestProbeBridgeStartupRejectsMissingSlotModel(t *testing.T) {
	client := &fakeProbeRPC{
		version: bridgeVersionInfo{ProtocolVersion: bridgeProtocolVersion, Capabilities: []string{bridgeCapabilityCreate}},
		models:  []bridgeModel{{ID: "composer-2.5", Parameters: []bridgeModelParam{{ID: "fast", Values: []string{"false", "true"}}}}},
	}
	err := probeBridgeStartup(context.Background(), client, "k", []CloudSlotConfig{
		{Model: "missing-model"},
	})
	if err == nil || !strings.Contains(err.Error(), "missing-model") {
		t.Fatalf("want missing model error, got %v", err)
	}
}

func TestProbeBridgeStartupRejectsMissingFastParam(t *testing.T) {
	client := &fakeProbeRPC{
		version: bridgeVersionInfo{ProtocolVersion: bridgeProtocolVersion, Capabilities: []string{bridgeCapabilityCreate}},
		models:  []bridgeModel{{ID: "composer-2.5", Parameters: []bridgeModelParam{}}},
	}
	err := probeBridgeStartup(context.Background(), client, "k", []CloudSlotConfig{
		{Model: "composer-2.5", Fast: true},
	})
	if err == nil || !strings.Contains(err.Error(), "fast") {
		t.Fatalf("want fast-param error, got %v", err)
	}
}

func TestProbeBridgeStartupAcceptsFixtureCatalog(t *testing.T) {
	data, err := os.ReadFile("../../testdata/fixtures/cursor-spike/list-models.json")
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Items []bridgeModel `json:"items"`
	}
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatal(err)
	}
	verData, err := os.ReadFile("../../testdata/fixtures/cursor-spike/get-version.json")
	if err != nil {
		t.Fatal(err)
	}
	var ver bridgeVersionInfo
	if err := json.Unmarshal(verData, &ver); err != nil {
		t.Fatal(err)
	}
	client := &fakeProbeRPC{version: ver, models: catalog.Items}
	err = probeBridgeStartup(context.Background(), client, "k", []CloudSlotConfig{
		{Model: "composer-2.5"},
		{Model: "composer-2.5", Fast: true},
		{Model: "claude-opus-5-5"},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestProbeBridgeStartupAgainstHTTPFake(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireAuth("probe-key")
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := fakeCursor(srv.URL, "probe-key", "probe-key")
	err := probeBridgeStartup(context.Background(), runner, "probe-key", []CloudSlotConfig{
		{Model: "composer-2.5", Fast: true},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestProbeBridgeStartupHTTPUnauthorizedMe(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireAuth("probe-key")
	bridge.failMe = "unauthorized"
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := fakeCursor(srv.URL, "probe-key", "probe-key")
	err := probeBridgeStartup(context.Background(), runner, "probe-key", nil)
	if err == nil || !strings.Contains(err.Error(), "Me") {
		t.Fatalf("want Me unauthorized, got %v", err)
	}
}

func TestBridgeEnvUsedBySpawnHelper(t *testing.T) {
	cmd := bridgeProcessCommand(context.Background(), "/bin/true", "/work", "/state", "/state/jsonl",
		"/run/home", "/run/tmp", "k", "", "",
		[]string{"PATH=/bin", "CURSOR_API_KEY=leak", "ANTHROPIC_API_KEY=leak"})
	joined := strings.Join(cmd.Env, "\n")
	if !strings.Contains(joined, "CURSOR_API_KEY=k") {
		t.Fatalf("want stage key in env, got %v", cmd.Env)
	}
	if strings.Contains(joined, "ANTHROPIC_API_KEY") || strings.Contains(joined, "CURSOR_API_KEY=leak") {
		t.Fatalf("inherited secrets in env: %v", cmd.Env)
	}
	if fmt.Sprint(cmd.Args[1:]) != fmt.Sprint(bridgeCommandArgs("/work", "/state", "/state/jsonl", "", "")) {
		t.Fatalf("want bridge args, got %v", cmd.Args)
	}
}

func TestCursorUsageCostComposerFast(t *testing.T) {
	cost, err := cursorUsageCost("composer-2.5", true, Usage{Input: 1_000_000, Output: 1_000_000})
	if err != nil {
		t.Fatal(err)
	}
	// $3 input + $15 output
	if cost < 17.99 || cost > 18.01 {
		t.Fatalf("want ~18, got %v", cost)
	}
}

func TestBridgeParamValsUnmarshalStringAndObjectForms(t *testing.T) {
	var summary bridgeModelParam
	if err := json.Unmarshal([]byte(`{"id":"fast","values":["false","true"]}`), &summary); err != nil {
		t.Fatal(err)
	}
	if len(summary.Values) != 2 || summary.Values[1] != "true" {
		t.Fatalf("summary form: %+v", summary.Values)
	}
	var live bridgeModelParam
	if err := json.Unmarshal([]byte(`{"id":"fast","values":[{"value":"false"},{"value":"true","displayName":"Fast"}]}`), &live); err != nil {
		t.Fatal(err)
	}
	if len(live.Values) != 2 || live.Values[1] != "true" {
		t.Fatalf("live form: %+v", live.Values)
	}
}
