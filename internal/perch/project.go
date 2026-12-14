package perch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/pelletier/go-toml/v2"
)

const setupSkillDirectory = "skills/engineering/setup-matt-pocock-skills"

type agentDoc struct {
	path string
	// template is the upstream setup Skill template the doc is written from,
	// so the docs match upstream setup output without vendoring it.
	template string
	// heading and summary make the doc's sub-section of the Agent skills
	// block, in the upstream setup Skill's shape (see ADR-0004).
	heading, summary string
}

var agentDocs = []agentDoc{
	{"docs/agents/issue-tracker.md", "issue-tracker-local.md", "Issue tracker",
		"Issues live as local markdown files under `.scratch/`."},
	{"docs/agents/triage-labels.md", "triage-labels.md", "Triage labels",
		"Default five-role vocabulary: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`."},
	{"docs/agents/domain.md", "domain.md", "Domain docs",
		"Single-context: root `GLOSSARY.md` + `docs/adr/`."},
}

// subSection only points at a doc the Project already had, which may
// describe a different setup.
func (d agentDoc) subSection(kept bool) string {
	summary := d.summary + " "
	if kept {
		summary = ""
	}
	return "### " + d.heading + "\n\n" + summary + "See `" + d.path + "`.\n"
}

// projectConfig is the committed .perch.toml as a Run reads it.
type projectConfig struct {
	Commands commands      `toml:"commands"`
	Budget   projectBudget `toml:"budget"`
}

// readProjectConfig decodes the .perch.toml in dir. A missing file is an
// error wrapping fs.ErrNotExist.
func readProjectConfig(dir string) (projectConfig, error) {
	data, err := os.ReadFile(filepath.Join(dir, ".perch.toml"))
	if err != nil {
		return projectConfig{}, fmt.Errorf("read the committed .perch.toml: %w", err)
	}
	return decodeProjectConfig(data)
}

func decodeProjectConfig(data []byte) (projectConfig, error) {
	var config projectConfig
	if err := toml.Unmarshal(data, &config); err != nil {
		return config, fmt.Errorf("parse the committed .perch.toml: %w", err)
	}
	return config, nil
}

// startCommands are the commands in .perch.toml as committed at the Run's
// start Checkpoint, or the defaults when it has none. The model can edit the
// worktree's copy, and a Checkpoint commits that edit, so a Stage must not
// choose the command that verifies it.
func startCommands(ctx context.Context, worktree, start string) (commands, error) {
	var config projectConfig
	entry, err := gitStdout(ctx, worktree, "ls-tree", "--name-only", start, "--", ".perch.toml")
	if err != nil {
		return commands{}, fmt.Errorf("read the committed .perch.toml: %w", err)
	}
	if entry != "" {
		data, err := gitStdout(ctx, worktree, "cat-file", "blob", start+":.perch.toml")
		if err != nil {
			return commands{}, fmt.Errorf("read the committed .perch.toml: %w", err)
		}
		if config, err = decodeProjectConfig([]byte(data)); err != nil {
			return commands{}, err
		}
	}
	if config.Commands.test() == "" {
		return commands{}, fmt.Errorf("configure commands.test in the committed .perch.toml")
	}
	return config.Commands, nil
}

func (c commands) test() string { return strings.TrimSpace(c.Test) }

// allowed are the configured commands a Stage run may execute.
func (c commands) allowed() []string {
	var allowed []string
	for _, command := range []string{c.Test, c.Build, c.Lint} {
		if strings.TrimSpace(command) != "" {
			allowed = append(allowed, strings.TrimSpace(command))
		}
	}
	return allowed
}

// projectSetup is .perch.toml as perch init reads and writes it.
type projectSetup struct {
	Commands projectCommands `toml:"commands"`
	Budget   *projectBudget  `toml:"budget,omitempty"`
}

type projectBudget struct {
	Cap *float64 `toml:"cap,omitempty"`
}

// projectCommands records a nil command as never confirmed, and "" as
// confirmed as none, so perch init asks for each command once.
type projectCommands struct {
	Test  *string `toml:"test"`
	Build *string `toml:"build"`
	Lint  *string `toml:"lint"`
}

// fields lists the commands in the order perch init asks for them.
func (c *projectCommands) fields() []struct {
	name  string
	value **string
} {
	return []struct {
		name  string
		value **string
	}{{"Test", &c.Test}, {"Build", &c.Build}, {"Lint", &c.Lint}}
}

