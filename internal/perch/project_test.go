package perch_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LouisParkin/Perch/internal/perch"
)

// setupTemplates stand in for the upstream setup Skill's seed templates in the
// Skills archive fixture.
var setupTemplates = map[string]string{
	"issue-tracker-local.md": "# Issue tracker: Local Markdown\n\nFixture local tracker template.\n",
	"triage-labels.md":       "# Triage Labels\n\nFixture default labels template.\n",
	"domain.md":              "# Domain Docs\n\nFixture single-context template.\n",
}

func TestInitSkipsProjectSetupOutsideAGitRepository(t *testing.T) {
	m := newMachine(t)
	m.installClaude("2.1.333")

	err := m.init()

	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.terminal.output.String(), "Project: skipped (not in a git repository)") {
		t.Fatalf("missing Project status:\n%s", m.terminal.output.String())
	}
	if _, err := os.Stat(filepath.Join(m.directory, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatal("set up a Project outside a git repository")
	}
}

func TestInitSetsUpAFreshGoProjectThatPreflightAccepts(t *testing.T) {
	m := newSetupProject(t, map[string]string{
		"go.mod":      "module example.com/fresh\n\ngo 1.23\n",
		"add.go":      "package fresh\n\nfunc Add(a, b int) int { return a + b }\n",
		"add_test.go": "package fresh\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong sum\")\n\t}\n}\n",
		"README.md":   "A fresh Go service.\n",
		// docs/ without docs/agents/ makes git warn about the missing directory.
		"docs/adr/0001-first.md": "# 1. First\n",
	})
	useRealGo(t, m)
	write(t, filepath.Join(m.directory, "unrelated.txt"), "staged by the developer\n")
	git(t, m.directory, "add", "unrelated.txt")
	before := git(t, m.directory, "rev-parse", "HEAD")
	m.terminal.answers = []string{"", "", "", "yes"}

	err := m.init()

	if err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}
	output := m.terminal.output.String()
	// A fresh Project has no edits of the developer's; git's warning about the
	// missing docs/agents/ directory must not read as one.
	if strings.Contains(output, "including your uncommitted changes") {
		t.Fatalf("a fresh Project was reported as having uncommitted changes:\n%s", output)
	}
	for _, want := range []string{"Test command [go test ./...]", "Build command [go build ./...]", "Lint command [go vet ./...]",
		"Commit these Project setup files on main? [yes/no]"} {
		if !strings.Contains(output, want) {
			t.Fatalf("missing %q in output:\n%s", want, output)
		}
	}
	for doc, template := range map[string]string{
		"docs/agents/issue-tracker.md": "issue-tracker-local.md",
		"docs/agents/triage-labels.md": "triage-labels.md",
		"docs/agents/domain.md":        "domain.md",
	} {
		if got := read(t, filepath.Join(m.directory, doc)); got != setupTemplates[template] {
			t.Fatalf("%s was not written from the pinned Skills template %s: %q", doc, template, got)
		}
	}
	if got := read(t, filepath.Join(m.directory, "AGENTS.md")); got != agentSkillsBlock {
		t.Fatalf("unexpected AGENTS.md:\n%s", got)
	}
	if _, err := os.Lstat(filepath.Join(m.directory, "CLAUDE.md")); !os.IsNotExist(err) {
		t.Fatal("created CLAUDE.md as well as AGENTS.md")
	}
	if got := read(t, filepath.Join(m.directory, ".perch.toml")); got != "[commands]\ntest = 'go test ./...'\nbuild = 'go build ./...'\nlint = 'go vet ./...'\n" {
		t.Fatalf("unexpected .perch.toml:\n%s", got)
	}
	if git(t, m.directory, "log", "-1", "--format=%s") != "Perch: Project setup" || git(t, m.directory, "rev-parse", "HEAD~1") != before {
		t.Fatalf("want one Project setup commit on top of %s:\n%s", before, git(t, m.directory, "log", "--oneline"))
	}
	committed := git(t, m.directory, "show", "--name-only", "--format=", "HEAD")
	if committed != ".gitignore\n.perch.toml\nAGENTS.md\ndocs/agents/domain.md\ndocs/agents/issue-tracker.md\ndocs/agents/triage-labels.md" {
		t.Fatalf("committed the wrong files:\n%s", committed)
	}
	if got := git(t, m.directory, "status", "--porcelain"); got != "A  unrelated.txt" {
		t.Fatalf("want only the developer's staged change left, got:\n%s", got)
	}

	// deliver needs the base commit on origin; a bare repository stands in.
	remote := filepath.Join(t.TempDir(), "remote.git")
	git(t, m.directory, "init", "-q", "--bare", remote)
	git(t, m.directory, "remote", "add", "origin", remote)
	git(t, m.directory, "push", "-q", "origin", "HEAD")
	git(t, m.directory, "fetch", "-q", "origin")

	err = perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: m.directory, ConfigFile: m.config, Runner: stopAfterPreflight{}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
		Terminal: &scriptedTerminal{},
	})

	if err == nil || !strings.Contains(err.Error(), errPreflightPassed.Error()) {
		t.Fatalf("want perch feature to pass preflight with the committed setup, got %v", err)
	}
}

