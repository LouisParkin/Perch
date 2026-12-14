package perch

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	cursorToolCallbackPath        = "/sdk.v1.SdkCustomToolCallbackService/CallCustomTool"
	cursorProjectCommandTimeout   = 5 * time.Minute
	cursorToolHostShutdownTimeout = 2 * time.Second
	cursorToolOutputLimit         = 1 << 20
	cursorToolOutputTruncated     = "\n...[truncated by Perch]\n"
)

// cursorToolSelection picks which closed builtins a host exposes.
type cursorToolSelection struct {
	echo          bool
	runCommand    bool
	gitStatus     bool
	writeFindings bool
	writePRText   bool
}

func (s cursorToolSelection) empty() bool {
	return !s.echo && !s.runCommand && !s.gitStatus && !s.writeFindings && !s.writePRText
}

// cursorStageTools is the production catalog for a Stage.
func cursorStageTools(stage string) cursorToolSelection {
	switch stage {
	case "implement", "fix":
		return cursorToolSelection{runCommand: true, gitStatus: true}
	case "review-standards", "review-spec":
		return cursorToolSelection{writeFindings: true}
	case "deliver":
		return cursorToolSelection{writePRText: true}
	default:
		return cursorToolSelection{}
	}
}

func resolveToolSelection(sel cursorToolSelection, allowed []string) cursorToolSelection {
	if sel.runCommand && len(allowed) == 0 {
		sel.runCommand = false
	}
	return sel
}

// cursorFindingsPath is the worktree-relative scratch file write_findings may touch.
func cursorFindingsPath(directory, stage string) string {
	return worktreeCheckpoints(directory).scratch(stage + ".md")
}

// cursorPRPath is the worktree-relative scratch file write_pr_text may touch.
func cursorPRPath(directory string) string {
	return worktreeCheckpoints(directory).scratch("pr.md")
}

// cursorHostWritePath is the scratch path the runner passes into the tool host.
func cursorHostWritePath(directory, stage string, sel cursorToolSelection) string {
	switch {
	case sel.writeFindings:
		return cursorFindingsPath(directory, stage)
	case sel.writePRText:
		return cursorPRPath(directory)
	default:
		return ""
	}
}

// cursorToolHost serves SdkCustomToolCallbackService.CallCustomTool on loopback.
type cursorToolHost struct {
	listener  net.Listener
	server    *http.Server
	baseURL   string
	auth      string
	sel       cursorToolSelection
	dir       string
	allowed   []string
	writePath string // worktree-relative path for write_findings / write_pr_text
	closeOnce sync.Once
	// calls counts CallCustomTool POSTs that reached the handler (live probes).
	calls atomic.Int64
}

func listenCursorToolHost(directory string, allowed []string, sel cursorToolSelection, writePath string) (*cursorToolHost, error) {
	sel = resolveToolSelection(sel, allowed)
	if sel.empty() {
		return nil, nil
	}
	if directory == "" {
		return nil, fmt.Errorf("cursor tool host needs a worktree directory")
	}
	if sel.writeFindings || sel.writePRText {
		if writePath == "" {
			return nil, fmt.Errorf("scratch write tool needs a path")
		}
		if filepath.IsAbs(writePath) {
			return nil, fmt.Errorf("scratch write path must be worktree-relative")
		}
	}
	token, err := randomBearerToken()
	if err != nil {
		return nil, err
	}
	if token == "" {
		return nil, fmt.Errorf("tool callback auth token is empty")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen tool callback: %w", err)
	}
	host := &cursorToolHost{
		listener:  ln,
		baseURL:   "http://" + ln.Addr().String(),
		auth:      token,
		sel:       sel,
		dir:       directory,
		allowed:   append([]string(nil), allowed...),
		writePath: writePath,
	}
	if err := validateToolCallbackBaseURL(host.baseURL); err != nil {
		ln.Close()
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc(cursorToolCallbackPath, host.handleCallCustomTool)
	host.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = host.server.Serve(ln) }()
	return host, nil
}

