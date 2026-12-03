package perch_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LouisParkin/Perch/internal/perch"
)

func TestClaudeRunnerIsolatesEnvironmentAndContinuesRecordedTurn(t *testing.T) {
	for _, auth := range []string{"api-key", "bedrock"} {
		t.Run(auth, func(t *testing.T) {
			runner, req := newClaudeProcess(t)
			req.Cloud = perch.CloudSlotConfig{Auth: auth, Model: "exact-model-id", APIKeyEnv: "PERCH_CONTRACT_KEY",
				Profile: "perch-test-profile", Region: "eu-west-1"}
			for _, name := range []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_USE_VERTEX",
				"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_SUBAGENT_MODEL", "ANTHROPIC_DEFAULT_OPUS_MODEL",
				"ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_DEFAULT_FABLE_MODEL",
				"ANTHROPIC_BASE_URL", "ANTHROPIC_MODEL", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_PROFILE"} {
				t.Setenv(name, "must-not-inherit")
			}
			t.Setenv("PERCH_CONTRACT_KEY", "sk-ant-contract-private-value")
			turn, err := runner.Start(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if !turn.Done || !strings.Contains(turn.Text, "Q1") || turn.Usage.Output != 1735 ||
				turn.Usage.CacheRead != 64884 {
				t.Fatalf("lost recorded turn: %+v", turn)
			}
			record := processRecord(t, req.Directory)
			if record.Stdin != req.Prompt {
				t.Fatalf("child read %q from stdin, want the prompt", record.Stdin)
			}
			env := map[string]string{}
			for _, entry := range record.Env {
				key, value, _ := strings.Cut(entry, "=")
				env[key] = value
				if value == "must-not-inherit" {
					t.Fatalf("inherited %s", key)
				}
			}
			if env["CLAUDE_CONFIG_DIR"] != req.ConfigDirectory {
				t.Fatal("missing isolated config directory")
			}
			if auth == "api-key" {
				if env["ANTHROPIC_API_KEY"] != "sk-ant-contract-private-value" || env["CLAUDE_CODE_USE_BEDROCK"] != "" {
					t.Fatalf("wrong API-key environment")
				}
			} else if env["AWS_PROFILE"] != "perch-test-profile" || env["AWS_REGION"] != "eu-west-1" ||
				env["CLAUDE_CODE_USE_BEDROCK"] != "1" || env["ANTHROPIC_API_KEY"] != "" {
				t.Fatalf("wrong Bedrock environment")
			}
			for flag, value := range map[string]string{
				"--permission-mode": "dontAsk", "--setting-sources": "user",
				"--output-format": "stream-json", "--model": "exact-model-id",
				"--plugin-dir": req.SkillsDirectory,
			} {
				if got := argument(record.Args, flag); got != value {
					t.Fatalf("%s = %q, want %q", flag, got, value)
				}
			}
			if slices.Contains(record.Args, "--bare") || !slices.Contains(record.Args, "--strict-mcp-config") {
				t.Fatalf("unsafe flags: %v", record.Args)
			}
			assertNoPromptArgument(t, record.Args, req.Prompt)
			if !strings.Contains(argument(record.Args, "--append-system-prompt"), "AGENTS.md") {
				t.Fatal("missing Project instructions steering")
			}
			var settings struct {
				Permissions struct {
					BlockReads  bool `json:"blockReadsOutsideWorkingDirectories"`
					BlockWrites bool `json:"blockWritesOutsideWorkingDirectories"`
				} `json:"permissions"`
			}
			if err := json.Unmarshal([]byte(argument(record.Args, "--settings")), &settings); err != nil {
				t.Fatal(err)
			}
			if !settings.Permissions.BlockReads || !settings.Permissions.BlockWrites ||
				!strings.Contains(argument(record.Args, "--disallowedTools"), "Bash") {
				t.Fatal("grill must confine file tools and disable shell execution")
			}
			_, err = runner.Continue(context.Background(), req, turn.SessionID, "Use Kubernetes.")
			if err != nil {
				t.Fatal(err)
			}
			record = processRecord(t, req.Directory)
			if argument(record.Args, "--resume") != turn.SessionID || record.Stdin != "Use Kubernetes." {
				t.Fatal("continuation lost session or answer")
			}
		})
	}
}