const agentSkillsBlock = "## Agent skills\n\n" +
	"### Issue tracker\n\nIssues live as local markdown files under `.scratch/`. See `docs/agents/issue-tracker.md`.\n\n" +
	"### Triage labels\n\nDefault five-role vocabulary: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`. See `docs/agents/triage-labels.md`.\n\n" +
	"### Domain docs\n\nSingle-context: root `GLOSSARY.md` + `docs/adr/`. See `docs/agents/domain.md`.\n"

var errPreflightPassed = errors.New("preflight passed")

// stopAfterPreflight ends a Run at its first Stage call, which perch feature
// only makes once preflight has passed.
type stopAfterPreflight struct{}

func (stopAfterPreflight) Start(context.Context, perch.StageRequest) (perch.Turn, error) {
	return perch.Turn{}, errPreflightPassed
}

func (stopAfterPreflight) Continue(context.Context, perch.StageRequest, string, string) (perch.Turn, error) {
	return perch.Turn{}, errPreflightPassed
}

// newSetupProject is a machine fixture whose perch init runs in a real git
// repository holding files as its only commit, on branch main.
func newSetupProject(t *testing.T, files map[string]string) *machineFixture {
	t.Helper()
	m := newMachine(t)
	m.installClaude("2.1.333")
	m.directory = filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(m.directory, 0700); err != nil {
		t.Fatal(err)
	}
	git(t, m.directory, "init", "-q", "-b", "main")
	git(t, m.directory, "config", "user.name", "Perch Test")
	git(t, m.directory, "config", "user.email", "perch@example.invalid")
	git(t, m.directory, "config", "core.autocrlf", "false")
	git(t, m.directory, "config", "commit.gpgsign", "false")
	for name, text := range files {
		write(t, filepath.Join(m.directory, name), text)
	}
	git(t, m.directory, "add", "-A")
	git(t, m.directory, "commit", "-q", "--allow-empty", "-m", "Initial Project")
	// perch feature uses the configured Skills directory, so point it at the
	// fixture commit that the Skills step installs.
	skills := filepath.Join(m.home, ".local/share/perch/skills", m.skills.pin.Commit)
	write(t, m.config, read(t, m.config)+fmt.Sprintf("[skills]\ndirectory = %q\n", skills))
	return m
}

