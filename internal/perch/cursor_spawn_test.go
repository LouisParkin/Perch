package perch

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestWaitBridgeReadyReadsURLAndAuthTokenFile(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "auth-token")
	if err := os.WriteFile(tokenPath, []byte("ready-bearer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	payload := fmt.Sprintf(
		`cursor-sdk-bridge ready {"schemaVersion":1,"transport":"tcp","protocol":"connect","url":"http://127.0.0.1:43581","authTokenFile":%q}`+"\n",
		tokenPath,
	)
	ready, err := waitBridgeReady(context.Background(), strings.NewReader("boot\n"+payload), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if ready.URL != "http://127.0.0.1:43581" {
		t.Fatalf("want URL, got %q", ready.URL)
	}
	if ready.AuthTokenFile != tokenPath {
		t.Fatalf("want authTokenFile %q, got %q", tokenPath, ready.AuthTokenFile)
	}
}

func TestWaitBridgeReadyTimesOut(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	go func() {
		_, _ = io.WriteString(w, "still starting\n")
		// Leave the pipe open so the scanner does not see EOF before the timeout.
	}()
	_, err := waitBridgeReady(context.Background(), r, 20*time.Millisecond)
	_ = w.Close()
	if err == nil || !strings.Contains(err.Error(), "ready timeout") {
		t.Fatalf("want ready timeout, got %v", err)
	}
}

func TestStartBridgeSessionReadsBearerFromAuthTokenFile(t *testing.T) {
	home := t.TempDir()
	binary := writeFakeBridgeScript(t, "http://127.0.0.1:9", "spawn-bearer")
	session, err := startBridgeSession(context.Background(), binary, t.TempDir(),
		filepath.Join(home, "state"), home, "api-key")
	if err != nil {
		t.Fatal(err)
	}
	defer session.Stop(context.Background())
	if session.baseURL != "http://127.0.0.1:9" {
		t.Fatalf("want base URL from ready line, got %q", session.baseURL)
	}
	if session.bridgeAuth != "spawn-bearer" {
		t.Fatalf("want bearer from authTokenFile, got %q", session.bridgeAuth)
	}
}

func TestStartBridgeSessionRejectsEmptyAuthTokenFile(t *testing.T) {
	home := t.TempDir()
	binary := writeFakeBridgeScript(t, "http://127.0.0.1:9", "")
	_, err := startBridgeSession(context.Background(), binary, t.TempDir(),
		filepath.Join(home, "state"), home, "api-key")
	if err == nil || !strings.Contains(err.Error(), "auth token file is empty") {
		t.Fatalf("want empty token failure, got %v", err)
	}
	assertBridgeProcessStopped(t, home)
}

func TestEnsureBridgeInstallsPinnedArchive(t *testing.T) {
	platform := bridgePlatform()
	if platform == "" {
		t.Skip("no bridge archive for this GOOS/GOARCH")
	}
	archive := bridgeTestArchive(t, "#!/bin/sh\necho ok\n")
	sum := sha256.Sum256(archive)
	digest := hex.EncodeToString(sum[:])

	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		want := "/v-test/cursor-sdk-bridge-standalone-" + platform + ".tar.gz"
		if r.URL.Path != want {
			http.NotFound(w, r)
			return
		}
		w.Write(archive)
	}))
	defer srv.Close()

	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	pin := BridgeRelease{
		URL: srv.URL,
		Tag: "v-test",
		Assets: map[string]string{
			platform: digest,
		},
	}
	binary, err := ensureBridge(context.Background(), pin, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(binary); err != nil {
		t.Fatal(err)
	}
	if hits != 1 {
		t.Fatalf("want one download, got %d", hits)
	}
	markerPath := filepath.Join(filepath.Dir(filepath.Dir(binary)), bridgeMarker)
	raw, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	var marker bridgeMarkerFile
	if err := json.Unmarshal(raw, &marker); err != nil {
		t.Fatal(err)
	}
	if marker.URL != pin.URL {
		t.Fatalf("install marker URL: want %q, got %q", pin.URL, marker.URL)
	}
	if marker.Repository != bridgeRepository {
		t.Fatalf("install marker repository: want %q, got %q", bridgeRepository, marker.Repository)
	}
	if marker.SHA256 != digest {
		t.Fatalf("install marker SHA256: want %q, got %q", digest, marker.SHA256)
	}
	again, err := ensureBridge(context.Background(), pin, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if again != binary {
		t.Fatalf("want cached binary %q, got %q", binary, again)
	}
	if hits != 1 {
		t.Fatalf("want cache hit with no second download, got %d hits", hits)
	}
}

func TestEnsureBridgeRejectsTamperedArchive(t *testing.T) {
	platform := bridgePlatform()
	if platform == "" {
		t.Skip("no bridge archive for this GOOS/GOARCH")
	}
	archive := bridgeTestArchive(t, "#!/bin/sh\necho tampered\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write(archive)
	}))
	defer srv.Close()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	pin := BridgeRelease{
		URL: srv.URL,
		Tag: "v-tamper",
		Assets: map[string]string{
			platform: strings.Repeat("a", 64),
		},
	}
	_, err := ensureBridge(context.Background(), pin, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "does not match the pinned") {
		t.Fatalf("want SHA256 mismatch, got %v", err)
	}
}

