package perch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	cursorWorktreeMarker = "perch-worktree"
	cursorHookSubcommand = "hook"
	cursorHookGuardName  = "cursor-guard"
)

// prepareCursorHOME materializes Skills, fail-closed USER hooks, the worktree
// marker, and the JSONL agent store under the per-Skill ConfigDirectory.
func prepareCursorHOME(request StageRequest) error {
	if request.ConfigDirectory == "" {
		return nil
	}
	if request.Directory == "" {
		return fmt.Errorf("cursor HOME needs the worktree Directory")
	}
	home := request.ConfigDirectory
	if err := materializeCursorSkills(request.SkillsDirectory, home); err != nil {
		return err
	}
	if err := requireCursorSkills(home, stageRunners[request.Stage].requiredSkills); err != nil {
		return err
	}
	jsonl := filepath.Join(home, "state", "jsonl")
	if err := os.MkdirAll(jsonl, 0700); err != nil {
		return err
	}
	if err := materializeCursorHooks(home, request.Directory); err != nil {
		return err
	}
	return nil
}

func materializeCursorHooks(home, worktree string) error {
	cursorDir := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorDir, 0700); err != nil {
		return err
	}
	absWorktree, err := filepath.Abs(worktree)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(cursorDir, cursorWorktreeMarker), []byte(absWorktree), 0600); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve perch for hooks: %w", err)
	}
	command := fmt.Sprintf("%s %s %s", shellQuote(exe), cursorHookSubcommand, cursorHookGuardName)
	hooks := map[string]any{
		"version": 1,
		"hooks": map[string]any{
			"preToolUse": []map[string]any{{
				"matcher":    "Read|Write|Edit|Delete|Grep|Glob|LS|read|write|edit|delete|grep|glob|ls",
				"failClosed": true,
				"command":    command,
			}},
			"beforeReadFile": []map[string]any{{
				"failClosed": true,
				"command":    command,
			}},
		},
	}
	data, err := json.MarshalIndent(hooks, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(cursorDir, "hooks.json"), data, 0600)
}

// cursorHookGuard decides allow/deny for a Cursor hook stdin payload.
// home is the Perch-owned HOME that holds .cursor/perch-worktree.
func cursorHookGuard(home string, event map[string]any) (string, error) {
	marker, err := os.ReadFile(filepath.Join(home, ".cursor", cursorWorktreeMarker))
	if err != nil {
		return "deny", fmt.Errorf("read worktree marker: %w", err)
	}
	worktree := filepath.Clean(strings.TrimSpace(string(marker)))
	path := hookEventPath(event)
	if path == "" {
		return "allow", nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "deny", err
	}
	abs = filepath.Clean(abs)
	if !pathInside(worktree, abs) {
		return "deny", nil
	}
	if deniedWorktreePath(worktree, abs) {
		return "deny", nil
	}
	return "allow", nil
}

func hookEventPath(event map[string]any) string {
	for _, key := range []string{"file_path", "filePath", "path"} {
		if s, ok := event[key].(string); ok && s != "" {
			return s
		}
	}
	if input, ok := event["tool_input"].(map[string]any); ok {
		for _, key := range []string{"path", "file_path", "filePath", "target_notebook"} {
			if s, ok := input[key].(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

func pathInside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func deniedWorktreePath(worktree, path string) bool {
	rel, err := filepath.Rel(worktree, path)
	if err != nil {
		return true
	}
	rel = filepath.ToSlash(rel)
	base := filepath.Base(path)
	if strings.HasPrefix(base, ".env") {
		return true
	}
	for _, prefix := range []string{".git/", ".perch/", ".claude/", ".cursor/", ".ssh/", ".aws/"} {
		if rel == strings.TrimSuffix(prefix, "/") || strings.HasPrefix(rel, prefix) {
			return true
		}
	}
	return false
}

// runCursorHookGuard is the hidden perch hook cursor-guard entry point.
// It reads hook JSON from stdin and writes {"permission":"…"} to stdout.
func runCursorHookGuard(home string, stdin []byte) ([]byte, error) {
	if home == "" {
		home = os.Getenv("HOME")
	}
	var event map[string]any
	if err := json.Unmarshal(stdin, &event); err != nil {
		return nil, err
	}
	perm, err := cursorHookGuard(home, event)
	if err != nil {
		perm = "deny"
	}
	return json.Marshal(map[string]string{"permission": perm})
}