// useRealGo puts the Go toolchain running these tests on the fixture's PATH
// and keeps its build cache, so preflight can run go test in the Project.
func useRealGo(t *testing.T, m *machineFixture) {
	t.Helper()
	if goToolchain.root == "" || goToolchain.cache == "" {
		t.Fatal("TestMain did not record the Go toolchain")
	}
	if err := os.Symlink(filepath.Join(goToolchain.root, "bin", "go"), filepath.Join(m.bin, "go")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOCACHE", goToolchain.cache)
	// HOME is a temp dir, so the module cache is too. Go writes module files
	// read-only, which stops t.TempDir's cleanup; a fresh CI runner also
	// downloads golang.org/x/telemetry there unless telemetry is off.
	t.Setenv("GOFLAGS", "-modcacherw")
	t.Setenv("GOTELEMETRY", "off")
	t.Setenv("GOTOOLCHAIN", "local")
}

var goToolchain struct{ root, cache string }

// recordGoToolchain runs before any test isolates HOME and PATH.
func recordGoToolchain() {
	out, err := exec.Command("go", "env", "GOROOT", "GOCACHE").Output()
	if lines := strings.Split(strings.TrimSpace(string(out)), "\n"); err == nil && len(lines) == 2 {
		goToolchain.root, goToolchain.cache = lines[0], lines[1]
	}
}

func TestInitEditsTheInstructionsFileTheProjectAlreadyHas(t *testing.T) {
	for _, tt := range []struct {
		name, existing, absent string
		symlink                bool
	}{
		{name: "CLAUDE.md", existing: "CLAUDE.md", absent: "AGENTS.md"},
		{name: "AGENTS.md", existing: "AGENTS.md", absent: "CLAUDE.md"},
		{name: "CLAUDE.md linked to AGENTS.md", existing: "AGENTS.md", symlink: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n", tt.existing: "# Project\n\nHouse rules.\n"})
			if tt.symlink {
				if err := os.Symlink("AGENTS.md", filepath.Join(m.directory, "CLAUDE.md")); err != nil {
					t.Fatal(err)
				}
				git(t, m.directory, "add", "CLAUDE.md")
				git(t, m.directory, "commit", "-qm", "Link CLAUDE.md")
			}
			m.terminal.answers = []string{"", "", "", "yes"}

			if err := m.init(); err != nil {
				t.Fatalf("%v\n%s", err, m.terminal.output.String())
			}

			if got := read(t, filepath.Join(m.directory, tt.existing)); got != "# Project\n\nHouse rules.\n\n"+agentSkillsBlock {
				t.Fatalf("want the block appended once to %s, got:\n%s", tt.existing, got)
			}
			if tt.absent != "" {
				if _, err := os.Lstat(filepath.Join(m.directory, tt.absent)); !os.IsNotExist(err) {
					t.Fatalf("created %s although %s exists", tt.absent, tt.existing)
				}
			}
			if tt.symlink {
				if target, err := os.Readlink(filepath.Join(m.directory, "CLAUDE.md")); err != nil || target != "AGENTS.md" {
					t.Fatalf("replaced the CLAUDE.md link: %q, %v", target, err)
				}
			}
			if got := git(t, m.directory, "status", "--porcelain"); got != "" {
				t.Fatalf("left setup changes uncommitted:\n%s", got)
			}
		})
	}
}

func TestInitUpdatesAnExistingAgentSkillsBlockInPlace(t *testing.T) {
	for _, tt := range []struct{ name, before, after string }{
		{"followed by another section",
			"# Project\n\n## Agent skills\n\n### Issue tracker\n\nGitHub issues.\n\n## Testing\n\nRun make.\n",
			"# Project\n\n" + agentSkillsBlock + "\n## Testing\n\nRun make.\n"},
		{"at the end of the file, keeping its own text",
			"# Project\n\nIntro.\n\n## Agent skills\n\nOur notes.\n",
			"# Project\n\nIntro.\n\n## Agent skills\n\nOur notes.\n\n" + strings.TrimPrefix(agentSkillsBlock, "## Agent skills\n\n")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n", "CLAUDE.md": tt.before})
			m.terminal.answers = []string{"", "", "", "yes"}

			if err := m.init(); err != nil {
				t.Fatalf("%v\n%s", err, m.terminal.output.String())
			}

			if got := read(t, filepath.Join(m.directory, "CLAUDE.md")); got != tt.after {
				t.Fatalf("want the block replaced in place:\n%s\ngot:\n%s", tt.after, got)
			}
		})
	}
}

func TestInitKeepsTheDevelopersOwnAgentSkillsSubSections(t *testing.T) {
	workflow := "### Workflow candidates\n\nCapture hand-run workflows. See `docs/agents/workflow-candidates.md`.\n"
	m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n",
		"CLAUDE.md": "# Project\n\n## Agent skills\n\n### Issue tracker\n\nOld tracker.\n\n" + workflow + "\n## Testing\n\nRun make.\n"})
	m.terminal.answers = []string{"", "", "", "yes"}

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	want := "# Project\n\n## Agent skills\n\n" +
		"### Issue tracker\n\nIssues live as local markdown files under `.scratch/`. See `docs/agents/issue-tracker.md`.\n\n" +
		"### Triage labels\n\nDefault five-role vocabulary: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`. See `docs/agents/triage-labels.md`.\n\n" +
		"### Domain docs\n\nSingle-context: root `GLOSSARY.md` + `docs/adr/`. See `docs/agents/domain.md`.\n\n" +
		workflow + "\n## Testing\n\nRun make.\n"
	if got := read(t, filepath.Join(m.directory, "CLAUDE.md")); got != want {
		t.Fatalf("want only the managed sub-sections updated:\n%s\ngot:\n%s", want, got)
	}
}