func TestClaudeRunnerGivesALocalRunExactlyTheLocalEnvironment(t *testing.T) {
	runner, req := newClaudeProcess(t)
	req.Stage, req.Slot = "implement", "local"
	req.Cloud = perch.CloudSlotConfig{Auth: "bedrock", Model: "eu.anthropic.claude-opus-5-5", APIKeyEnv: "PERCH_CONTRACT_KEY",
		Profile: "perch-test-profile", Region: "eu-west-1"}
	req.Local = &perch.LocalLease{URL: "http://127.0.0.1:8017", Model: "qwen3-coder-30b", Token: "coli-lease-private-value"}
	req.MaxBudgetUSD = 1.5
	for _, name := range []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX",
		"ANTHROPIC_BASE_URL", "ANTHROPIC_MODEL", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_PROFILE", "AWS_REGION"} {
		t.Setenv(name, "must-not-inherit")
	}
	t.Setenv("PERCH_CONTRACT_KEY", "sk-ant-contract-private-value")
	t.Setenv("LANG", "C.UTF-8")
	t.Setenv("TERM", "dumb")
	write(t, filepath.Join(req.Directory, "stderr.txt"), "warning: unrecognized_model; key coli-lease-private-value\n")

	turn, err := runner.Start(context.Background(), req)

	if err != nil {
		t.Fatal(err)
	}
	record := processRecord(t, req.Directory)
	env := map[string]string{}
	for _, entry := range record.Env {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	want := map[string]string{
		"PATH": os.Getenv("PATH"), "HOME": os.Getenv("HOME"), "LANG": "C.UTF-8", "TERM": "dumb",
		"CLAUDE_CONFIG_DIR":                        req.ConfigDirectory,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
		"CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS":   "1",
		"CLAUDE_CODE_DISABLE_STRUCTURED_OUTPUTS":   "1",
		"ANTHROPIC_BASE_URL":                       "http://127.0.0.1:8017",
		"ANTHROPIC_API_KEY":                        "coli-lease-private-value",
		"ANTHROPIC_MODEL":                          "qwen3-coder-30b",
		"ANTHROPIC_DEFAULT_OPUS_MODEL":             "qwen3-coder-30b",
		"ANTHROPIC_DEFAULT_SONNET_MODEL":           "qwen3-coder-30b",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL":            "qwen3-coder-30b",
		"ANTHROPIC_DEFAULT_FABLE_MODEL":            "qwen3-coder-30b",
		"CLAUDE_CODE_SUBAGENT_MODEL":               "qwen3-coder-30b",
	}
	for key, value := range want {
		if env[key] != value {
			t.Errorf("%s = %q, want %q", key, env[key], value)
		}
	}
	for key := range env {
		// The fake claude is a shell script, and the shell exports these itself.
		if _, ok := want[key]; !ok && key != "PWD" && key != "OLDPWD" && key != "SHLVL" && key != "_" {
			t.Errorf("unexpected %s in the Local environment", key)
		}
	}
	if got := argument(record.Args, "--model"); got != "qwen3-coder-30b" {
		t.Fatalf("--model = %q, want the served model", got)
	}
	if slices.Contains(record.Args, "--max-budget-usd") {
		t.Fatal("a Local run was given a Cloud budget backstop")
	}
	if strings.Contains(string(turn.Transcript), "coli-lease-private-value") {
		t.Fatal("the lease token reached the transcript")
	}

	req.Local, req.ConfigDirectory = nil, filepath.Join(req.Directory, "config-2")
	if _, err := runner.Start(context.Background(), req); err == nil || !strings.Contains(err.Error(), "Local endpoint lease") {
		t.Fatalf("want a Local run without a lease rejected, got %v", err)
	}
}

