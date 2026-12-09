package perch

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// verifiedClaudeVersions are the Claude Code releases whose process contract
// Perch has checked. Later patch releases on the same major.minor line are
// accepted in good faith (ADR-0001); validateInit's startup checks still fail
// closed. installClaudeVersion is what perch init installs.
var verifiedClaudeVersions = []string{"2.1.332", "2.1.333"}

const installClaudeVersion = "2.1.333"

// claudeVersionSupport reports whether version is accepted, and whether it is
// one of the verified releases rather than a good-faith patch release.
func claudeVersionSupport(version string) (supported, verified bool) {
	if slices.Contains(verifiedClaudeVersions, version) {
		return true, true
	}
	base, _ := parseClaudeVersion(verifiedClaudeVersions[0])
	got, ok := parseClaudeVersion(version)
	return ok && got[0] == base[0] && got[1] == base[1] && got[2] >= base[2], false
}

func parseClaudeVersion(version string) ([3]int, bool) {
	var parsed [3]int
	parts := strings.Split(version, ".")
	if len(parts) != 3 {
		return parsed, false
	}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || strconv.Itoa(n) != part {
			return parsed, false
		}
		parsed[i] = n
	}
	return parsed, true
}

func claudeVersionLine() string {
	base, _ := parseClaudeVersion(verifiedClaudeVersions[0])
	return fmt.Sprintf("%d.%d", base[0], base[1])
}

func supportedClaudeVersions() string {
	return fmt.Sprintf("%s and later %s patch releases", verifiedClaudeVersions[0], claudeVersionLine())
}

const grillSteering = `Run only mattpocock-skills:grill-with-docs, using
mattpocock-skills:grilling and mattpocock-skills:domain-modeling as needed.
Read the Project's AGENTS.md or CLAUDE.md first, if present. Do not spawn
sub-agents or start other Stages. Use Read, Glob and Grep instead of Bash.
Ask questions as ordinary text, not AskUserQuestion: Perch owns terminal Q&A.
Record settled terms and decisions in GLOSSARY.md and docs/adr/ as you go.
Do not implement code, commit, push, or access the network.
Summarize the shared understanding when the design is settled. Perch, not
the model, obtains final developer approval and makes the Checkpoint.`

const specSteering = `Run only mattpocock-skills:to-spec.
Read the Project's AGENTS.md or CLAUDE.md first, if present, and respect its
GLOSSARY.md and ADRs. Do not spawn sub-agents or start other Stages.
Use Read, Glob and Grep instead of Bash. Synthesize the approved grill
conversation supplied in the prompt; do not interview the developer again.
Write the Spec to the .scratch/<slug>/spec.md path supplied in the prompt,
not to the issue tracker, even if Project instructions normally publish there.
Include a nonempty "## Test seams" section naming the proposed public test
boundaries and the observable behavior they cover, preferring existing seams.
Do not stop for separate seam confirmation: Perch shows the entire Spec,
including those seams, for developer approval after you write it.
On a change request, revise that same file and retain the test-seams section.
Do not implement code, commit, push, or access the network.
Perch, not the model, obtains final approval and makes the Checkpoint.`

// stageRunner is what the Claude Code runner needs for one Stage.
type stageRunner struct {
	steering       string
	requiredSkills []string
	tools          string
	allowedTools   func(StageRequest) string
	denied         string
}

func worktreeFiles(request StageRequest) string {
	dir := filepath.ToSlash(request.Directory)
	return "Read(/" + dir + "/**),Edit(/" + dir + "/**)"
}

func worktreeFilesAndSkills(request StageRequest) string {
	return "Skill," + worktreeFiles(request)
}

func worktreeReadOnly(request StageRequest) string {
	return "Read(/" + filepath.ToSlash(request.Directory) + "/**)"
}

// worktreeFilesSkillsAndCommands also lets the model run the Project's own
// commands, which tdd needs to see red and green.
func worktreeFilesSkillsAndCommands(request StageRequest) string {
	return "Skill," + worktreeFilesAndCommands(request)
}