func TestInitKeepsTheAgentSkillsBlockConsistentWithTheAgentDocsItKeeps(t *testing.T) {
	github := "### Issue tracker\n\nIssues live in GitHub Issues (via `gh`). See `docs/agents/issue-tracker.md`.\n"
	rest := "### Triage labels\n\nDefault five-role vocabulary: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`. See `docs/agents/triage-labels.md`.\n\n" +
		"### Domain docs\n\nSingle-context: root `GLOSSARY.md` + `docs/adr/`. See `docs/agents/domain.md`.\n"
	for _, tt := range []struct{ name, before, after string }{
		{"keeps the existing sub-section", "# Project\n\n## Agent skills\n\n" + github,
			"# Project\n\n## Agent skills\n\n" + github + "\n" + rest},
		{"points at the doc without describing it", "# Project\n",
			"# Project\n\n## Agent skills\n\n### Issue tracker\n\nSee `docs/agents/issue-tracker.md`.\n\n" + rest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n", "CLAUDE.md": tt.before,
				"docs/agents/issue-tracker.md": "# Issue tracker: GitHub\n\nOur own conventions.\n"})
			m.terminal.answers = []string{"", "", "", "yes"}

			if err := m.init(); err != nil {
				t.Fatalf("%v\n%s", err, m.terminal.output.String())
			}

			if got := read(t, filepath.Join(m.directory, "CLAUDE.md")); got != tt.after {
				t.Fatalf("want the block to agree with the kept tracker doc:\n%s\ngot:\n%s", tt.after, got)
			}
		})
	}
}

func TestInitAsksOnlyForTheCommandsTheProjectHasNotSaved(t *testing.T) {
	m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n", ".perch.toml": "[commands]\ntest = \"make check\"\n"})
	m.terminal.answers = []string{"", "", "yes"}

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	output := m.terminal.output.String()
	if strings.Contains(output, "Test command") || !strings.Contains(output, "Build command [go build ./...]") ||
		!strings.Contains(output, "Lint command [go vet ./...]") {
		t.Fatalf("want only the unsaved build and lint commands asked for:\n%s", output)
	}
	if got := git(t, m.directory, "show", "HEAD:.perch.toml"); got != "[commands]\ntest = 'make check'\nbuild = 'go build ./...'\nlint = 'go vet ./...'" {
		t.Fatalf("want the saved test command kept beside the confirmed ones, got:\n%s", got)
	}
}

func TestInitRerunDoesNotAskAgainForACommandTheDeveloperCleared(t *testing.T) {
	m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n"})
	m.terminal.answers = []string{"", "", "-", "yes"}
	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}
	m.terminal.output.Reset()

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	if output := m.terminal.output.String(); strings.Contains(output, "command [") || !strings.Contains(output, "Project: already set up") {
		t.Fatalf("want the cleared lint command remembered:\n%s", output)
	}
}

func TestInitSavesTheCommandsTheDeveloperCorrects(t *testing.T) {
	m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n"})
	m.terminal.answers = []string{"go test -race ./...", "", "-", "yes"}

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	if got := git(t, m.directory, "show", "HEAD:.perch.toml"); got != "[commands]\ntest = 'go test -race ./...'\nbuild = 'go build ./...'\nlint = ''" {
		t.Fatalf("want the overridden test, detected build and cleared lint command committed, got:\n%s", got)
	}
}

func TestInitRequiresATestCommand(t *testing.T) {
	m := newSetupProject(t, map[string]string{"README.md": "No build system.\n"})
	m.terminal.answers = []string{"", "", ""}

	err := m.init()

	if err == nil || !strings.Contains(err.Error(), "Project: a test command is required") {
		t.Fatalf("want a missing test command reported, got %v\n%s", err, m.terminal.output.String())
	}
	if !strings.Contains(m.terminal.output.String(), "Test command []") {
		t.Fatalf("want no detected test command offered:\n%s", m.terminal.output.String())
	}
	if !strings.Contains(m.terminal.output.String(), "Cloud credentials: Anthropic API key from PERCH_INIT_KEY: accepted") {
		t.Fatalf("the Project failure hid the machine steps:\n%s", m.terminal.output.String())
	}
	if got := git(t, m.directory, "status", "--porcelain", "--untracked-files=all"); got != "" {
		t.Fatalf("wrote Project setup files without a test command:\n%s", got)
	}
}