func TestClaudeRunnerRejectsIncompatibleOrIncompleteStreams(t *testing.T) {
	cases := []struct {
		name   string
		mutate func([]map[string]any) []map[string]any
		want   string
	}{
		{"valid stream", func(events []map[string]any) []map[string]any {
			return events
		}, ""},
		{"Claude Code 2.1.333", func(events []map[string]any) []map[string]any {
			events[0]["claude_code_version"] = "2.1.333"
			return events
		}, ""},
		{"unverified patch release", func(events []map[string]any) []map[string]any {
			events[0]["claude_code_version"] = "2.1.334"
			return events
		}, ""},
		{"distant patch release", func(events []map[string]any) []map[string]any {
			events[0]["claude_code_version"] = "2.1.1000"
			return events
		}, ""},
		{"unsupported version", func(events []map[string]any) []map[string]any {
			events[0]["claude_code_version"] = "99.0.0"
			return events
		}, "unsupported Claude Code version"},
		{"newer minor version", func(events []map[string]any) []map[string]any {
			events[0]["claude_code_version"] = "2.2.0"
			return events
		}, "unsupported Claude Code version"},
		{"newer major version", func(events []map[string]any) []map[string]any {
			events[0]["claude_code_version"] = "3.0.0"
			return events
		}, "unsupported Claude Code version"},
		{"older patch release", func(events []map[string]any) []map[string]any {
			events[0]["claude_code_version"] = "2.1.331"
			return events
		}, "unsupported Claude Code version"},
		{"pre-release", func(events []map[string]any) []map[string]any {
			events[0]["claude_code_version"] = "2.1.334-beta.1"
			return events
		}, "unsupported Claude Code version"},
		{"malformed version", func(events []map[string]any) []map[string]any {
			events[0]["claude_code_version"] = "2.1"
			return events
		}, "unsupported Claude Code version"},
		{"missing plugin", func(events []map[string]any) []map[string]any {
			events[0]["plugins"] = []any{}
			return events
		}, "mattpocock-skills plugin"},
		{"plugin errors", func(events []map[string]any) []map[string]any {
			events[0]["plugin_errors"] = []string{"failed to load"}
			return events
		}, "plugin errors"},
		{"missing Skill tool", func(events []map[string]any) []map[string]any {
			events[0]["tools"] = []string{"Read"}
			return events
		}, "Skill tool"},
		{"wrong permissions", func(events []map[string]any) []map[string]any {
			events[0]["permissionMode"] = "auto"
			return events
		}, "dontAsk"},
		{"no init", func(events []map[string]any) []map[string]any {
			return events[1:]
		}, "before system/init"},
		{"missing result", func(events []map[string]any) []map[string]any {
			return events[:len(events)-1]
		}, "without a result"},
		{"missing usage", func(events []map[string]any) []map[string]any {
			delete(events[len(events)-1], "usage")
			return events
		}, "usage"},
		{"changed session", func(events []map[string]any) []map[string]any {
			events[len(events)-1]["session_id"] = "different-session"
			return events
		}, "session"},
		{"failed result", func(events []map[string]any) []map[string]any {
			events[len(events)-1]["is_error"] = true
			return events
		}, "turn failed"},
	}
	for _, fixture := range []string{
		"spike-01/bedrock-isolated.jsonl", "spec-live/turn-1.jsonl", "spec-live/turn-2.jsonl",
		"spec-live/turn-3.jsonl", "spec-live/turn-4.jsonl",
	} {
		t.Run(fixture, func(t *testing.T) {
			for _, tt := range cases {
				t.Run(tt.name, func(t *testing.T) {
					runner, req := newClaudeProcess(t)
					req.Cloud = perch.CloudSlotConfig{Auth: "bedrock", Profile: "test", Region: "eu-west-1", Model: "exact"}
					var events []map[string]any
					for _, line := range strings.Split(strings.TrimSpace(read(t, filepath.Join("../../testdata/fixtures", fixture))), "\n") {
						var event map[string]any
						if err := json.Unmarshal([]byte(line), &event); err != nil {
							t.Fatal(err)
						}
						events = append(events, event)
					}
					var data strings.Builder
					for _, event := range tt.mutate(events) {
						line, err := json.Marshal(event)
						if err != nil {
							t.Fatal(err)
						}
						data.Write(line)
						data.WriteByte('\n')
					}
					write(t, filepath.Join(req.Directory, "response.jsonl"), data.String())
					turn, err := runner.Start(context.Background(), req)
					if tt.want == "" {
						if err != nil || !turn.Done {
							t.Fatalf("valid recording was rejected: %v", err)
						}
					} else if err == nil || !strings.Contains(err.Error(), tt.want) {
						t.Fatalf("want %q, got %v", tt.want, err)
					}
				})
			}
		})
	}
}