func worktreeFilesAndCommands(request StageRequest) string {
	// git diff, log and show can write any path with --output; status can't.
	rules := []string{worktreeFiles(request), "Bash(git status:*)"}
	for _, command := range request.AllowedCommands {
		// The exact command, optionally with trailing arguments; never a
		// shorter prefix, which for launchers like "bundle exec" runs anything.
		rules = append(rules, "Bash("+command+")", "Bash("+command+":*)")
	}
	return strings.Join(rules, ",")
}

const (
	designTools    = "Read,Glob,Grep,Edit,Write,Skill"
	implementTools = "Read,Glob,Grep,Edit,Write,Skill,Bash"
	fixTools       = "Read,Glob,Grep,Edit,Write,Bash"
	deniedAgents   = "Task,Agent,WebFetch,WebSearch,Workflow,EnterWorktree,ExitWorktree,mcp__*"
	deniedDesign   = "Bash," + deniedAgents
	// Perch runs the tests and makes the Checkpoint; the model never commits,
	// pushes, or runs gh, curl or wget directly.
	// git diff, log, show and format-patch take --output and similar, which
	// write anywhere; dontAsk runs read-only commands without an allow rule.
	deniedImplement = deniedAgents + ",Bash(git commit:*),Bash(git push:*),Bash(git reset:*),Bash(gh:*),Bash(curl:*),Bash(wget:*)" +
		",Bash(git diff:*),Bash(git log:*),Bash(git show:*),Bash(git format-patch:*)"
)

var stageRunners = map[string]stageRunner{
	"grill":     {grillSteering, []string{"grill-with-docs", "grilling", "domain-modeling"}, designTools, worktreeFilesAndSkills, deniedDesign},
	"spec":      {specSteering, []string{"to-spec"}, designTools, worktreeFilesAndSkills, deniedDesign},
	"plan":      {planSteering, []string{"to-tickets"}, designTools, worktreeFilesAndSkills, deniedDesign},
	"rate":      {rateSteering, nil, "", worktreeReadOnly, deniedDesign},
	"implement": {implementSteering, []string{"tdd"}, implementTools, worktreeFilesSkillsAndCommands, deniedImplement},
	// Review and deliver read the diff Perch gives them, without Bash: under
	// dontAsk, read-only commands run without an allow rule.
	"review-standards": {reviewStandardsSteering, []string{"code-review"}, designTools, findingsOnly, deniedDesign},
	"review-spec":      {reviewSpecSteering, []string{"code-review"}, designTools, findingsOnly, deniedDesign},
	"fix":              {fixSteering, nil, fixTools, worktreeFilesAndCommands, deniedImplement},
	"deliver":          {deliverSteering, []string{"pr"}, designTools, prTextOnly, deniedDesign},
}

// findingsOnly lets a review run read the worktree, including a diff file,
// and write only its own findings file.
func findingsOnly(request StageRequest) string {
	return scratchFileOnly(request, worktreeCheckpoints(request.Directory).scratch(request.Stage+".md"))
}

// prTextOnly lets the PR-text call write only pr.md.
func prTextOnly(request StageRequest) string {
	return scratchFileOnly(request, worktreeCheckpoints(request.Directory).scratch("pr.md"))
}

func scratchFileOnly(request StageRequest, path string) string {
	dir := filepath.ToSlash(request.Directory)
	return "Skill,Read(/" + dir + "/**),Edit(/" + dir + "/" + filepath.ToSlash(path) + ")"
}

const deliverSteering = `Run only mattpocock-skills:pr, to describe the Run's branch for its
draft pull request. Read the Project's AGENTS.md or CLAUDE.md first, if
present, and use its GLOSSARY.md terms. Do not spawn sub-agents or start
other Stages. Do not ask questions; Perch runs this call unattended.
The prompt has the diff since the fixed point in it, or names the file that
holds it when it is too large: read that file in parts. Run no shell commands.
Write the description to the pr.md file named in the
prompt: the first line is "# <title>", a short title, then a blank line, then
the body in the Skill's template. Change no other file. Do not commit, push,
run gh, or access the network: Perch shows the description to the developer
and, on approval, pushes the branch and opens the draft pull request itself.`