func TestInitPrintsTheCommitCommandsWhenTheDeveloperDeclines(t *testing.T) {
	m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n", "CLAUDE.md": "# Project\n"})
	before := git(t, m.directory, "rev-parse", "HEAD")
	m.terminal.answers = []string{"", "", "", "no"}

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	if got := git(t, m.directory, "rev-parse", "HEAD"); got != before {
		t.Fatal("committed although the developer declined")
	}
	if got := git(t, m.directory, "diff", "--cached", "--name-only"); got != "" {
		t.Fatalf("staged files although the developer declined:\n%s", got)
	}
	paths := ".gitignore .perch.toml CLAUDE.md docs/agents/domain.md docs/agents/issue-tracker.md docs/agents/triage-labels.md"
	add := "git -C " + m.directory + " add -- " + paths
	commit := "git -C " + m.directory + " commit -m 'Perch: Project setup' -- " + paths
	for _, want := range []string{add + "\n", commit + "\n"} {
		if !strings.Contains(m.terminal.output.String(), want) {
			t.Fatalf("missing %q in output:\n%s", want, m.terminal.output.String())
		}
	}

	if out, err := exec.Command("sh", "-c", add+" && "+commit).CombinedOutput(); err != nil {
		t.Fatalf("the printed commands failed: %v\n%s", err, out)
	}
	if got := git(t, m.directory, "status", "--porcelain", "--untracked-files=all"); got != "" {
		t.Fatalf("the printed commands left setup files uncommitted:\n%s", got)
	}
}

func TestInitRerunLeavesASetUpProjectAlone(t *testing.T) {
	m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n", "CLAUDE.md": "# Project\n"})
	m.terminal.answers = []string{"", "", "", "yes"}
	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}
	head := git(t, m.directory, "rev-parse", "HEAD")
	written := map[string]os.FileInfo{}
	for _, path := range []string{".gitignore", ".perch.toml", "CLAUDE.md", "docs/agents/domain.md", "docs/agents/issue-tracker.md", "docs/agents/triage-labels.md"} {
		info, err := os.Stat(filepath.Join(m.directory, path))
		if err != nil {
			t.Fatal(err)
		}
		written[path] = info
	}
	m.terminal.output.Reset()

	err := m.init()

	if err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}
	if !strings.Contains(m.terminal.output.String(), "Project: already set up") {
		t.Fatalf("missing already-set-up status:\n%s", m.terminal.output.String())
	}
	if got := git(t, m.directory, "rev-parse", "HEAD"); got != head {
		t.Fatal("rerun made another commit")
	}
	for path, before := range written {
		after, err := os.Stat(filepath.Join(m.directory, path))
		if err != nil || !after.ModTime().Equal(before.ModTime()) {
			t.Fatalf("rerun rewrote %s", path)
		}
	}
	if got := read(t, filepath.Join(m.directory, "CLAUDE.md")); strings.Count(got, "## Agent skills") != 1 {
		t.Fatalf("rerun duplicated the block:\n%s", got)
	}
}

func TestInitRerunOffersToCommitSetupLeftUncommitted(t *testing.T) {
	m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n"})
	m.terminal.answers = []string{"", "", "", "no"}
	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}
	m.terminal.answers = []string{"yes"}

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	if got := git(t, m.directory, "log", "-1", "--format=%s"); got != "Perch: Project setup" {
		t.Fatalf("want the setup committed on rerun, got %q", got)
	}
	if got := git(t, m.directory, "status", "--porcelain", "--untracked-files=all"); got != "" {
		t.Fatalf("left setup files uncommitted:\n%s", got)
	}
}

func TestInitPointsAtTheSkillsStepWhenTheSetupTemplatesAreMissing(t *testing.T) {
	m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n"})
	m.skills.serve = func(w http.ResponseWriter, _ []byte) { http.Error(w, "unavailable", http.StatusServiceUnavailable) }

	err := m.init()

	if err == nil || !strings.Contains(err.Error(), "Skills: ") ||
		!strings.Contains(err.Error(), "Project: read the agent docs template issue-tracker-local.md") ||
		!strings.Contains(err.Error(), "once the Skills step succeeds") {
		t.Fatalf("want the Project failure tied to the Skills step, got %v", err)
	}
	if got := git(t, m.directory, "status", "--porcelain", "--untracked-files=all"); got != "" {
		t.Fatalf("wrote Project setup files without the templates:\n%s", got)
	}
}

