package perch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaterializeCursorSkillsFlattensListedFolders(t *testing.T) {
	src := t.TempDir()
	home := t.TempDir()
	writeListedSkills(t, src, map[string]string{
		"skills/engineering/grilling": "# grilling\n",
		"skills/engineering/tdd":      "# tdd\n",
	})

	if err := materializeCursorSkills(src, home); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"grilling", "tdd"} {
		got := filepath.Join(home, ".cursor", "skills", name, "SKILL.md")
		data, err := os.ReadFile(got)
		if err != nil {
			t.Fatalf("want %s: %v", got, err)
		}
		if !strings.Contains(string(data), name) {
			t.Fatalf("copied %s: %q", name, data)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor", "skills", "engineering")); !os.IsNotExist(err) {
		t.Fatalf("category folder must not appear under .cursor/skills: %v", err)
	}
}

func TestMaterializeCursorSkillsSkipsUnlistedFolders(t *testing.T) {
	src := t.TempDir()
	home := t.TempDir()
	writeListedSkills(t, src, map[string]string{
		"skills/engineering/grilling": "# grilling\n",
	})
	// On-disk Skill Claude never loads (not in plugin.json).
	writeSkillAt(t, src, "skills/in-progress/loop-me", "# loop-me\n")

	if err := materializeCursorSkills(src, home); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor", "skills", "grilling", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor", "skills", "loop-me")); !os.IsNotExist(err) {
		t.Fatalf("unlisted Skill must not be copied, got %v", err)
	}
}

func TestMaterializeCursorSkillsRequiresPluginManifest(t *testing.T) {
	src := t.TempDir()
	home := t.TempDir()
	writeSkillAt(t, src, "skills/engineering/grilling", "# grilling\n")
	err := materializeCursorSkills(src, home)
	if err == nil || !strings.Contains(err.Error(), "plugin.json") {
		t.Fatalf("want missing plugin.json error, got %v", err)
	}
}

func TestMaterializeCursorSkillsRejectsDuplicateBareNames(t *testing.T) {
	src := t.TempDir()
	home := t.TempDir()
	writeListedSkills(t, src, map[string]string{
		"skills/engineering/grilling":  "# a\n",
		"skills/productivity/grilling": "# b\n",
	})

	err := materializeCursorSkills(src, home)
	if err == nil || !strings.Contains(err.Error(), "grilling") {
		t.Fatalf("want duplicate bare-name error, got %v", err)
	}
}

func TestMaterializeCursorSkillsRejectsSymlinkSkillFolder(t *testing.T) {
	src := t.TempDir()
	home := t.TempDir()
	real := filepath.Join(src, "skills", "engineering", "grilling-real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "SKILL.md"), []byte("# grilling\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(src, "skills", "engineering", "grilling")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	writePluginManifest(t, src, []string{"./skills/engineering/grilling"})

	err := materializeCursorSkills(src, home)
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("want symlink refusal, got %v", err)
	}
}

func TestMaterializeCursorSkillsRejectsSymlinkInsideSkill(t *testing.T) {
	src := t.TempDir()
	home := t.TempDir()
	writeListedSkills(t, src, map[string]string{
		"skills/engineering/grilling": "# grilling\n",
	})
	skillDir := filepath.Join(src, "skills", "engineering", "grilling")
	if err := os.Symlink("/etc/passwd", filepath.Join(skillDir, "secret")); err != nil {
		t.Fatal(err)
	}

	err := materializeCursorSkills(src, home)
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("want symlink refusal, got %v", err)
	}
}

func TestRequireCursorSkillsAcceptsPresentFolders(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".cursor", "skills", "tdd")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# tdd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := requireCursorSkills(home, []string{"tdd"}); err != nil {
		t.Fatal(err)
	}
}

func TestRequireCursorSkillsRejectsMissingFolders(t *testing.T) {
	home := t.TempDir()
	err := requireCursorSkills(home, []string{"tdd"})
	if err == nil || !strings.Contains(err.Error(), "tdd") {
		t.Fatalf("want missing skill error, got %v", err)
	}
}

func TestRequireCursorSkillsAllowsEmptyList(t *testing.T) {
	if err := requireCursorSkills(t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
}

func writeListedSkills(t *testing.T, root string, files map[string]string) {
	t.Helper()
	var listed []string
	for rel, body := range files {
		writeSkillAt(t, root, rel, body)
		listed = append(listed, "./"+filepath.ToSlash(rel))
	}
	writePluginManifest(t, root, listed)
}

func writePluginManifest(t *testing.T, root string, skills []string) {
	t.Helper()
	dir := filepath.Join(root, ".claude-plugin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"name": "mattpocock-skills", "skills": skills})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeSkillAt(t *testing.T, root, rel, body string) {
	t.Helper()
	dir := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeSkill keeps the spawn-test helper shape used elsewhere.
func writeSkill(t *testing.T, root, category, name, body string) {
	t.Helper()
	writeSkillAt(t, root, filepath.ToSlash(filepath.Join("skills", category, name)), body)
}