func TestClaudeRunnerSendsAPromptOverTheArgumentLimitOnStdin(t *testing.T) {
	runner, req := newClaudeProcess(t)
	req.Cloud = perch.CloudSlotConfig{Auth: "bedrock", Profile: "test", Region: "eu-west-1", Model: "exact"}
	// Linux limits one argument to 128 KiB (MAX_ARG_STRLEN).
	req.Prompt = strings.Repeat("Spec line — with “quotes” and\ttabs.\n", 5000) + "end without newline"
	if len(req.Prompt) <= 128<<10 {
		t.Fatalf("prompt is only %d bytes", len(req.Prompt))
	}

	turn, err := runner.Start(context.Background(), req)

	if err != nil {
		t.Fatal(err)
	}
	record := processRecord(t, req.Directory)
	if record.Stdin != req.Prompt {
		t.Fatalf("child read %d bytes of stdin, want the %d-byte prompt exactly", len(record.Stdin), len(req.Prompt))
	}
	assertNoPromptArgument(t, record.Args, req.Prompt)
	if _, err := runner.Continue(context.Background(), req, turn.SessionID, req.Prompt); err != nil {
		t.Fatal(err)
	}
	if record = processRecord(t, req.Directory); record.Stdin != req.Prompt || argument(record.Args, "--resume") != turn.SessionID {
		t.Fatal("a resumed session did not read its prompt from stdin")
	}
	assertNoPromptArgument(t, record.Args, req.Prompt)
}

func assertNoPromptArgument(t *testing.T, args []string, prompt string) {
	t.Helper()
	if slices.Contains(args, "--") {
		t.Fatalf("argument list still ends its options for a prompt: %q", args[len(args)-1])
	}
	for _, arg := range args {
		if strings.Contains(arg, prompt) {
			t.Fatal("the prompt is in the argument list")
		}
	}
}