const reviewSteering = `Read the Project's AGENTS.md or CLAUDE.md first, if present.
Do not spawn sub-agents: review this one axis yourself, in this context.
The fixed point in the prompt is the plan Checkpoint: it resolves and the diff
is what implement added. The prompt includes the whole diff when it fits;
otherwise it names the file that holds it: read that file in parts.
Run no shell commands.
Do not ask questions; Perch runs this Stage unattended.
Write the findings to the findings file named in the prompt, and change no
other file. Do not edit code, commit, push, or access the network: Perch
commits the findings and a later Stage acts on them.`

const reviewStandardsSteering = `Run only mattpocock-skills:code-review, and only its Standards axis:
the Project's documented coding standards plus the Skill's smell baseline.
Do not review conformance to the Spec; a separate run covers that axis.
Put the findings under a "## Standards" heading; Perch checks for it.
` + reviewSteering

const reviewSpecSteering = `Run only mattpocock-skills:code-review, and only its Spec axis:
does the diff faithfully implement the approved Spec at the path in the
prompt? That file is the originating spec; do not consult the issue tracker.
Do not review coding standards; a separate run covers that axis.
Put the findings under a "## Spec" heading; Perch checks for it.
` + reviewSteering

const fixSteering = `Make one pass over the review findings named in the prompt.
Read the Project's AGENTS.md or CLAUDE.md first, if present, and respect its
GLOSSARY.md and ADRs. Do not spawn sub-agents, run Skills or start other Stages.
Change code only for findings that warrant it; a judgement call you disagree
with may stay as it is. Leave the findings files and the Spec unchanged.
Keep the Project's tests passing. Run only the Project's own test, build and
lint commands. Do not ask questions. Do not commit, push, or access the
network: Perch runs the tests itself and makes the Checkpoint.`

const implementSteering = `Run only mattpocock-skills:tdd, for the single Ticket named in the prompt.
Read the Project's AGENTS.md or CLAUDE.md first, if present, and respect its
GLOSSARY.md and ADRs. Do not spawn sub-agents or start other Stages.
The developer approved the Spec, including the seams in its Test seams
section: test at those seams and do not stop to confirm them.
Do not call code-review: Perch reviews the work in a later Stage.
Implement only this Ticket's acceptance criteria. Run only the Project's
own test, build and lint commands. Do not commit, push, or access the
network: Perch runs the tests itself and makes the Checkpoint.`

const planSteering = `Run only mattpocock-skills:to-tickets.
Read the Project's AGENTS.md or CLAUDE.md first, if present, and respect its
GLOSSARY.md and ADRs. Do not spawn sub-agents or start other Stages.
Use Read, Glob and Grep instead of Bash. The developer has already approved
the Spec named in the prompt, and that approval covers the breakdown: do not
ask for approval or iterate on the breakdown with the developer.
Write one Ticket file per Ticket in the issues directory named in the prompt,
as NN-<slug>.md numbered from 01 in dependency order, blockers first, not to
the issue tracker, even if Project instructions normally publish there.
Each file starts with "# NN: <title>" and has "**What to build:**",
"**Blocked by:**" (the blocking Ticket numbers, or "None (can start
immediately)"), "**Status:** ready-for-agent" and acceptance criteria.
Do not rate the Tickets: Perch rates them.
Do not implement code, commit, push, or access the network.`

const rateSteering = `Rate the single Ticket in the prompt for routing, using the
rubric given there. Reply with exactly one line, "easy: <reason>",
"medium: <reason>" or "hard: <reason>", and nothing else. Use no tools.`

