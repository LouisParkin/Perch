package perch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

const setupTemplates = "skills/engineering/setup-matt-pocock-skills"

const agentSkillsBlock = "## Agent skills\n\n" +
	"### Issue tracker\n\nIssues live as local markdown files under `.scratch/`. See `docs/agents/issue-tracker.md`.\n\n" +
	"### Triage labels\n\nDefault five-role vocabulary: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`. See `docs/agents/triage-labels.md`.\n\n" +
	"### Domain docs\n\nSingle-context: root `GLOSSARY.md` + `docs/adr/`. See `docs/agents/domain.md`.\n"

// agentDocs maps each agent doc to the upstream setup Skill template it is
// written from, so the docs match upstream setup output without vendoring it.
var agentDocs = []struct{ path, template string }{
	{"docs/agents/issue-tracker.md", "issue-tracker-local.md"},
	{"docs/agents/triage-labels.md", "triage-labels.md"},
	{"docs/agents/domain.md", "domain.md"},
}

type projectConfig struct {
	Commands commands `toml:"commands"`
}

// setUpProject is the per-repo part of perch init. skills is the Skills
// directory perch feature uses.
func setUpProject(ctx context.Context, options Options, skills string) (string, error) {
	top, err := gitCommand(ctx, options.Directory, "rev-parse", "--show-toplevel")
	if err != nil {
		if strings.Contains(err.Error(), "not a git repository") {
			return "skipped (not in a git repository).", nil
		}
		return "", err
	}
	// Everything is read and confirmed before anything is written, so a
	// failure leaves the Project untouched.
	files := map[string]string{}
	for _, doc := range agentDocs {
		template, err := os.ReadFile(filepath.Join(skills, setupTemplates, doc.template))
		if err != nil {
			return "", fmt.Errorf("read the agent docs template %s from the Skills in %s (rerun perch init once the Skills step succeeds): %w",
				doc.template, skills, err)
		}
		if _, err := os.Lstat(filepath.Join(top, doc.path)); os.IsNotExist(err) {
			files[doc.path] = string(template)
		} else if err != nil {
			return "", err
		}
	}
	instructions, err := instructionsFile(top)
	if err != nil {
		return "", err
	}
	existing, err := readProjectFile(top, instructions)
	if err != nil {
		return "", err
	}
	if updated := withAgentSkills(existing); updated != existing {
		files[instructions] = updated
	}
	saved, err := readProjectFile(top, ".perch.toml")
	if err != nil {
		return "", err
	}
	config, err := parseProjectConfig(saved)
	if err != nil {
		return "", err
	}
	if config.Commands.Test == "" {
		confirmed, err := confirmCommands(ctx, options.Terminal, config.Commands, detectCommands(top))
		if err != nil {
			return "", err
		}
		data, err := toml.Marshal(projectConfig{Commands: confirmed})
		if err != nil {
			return "", err
		}
		files[".perch.toml"] = string(data)
	}

	managed := []string{".gitignore", ".perch.toml", instructions}
	for _, doc := range agentDocs {
		managed = append(managed, doc.path)
	}
	written := map[string]bool{}
	for path, content := range files {
		if err := writeProjectFile(top, path, content); err != nil {
			return "", err
		}
		written[path] = true
	}
	if _, err := gitCommand(ctx, top, "check-ignore", "--quiet", ".perch/"); err != nil {
		gitignore, err := readProjectFile(top, ".gitignore")
		if err != nil {
			return "", err
		}
		if gitignore != "" && !strings.HasSuffix(gitignore, "\n") {
			gitignore += "\n"
		}
		if err := writeProjectFile(top, ".gitignore", gitignore+".perch/\n"); err != nil {
			return "", err
		}
		written[".gitignore"] = true
		if _, err := gitCommand(ctx, top, "check-ignore", "--quiet", ".perch/"); err != nil {
			return "", fmt.Errorf("added .perch/ to .gitignore, but another ignore rule still includes it; remove that rule and rerun perch init")
		}
	}

	var paths []string
	for _, path := range managed {
		if !written[path] && committedSetup(ctx, top, path) {
			continue
		}
		status, err := gitCommand(ctx, top, "status", "--porcelain", "--untracked-files=all", "--", path)
		if err != nil {
			return "", err
		}
		if status != "" {
			paths = append(paths, path)
		}
	}
	if len(paths) == 0 {
		return "already set up.", nil
	}
	slices.Sort(paths)
	return commitSetup(ctx, options.Terminal, top, paths)
}