func TestInitAcceptsDetectedCommandsWithEnterInTheConsole(t *testing.T) {
	m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n"})
	var output strings.Builder

	err := perch.Execute(context.Background(), []string{"init"}, perch.Options{
		Directory: m.directory, ConfigFile: m.config, Machine: m.machine, Clock: fixedClock{}, Forge: &recordingForge{t: t},
		Terminal:      perch.NewConsole(strings.NewReader("\n\n-\nyes\n"), &output, ""),
		SkillsArchive: &m.skills.pin, AnthropicURL: m.anthropic.url,
	})

	if err != nil {
		t.Fatalf("%v\n%s", err, output.String())
	}
	if got := git(t, m.directory, "show", "HEAD:.perch.toml"); got != "[commands]\ntest = 'go test ./...'\nbuild = 'go build ./...'\nlint = ''" {
		t.Fatalf("want Enter to accept the detected commands, got:\n%s\n%s", got, output.String())
	}
}

func TestInitDetectsNodeScriptsAndMakeTargets(t *testing.T) {
	for _, tt := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"package.json scripts", map[string]string{"package.json": `{"scripts":{"test":"vitest","lint":"eslint ."}}`},
			[]string{"Test command [npm test]", "Build command []", "Lint command [npm run lint]"}},
		{"Makefile targets", map[string]string{"Makefile": "VERSION := 1\nbuild: deps\n\tcc main.c\ntest:\n\t./run-tests\n"},
			[]string{"Test command [make test]", "Build command [make build]", "Lint command []"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newSetupProject(t, tt.files)
			m.terminal.answers = []string{"", "", "", "no"}

			if err := m.init(); err != nil {
				t.Fatalf("%v\n%s", err, m.terminal.output.String())
			}

			for _, want := range tt.want {
				if !strings.Contains(m.terminal.output.String(), want) {
					t.Fatalf("missing %q in output:\n%s", want, m.terminal.output.String())
				}
			}
		})
	}
}

func TestInitKeepsAgentDocsAndCommandsTheProjectAlreadyHas(t *testing.T) {
	tracker := "# Issue tracker: GitHub\n\nOur own conventions.\n"
	m := newSetupProject(t, map[string]string{
		"go.mod":                       "module example.com/p\n",
		".perch.toml":                  "[commands]\ntest = \"make check\"\nbuild = \"make\"\nlint = \"make lint\"\n",
		"docs/agents/issue-tracker.md": tracker,
	})
	m.terminal.answers = []string{"yes"}

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	if strings.Contains(m.terminal.output.String(), "command [") {
		t.Fatalf("asked for commands the Project already saved:\n%s", m.terminal.output.String())
	}
	if got := read(t, filepath.Join(m.directory, "docs/agents/issue-tracker.md")); got != tracker {
		t.Fatalf("overwrote the Project's own agent doc:\n%s", got)
	}
	committed := git(t, m.directory, "show", "--name-only", "--format=", "HEAD")
	if committed != ".gitignore\nAGENTS.md\ndocs/agents/domain.md\ndocs/agents/triage-labels.md" {
		t.Fatalf("committed the wrong files:\n%s", committed)
	}
}

func TestInitRejectsUnknownProjectSettings(t *testing.T) {
	m := newSetupProject(t, map[string]string{".perch.toml": "[commands]\ntest = \"true\"\nformat = \"gofmt\"\n"})

	err := m.init()

	if err == nil || !strings.Contains(err.Error(), "Project: parse .perch.toml") {
		t.Fatalf("want the unknown setting rejected, got %v", err)
	}
}

func TestInitAcceptsUnknownProjectSettingsItDoesNotRewrite(t *testing.T) {
	config := "[commands]\ntest = \"true\"\nbuild = \"\"\nlint = \"\"\nformat = \"gofmt\"\n"
	m := newSetupProject(t, map[string]string{".perch.toml": config})
	m.terminal.answers = []string{"yes"}

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	if got := read(t, filepath.Join(m.directory, ".perch.toml")); got != config {
		t.Fatalf("rewrote .perch.toml:\n%s", got)
	}
}

