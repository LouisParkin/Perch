package perch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaterializeCursorSkillsFlattensPluginFolders(t *testing.T) {
	src := t.TempDir()
	home := t.TempDir()
	writeSkill(t, src, "mattpocock-skills", "grilling", "# grilling\n")
	writeSkill(t, src, "mattpocock-skills", "tdd", "# tdd\n")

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
		if _, err := os.Stat(filepath.Join(home, ".cursor", "skills", "mattpocock-skills")); !os.IsNotExist(err) {
			t.Fatalf("plugin namespace must not appear under .cursor/skills: %v", err)
		}
	}
}

func TestMaterializeCursorSkillsRejectsDuplicateBareNames(t *testing.T) {
	src := t.TempDir()
	home := t.TempDir()
	writeSkill(t, src, "plugin-a", "grilling", "# a\n")
	writeSkill(t, src, "plugin-b", "grilling", "# b\n")

	err := materializeCursorSkills(src, home)
	if err == nil || !strings.Contains(err.Error(), "grilling") {
		t.Fatalf("want duplicate bare-name error, got %v", err)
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

func writeSkill(t *testing.T, root, plugin, name, body string) {
	t.Helper()
	dir := filepath.Join(root, "skills", plugin, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
