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
// marker, and the JSONL agent store under the per-Run ConfigDirectory (HOME).
// It must not write .cursor/mcp.json: USER mcp.json under this HOME is started
// by the bridge (ADR-0006). ConfigDirectory must stay outside the worktree.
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
	// No matcher: every tool runs the guard. Path-less events still allow.
	hooks := map[string]any{
		"version": 1,
		"hooks": map[string]any{
			"preToolUse": []map[string]any{{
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
	if resolved, err := filepath.EvalSymlinks(worktree); err == nil {
		worktree = resolved
	}
	cwd, _ := event["cwd"].(string)
	paths := hookEventPaths(event)
	if len(paths) == 0 {
		return "allow", nil
	}
	for _, path := range paths {
		if homePathLiteral(path) {
			return "deny", nil
		}
		resolved, err := resolveHookPath(worktree, cwd, path)
		if err != nil {
			return "deny", err
		}
		if !pathInside(worktree, resolved) {
			return "deny", nil
		}
		// Deny secret names only on the path relative to the worktree. Checking
		// the absolute path would deny every file under <project>/.perch/worktrees/.
		rel, err := filepath.Rel(worktree, resolved)
		if err != nil || deniedPathSegments(rel) {
			return "deny", nil
		}
	}
	return "allow", nil
}

// contentToolInputKeys are Edit/Write-style fields that hold file contents, not paths.
// "pattern" is special: Glob puts path globs there, so absolute / ~ / .. values still count.
var contentToolInputKeys = map[string]bool{
	"old_string": true, "new_string": true, "oldString": true, "newString": true,
	"contents": true, "content": true, "text": true, "command": true, "pattern": true,
}

// hookEventPaths collects every path-like string from top-level path fields and
// from tool_input. Content fields are skipped so Edit text starting with "/" is not a path,
// except pattern values that are absolute, home literals, or contain "..".
func hookEventPaths(event map[string]any) []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		if !isPathLike(s) || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	for _, key := range []string{"file_path", "filePath", "path"} {
		if s, ok := event[key].(string); ok {
			add(s)
		}
	}
	if input, ok := event["tool_input"].(map[string]any); ok {
		for key, v := range input {
			s, ok := v.(string)
			if !ok {
				continue
			}
			if contentToolInputKeys[key] {
				if key == "pattern" && pathLikeOutsideHint(s) {
					add(s)
				}
				continue
			}
			add(s)
		}
	}
	return out
}

// pathLikeOutsideHint is true for values that should be path-checked even in
// content-ish fields (Glob's pattern): absolute paths, ~ home, or parent traversal.
func pathLikeOutsideHint(s string) bool {
	return homePathLiteral(s) || filepath.IsAbs(s) || strings.Contains(s, "..")
}

func isPathLike(s string) bool {
	if s == "" {
		return false
	}
	if homePathLiteral(s) || filepath.IsAbs(s) {
		return true
	}
	return strings.ContainsAny(s, `/\`)
}

func homePathLiteral(s string) bool {
	return s == "~" || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, `~\`)
}

func resolveHookPath(worktree, cwd, path string) (string, error) {
	if !filepath.IsAbs(path) {
		base := worktree
		if cwd != "" {
			if abs, err := filepath.Abs(cwd); err == nil {
				base = abs
			}
		}
		path = filepath.Join(base, path)
	}
	path = filepath.Clean(path)
	return evalExistingSymlinks(path)
}

// evalExistingSymlinks resolves symlinks on the deepest existing ancestor,
// then rejoins any missing trailing segments.
func evalExistingSymlinks(path string) (string, error) {
	cur := path
	var missing []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", err
			}
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		}
		dir, base := filepath.Dir(cur), filepath.Base(cur)
		if dir == cur {
			return filepath.Clean(path), nil
		}
		missing = append(missing, base)
		cur = dir
	}
}

func pathInside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func deniedPathSegments(path string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(path), "/") {
		if seg == "" || seg == "." {
			continue
		}
		switch seg {
		case ".git", ".perch", ".claude", ".cursor", ".ssh", ".aws":
			return true
		}
		if strings.HasPrefix(seg, ".env") {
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