func TestClaudeRunnerBoundsChildStderr(t *testing.T) {
	runner, request := newClaudeProcess(t)
	request.Cloud = perch.CloudSlotConfig{Auth: "bedrock", Profile: "test", Region: "eu-west-1", Model: "exact"}
	write(t, filepath.Join(request.Directory, "stderr.txt"), strings.Repeat("x", 256*1024))
	turn, err := runner.Start(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	var captured string
	for _, line := range strings.Split(strings.TrimSpace(string(turn.Transcript)), "\n") {
		var event struct{ Type, Text string }
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == "perch_stderr" {
			captured += event.Text
		}
	}
	if captured != strings.Repeat("x", 64*1024) {
		t.Fatalf("captured %d bytes of child stderr, want exactly 64 KiB", len(captured))
	}
}

func TestClaudeRunnerSteersAndValidatesSpec(t *testing.T) {
	for _, missingSkill := range []bool{false, true} {
		t.Run(fmt.Sprint("missing to-spec=", missingSkill), func(t *testing.T) {
			runner, request := newClaudeProcess(t)
			request.Stage = "spec"
			request.Prompt = "Use /mattpocock-skills:to-spec to write .scratch/feature/spec.md."
			request.Cloud = perch.CloudSlotConfig{Auth: "bedrock", Profile: "test", Model: "exact"}
			if missingSkill {
				response := filepath.Join(request.Directory, "response.jsonl")
				write(t, response, strings.ReplaceAll(read(t, response), "mattpocock-skills:to-spec", "missing-to-spec"))
			}
			turn, err := runner.Start(context.Background(), request)
			if missingSkill {
				if err == nil || !strings.Contains(err.Error(), "missing mattpocock-skills:to-spec") {
					t.Fatalf("missing Spec Skill must fail startup: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, answer := range []string{"Require Retry-After.", "Test it through HTTP."} {
				record := processRecord(t, request.Directory)
				steering := argument(record.Args, "--append-system-prompt")
				for _, required := range []string{"mattpocock-skills:to-spec", "AGENTS.md", "CLAUDE.md",
					"sub-agents", "Test seams", "issue tracker", "Perch"} {
					if !strings.Contains(steering, required) {
						t.Fatalf("Spec steering missing %q: %s", required, steering)
					}
				}
				if strings.Contains(steering, "grill-with-docs") {
					t.Fatal("Spec was given grill-only steering")
				}
				if _, err := runner.Continue(context.Background(), request, turn.SessionID, answer); err != nil {
					t.Fatal(err)
				}
				record = processRecord(t, request.Directory)
				if argument(record.Args, "--resume") != turn.SessionID || record.Stdin != answer {
					t.Fatal("Spec revision did not preserve the session and answer")
				}
			}
		})
	}
}

func TestClaudeProcess(t *testing.T) {
	index := slices.Index(os.Args, "--")
	if index < 0 {
		return
	}
	args := os.Args[index+1:]
	stdin, _ := io.ReadAll(os.Stdin)
	record, _ := json.Marshal(struct {
		Args  []string
		Env   []string
		Stdin string
	}{args, os.Environ(), string(stdin)})
	if err := os.WriteFile("process.json", record, 0600); err != nil {
		os.Exit(2)
	}
	data, err := os.ReadFile("response.jsonl")
	if err != nil {
		os.Exit(2)
	}
	if stderr, err := os.ReadFile("stderr.txt"); err == nil {
		os.Stderr.Write(stderr)
	} else if !os.IsNotExist(err) {
		os.Exit(2)
	}
	os.Stdout.Write(data)
	os.Exit(0)
}

func newClaudeProcess(t *testing.T) (*perch.ClaudeRunner, perch.StageRequest) {
	t.Helper()
	dir := t.TempDir()
	script := fakeClaude(t, dir, "")
	write(t, filepath.Join(dir, "response.jsonl"), read(t, "../../testdata/fixtures/spike-01/bedrock-isolated.jsonl"))
	return &perch.ClaudeRunner{Executable: script}, perch.StageRequest{
		Stage: "grill", Directory: dir, ConfigDirectory: filepath.Join(dir, "config"),
		SkillsDirectory: filepath.Join(dir, "skills"), Slot: "frontier",
		Prompt: "Use /mattpocock-skills:grill-with-docs to design a health endpoint.",
	}
}

// fakeClaude writes dir/claude, which runs TestClaudeProcess in workdir, or
// in the directory it was started in when workdir is empty.
func fakeClaude(t *testing.T, dir, workdir string) string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	cd := ""
	if workdir != "" {
		cd = "cd " + quote(workdir) + " && "
	}
	script := filepath.Join(dir, "claude")
	write(t, script, "#!/bin/sh\n"+cd+"exec "+quote(executable)+" -test.run=^TestClaudeProcess$ -- \"$@\"\n")
	if err := os.Chmod(script, 0700); err != nil {
		t.Fatal(err)
	}
	return script
}

func processRecord(t *testing.T, dir string) (record struct {
	Args  []string
	Env   []string
	Stdin string
}) {
	t.Helper()
	if err := json.Unmarshal([]byte(read(t, filepath.Join(dir, "process.json"))), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func argument(args []string, name string) string {
	index := slices.Index(args, name)
	if index < 0 || index+1 == len(args) {
		return ""
	}
	return args[index+1]
}

func TestClaudeRunnerConfiguresThePlanAndRateStages(t *testing.T) {
	t.Setenv("PERCH_CONTRACT_KEY", "sk-ant-contract-private-value")
	cloud := perch.CloudSlotConfig{Auth: "api-key", Model: "claude-sonnet-5-5", APIKeyEnv: "PERCH_CONTRACT_KEY"}

	runner, req := newClaudeProcess(t)
	req.Stage, req.Cloud = "plan", cloud
	if _, err := runner.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	args := processRecord(t, req.Directory).Args
	if !strings.Contains(argument(args, "--append-system-prompt"), "mattpocock-skills:to-tickets") ||
		argument(args, "--tools") != "Read,Glob,Grep,Edit,Write,Skill" {
		t.Fatalf("plan not steered to to-tickets with the design tools: %q", args)
	}

	runner, req = newClaudeProcess(t)
	req.Stage, req.Cloud = "rate", cloud
	lines := strings.Split(strings.TrimSpace(read(t, filepath.Join(req.Directory, "response.jsonl"))), "\n")
	var init map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &init); err != nil {
		t.Fatal(err)
	}
	init["tools"] = []string{}
	first, err := json.Marshal(init)
	if err != nil {
		t.Fatal(err)
	}
	lines[0] = string(first)
	write(t, filepath.Join(req.Directory, "response.jsonl"), strings.Join(lines, "\n")+"\n")
	if _, err := runner.Start(context.Background(), req); err != nil {
		t.Fatalf("a rating call without tools was rejected: %v", err)
	}
	args = processRecord(t, req.Directory).Args
	if !slices.Contains(args, "--tools") || argument(args, "--tools") != "" ||
		!strings.Contains(argument(args, "--append-system-prompt"), "exactly one line") {
		t.Fatalf("rate not run without tools and one-line steering: %q", args)
	}
}

func TestClaudeRunnerLetsImplementRunOnlyTheProjectsCommands(t *testing.T) {
	t.Setenv("PERCH_CONTRACT_KEY", "sk-ant-contract-private-value")
	runner, req := newClaudeProcess(t)
	req.Stage = "implement"
	req.Cloud = perch.CloudSlotConfig{Auth: "api-key", Model: "claude-sonnet-5-5", APIKeyEnv: "PERCH_CONTRACT_KEY"}
	req.AllowedCommands = []string{"go test ./...", "go vet ./...", "bundle exec rspec"}

	if _, err := runner.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}

	args := processRecord(t, req.Directory).Args
	if !strings.Contains(argument(args, "--append-system-prompt"), "mattpocock-skills:tdd") ||
		!strings.Contains(argument(args, "--tools"), "Bash") {
		t.Fatalf("implement not steered to tdd with Bash: %q", args)
	}
	allowed, denied := argument(args, "--allowedTools"), argument(args, "--disallowedTools")
	rules := strings.Split(allowed, ",")
	for _, want := range []string{"Bash(git status:*)", "Bash(go test ./...)", "Bash(go test ./...:*)", "Bash(go vet ./...:*)", "Bash(bundle exec rspec:*)"} {
		if !slices.Contains(rules, want) {
			t.Errorf("--allowedTools lacks %q: %s", want, allowed)
		}
	}
	// A launcher prefix such as "bundle exec" would let the model run anything.
	for _, wider := range []string{"Bash(go test:*)", "Bash(bundle exec:*)"} {
		if slices.Contains(rules, wider) {
			t.Errorf("--allowedTools allows more than the configured command: %q", wider)
		}
	}
	for _, want := range []string{"Bash(git push:*)", "Bash(git commit:*)", "Bash(gh:*)", "Bash(curl:*)", "WebFetch"} {
		if !strings.Contains(denied, want) {
			t.Errorf("--disallowedTools lacks %q: %s", want, denied)
		}
	}
	if slices.Contains(strings.Split(denied, ","), "Bash") {
		t.Fatalf("implement must not deny all of Bash: %s", denied)
	}
}

// git diff, log, show, format-patch and others write to any path given
// --output, -o or --output-directory; of git, only status is safe to allow.
func TestClaudeRunnerAllowsNoStageAGitCommandThatCanWriteAFile(t *testing.T) {
	t.Setenv("PERCH_CONTRACT_KEY", "sk-ant-contract-private-value")
	for _, stage := range []string{"grill", "spec", "plan", "rate", "implement", "review-standards", "review-spec", "fix", "deliver"} {
		t.Run(stage, func(t *testing.T) {
			runner, req := newClaudeProcess(t)
			req.Stage = stage
			req.Cloud = perch.CloudSlotConfig{Auth: "api-key", Model: "claude-sonnet-5-5", APIKeyEnv: "PERCH_CONTRACT_KEY"}
			req.AllowedCommands = []string{"go test ./..."}

			// The fixture's init may lack this Stage's Skills; the arguments are recorded first.
			_, _ = runner.Start(context.Background(), req)

			for _, rule := range strings.Split(argument(processRecord(t, req.Directory).Args, "--allowedTools"), ",") {
				if command, ok := strings.CutPrefix(rule, "Bash(git"); ok && command != " status:*)" {
					t.Errorf("%s may run git beyond git status: %s", stage, rule)
				}
			}
			// Under dontAsk, read-only commands run without an allow rule, so a
			// Stage that has Bash must deny the writing git commands outright.
			args := processRecord(t, req.Directory).Args
			if slices.Contains(strings.Split(argument(args, "--tools"), ","), "Bash") {
				denied := strings.Split(argument(args, "--disallowedTools"), ",")
				for _, want := range []string{"Bash(git diff:*)", "Bash(git log:*)", "Bash(git show:*)", "Bash(git format-patch:*)"} {
					if !slices.Contains(denied, want) {
						t.Errorf("%s has Bash but doesn't deny %s", stage, want)
					}
				}
			}
		})
	}
}

func TestClaudeRunnerPassesTheRemainingCapAndReportsABudgetStop(t *testing.T) {
	t.Setenv("PERCH_CONTRACT_KEY", "sk-ant-contract-private-value")
	runner, req := newClaudeProcess(t)
	req.Cloud = perch.CloudSlotConfig{Auth: "api-key", Model: "claude-opus-5-5", APIKeyEnv: "PERCH_CONTRACT_KEY"}
	req.MaxBudgetUSD = 0.1234
	response := filepath.Join(req.Directory, "response.jsonl")
	write(t, response, strings.Replace(strings.Replace(read(t, response),
		`"is_error":false`, `"is_error":true`, 1), `"subtype":"success"`, `"subtype":"error_max_budget_usd"`, 1))

	_, err := runner.Start(context.Background(), req)

	if got := argument(processRecord(t, req.Directory).Args, "--max-budget-usd"); got != "0.1234" {
		t.Fatalf("want --max-budget-usd 0.1234, got %q", got)
	}
	if !errors.Is(err, perch.ErrBudgetStop) || !strings.Contains(err.Error(), "--max-budget-usd") {
		t.Fatalf("want a budget stop, got %v", err)
	}
}

func TestClaudeRunnerConfiguresTheReviewStages(t *testing.T) {
	t.Setenv("PERCH_CONTRACT_KEY", "sk-ant-contract-private-value")
	for _, tt := range []struct{ stage, axis, other string }{
		{"review-standards", "Standards", "Spec axis"},
		{"review-spec", "Spec", "Standards axis"},
	} {
		t.Run(tt.stage, func(t *testing.T) {
			runner, req := newClaudeProcess(t)
			req.Stage = tt.stage
			req.Cloud = perch.CloudSlotConfig{Auth: "api-key", Model: "claude-haiku-5-5", APIKeyEnv: "PERCH_CONTRACT_KEY"}
			write(t, filepath.Join(req.Directory, "response.jsonl"), read(t, "../../testdata/fixtures/review/"+tt.stage+".jsonl"))

			if _, err := runner.Start(context.Background(), req); err != nil {
				t.Fatalf("the recorded %s fixture was rejected: %v", tt.stage, err)
			}

			args := processRecord(t, req.Directory).Args
			steering := argument(args, "--append-system-prompt")
			for _, want := range []string{"mattpocock-skills:code-review", tt.axis + " axis", "Do not spawn sub-agents", "Do not edit code"} {
				if !strings.Contains(steering, want) {
					t.Errorf("%s steering lacks %q:\n%s", tt.stage, want, steering)
				}
			}
			if strings.Contains(steering, "only its "+tt.other) {
				t.Errorf("%s steered to the other axis", tt.stage)
			}
			dir := filepath.ToSlash(req.Directory)
			findings := "Edit(/" + dir + "/.scratch/" + filepath.Base(req.Directory) + "/" + tt.stage + ".md)"
			allowed := strings.Split(argument(args, "--allowedTools"), ",")
			var bash []string
			for _, rule := range allowed {
				if strings.HasPrefix(rule, "Bash") {
					bash = append(bash, rule)
				}
				if strings.HasPrefix(rule, "Edit(") && rule != findings {
					t.Errorf("%s may edit more than its findings: %s", tt.stage, rule)
				}
			}
			if !slices.Contains(allowed, findings) || !slices.Contains(allowed, "Skill") {
				t.Errorf("%s may not write its findings with the Skill: %q", tt.stage, allowed)
			}
			if len(bash) > 0 || slices.Contains(strings.Split(argument(args, "--tools"), ","), "Bash") {
				t.Errorf("%s may run shell commands: --tools %s, Bash rules %s", tt.stage, argument(args, "--tools"), bash)
			}
			if !strings.Contains(steering, "Run no shell commands") || strings.Contains(steering, "git diff") {
				t.Errorf("%s steering does not match an allowlist without Bash:\n%s", tt.stage, steering)
			}
			denied := argument(args, "--disallowedTools")
			for _, want := range []string{"Task", "Agent", "WebFetch", "Bash"} {
				if !slices.Contains(strings.Split(denied, ","), want) {
					t.Errorf("%s --disallowedTools lacks %q: %s", tt.stage, want, denied)
				}
			}
		})
	}
}

func TestClaudeRunnerGivesFixTheImplementPermissionsWithoutASkill(t *testing.T) {
	t.Setenv("PERCH_CONTRACT_KEY", "sk-ant-contract-private-value")
	runner, req := newClaudeProcess(t)
	req.Stage = "fix"
	req.Cloud = perch.CloudSlotConfig{Auth: "api-key", Model: "claude-sonnet-5-5", APIKeyEnv: "PERCH_CONTRACT_KEY"}
	req.AllowedCommands = []string{"go test ./..."}
	write(t, filepath.Join(req.Directory, "response.jsonl"), read(t, "../../testdata/fixtures/review/fix.jsonl"))

	if _, err := runner.Start(context.Background(), req); err != nil {
		t.Fatalf("the recorded fix fixture was rejected: %v", err)
	}

	args := processRecord(t, req.Directory).Args
	steering := argument(args, "--append-system-prompt")
	for _, want := range []string{"review findings", "Leave the findings files", "Do not commit"} {
		if !strings.Contains(steering, want) {
			t.Errorf("fix steering lacks %q:\n%s", want, steering)
		}
	}
	if !strings.Contains(argument(args, "--tools"), "Bash") || !strings.Contains(argument(args, "--allowedTools"), "Bash(go test ./...)") {
		t.Fatalf("fix may not run the Project's commands: %q", args)
	}
	for _, flag := range []string{"--tools", "--allowedTools"} {
		if slices.Contains(strings.Split(argument(args, flag), ","), "Skill") {
			t.Errorf("fix %s allows a Skill: %s", flag, argument(args, flag))
		}
	}
	denied := strings.Split(argument(args, "--disallowedTools"), ",")
	for _, want := range []string{"Bash(git commit:*)", "Bash(git push:*)", "Bash(gh:*)", "Bash(curl:*)", "Agent"} {
		if !slices.Contains(denied, want) {
			t.Errorf("fix --disallowedTools lacks %q", want)
		}
	}
}

func TestClaudeRunnerLetsTheDeliverCallWriteOnlyThePRDescription(t *testing.T) {
	t.Setenv("PERCH_CONTRACT_KEY", "sk-ant-contract-private-value")
	runner, req := newClaudeProcess(t)
	req.Stage = "deliver"
	req.Cloud = perch.CloudSlotConfig{Auth: "api-key", Model: "claude-haiku-5-5", APIKeyEnv: "PERCH_CONTRACT_KEY"}
	fixture := read(t, "../../testdata/fixtures/deliver/deliver.jsonl")
	write(t, filepath.Join(req.Directory, "response.jsonl"), fixture)

	if _, err := runner.Start(context.Background(), req); err != nil {
		t.Fatalf("the recorded deliver fixture was rejected: %v", err)
	}

	args := processRecord(t, req.Directory).Args
	steering := argument(args, "--append-system-prompt")
	for _, want := range []string{"mattpocock-skills:pr", "AGENTS.md", "Do not spawn sub-agents", "pr.md", "Do not commit, push,\nrun gh"} {
		if !strings.Contains(steering, want) {
			t.Errorf("deliver steering lacks %q:\n%s", want, steering)
		}
	}
	dir := filepath.ToSlash(req.Directory)
	description := "Edit(/" + dir + "/.scratch/" + filepath.Base(req.Directory) + "/pr.md)"
	allowed := strings.Split(argument(args, "--allowedTools"), ",")
	var bash []string
	for _, rule := range allowed {
		if strings.HasPrefix(rule, "Bash") {
			bash = append(bash, rule)
		}
		if strings.HasPrefix(rule, "Edit(") && rule != description {
			t.Errorf("deliver may edit more than pr.md: %s", rule)
		}
	}
	if !slices.Contains(allowed, description) || !slices.Contains(allowed, "Skill") {
		t.Errorf("deliver may not write pr.md with the Skill: %q", allowed)
	}
	if len(bash) > 0 || slices.Contains(strings.Split(argument(args, "--tools"), ","), "Bash") {
		t.Errorf("deliver may run shell commands: --tools %s, Bash rules %s", argument(args, "--tools"), bash)
	}
	if !strings.Contains(steering, "Run no shell commands") || strings.Contains(steering, "git diff") {
		t.Errorf("deliver steering does not match an allowlist without Bash:\n%s", steering)
	}
	denied := strings.Split(argument(args, "--disallowedTools"), ",")
	for _, want := range []string{"Agent", "WebFetch", "Bash"} {
		if !slices.Contains(denied, want) {
			t.Errorf("deliver --disallowedTools lacks %q", want)
		}
	}

	runner, req = newClaudeProcess(t)
	req.Stage = "deliver"
	req.Cloud = perch.CloudSlotConfig{Auth: "api-key", Model: "claude-haiku-5-5", APIKeyEnv: "PERCH_CONTRACT_KEY"}
	write(t, filepath.Join(req.Directory, "response.jsonl"), strings.Replace(fixture, `"mattpocock-skills:pr",`, "", 1))
	if _, err := runner.Start(context.Background(), req); err == nil || !strings.Contains(err.Error(), "mattpocock-skills:pr") {
		t.Fatalf("want a missing pr Skill rejected, got %v", err)
	}
}
