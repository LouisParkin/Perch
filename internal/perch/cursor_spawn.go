package perch

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	bridgeMarker          = ".perch-bridge.json"
	maxBridgeArchiveBytes = 256 << 20
	maxBridgeTreeBytes    = 512 << 20
	bridgeReadyTimeout    = 60 * time.Second
	bridgeShutdownGrace   = 5 * time.Second
)

type bridgeMarkerFile struct {
	// Repository is the owner/name the archive was downloaded from.
	Repository string `json:"repository"`
	// URL is the release download prefix (pin.URL) used for that install.
	URL      string `json:"url"`
	Tag      string `json:"tag"`
	Platform string `json:"platform"`
	SHA256   string `json:"sha256"`
}

// bridgeSession is one spawned bridge process for a Stage call.
type bridgeSession struct {
	baseURL    string
	bridgeAuth string
	cmd        *exec.Cmd
	stderr     io.ReadCloser
	toolHost   *cursorToolHost
	stopOnce   sync.Once
}

func bridgeDirectory(pin BridgeRelease) (string, error) {
	data, err := perchDataDirectory()
	if err != nil {
		return "", err
	}
	return filepath.Join(data, "cursor-sdk-bridge", pin.Tag), nil
}

func bridgeArchiveURL(pin BridgeRelease, platform string) string {
	name := "cursor-sdk-bridge-standalone-" + platform + ".tar.gz"
	return strings.TrimRight(pin.URL, "/") + "/" + pin.Tag + "/" + name
}