type ClaudeRunner struct {
	Executable string
}

func (r *ClaudeRunner) Start(ctx context.Context, request StageRequest) (Turn, error) {
	if err := os.Mkdir(request.ConfigDirectory, 0700); err != nil {
		return Turn{}, fmt.Errorf("create empty Claude config directory: %w", err)
	}
	return r.run(ctx, request, "", request.Prompt)
}

func (r *ClaudeRunner) Continue(ctx context.Context, request StageRequest, session, answer string) (Turn, error) {
	if session == "" {
		return Turn{}, fmt.Errorf("cannot continue without a session ID")
	}
	return r.run(ctx, request, session, answer)
}

func (r *ClaudeRunner) run(ctx context.Context, request StageRequest, session, prompt string) (turn Turn, err error) {
	var secrets []string
	if request.Local != nil && request.Local.Token != "" {
		secrets = append(secrets, request.Local.Token)
	}
	redact := redactorWith(secrets, request.Cloud.APIKeyEnv)
	var transcript bytes.Buffer
	defer func() {
		turn.Transcript = []byte(redact(transcript.String()))
		if err != nil {
			turn.Done = false
			// The budget stop's text is fixed, and Perch pauses on its identity.
			if !errors.Is(err, ErrBudgetStop) {
				err = fmt.Errorf("%s", redact(err.Error()))
			}
		}
	}()
	stage, ok := stageRunners[request.Stage]
	if !ok {
		return turn, fmt.Errorf("unsupported Stage %q", request.Stage)
	}
	env, model, err := childEnvironment(request)
	if err != nil {
		return turn, err
	}
	permissions := map[string]any{
		"blockReadsOutsideWorkingDirectories":  true,
		"blockWritesOutsideWorkingDirectories": true,
		"deny": []string{
			"Edit(/" + filepath.ToSlash(request.SkillsDirectory) + "/**)",
			"Read(.env)", "Read(.env.*)", "Read(**/.aws/**)", "Read(**/.ssh/**)",
			"Edit(.git)", "Edit(.git/**)", "Edit(.claude/**)", "Edit(.perch/**)",
		},
	}
	settings, err := json.Marshal(map[string]any{"permissions": permissions})
	if err != nil {
		return turn, err
	}
	args := []string{
		"-p", "--plugin-dir", request.SkillsDirectory,
		"--setting-sources", "user", "--permission-mode", "dontAsk",
		"--output-format", "stream-json", "--verbose",
		"--model", model,
		"--tools", stage.tools,
		"--allowedTools", stage.allowedTools(request),
		"--disallowedTools", stage.denied,
		"--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--add-dir", request.SkillsDirectory,
		"--settings", string(settings), "--append-system-prompt", stage.steering,
	}
	if session != "" {
		args = append(args, "--resume", session)
	}
	if request.MaxBudgetUSD > 0 && request.Slot != routeLocal {
		args = append(args, "--max-budget-usd", strconv.FormatFloat(request.MaxBudgetUSD, 'f', 4, 64))
	}
	executable := r.Executable
	if executable == "" {
		executable = "claude"
	}
	cmd := processCommand(ctx, executable, args...)
	// Linux limits one argument to 128 KiB, so the prompt goes on stdin.
	cmd.Dir, cmd.Env, cmd.Stdin = request.Directory, env, strings.NewReader(prompt)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return turn, err
	}
	stderr := &limitedBuffer{limit: 64 * 1024}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return turn, fmt.Errorf("start Claude Code: %w", err)
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var resultSeen bool
	var initSession string
	for scanner.Scan() {
		if transcript.Len()+len(scanner.Bytes()) > 16*1024*1024 {
			err = fmt.Errorf("Claude transcript exceeded 16 MiB")
			break
		}
		transcript.Write(scanner.Bytes())
		transcript.WriteByte('\n')
		var event struct {
			Type      string `json:"type"`
			Subtype   string `json:"subtype"`
			SessionID string `json:"session_id"`
			Result    string `json:"result"`
			IsError   bool   `json:"is_error"`
			Usage     *Usage `json:"usage"`
		}
		if decodeErr := json.Unmarshal(scanner.Bytes(), &event); decodeErr != nil {
			err = fmt.Errorf("invalid Claude stream-json event: %w", decodeErr)
			break
		}
		if event.Type == "system" && event.Subtype == "init" {
			if initSession != "" {
				err = fmt.Errorf("duplicate Claude system/init")
				break
			}
			if err = validateInit(scanner.Bytes(), stage.requiredSkills); err != nil {
				break
			}
			initSession = event.SessionID
			if initSession == "" || (session != "" && session != initSession) {
				err = fmt.Errorf("Claude system/init has a missing or unexpected session ID")
				break
			}
			continue
		}
		if initSession == "" {
			err = fmt.Errorf("Claude emitted %s before system/init", event.Type)
			break
		}
		if event.Type == "result" {
			if resultSeen || event.SessionID != initSession {
				err = fmt.Errorf("duplicate result or mismatched Claude session ID")
				break
			}
			if event.Usage == nil || event.Usage.Input < 0 || event.Usage.Output < 0 ||
				event.Usage.CacheCreation < 0 || event.Usage.CacheRead < 0 {
				err = fmt.Errorf("Claude result has missing or invalid usage")
				break
			}
			turn.Text, turn.SessionID, turn.Usage = event.Result, event.SessionID, *event.Usage
			turn.Done = event.Subtype == "success" && !event.IsError
			resultSeen = true
			if event.Subtype == "error_max_budget_usd" {
				err = fmt.Errorf("the runner stopped at --max-budget-usd: %w", ErrBudgetStop)
				break
			}
			if !turn.Done {
				err = fmt.Errorf("Claude turn failed (%s): %s", event.Subtype, event.Result)
				break
			}
		}
	}
	if scanErr := scanner.Err(); err == nil && scanErr != nil {
		err = fmt.Errorf("read Claude stream: %w", scanErr)
	}
	if err != nil {
		_ = cmd.Cancel()
	}
	waitErr := cmd.Wait()
	if stderr.Len() > 0 {
		event, _ := json.Marshal(map[string]string{"type": "perch_stderr", "text": stderr.String()})
		transcript.Write(event)
		transcript.WriteByte('\n')
	}
	if err != nil {
		return turn, err
	}
	if waitErr != nil {
		return turn, fmt.Errorf("Claude Code exited: %w: %s", waitErr, stderr.String())
	}
	if !resultSeen {
		return turn, fmt.Errorf("Claude stream ended without a result: %s", stderr.String())
	}
	return turn, nil
}