func (h *cursorToolHost) Close() {
	if h == nil {
		return
	}
	h.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), cursorToolHostShutdownTimeout)
		defer cancel()
		_ = h.server.Shutdown(ctx)
	})
}

func validateToolCallbackBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("tool callback URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("tool callback URL scheme %q, want http", u.Scheme)
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return fmt.Errorf("tool callback URL must be loopback, got %q", host)
	}
	return nil
}

func randomBearerToken() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func cursorCustomToolDefs(sel cursorToolSelection, allowed []string) map[string]any {
	sel = resolveToolSelection(sel, allowed)
	if sel.empty() {
		return nil
	}
	defs := map[string]any{}
	if sel.echo {
		defs["perch_echo"] = map[string]any{
			"description": "Echo a ping string. Used only in Perch probes and tests.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"ping": map[string]any{"type": "string"},
				},
				"required": []string{"ping"},
			},
		}
	}
	if sel.runCommand {
		defs["run_project_command"] = map[string]any{
			"description": "Run exactly one of the Project's configured test, build or lint commands in the worktree.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{
						"type": "string",
						"enum": allowed,
					},
				},
				"required": []string{"command"},
			},
		}
	}
	if sel.gitStatus {
		defs["git_status"] = map[string]any{
			"description": "Run git status in the worktree.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		}
	}
	if sel.writeFindings {
		defs["write_findings"] = map[string]any{
			"description": "Write the review findings markdown to the single scratch path Perch allows for this Stage.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"markdown": map[string]any{"type": "string"},
				},
				"required": []string{"markdown"},
			},
		}
	}
	if sel.writePRText {
		defs["write_pr_text"] = map[string]any{
			"description": "Write the pull request description markdown to the single scratch path Perch allows for deliver.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"markdown": map[string]any{"type": "string"},
				},
				"required": []string{"markdown"},
			},
		}
	}
	return defs
}