func (c projectCommands) missing() bool {
	return c.Test == nil || *c.Test == "" || c.Build == nil || c.Lint == nil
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
	// Templates, answers and write targets are all checked before the first
	// write, so those failures leave the Project untouched.
	files := map[string]string{}
	kept := map[string]bool{}
	for _, doc := range agentDocs {
		template, err := os.ReadFile(filepath.Join(skills, setupSkillDirectory, doc.template))
		if err != nil {
			return "", fmt.Errorf("read the agent docs template %s from the Skills in %s (rerun perch init once the Skills step succeeds): %w",
				doc.template, skills, err)
		}
		if _, err := os.Lstat(filepath.Join(top, doc.path)); os.IsNotExist(err) {
			files[doc.path] = string(template)
		} else if err != nil {
			return "", err
		} else {
			kept[doc.path] = true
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
	if updated := withAgentSkills(existing, kept); updated != existing {
		files[instructions] = updated
	}
	saved, err := readProjectFile(top, ".perch.toml")
	if err != nil {
		return "", err
	}
	config, err := parseProjectConfig(saved, false)
	if err != nil {
		return "", err
	}
	if config.Commands.missing() {
		if _, err := parseProjectConfig(saved, true); err != nil {
			return "", err
		}
		confirmed, err := confirmCommands(ctx, options.Terminal, config.Commands, detectCommands(top))
		if err != nil {
			return "", err
		}
		data, err := toml.Marshal(projectSetup{Commands: confirmed, Budget: config.Budget})
		if err != nil {
			return "", err
		}
		files[".perch.toml"] = string(data)
	}
	if err := ignoresRunState(ctx, top); err != nil {
		gitignore, err := readProjectFile(top, ".gitignore")
		if err != nil {
			return "", err
		}
		if gitignore != "" && !strings.HasSuffix(gitignore, "\n") {
			gitignore += "\n"
		}
		files[".gitignore"] = gitignore + ".perch/\n"
	}

	managed := managedFiles(instructions)
	// The commit takes whole files, so the developer is told when it would
	// include their own uncommitted edits.
	dirty := map[string]bool{}
	for _, file := range managed {
		if dirty[file.path], err = uncommitted(ctx, top, file.path); err != nil {
			return "", err
		}
	}
	for path := range files {
		if err := checkWritable(top, path); err != nil {
			return "", err
		}
	}
	for path, content := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(top, path)), 0755); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(top, path), []byte(content), 0644); err != nil {
			return "", err
		}
	}
	if err := ignoresRunState(ctx, top); err != nil {
		return "", fmt.Errorf("added .perch/ to .gitignore, but another ignore rule still includes it; remove that rule and rerun perch init")
	}

	var pending []setupFile
	for _, file := range managed {
		if _, written := files[file.path]; !written {
			// An earlier perch init may have left its setup uncommitted, but
			// other uncommitted edits to the file are the developer's own.
			current, err := readProjectFile(top, file.path)
			if err != nil {
				return "", err
			}
			committed, _ := gitCommand(ctx, top, "show", "HEAD:"+file.path)
			if !file.holdsSetup(current) || file.holdsSetup(committed) {
				continue
			}
		}
		if changed, err := uncommitted(ctx, top, file.path); err != nil {
			return "", err
		} else if changed {
			pending = append(pending, setupFile{path: file.path, developerEdits: dirty[file.path]})
		}
	}
	if len(pending) == 0 {
		return "already set up.", nil
	}
	slices.SortFunc(pending, func(a, b setupFile) int { return strings.Compare(a.path, b.path) })
	return commitSetup(ctx, options.Terminal, top, pending)
}

type setupFile struct {
	path string
	// developerEdits marks a file that had uncommitted changes before Perch
	// edited it.
	developerEdits bool
}

func uncommitted(ctx context.Context, top, path string) (bool, error) {
	status, err := gitStdout(ctx, top, "status", "--porcelain", "--untracked-files=all", "--", path)
	return status != "", err
}