func TestCursorRunnerSpawnsBridgeAndUsesReadyBearer(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireBridgeAuth = "spawn-bearer"
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	home := t.TempDir()
	skills := cursorTestSkills(t)
	binary := writeFakeBridgeScript(t, srv.URL, "spawn-bearer")
	runner := &cursorRunner{
		token:        "api-key",
		bridgeBinary: binary,
	}
	turn, err := runner.Start(context.Background(), StageRequest{
		Stage:           "rate",
		Directory:       t.TempDir(),
		ConfigDirectory: home,
		SkillsDirectory: skills,
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:          "Rate.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !turn.Done {
		t.Fatal("want Done")
	}
	if runner.baseURL != srv.URL {
		t.Fatalf("want runner baseURL from ready line, got %q", runner.baseURL)
	}
	if runner.bridgeAuth != "spawn-bearer" {
		t.Fatalf("want runner bridgeAuth from file, got %q", runner.bridgeAuth)
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor", "skills", "grilling", "SKILL.md")); err != nil {
		t.Fatalf("want Skills materialized under HOME: %v", err)
	}
	assertBridgeProcessStopped(t, home)
}

func TestCursorRunnerStopsBridgeAfterFailedCall(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireBridgeAuth = "spawn-bearer"
	bridge.failCreate = "create failed"
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	home := t.TempDir()
	binary := writeFakeBridgeScript(t, srv.URL, "spawn-bearer")
	runner := &cursorRunner{
		token:        "api-key",
		bridgeBinary: binary,
	}
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:           "rate",
		Directory:       t.TempDir(),
		ConfigDirectory: home,
		SkillsDirectory: cursorTestSkills(t),
		Cloud:           CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:          "Rate.",
	})
	if err == nil || !strings.Contains(err.Error(), "CreateAgent") {
		t.Fatalf("want CreateAgent failure, got %v", err)
	}
	assertBridgeProcessStopped(t, home)
}

func cursorTestSkills(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeListedSkills(t, root, map[string]string{
		"skills/productivity/grilling": "# grilling\n",
	})
	return root
}

// writeFakeBridgeScript installs a long-lived fake bridge that records its pid,
// traps INT/TERM into HOME/bridge.stopped, and prints a ready line for url.
// Ready goes through printf (builtin) and the keep-alive is "sleep & wait $!" so
// a trapped SIGINT is not dropped when /bin/sh is bash (dash is fine either way).
func writeFakeBridgeScript(t *testing.T, url, bearer string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "fake-bridge")
	// Escaped quotes: the shell double-quoted printf argument must survive
	// bash/dash, then expand $token, then print valid ready-line JSON.
	ready := `cursor-sdk-bridge ready {\"schemaVersion\":1,\"transport\":\"tcp\",\"protocol\":\"connect\",\"url\":\"` + url + `\",\"authTokenFile\":\"$token\",\"host\":\"127.0.0.1\",\"port\":1}`
	script := "#!/bin/sh\n" +
		"echo $$ > \"$HOME/bridge.pid\"\n" +
		"trap 'echo stopped > \"$HOME/bridge.stopped\"; exit 0' INT TERM\n" +
		"token=\"$TMPDIR/auth-token\"\n" +
		"printf '%s' '" + bearer + "' > \"$token\"\n" +
		"printf '%s\\n' \"" + ready + "\" >&2\n" +
		"while true; do sleep 60 & wait $!; done\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return binary
}

func assertBridgeProcessStopped(t *testing.T, home string) {
	t.Helper()
	stopped := filepath.Join(home, "bridge.stopped")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(stopped); err == nil && strings.TrimSpace(string(data)) == "stopped" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if data, err := os.ReadFile(stopped); err != nil || strings.TrimSpace(string(data)) != "stopped" {
		t.Fatalf("bridge did not write stop marker under %s: %v", stopped, err)
	}
	pidData, err := os.ReadFile(filepath.Join(home, "bridge.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidData)))
	if err != nil || pid <= 0 {
		t.Fatalf("bad bridge pid %q: %v", pidData, err)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("bridge process %d still running after Stop", pid)
	}
}

func bridgeTestArchive(t *testing.T, script string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, entry := range []struct {
		name string
		mode int64
		body string
		dir  bool
	}{
		{name: "bin/", mode: 0755, dir: true},
		{name: "bin/cursor-sdk-bridge", mode: 0755, body: script},
		{name: "manifest.json", mode: 0644, body: `{"bridgeVersion":"test"}`},
	} {
		hdr := &tar.Header{Name: entry.name, Mode: entry.mode}
		if entry.dir {
			hdr.Typeflag = tar.TypeDir
		} else {
			hdr.Typeflag = tar.TypeReg
			hdr.Size = int64(len(entry.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if !entry.dir {
			if _, err := io.WriteString(tw, entry.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