func TestInitKeepsTheProjectSpendingCapWhenItWritesTheCommands(t *testing.T) {
	m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n", ".perch.toml": "[budget]\ncap = 5.0\n"})
	m.terminal.answers = []string{"", "", "", "yes"}

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	got := git(t, m.directory, "show", "HEAD:.perch.toml")
	if !strings.Contains(got, "[budget]\ncap = 5.0") || !strings.Contains(got, "test = 'go test ./...'") {
		t.Fatalf("want the commands written and the cap kept:\n%s", got)
	}
}

func TestInitAddsTheIgnoreRuleOnlyWhenGitDoesNotAlreadyIgnoreRunState(t *testing.T) {
	for _, tt := range []struct{ name, before, after string }{
		{"no trailing newline", "node_modules", "node_modules\n.perch/\n"},
		{"already ignored", "/.perch/\nbin/\n", "/.perch/\nbin/\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n", ".gitignore": tt.before})
			m.terminal.answers = []string{"", "", "", "yes"}

			if err := m.init(); err != nil {
				t.Fatalf("%v\n%s", err, m.terminal.output.String())
			}

			if got := git(t, m.directory, "show", "HEAD:.gitignore"); got+"\n" != tt.after {
				t.Fatalf("want .gitignore %q, got %q", tt.after, got+"\n")
			}
		})
	}
}

func TestInitLeavesUnrelatedGitignoreEditsOutOfTheSetupCommit(t *testing.T) {
	m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n", ".gitignore": "bin/\n"})
	write(t, filepath.Join(m.directory, ".git/info/exclude"), ".perch/\n")
	write(t, filepath.Join(m.directory, ".gitignore"), "bin/\ntmp/\n")
	m.terminal.answers = []string{"", "", "", "yes"}

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	if committed := git(t, m.directory, "show", "--name-only", "--format=", "HEAD"); strings.Contains(committed, ".gitignore") {
		t.Fatalf("committed the developer's unrelated .gitignore edit as Project setup:\n%s", committed)
	}
	if got := git(t, m.directory, "status", "--porcelain"); got != "M .gitignore" {
		t.Fatalf("want the .gitignore edit left for the developer, got:\n%s", got)
	}
}

func TestInitRerunSaysWhenLeftoverSetupHoldsTheDevelopersEdits(t *testing.T) {
	m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n"})
	m.terminal.answers = []string{"", "", "", "no"}
	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}
	write(t, filepath.Join(m.directory, "AGENTS.md"), "# Project\n\nDraft rules.\n\n"+agentSkillsBlock)
	m.terminal.output.Reset()
	m.terminal.answers = []string{"no"}

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	if !strings.Contains(m.terminal.output.String(), "AGENTS.md (including your uncommitted changes to it)") {
		t.Fatalf("did not warn that AGENTS.md holds the developer's edits:\n%s", m.terminal.output.String())
	}
}

func TestInitRefusesToWriteThroughSymlinkedDirectories(t *testing.T) {
	m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n"})
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(m.directory, "docs")); err != nil {
		t.Fatal(err)
	}
	m.terminal.answers = []string{"", "", ""}

	err := m.init()

	if err == nil || !strings.Contains(err.Error(), "does not write through links") {
		t.Fatalf("want the symlinked docs directory refused, got %v", err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("wrote outside the Project: %v", entries)
	}
	if got := git(t, m.directory, "status", "--porcelain", "--untracked-files=all"); got != "?? docs" {
		t.Fatalf("wrote Project files before refusing:\n%s", got)
	}
}

func TestInitSaysWhenTheSetupCommitIncludesTheDevelopersEdits(t *testing.T) {
	m := newSetupProject(t, map[string]string{"go.mod": "module example.com/p\n", "CLAUDE.md": "# Project\n"})
	write(t, filepath.Join(m.directory, "CLAUDE.md"), "# Project\n\nDraft rules.\n")
	m.terminal.answers = []string{"", "", "", "no"}

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	if !strings.Contains(m.terminal.output.String(), "CLAUDE.md (including your uncommitted changes to it)") {
		t.Fatalf("did not warn that CLAUDE.md holds the developer's edits:\n%s", m.terminal.output.String())
	}
	if strings.Contains(m.terminal.output.String(), ".perch.toml (including") {
		t.Fatalf("flagged a file the developer had not edited:\n%s", m.terminal.output.String())
	}
}