// confirmCommands asks the developer to confirm or correct each command the
// Project has not saved, offering the detected one.
func confirmCommands(ctx context.Context, terminal Terminal, saved, detected projectCommands) (projectCommands, error) {
	if err := terminal.Show("Confirm the Project's commands: press Enter to accept the value in brackets, type a replacement, or enter - for none.\n"); err != nil {
		return projectCommands{}, err
	}
	confirmed := saved
	if confirmed.Test != nil && *confirmed.Test == "" {
		confirmed.Test = nil
	}
	offered := detected.fields()
	for i, command := range confirmed.fields() {
		if *command.value != nil {
			continue
		}
		var offer string
		if *offered[i].value != nil {
			offer = **offered[i].value
		}
		if err := terminal.Show(fmt.Sprintf("%s command [%s]: ", command.name, offer)); err != nil {
			return projectCommands{}, err
		}
		answer, err := answerLine(ctx, terminal)
		if err != nil {
			return projectCommands{}, err
		}
		switch answer = strings.TrimSpace(answer); answer {
		case "":
		case "-":
			offer = ""
		default:
			offer = answer
		}
		*command.value = &offer
	}
	if *confirmed.Test == "" {
		return projectCommands{}, fmt.Errorf("a test command is required, because perch feature runs it before every Run; rerun perch init and enter one")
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

type managedFile struct {
	path string
	// holdsSetup reports whether content, "" for a missing file, holds the
	// file's part of the Project setup.
	holdsSetup func(content string) bool
}

func managedFiles(instructions string) []managedFile {
	kept := map[string]bool{}
	for _, doc := range agentDocs {
		kept[doc.path] = true
	}
	files := []managedFile{
		{".gitignore", func(content string) bool {
			for _, line := range strings.Split(content, "\n") {
				switch strings.TrimSpace(line) {
				case ".perch/", ".perch", "/.perch/", "/.perch":
					return true
				}
			}
			return false
		}},
		{".perch.toml", func(content string) bool {
			config, err := parseProjectConfig(content, false)
			return err == nil && !config.Commands.missing()
		}},
		// Every agent doc exists once perch init has written them.
		{instructions, func(content string) bool {
			return strings.TrimSpace(withAgentSkills(content, kept)) == strings.TrimSpace(content)
		}},
	}
	for _, doc := range agentDocs {
		files = append(files, managedFile{doc.path, func(content string) bool { return content != "" }})
	}
	return files
}

// parseProjectConfig is strict before perch init rewrites the file, which
// would silently drop settings it does not know.
func parseProjectConfig(data string, strict bool) (projectSetup, error) {
	var config projectSetup
	decoder := toml.NewDecoder(strings.NewReader(data))
	if strict {
		decoder.DisallowUnknownFields()
	}
	if err := decoder.Decode(&config); err != nil {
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

// checkWritable refuses a path that is, or is beneath, a symlink, which
// could point outside the Project.
func checkWritable(top, path string) error {
	if err := refuseSymlinkedParents(top, path); err != nil {
		return fmt.Errorf("%s %w; Perch does not write through links", path, err)
	}
	if info, err := os.Lstat(filepath.Join(top, path)); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; Perch does not write through links", path)
	}
	return nil
}

// writeWorktreeFile writes data at a worktree-relative path without following
// symlinks: checkWritable on parents and the leaf, then O_NOFOLLOW.
func writeWorktreeFile(worktree, rel string, data []byte, mode os.FileMode) error {
	if rel == "" || filepath.IsAbs(rel) {
		return fmt.Errorf("%s must be worktree-relative", rel)
	}
	if err := checkWritable(worktree, rel); err != nil {
		return err
	}
	full := filepath.Join(worktree, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	if err := checkWritable(worktree, rel); err != nil {
		return err
	}
	file, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, mode)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}

// commitSetup asks once to commit exactly files, so changes the developer
// has staged elsewhere stay out of the commit, and otherwise shows how to
// commit them.
func commitSetup(ctx context.Context, terminal Terminal, top string, files []setupFile) (string, error) {
	branch, err := gitCommand(ctx, top, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		branch = "a detached HEAD"
	}
	var paths []string
	list := "Project setup changed:\n"
	for _, file := range files {
		paths = append(paths, file.path)
		list += "  " + file.path
		if file.developerEdits {
			list += " (including your uncommitted changes to it)"
		}
		list += "\n"
	}
	add := append([]string{"add", "--"}, paths...)
	commit := append([]string{"commit", "-m", "Perch: Project setup", "--"}, paths...)
	if err := terminal.Show(fmt.Sprintf("%sCommit these Project setup files on %s? [yes/no]\n", list, branch)); err != nil {
		return "", err
	}
	answer, err := terminal.Answer(ctx)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(strings.TrimSpace(answer), "yes") {
		if err := terminal.Show(fmt.Sprintf("Not committed. perch feature needs these files committed; run:\n  %s\n  %s\n",
			shellCommand(top, add), shellCommand(top, commit))); err != nil {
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

// shellCommand renders git -C top args for the developer to paste.
func shellCommand(top string, args []string) string {
	words := []string{"git", "-C", shellQuote(top)}
	for _, arg := range args {
		words = append(words, shellQuote(arg))
	}
	return strings.Join(words, " ")
}

func shellQuote(word string) string {
	if word != "" && strings.Trim(word, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./-") == "" {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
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

// withAgentSkills returns instructions with the managed sub-sections of the
// "## Agent skills" section, which runs to the next level-one or level-two
// heading, written or added, keeping the developer's other content in it. A
// missing section is appended. The sub-section of a kept agent doc is left
// alone, so the block never contradicts it.
func withAgentSkills(instructions string, kept map[string]bool) string {
	lines := strings.SplitAfter(instructions, "\n")
	start, end := -1, len(lines)
	for i, line := range lines {
		heading := strings.TrimRight(line, " \t\r\n")
		if start < 0 && heading == "## Agent skills" {
			start = i
		} else if start >= 0 && (strings.HasPrefix(heading, "## ") || strings.HasPrefix(heading, "# ")) {
			end = i
			break
		}
	}
	if start < 0 {
		block := agentSkillsSection("", nil, kept)
		if instructions == "" {
			return block
		}
		return strings.TrimRight(instructions, "\n") + "\n\n" + block
	}
	var preamble string
	var subSections []string
	for _, line := range lines[start+1 : end] {
		if strings.HasPrefix(line, "### ") {
			subSections = append(subSections, "")
		}
		if len(subSections) == 0 {
			preamble += line
		} else {
			subSections[len(subSections)-1] += line
		}
	}
	block := agentSkillsSection(preamble, subSections, kept)
	if end < len(lines) {
		block += "\n"
	}
	return strings.Join(lines[:start], "") + block + strings.Join(lines[end:], "")
}

// agentSkillsSection renders the section from its existing preamble and
// sub-sections, replacing the managed ones in place and adding those missing
// after the last managed one present.
func agentSkillsSection(preamble string, subSections []string, kept map[string]bool) string {
	managed := func(subSection string) int {
		heading, _, _ := strings.Cut(subSection, "\n")
		return slices.IndexFunc(agentDocs, func(doc agentDoc) bool {
			return strings.TrimSpace(strings.TrimPrefix(heading, "### ")) == doc.heading
		})
	}
	var chunks []string
	present := map[int]bool{}
	last := -1
	for _, subSection := range subSections {
		if i := managed(subSection); i >= 0 && !present[i] {
			present[i] = true
			if !kept[agentDocs[i].path] {
				subSection = agentDocs[i].subSection(false)
			}
			last = len(chunks)
		}
		chunks = append(chunks, subSection)
	}
	var missing []string
	for i, doc := range agentDocs {
		if !present[i] {
			missing = append(missing, doc.subSection(kept[doc.path]))
		}
	}
	chunks = slices.Insert(chunks, last+1, missing...)
	section := "## Agent skills\n\n"
	if preamble = strings.Trim(preamble, "\n"); preamble != "" {
		section += preamble + "\n\n"
	}
	for i, chunk := range chunks {
		chunks[i] = strings.TrimRight(chunk, "\n") + "\n"
	}
	return section + strings.Join(chunks, "\n")
}

// makeTarget matches a rule for one of the commands, not a variable
// assignment such as "test := 1".
var makeTarget = regexp.MustCompile(`(?m)^(test|build|lint)[ \t]*:(?:[^=]|$)`)

// detectCommands offers, for each command, the first of: the Go toolchain
// for a go.mod, an npm script of the same name, or a Makefile target.
func detectCommands(top string) projectCommands {
	if _, err := os.Stat(filepath.Join(top, "go.mod")); err == nil {
		test, build, lint := "go test ./...", "go build ./...", "go vet ./..."
		return projectCommands{Test: &test, Build: &build, Lint: &lint}
	}
	var npm struct {
		Scripts map[string]string `json:"scripts"`
	}
	if data, err := os.ReadFile(filepath.Join(top, "package.json")); err == nil {
		_ = json.Unmarshal(data, &npm)
	}
	makefile, _ := os.ReadFile(filepath.Join(top, "Makefile"))
	var targets []string
	for _, match := range makeTarget.FindAllSubmatch(makefile, -1) {
		targets = append(targets, string(match[1]))
	}
	var detected projectCommands
	for _, command := range detected.fields() {
		name := strings.ToLower(command.name)
		var offer string
		switch {
		case npm.Scripts[name] != "" && name == "test":
			offer = "npm test"
		case npm.Scripts[name] != "":
			offer = "npm run " + name
		case slices.Contains(targets, name):
			offer = "make " + name
		default:
			continue
		}
		*command.value = &offer
	}
	return detected
}