// confirmCommands asks the developer to confirm or correct each command,
// offering the saved value, else the detected one.
func confirmCommands(ctx context.Context, terminal Terminal, saved, detected commands) (commands, error) {
	if err := terminal.Show("Confirm the Project's commands: press Enter to accept the value in brackets, type a replacement, or enter - for none.\n"); err != nil {
		return commands{}, err
	}
	var confirmed commands
	for _, command := range []struct {
		name, saved, detected string
		value                 *string
	}{
		{"Test", saved.Test, detected.Test, &confirmed.Test},
		{"Build", saved.Build, detected.Build, &confirmed.Build},
		{"Lint", saved.Lint, detected.Lint, &confirmed.Lint},
	} {
		offered := command.saved
		if offered == "" {
			offered = command.detected
		}
		if err := terminal.Show(fmt.Sprintf("%s command [%s]: ", command.name, offered)); err != nil {
			return commands{}, err
		}
		answer, err := answerLine(ctx, terminal)
		if err != nil {
			return commands{}, err
		}
		switch answer = strings.TrimSpace(answer); answer {
		case "":
			*command.value = offered
		case "-":
		default:
			*command.value = answer
		}
	}
	if confirmed.Test == "" {
		return commands{}, fmt.Errorf("a test command is required, because perch feature runs it before every Run; rerun perch init and enter one")
	}
	return confirmed, nil
}

// answerLine reads an answer that may be empty from terminals that support
// it, such as the Console, whose Answer insists on text.
func answerLine(ctx context.Context, terminal Terminal) (string, error) {
	if lines, ok := terminal.(interface {
		AnswerLine(context.Context) (string, error)
	}); ok {
		return lines.AnswerLine(ctx)
	}
	return terminal.Answer(ctx)
}

// committedSetup reports whether HEAD already holds path's part of the
// Project setup, so later uncommitted edits by the developer are not offered
// for a setup commit.
func committedSetup(ctx context.Context, top, path string) bool {
	content, err := gitCommand(ctx, top, "show", "HEAD:"+path)
	if err != nil {
		return false
	}
	switch path {
	case ".gitignore":
		for _, line := range strings.Split(content, "\n") {
			switch strings.TrimSpace(line) {
			case ".perch/", ".perch", "/.perch/", "/.perch":
				return true
			}
		}
		return false
	case ".perch.toml":
		config, err := parseProjectConfig(content)
		return err == nil && config.Commands.Test != ""
	}
	for _, doc := range agentDocs {
		if path == doc.path {
			return true
		}
	}
	// gitCommand trims the trailing newline that withAgentSkills keeps.
	return withAgentSkills(content+"\n") == content+"\n"
}

func parseProjectConfig(data string) (projectConfig, error) {
	var config projectConfig
	if err := toml.NewDecoder(strings.NewReader(data)).DisallowUnknownFields().Decode(&config); err != nil {
		return config, fmt.Errorf("parse .perch.toml: %w", err)
	}
	return config, nil
}

// readProjectFile returns the content of a Project file, or "" if it does
// not exist.
func readProjectFile(top, path string) (string, error) {
	data, err := os.ReadFile(filepath.Join(top, path))
	if os.IsNotExist(err) {
		return "", nil
	}
	return string(data), err
}

// writeProjectFile refuses to write through a symlink, which could point
// outside the Project.
func writeProjectFile(top, path, content string) error {
	target := filepath.Join(top, path)
	if info, err := os.Lstat(target); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; Perch does not write through links", path)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	return os.WriteFile(target, []byte(content), 0644)
}