func (h *cursorToolHost) handleCallCustomTool(w http.ResponseWriter, r *http.Request) {
	h.calls.Add(1)
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	auth := r.Header.Get("Authorization")
	want := "Bearer " + h.auth
	if subtle.ConstantTimeCompare([]byte(auth), []byte(want)) != 1 {
		writeConnectError(w, http.StatusUnauthorized, "unauthenticated", "invalid tool callback bearer")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeConnectError(w, http.StatusBadRequest, "invalid_argument", "read body")
		return
	}
	var req struct {
		ToolName string         `json:"toolName"`
		Args     map[string]any `json:"args"`
		AgentID  string         `json:"agentId"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeConnectError(w, http.StatusBadRequest, "invalid_argument", "invalid JSON body")
		return
	}
	if req.Args == nil {
		req.Args = map[string]any{}
	}
	result, err := h.execute(r.Context(), req.ToolName, req.Args)
	if err != nil {
		writeConnectError(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
}

func writeConnectError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"code":    code,
		"message": message,
	})
}

func (h *cursorToolHost) execute(ctx context.Context, name string, args map[string]any) (map[string]any, error) {
	switch name {
	case "perch_echo":
		if !h.sel.echo {
			return nil, fmt.Errorf("unknown custom tool %q", name)
		}
		ping, _ := args["ping"].(string)
		return map[string]any{"ok": true, "echo": ping}, nil
	case "run_project_command":
		if !h.sel.runCommand {
			return nil, fmt.Errorf("unknown custom tool %q", name)
		}
		return h.runProjectCommand(ctx, args)
	case "git_status":
		if !h.sel.gitStatus {
			return nil, fmt.Errorf("unknown custom tool %q", name)
		}
		return h.runGitStatus(ctx)
	case "write_findings":
		if !h.sel.writeFindings {
			return nil, fmt.Errorf("unknown custom tool %q", name)
		}
		return h.writeScratchMarkdown("write_findings", args, maxFindingsBytes)
	case "write_pr_text":
		if !h.sel.writePRText {
			return nil, fmt.Errorf("unknown custom tool %q", name)
		}
		return h.writeScratchMarkdown("write_pr_text", args, maxPRBytes)
	default:
		return nil, fmt.Errorf("unknown custom tool %q", name)
	}
}

func (h *cursorToolHost) runProjectCommand(ctx context.Context, args map[string]any) (map[string]any, error) {
	command, _ := args["command"].(string)
	if command == "" {
		return nil, fmt.Errorf("run_project_command requires command")
	}
	if !containsString(h.allowed, command) {
		return nil, fmt.Errorf("command %q is not in AllowedCommands", command)
	}
	runCtx, cancel := context.WithTimeout(ctx, cursorProjectCommandTimeout)
	defer cancel()
	cmd := processCommand(runCtx, "sh", "-c", command)
	cmd.Dir = h.dir
	cmd.Env = projectEnvironment()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if runCtx.Err() != nil {
			return nil, fmt.Errorf("run_project_command timed out after %s", cursorProjectCommandTimeout)
		}
		exitCode = 1
		if code, ok := exitCodeFromError(err); ok {
			exitCode = code
		}
	}
	out, errOut := clipToolOutputs(stdout.String(), stderr.String())
	return map[string]any{
		"stdout":   out,
		"stderr":   errOut,
		"exitCode": exitCode,
	}, nil
}

func (h *cursorToolHost) runGitStatus(ctx context.Context) (map[string]any, error) {
	runCtx, cancel := context.WithTimeout(ctx, cursorProjectCommandTimeout)
	defer cancel()
	cmd := gitProcess(runCtx, h.dir, "status")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		exitCode = 1
		if code, ok := exitCodeFromError(err); ok {
			exitCode = code
		}
	}
	out, errOut := clipToolOutputs(stdout.String(), stderr.String())
	return map[string]any{
		"stdout":   out,
		"stderr":   errOut,
		"exitCode": exitCode,
	}, nil
}

// clipToolOutputs bounds combined stdout+stderr to cursorToolOutputLimit,
// preferring stdout, and marks any truncated stream.
func clipToolOutputs(stdout, stderr string) (string, string) {
	budget := cursorToolOutputLimit
	return clipToolOutput(stdout, &budget), clipToolOutput(stderr, &budget)
}

func clipToolOutput(s string, budget *int) string {
	if *budget <= 0 {
		if s == "" {
			return ""
		}
		return cursorToolOutputTruncated
	}
	if len(s) <= *budget {
		*budget -= len(s)
		return s
	}
	out := s[:*budget] + cursorToolOutputTruncated
	*budget = 0
	return out
}

func (h *cursorToolHost) writeScratchMarkdown(tool string, args map[string]any, limit int) (map[string]any, error) {
	if h.writePath == "" {
		return nil, fmt.Errorf("%s path not configured", tool)
	}
	markdown, _ := args["markdown"].(string)
	if strings.TrimSpace(markdown) == "" {
		return nil, fmt.Errorf("%s requires non-empty markdown", tool)
	}
	if !strings.HasSuffix(markdown, "\n") {
		markdown += "\n"
	}
	if len(markdown) > limit {
		return nil, fmt.Errorf("%s markdown larger than %d KiB", tool, limit>>10)
	}
	absDir, err := filepath.Abs(h.dir)
	if err != nil {
		return nil, err
	}
	dest := filepath.Join(absDir, filepath.Clean(h.writePath))
	rel, err := filepath.Rel(absDir, dest)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("%s path escapes worktree", tool)
	}
	if err := writeWorktreeFile(absDir, rel, []byte(markdown), 0o600); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "path": h.writePath}, nil
}

func exitCodeFromError(err error) (int, bool) {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), true
	}
	return 0, false
}
