package perch

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// claudePluginManifest is the Skills pin's .claude-plugin/plugin.json. Claude
// Code loads only the paths listed in Skills; Cursor must copy the same set.
type claudePluginManifest struct {
	Skills []string `json:"skills"`
}

// materializeCursorSkills copies each Skill listed in
// SkillsDirectory/.claude-plugin/plugin.json into home/.cursor/skills/<name>/
// (bare folder names for the Cursor SDK). Paths not in the manifest are
// ignored. Symlinks are refused so the shared pin cannot be written through.
func materializeCursorSkills(skillsDirectory, home string) error {
	if skillsDirectory == "" {
		return fmt.Errorf("cursor Skills materialization needs SkillsDirectory")
	}
	if home == "" {
		return fmt.Errorf("cursor Skills materialization needs HOME")
	}
	listed, err := listedCursorSkills(skillsDirectory)
	if err != nil {
		return err
	}
	destRoot := filepath.Join(home, ".cursor", "skills")
	if err := os.MkdirAll(destRoot, 0700); err != nil {
		return err
	}
	seen := map[string]string{}
	for _, rel := range listed {
		src, name, err := resolveListedSkill(skillsDirectory, rel)
		if err != nil {
			return err
		}
		if other, ok := seen[name]; ok {
			return fmt.Errorf("cursor Skill %q appears under both %s and %s", name, other, rel)
		}
		seen[name] = rel
		info, err := os.Lstat(src)
		if err != nil {
			return fmt.Errorf("Skill %q listed in plugin.json: %w", rel, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink Skill %q at %s", name, src)
		}
		if !info.IsDir() {
			return fmt.Errorf("Skill %q listed in plugin.json is not a directory", rel)
		}
		dst := filepath.Join(destRoot, name)
		if err := copySkillTree(src, dst); err != nil {
			return fmt.Errorf("copy Skill %q: %w", name, err)
		}
	}
	return nil
}

func listedCursorSkills(skillsDirectory string) ([]string, error) {
	path := filepath.Join(skillsDirectory, ".claude-plugin", "plugin.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read Skills plugin.json: %w", err)
	}
	var manifest claudePluginManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("parse Skills plugin.json: %w", err)
	}
	if len(manifest.Skills) == 0 {
		return nil, fmt.Errorf("Skills plugin.json lists no skills")
	}
	return manifest.Skills, nil
}

func resolveListedSkill(skillsDirectory, rel string) (src, bare string, err error) {
	rel = filepath.Clean(strings.TrimPrefix(filepath.ToSlash(rel), "./"))
	if rel == "." || !filepath.IsLocal(rel) {
		return "", "", fmt.Errorf("Skills plugin.json has unsafe path %q", rel)
	}
	src = filepath.Join(skillsDirectory, filepath.FromSlash(rel))
	bare = filepath.Base(src)
	if bare == "." || bare == string(filepath.Separator) {
		return "", "", fmt.Errorf("Skills plugin.json has empty Skill name in %q", rel)
	}
	return src, bare, nil
}

// requireCursorSkills fail-closes when a required bare Skill folder is missing
// under home/.cursor/skills/<name>/SKILL.md.
func requireCursorSkills(home string, required []string) error {
	for _, name := range required {
		path := filepath.Join(home, ".cursor", "skills", name, "SKILL.md")
		info, err := os.Lstat(path)
		if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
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
		// Walk uses Lstat; refuse any symlink in the Skill tree.
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink %s", path)
		}
		if info.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported Skill entry %s", path)
		}
		return copyFile(path, target, info.Mode().Perm())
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