// commitSetup asks once to commit exactly paths, so changes the developer
// has staged stay out of the commit, and otherwise shows how to commit them.
func commitSetup(ctx context.Context, terminal Terminal, top string, paths []string) (string, error) {
	branch, err := gitCommand(ctx, top, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		branch = "a detached HEAD"
	}
	add := append([]string{"add", "--"}, paths...)
	commit := append([]string{"commit", "-m", "Perch: Project setup", "--"}, paths...)
	if err := terminal.Show(fmt.Sprintf("Project setup changed:\n  %s\nCommit these Project setup files on %s? [yes/no]\n",
		strings.Join(paths, "\n  "), branch)); err != nil {
		return "", err
	}
	answer, err := terminal.Answer(ctx)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(strings.TrimSpace(answer), "yes") {
		if err := terminal.Show(fmt.Sprintf("Not committed. perch feature needs these files committed; in %s run:\n  git %s\n  git commit -m \"Perch: Project setup\" -- %s\n",
			top, strings.Join(add, " "), strings.Join(paths, " "))); err != nil {
			return "", err
		}
		return "set up, not committed.", nil
	}
	if _, err := gitCommand(ctx, top, add...); err != nil {
		return "", err
	}
	if _, err := gitCommand(ctx, top, commit...); err != nil {
		return "", err
	}
	return fmt.Sprintf("set up and committed on %s.", branch), nil
}

// instructionsFile picks the agent instructions file to edit, relative to
// top: CLAUDE.md, else AGENTS.md, else a new AGENTS.md. A link is resolved so
// its target is edited once; it must stay inside the Project.
func instructionsFile(top string) (string, error) {
	for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
		info, err := os.Lstat(filepath.Join(top, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return name, nil
		}
		root, err := filepath.EvalSymlinks(top)
		if err != nil {
			return "", err
		}
		target, err := filepath.EvalSymlinks(filepath.Join(top, name))
		if err != nil {
			return "", fmt.Errorf("resolve %s: %w", name, err)
		}
		rel, err := filepath.Rel(root, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			return "", fmt.Errorf("%s links outside the Project to %s; Perch only edits files inside the Project", name, target)
		}
		return filepath.ToSlash(rel), nil
	}
	return "AGENTS.md", nil
}

// withAgentSkills returns instructions with the Agent skills block replacing
// an existing "## Agent skills" section, which runs to the next level-two
// heading or the end of the file, or appended when there is none.
func withAgentSkills(instructions string) string {
	lines := strings.SplitAfter(instructions, "\n")
	start := -1
	for i, line := range lines {
		heading := strings.TrimRight(line, " \t\r\n")
		if start < 0 && heading == "## Agent skills" {
			start = i
		} else if start >= 0 && strings.HasPrefix(heading, "## ") {
			return strings.Join(lines[:start], "") + agentSkillsBlock + "\n" + strings.Join(lines[i:], "")
		}
	}
	if start >= 0 {
		return strings.Join(lines[:start], "") + agentSkillsBlock
	}
	if instructions == "" {
		return agentSkillsBlock
	}
	return strings.TrimRight(instructions, "\n") + "\n\n" + agentSkillsBlock
}

// makeTarget matches a rule for one of the commands, not a variable
// assignment such as "test := 1".
var makeTarget = regexp.MustCompile(`(?m)^(test|build|lint)[ \t]*:(?:[^=]|$)`)

// detectCommands offers, for each command, the first of: the Go toolchain
// for a go.mod, an npm script of the same name, or a Makefile target.
func detectCommands(top string) commands {
	if _, err := os.Stat(filepath.Join(top, "go.mod")); err == nil {
		return commands{Test: "go test ./...", Build: "go build ./...", Lint: "go vet ./..."}
	}
	var detected commands
	var npm struct {
		Scripts map[string]string `json:"scripts"`
	}
	if data, err := os.ReadFile(filepath.Join(top, "package.json")); err == nil && json.Unmarshal(data, &npm) == nil {
		if npm.Scripts["test"] != "" {
			detected.Test = "npm test"
		}
		if npm.Scripts["build"] != "" {
			detected.Build = "npm run build"
		}
		if npm.Scripts["lint"] != "" {
			detected.Lint = "npm run lint"
		}
	}
	makefile, _ := os.ReadFile(filepath.Join(top, "Makefile"))
	var targets []string
	for _, match := range makeTarget.FindAllSubmatch(makefile, -1) {
		targets = append(targets, string(match[1]))
	}
	for _, target := range []struct {
		name  string
		value *string
	}{{"test", &detected.Test}, {"build", &detected.Build}, {"lint", &detected.Lint}} {
		if *target.value == "" && slices.Contains(targets, target.name) {
			*target.value = "make " + target.name
		}
	}
	return detected
}
