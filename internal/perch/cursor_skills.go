package perch

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// materializeCursorSkills copies each skills/<plugin>/<name>/ tree from the
// pinned SkillsDirectory into home/.cursor/skills/<name>/ (bare names for the
// Cursor SDK). Symlinks are refused so the shared pin cannot be written through.
func materializeCursorSkills(skillsDirectory, home string) error {
	if skillsDirectory == "" {
		return fmt.Errorf("cursor Skills materialization needs SkillsDirectory")
	}
	if home == "" {
		return fmt.Errorf("cursor Skills materialization needs HOME")
	}
	plugins, err := os.ReadDir(filepath.Join(skillsDirectory, "skills"))
	if err != nil {
		return fmt.Errorf("read Skills directory: %w", err)
	}
	destRoot := filepath.Join(home, ".cursor", "skills")
	if err := os.MkdirAll(destRoot, 0700); err != nil {
		return err
	}
	seen := map[string]string{}
	for _, plugin := range plugins {
		if !plugin.IsDir() {
			continue
		}
		pluginDir := filepath.Join(skillsDirectory, "skills", plugin.Name())
		entries, err := os.ReadDir(pluginDir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			name := entry.Name()
			if other, ok := seen[name]; ok {
				return fmt.Errorf("cursor Skill %q appears under both %s and %s", name, other, plugin.Name())
			}
			seen[name] = plugin.Name()
			src := filepath.Join(pluginDir, name)
			dst := filepath.Join(destRoot, name)
			if err := copySkillTree(src, dst); err != nil {
				return fmt.Errorf("copy Skill %q: %w", name, err)
			}
		}
	}
	return nil
}

// requireCursorSkills fail-closes when a required bare Skill folder is missing
// under home/.cursor/skills/<name>/SKILL.md.
func requireCursorSkills(home string, required []string) error {
	for _, name := range required {
		path := filepath.Join(home, ".cursor", "skills", name, "SKILL.md")
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			return fmt.Errorf("cursor HOME is missing Skill %q at %s", name, path)
		}
	}
	return nil
}

func copySkillTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		mode := info.Mode()
		if mode&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink %s", path)
		}
		if info.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if !mode.IsRegular() {
			return fmt.Errorf("unsupported Skill entry %s", path)
		}
		return copyFile(path, target, mode.Perm())
	})
}

func copyFile(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}