func validateInit(data []byte, requiredSkills []string) error {
	var init struct {
		Version        string   `json:"claude_code_version"`
		PermissionMode string   `json:"permissionMode"`
		Tools          []string `json:"tools"`
		Skills         []string `json:"skills"`
		PluginErrors   []any    `json:"plugin_errors"`
		Errors         []any    `json:"errors"`
		Plugins        []struct {
			Name string `json:"name"`
			Path string `json:"path"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(data, &init); err != nil {
		return fmt.Errorf("invalid Claude system/init: %w", err)
	}
	if supported, _ := claudeVersionSupport(init.Version); !supported {
		return fmt.Errorf("unsupported Claude Code version %q; this Perch release supports %s", init.Version, supportedClaudeVersions())
	}
	if init.PermissionMode != "dontAsk" {
		return fmt.Errorf("Claude must use dontAsk permission mode, got %q", init.PermissionMode)
	}
	if len(init.PluginErrors) > 0 || len(init.Errors) > 0 {
		return fmt.Errorf("Claude system/init reports plugin errors")
	}
	found := false
	for _, plugin := range init.Plugins {
		if plugin.Name == "mattpocock-skills" {
			found = true
		} else if plugin.Path != "builtin" {
			return fmt.Errorf("unexpected Claude plugin %q in isolated Run", plugin.Name)
		}
	}
	if !found {
		return fmt.Errorf("Claude system/init is missing the mattpocock-skills plugin; check skills.directory")
	}
	if len(requiredSkills) > 0 && !slices.Contains(init.Tools, "Skill") {
		return fmt.Errorf("Claude system/init is missing the Skill tool")
	}
	for _, skill := range requiredSkills {
		if !slices.Contains(init.Skills, "mattpocock-skills:"+skill) {
			return fmt.Errorf("Claude system/init is missing mattpocock-skills:%s", skill)
		}
	}
	return nil
}

// scratchEnvironment is the only inherited part of a child's environment;
// everything else a child needs is added explicitly.
func scratchEnvironment() []string {
	var env []string
	for _, key := range []string{"PATH", "HOME", "LANG", "TERM"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}

var modelAliases = []string{"ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL",
	"ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_DEFAULT_FABLE_MODEL", "CLAUDE_CODE_SUBAGENT_MODEL"}

// childEnvironment is the child's whole environment for the request's
// backend, and the model it runs.
func childEnvironment(request StageRequest) ([]string, string, error) {
	if request.Slot != routeLocal {
		env, err := cloudEnvironment(request)
		return env, request.Cloud.Model, err
	}
	lease := request.Local
	if lease == nil || lease.URL == "" || lease.Model == "" {
		return nil, "", fmt.Errorf("a Local run needs a Local endpoint lease")
	}
	// Claude Code refuses to start without an API key; an external endpoint
	// without one accepts any.
	token := lease.Token
	if token == "" {
		token = "perch-local"
	}
	// ADR-0003's Local backend: no betas or structured outputs a Local endpoint lacks.
	env := append(scratchEnvironment(), "CLAUDE_CONFIG_DIR="+request.ConfigDirectory,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1",
		"CLAUDE_CODE_DISABLE_STRUCTURED_OUTPUTS=1", "ANTHROPIC_BASE_URL="+lease.URL, "ANTHROPIC_API_KEY="+token)
	for _, name := range modelAliases {
		env = append(env, name+"="+lease.Model)
	}
	return env, lease.Model, nil
}

func cloudEnvironment(request StageRequest) ([]string, error) {
	env := scratchEnvironment()
	env = append(env, "CLAUDE_CONFIG_DIR="+request.ConfigDirectory,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
	switch request.Cloud.Auth {
	case "api-key":
		value := os.Getenv(request.Cloud.APIKeyEnv)
		if value == "" {
			return nil, fmt.Errorf("credential environment variable %s is empty", request.Cloud.APIKeyEnv)
		}
		env = append(env, "ANTHROPIC_API_KEY="+value)
	case "bedrock":
		if request.Cloud.Profile == "" && request.Cloud.Region == "" {
			return nil, fmt.Errorf("Bedrock requires a profile or region")
		}
		profile := request.Cloud.Profile
		if profile == "" {
			profile = "default"
		}
		env = append(env, "CLAUDE_CODE_USE_BEDROCK=1", "AWS_PROFILE="+profile, "AWS_SDK_LOAD_CONFIG=1")
		if request.Cloud.Region != "" {
			env = append(env, "AWS_REGION="+request.Cloud.Region)
		}
	default:
		return nil, fmt.Errorf("unsupported Cloud authentication method %q", request.Cloud.Auth)
	}
	for _, name := range modelAliases {
		env = append(env, name+"="+request.Cloud.Model)
	}
	return env, nil
}

type limitedBuffer struct {
	buffer bytes.Buffer
	limit  int
}

func (b *limitedBuffer) Len() int       { return b.buffer.Len() }
func (b *limitedBuffer) String() string { return b.buffer.String() }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	size := len(p)
	if remaining := b.limit - b.Len(); remaining > 0 {
		b.buffer.Write(p[:min(remaining, size)])
	}
	return size, nil
}