// ensureBridge installs the pinned bridge binary unless a verified copy is
// already present. It returns the path to bin/cursor-sdk-bridge.
func ensureBridge(ctx context.Context, pin BridgeRelease, timeout time.Duration) (string, error) {
	platform := bridgePlatform()
	if platform == "" {
		return "", fmt.Errorf("cursor-sdk-bridge has no archive for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	want := pin.Assets[platform]
	if want == "" || !hexSHA256.MatchString(want) {
		return "", fmt.Errorf("cursor-sdk-bridge %s has no SHA256 pin for %s", pin.Tag, platform)
	}
	dir, err := bridgeDirectory(pin)
	if err != nil {
		return "", err
	}
	binary := filepath.Join(dir, "bin", "cursor-sdk-bridge")
	if bridgeVerified(dir, pin, platform, want) {
		return binary, nil
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", err
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	unlock, err := lockInstall(ctx, filepath.Join(parent, ".bridge.lock"), "cursor-sdk-bridge", timeout)
	if err != nil {
		return "", err
	}
	defer unlock()
	if bridgeVerified(dir, pin, platform, want) {
		return binary, nil
	}
	stale, err := filepath.Glob(filepath.Join(parent, ".partial-*"))
	if err != nil {
		return "", err
	}
	for _, leftover := range stale {
		if err := os.RemoveAll(leftover); err != nil {
			return "", err
		}
	}
	staging, err := os.MkdirTemp(parent, ".partial-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging)
	archive := filepath.Join(staging, "archive.tar.gz")
	downloadCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	digest, err := download(downloadCtx, bridgeArchiveURL(pin, platform), archive, maxBridgeArchiveBytes)
	if errors.Is(downloadCtx.Err(), context.DeadlineExceeded) {
		return "", fmt.Errorf("download cursor-sdk-bridge: no complete response within %s", timeout)
	}
	if err != nil {
		return "", fmt.Errorf("download cursor-sdk-bridge: %w", err)
	}
	if digest != want {
		return "", fmt.Errorf("cursor-sdk-bridge archive SHA256 %s does not match the pinned %s; the download was changed or tampered with", digest, want)
	}
	tree := filepath.Join(staging, "tree")
	// Standalone archives lay out bin/ and proto/ at the root (no git-archive top dir).
	if err := extractTree(archive, tree, "cursor-sdk-bridge", false, maxBridgeTreeBytes); err != nil {
		return "", err
	}
	installed := filepath.Join(tree, "bin", "cursor-sdk-bridge")
	if info, err := os.Stat(installed); err != nil || info.IsDir() {
		return "", fmt.Errorf("cursor-sdk-bridge archive has no bin/cursor-sdk-bridge")
	}
	if err := os.Chmod(installed, 0700); err != nil {
		return "", err
	}
	marker, err := json.Marshal(bridgeMarkerFile{
		Repository: bridgeRepository,
		URL:        pin.URL,
		Tag:        pin.Tag,
		Platform:   platform,
		SHA256:     want,
	})
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tree, bridgeMarker), marker, 0600); err != nil {
		return "", err
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.Rename(tree, dir); err != nil {
		return "", err
	}
	return filepath.Join(dir, "bin", "cursor-sdk-bridge"), nil
}

func bridgeVerified(dir string, pin BridgeRelease, platform, wantSHA string) bool {
	data, err := os.ReadFile(filepath.Join(dir, bridgeMarker))
	if err != nil {
		return false
	}
	var marker bridgeMarkerFile
	if json.Unmarshal(data, &marker) != nil {
		return false
	}
	if marker.Tag != pin.Tag || marker.Platform != platform || marker.SHA256 != wantSHA {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, "bin", "cursor-sdk-bridge"))
	return err == nil && !info.IsDir()
}

// startBridgeSession spawns binary, waits for a valid ready line, and reads
// the Connect bearer from authTokenFile. toolCallbackURL is the loopback
// Connect base URL for CallCustomTool (empty skips the flags).
func startBridgeSession(ctx context.Context, binary, workspace, stateRoot, jsonlRoot, home, apiKey, toolCallbackURL, toolCallbackAuth string) (*bridgeSession, error) {
	if binary == "" {
		return nil, fmt.Errorf("cursor-sdk-bridge binary path is empty")
	}
	if toolCallbackURL != "" {
		if err := validateToolCallbackBaseURL(toolCallbackURL); err != nil {
			return nil, err
		}
		if toolCallbackAuth == "" {
			return nil, fmt.Errorf("tool callback auth token is empty")
		}
	}
	tmpdir := filepath.Join(home, "tmp")
	for _, dir := range []string{home, tmpdir, stateRoot, jsonlRoot} {
		if dir == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	cmd := bridgeProcessCommand(ctx, binary, workspace, stateRoot, jsonlRoot, home, tmpdir, apiKey, toolCallbackURL, toolCallbackAuth, os.Environ())
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	// Leave Stdout nil (null device). io.Discard starts a copy goroutine that
	// can keep Wait blocked after the process group is killed.
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start cursor-sdk-bridge: %w", err)
	}
	session := &bridgeSession{cmd: cmd, stderr: stderr}

	ready, err := waitBridgeReady(ctx, stderr, bridgeReadyTimeout)
	if err != nil {
		session.Stop(context.Background())
		return nil, err
	}
	token, err := os.ReadFile(ready.AuthTokenFile)
	if err != nil {
		session.Stop(context.Background())
		return nil, fmt.Errorf("read bridge auth token: %w", err)
	}
	auth := strings.TrimSpace(string(token))
	if auth == "" {
		session.Stop(context.Background())
		return nil, fmt.Errorf("bridge auth token file is empty")
	}
	session.baseURL = ready.URL
	session.bridgeAuth = auth
	go session.drainStderr()
	return session, nil
}

func waitBridgeReady(ctx context.Context, stderr io.Reader, timeout time.Duration) (bridgeReady, error) {
	var ready bridgeReady
	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		scanner := bufio.NewScanner(stderr)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, bridgeReadyPrefix) {
				ch <- result{line: line}
				return
			}
		}
		if err := scanner.Err(); err != nil {
			ch <- result{err: err}
			return
		}
		ch <- result{err: io.EOF}
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ready, ctx.Err()
	case <-timer.C:
		return ready, fmt.Errorf("cursor-sdk-bridge ready timeout after %s", timeout)
	case got := <-ch:
		if got.err != nil {
			if errors.Is(got.err, io.EOF) {
				return ready, fmt.Errorf("cursor-sdk-bridge exited before ready")
			}
			return ready, fmt.Errorf("read bridge stderr: %w", got.err)
		}
		return parseBridgeReadyLine(got.line)
	}
}

func (s *bridgeSession) drainStderr() {
	if s == nil || s.stderr == nil {
		return
	}
	io.Copy(io.Discard, s.stderr)
}

// Stop shuts the bridge down. It is safe to call more than once.
// processCommand starts the child in its own process group, so signals go to
// the group (-pid), matching processCommand's Cancel path.
func (s *bridgeSession) Stop(ctx context.Context) {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() {
		if s.baseURL != "" && s.bridgeAuth != "" {
			// Best-effort Shutdown on a fresh client: a prior Connect stream can
			// leave DefaultClient's keep-alive conn wedged, which would block
			// signals for the full request timeout.
			runner := &cursorRunner{
				baseURL:    s.baseURL,
				bridgeAuth: s.bridgeAuth,
				httpClient: &http.Client{Timeout: 200 * time.Millisecond},
			}
			_, _ = runner.connectUnary(ctx, "/sdk.v1.SdkBridgeControlService/Shutdown", []byte(`{"graceSeconds":2}`))
		}
		if s.cmd != nil && s.cmd.Process != nil {
			pid := s.cmd.Process.Pid
			_ = syscall.Kill(-pid, syscall.SIGINT)
			done := make(chan struct{})
			go func() {
				_ = s.cmd.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(bridgeShutdownGrace):
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				select {
				case <-done:
				case <-time.After(time.Second):
				}
			}
		}
		if s.toolHost != nil {
			s.toolHost.Close()
		}
	})
}
