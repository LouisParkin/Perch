package perch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVerifyCredentialsAcceptsCursorAPIKey(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireBridgeAuth = "init-bearer"
	bridge.requireAPIKey = "cursor-init-key"
	srv := httptest.NewServer(bridge.handler())
	t.Cleanup(srv.Close)

	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv("CURSOR_API_KEY", "cursor-init-key")
	pin := cursorInitTestPin(t, srv.URL, "init-bearer")

	config := machineConfig{
		Slots: map[string]slotSettings{
			"frontier":  {Model: "composer-2.5"},
			"workhorse": {Model: "composer-2.5"},
			"fast":      {Model: "composer-2.5", Fast: true},
		},
	}
	config.Cloud.Auth = "cursor-api-key"
	config.Cloud.APIKeyEnv = "CURSOR_API_KEY"

	status, err := verifyCredentials(context.Background(), config, Options{
		BridgeRelease: &pin, DownloadTimeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if status != "Cursor API key from CURSOR_API_KEY: accepted" {
		t.Fatalf("status: %q", status)
	}
	if _, err := os.Stat(filepath.Join(data, "perch", "cursor-sdk-bridge", pin.Tag, "bin", "cursor-sdk-bridge")); err != nil {
		t.Fatalf("want bridge installed under XDG_DATA_HOME/perch: %v", err)
	}
}

func TestVerifyCredentialsReportsRejectedCursorAPIKey(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireBridgeAuth = "init-bearer"
	bridge.requireAPIKey = "cursor-init-key"
	bridge.failMe = "unauthorized"
	srv := httptest.NewServer(bridge.handler())
	t.Cleanup(srv.Close)

	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("CURSOR_API_KEY", "cursor-init-key")
	pin := cursorInitTestPin(t, srv.URL, "init-bearer")

	config := machineConfig{
		Slots: map[string]slotSettings{"frontier": {Model: "composer-2.5"}},
	}
	config.Cloud.Auth = "cursor-api-key"
	config.Cloud.APIKeyEnv = "CURSOR_API_KEY"

	_, err := verifyCredentials(context.Background(), config, Options{
		BridgeRelease: &pin, DownloadTimeout: time.Minute,
	})
	if err == nil || !strings.Contains(err.Error(), "rejected the API key from CURSOR_API_KEY") {
		t.Fatalf("want rejected key, got %v", err)
	}
	if strings.Contains(err.Error(), "cursor-init-key") {
		t.Fatal("error contains the API key")
	}
}

func TestVerifyCredentialsReportsMissingCursorSlotModel(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireBridgeAuth = "init-bearer"
	bridge.requireAPIKey = "cursor-init-key"
	srv := httptest.NewServer(bridge.handler())
	t.Cleanup(srv.Close)

	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("CURSOR_API_KEY", "cursor-init-key")
	pin := cursorInitTestPin(t, srv.URL, "init-bearer")

	config := machineConfig{
		Slots: map[string]slotSettings{"frontier": {Model: "not-in-catalog"}},
	}
	config.Cloud.Auth = "cursor-api-key"
	config.Cloud.APIKeyEnv = "CURSOR_API_KEY"

	_, err := verifyCredentials(context.Background(), config, Options{
		BridgeRelease: &pin, DownloadTimeout: time.Minute,
	})
	if err == nil || !strings.Contains(err.Error(), "not-in-catalog") {
		t.Fatalf("want missing model, got %v", err)
	}
}

func cursorInitTestPin(t *testing.T, bridgeURL, bearer string) BridgeRelease {
	t.Helper()
	platform := bridgePlatform()
	if platform == "" {
		t.Skip("no bridge archive for this GOOS/GOARCH")
	}
	archive := bridgeTestArchive(t, fakeBridgeScript(bridgeURL, bearer))
	sum := sha256.Sum256(archive)
	digest := hex.EncodeToString(sum[:])
	want := "/v-init-test/cursor-sdk-bridge-standalone-" + platform + ".tar.gz"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != want {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(archive)
	}))
	t.Cleanup(srv.Close)
	return BridgeRelease{
		URL: srv.URL,
		Tag: "v-init-test",
		Assets: map[string]string{
			platform: digest,
		},
	}
}

func fakeBridgeScript(url, bearer string) string {
	ready := `cursor-sdk-bridge ready {\"schemaVersion\":1,\"transport\":\"tcp\",\"protocol\":\"connect\",\"url\":\"` + url + `\",\"authTokenFile\":\"$token\",\"host\":\"127.0.0.1\",\"port\":1}`
	return "#!/bin/sh\n" +
		"echo $$ > \"$HOME/bridge.pid\"\n" +
		"trap 'echo stopped > \"$HOME/bridge.stopped\"; exit 0' INT TERM\n" +
		"token=\"$TMPDIR/auth-token\"\n" +
		"printf '%s' '" + bearer + "' > \"$token\"\n" +
		"printf '%s\\n' \"" + ready + "\" >&2\n" +
		"while true; do sleep 60 & wait $!; done\n"
}
