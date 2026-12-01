package perch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func Execute(ctx context.Context, args []string, options Options) (err error) {
	redact := redactor("")
	defer func() {
		if err != nil {
			err = fmt.Errorf("%s", redact(err.Error()))
		}
	}()
	if len(args) == 1 && args[0] == "init" {
		config, configErr := loadConfig(options.ConfigFile)
		if configErr == nil {
			redact = redactor(config.Cloud.APIKeyEnv)
		}
		return initMachine(ctx, options, config, configErr, redact)
	}
	if len(args) == 1 && args[0] == bedrockCheckCommand {
		return checkBedrockHere(ctx)
	}
	if len(args) != 2 || args[0] != "feature" || strings.TrimSpace(args[1]) == "" {
		return fmt.Errorf("usage: perch init | perch feature \"<description>\"")
	}
	if options.Runner == nil || options.Terminal == nil || options.Clock == nil {
		return fmt.Errorf("Stage runner, Terminal and Clock are required")
	}
	config, err := loadConfig(options.ConfigFile)
	if err != nil {
		return err
	}
	redact = redactor(config.Cloud.APIKeyEnv)
	project, err := gitCommand(ctx, options.Directory, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	base, err := gitCommand(ctx, project, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	redactedDescription := redact(args[1])
	slug := strings.Trim(slugSeparators.ReplaceAllString(strings.ToLower(redactedDescription), "-"), "-")
	if slug == "" || len(slug) > 80 {
		return fmt.Errorf("feature description must yield a slug of 1-80 ASCII letters, digits or hyphens")
	}
	for _, path := range []string{".perch", ".perch/runs", ".perch/worktrees"} {
		info, err := os.Lstat(filepath.Join(project, path))
		if err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
			return fmt.Errorf("%s must be a real directory, not a symlink", path)
		}
		if err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	existing, err := gitCommand(ctx, project, "branch", "--list", "perch/"+slug)
	if err != nil {
		return err
	}
	if existing != "" {
		return fmt.Errorf("branch perch/%s already exists; choose a different feature description (resume is not available yet)", slug)
	}
	dirty, err := gitCommand(ctx, project, "status", "--porcelain")
	if err != nil {
		return err
	}
	if dirty != "" {
		if err := options.Terminal.Show("Warning: uncommitted changes are not included; using the base commit.\n"); err != nil {
			return err
		}
	}
	if err := preflight(ctx, project, base); err != nil {
		return err
	}
	runDir := filepath.Join(project, ".perch", "runs", slug)
	if err := os.MkdirAll(filepath.Dir(runDir), 0700); err != nil {
		return err
	}
	if err := os.Mkdir(runDir, 0700); err != nil {
		return fmt.Errorf("create Run (choose a different feature description for an existing Run): %w", err)
	}
	worktree := filepath.Join(project, ".perch", "worktrees", slug)
	if _, err := gitCommand(ctx, project, "worktree", "add", "-b", "perch/"+slug, worktree, base); err != nil {
		return err
	}
	description, err := json.Marshal(redactedDescription)
	if err != nil {
		return err
	}
	if err := checkpoint(ctx, worktree, "start", "Perch-Description: "+string(description)); err != nil {
		return err
	}
	state := runState{}
	stateFile := filepath.Join(runDir, "state.json")
	if err := saveState(stateFile, state, redact); err != nil {
		return err
	}
	request := StageRequest{
		Directory: worktree, ConfigDirectory: filepath.Join(runDir, "claude"),
		SkillsDirectory: config.Skills.Directory, Slot: "frontier", Cloud: config.frontier(),
		Prompt: "Use /mattpocock-skills:grill-with-docs to design this feature:\n" + args[1],
	}
	defer func() {
		// Claude's native session files are needed between turns but are not
		// redacted. Only Perch's redacted transcript and Q&A log survive.
		if cleanup := os.RemoveAll(request.ConfigDirectory); cleanup != nil {
			err = errors.Join(err, fmt.Errorf("remove private Claude session files: %w", cleanup))
		}
	}()
	start := options.Clock.Now()
	turn, turnErr := options.Runner.Start(ctx, request)
	for {
		state.Calls++
		transcript := filepath.Join(runDir, fmt.Sprintf("grill-%03d.jsonl", state.Calls))
		if err := os.WriteFile(transcript, []byte(redact(string(turn.Transcript))), 0600); err != nil {
			return err
		}
		state.Usage.Input += turn.Usage.Input
		state.Usage.Output += turn.Usage.Output
		state.Usage.CacheCreation += turn.Usage.CacheCreation
		state.Usage.CacheRead += turn.Usage.CacheRead
		if err := saveState(stateFile, state, redact); err != nil {
			return err
		}
		if turnErr != nil {
			return fmt.Errorf("grill: %w", turnErr)
		}
		if !turn.Done || turn.SessionID == "" {
			return fmt.Errorf("grill: incomplete turn or missing session ID")
		}
		state.Dialogue = append(state.Dialogue, exchange{Question: turn.Text})
		if err := saveState(stateFile, state, redact); err != nil {
			return err
		}
		if err := options.Terminal.Show(redact(turn.Text) + "\n\nAnswer inline, /edit for $EDITOR, /approve to confirm our shared understanding, or /quit.\n"); err != nil {
			return err
		}
		answer, err := options.Terminal.Answer(ctx)
		if err != nil {
			return fmt.Errorf("grill input: %w", err)
		}
		state.Dialogue[len(state.Dialogue)-1].Answer = answer
		if err := saveState(stateFile, state, redact); err != nil {
			return err
		}
		switch strings.TrimSpace(answer) {
		case "/approve":
			if err := checkpoint(ctx, worktree, "grill"); err != nil {
				return err
			}
			return options.Terminal.Show(fmt.Sprintf(
				"grill: frontier, %d calls, %d input tokens, %d output tokens, %d cache creation tokens, %d cache read tokens, %s\nCheckpoint: perch/%s (grill). Later Stages are not implemented yet.\n",
				state.Calls, state.Usage.Input, state.Usage.Output, state.Usage.CacheCreation,
				state.Usage.CacheRead, options.Clock.Now().Sub(start), slug))
		case "/quit":
			return fmt.Errorf("grill stopped without approval; work is kept at %s", worktree)
		case "":
			return fmt.Errorf("grill answer must not be empty")
		}
		turn, turnErr = options.Runner.Continue(ctx, request, turn.SessionID, answer)
	}
}
