package perch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	if len(args) >= 1 && args[0] == "init" && (len(args) == 1 || (len(args) == 2 && args[1] == "--remeasure")) {
		config, configErr := loadConfig(options.ConfigFile)
		if configErr == nil {
			configErr = openLocal(&config, options)
		}
		if configErr == nil {
			redact = config.redactor()
			defer func() { err = errors.Join(err, closeLocal(ctx, config)) }()
		}
		return initMachine(ctx, options, config, configErr, len(args) == 2, redact)
	}
	if len(args) == 1 && args[0] == bedrockCheckCommand {
		return checkBedrockHere(ctx)
	}
	if len(args) == 2 && args[0] == cursorHookSubcommand && args[1] == cursorHookGuardName {
		stdin, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		out, err := runCursorHookGuard(os.Getenv("HOME"), stdin)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(append(out, '\n'))
		return err
	}
	feature := len(args) == 2 && args[0] == "feature" && strings.TrimSpace(args[1]) != ""
	resume := len(args) >= 1 && len(args) <= 2 && args[0] == "resume"
	if !feature && !resume {
		return fmt.Errorf("usage: perch init [--remeasure] | perch feature \"<description>\" | perch resume [<run>]")
	}
	if options.Runner == nil || options.Terminal == nil || options.Forge == nil || options.Clock == nil {
		return fmt.Errorf("Stage runner, Terminal, Forge and Clock are required")
	}
	config, err := loadConfig(options.ConfigFile)
	if err != nil {
		return err
	}
	if err := openLocal(&config, options); err != nil {
		return err
	}
	redact = config.redactor()
	defer func() { err = errors.Join(err, closeLocal(ctx, config)) }()
	if err := config.requireSlots(); err != nil {
		return err
	}
	if err := config.requirePrices(); err != nil {
		return err
	}
	project, err := gitCommand(ctx, options.Directory, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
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
	var run featureRun
	if feature {
		run, err = openFeature(ctx, options, project, args[1], redact)
	} else {
		run, err = findRun(ctx, project, args[1:])
	}
	if err != nil {
		return err
	}
	var unlock func()
	state := runState{}
	stateFile := filepath.Join(run.runDir, "state.json")
	if run.resumed {
		if unlock, err = lockRun(run.runDir); err != nil {
			return err
		}
		defer unlock()
		if state, err = resumeState(ctx, options, run, project, redact); err != nil {
			return err
		}
	} else {
		if unlock, err = startRun(ctx, options, run, project, redact); err != nil {
			return err
		}
		defer unlock()
	}
	local, err := openTier(ctx, config, options, redact, &state)
	if err != nil {
		return err
	}
	if err := saveState(stateFile, state, redact); err != nil {
		return err
	}
	claudeDirectory := filepath.Join(run.runDir, "claude")
	// A crashed Run may have left unredacted Claude session files behind.
	if err := os.RemoveAll(claudeDirectory); err != nil {
		return err
	}
	if err := os.Mkdir(claudeDirectory, 0700); err != nil {
		return err
	}
	defer func() {
		// Claude's native session files are needed between turns but are not
		// redacted. Only Perch's redacted transcript and Q&A log survive.
		if cleanup := os.RemoveAll(claudeDirectory); cleanup != nil {
			err = errors.Join(err, fmt.Errorf("remove private Claude session files: %w", cleanup))
		}
	}()
	cap, err := spendingCap(config, run.worktree)
	if err != nil {
		return err
	}
	worktree, runDir := run.worktree, run.runDir
	questions := newQuestionLog(options.Terminal, &state, stateFile, redact)
	ledger := newLedger(&state, runDir, redact, config, cap, options.Clock, questions)
	s := newStages(options.Runner, ledger, local, config,
		StageRequest{Directory: worktree, ConfigDirectory: claudeDirectory, SkillsDirectory: config.Skills.Directory}, options, redact)
	progress, err := worktreeCheckpoints(run.worktree).read(ctx)
	if err != nil {
		return err
	}
	workflow := Feature()
	for _, stage := range workflow.Stages {
		if stage != "implement" && progress.done(stage) {
			if workflow.StopAfter == stage {
				break
			}
			continue
		}
		switch stage {
		case "grill":
			prompt := "Use /mattpocock-skills:grill-with-docs to design this feature:\n" + run.description + answersSoFar(questions.Answered("grill"))
			if err := interactiveStage(ctx, s, questions, "grill", prompt); err != nil {
				return err
			}
		case "spec":
			dialogue, err := json.MarshalIndent(questions.Answered("grill"), "", "  ")
			if err != nil {
				return err
			}
			prompt := fmt.Sprintf("Use /mattpocock-skills:to-spec to write %s with a Test seams section.\nFeature:\n%s\n\nApproved grill questions and answers:\n%s",
				worktreeCheckpoints(worktree).scratch("spec.md"), run.description, dialogue) + answersSoFar(questions.Answered("spec"))
			if err := interactiveStage(ctx, s, questions, "spec", prompt); err != nil {
				return err
			}
		case "plan":
			if err := planStage(ctx, s, questions); err != nil {
				return err
			}
		case "implement":
			// Always enter implementStage (Ticket Checkpoints); same as before
			// the Workflow definition when review was already done.
			if err := implementStage(ctx, s, questions, &state, progress); err != nil {
				return err
			}
		case "review":
			if err := reviewStage(ctx, s); err != nil {
				return err
			}
		case "fix":
			if err := fixStage(ctx, s, progress.Start); err != nil {
				return err
			}
		case "deliver":
			if err := deliverStage(ctx, s, questions); err != nil {
				return err
			}
		default:
			return fmt.Errorf("Workflow Stage %q has no runner", stage)
		}
		if workflow.StopAfter == stage {
			break
		}
	}
	return options.Terminal.Show(ledger.Report(Scope{}).Lines)
}

// startRun creates a new Run: its directory, lock, worktree and start
// Checkpoint carrying the redacted description as the Run's identity.
func startRun(ctx context.Context, options Options, run featureRun, project string, redact func(string) string) (func(), error) {
	base, err := gitCommand(ctx, project, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	dirty, err := gitStdout(ctx, project, "status", "--porcelain")
	if err != nil {
		return nil, err
	}
	if dirty != "" {
		if err := options.Terminal.Show("Warning: uncommitted changes are not included; using the base commit.\n"); err != nil {
			return nil, err
		}
	}
	head, err := gitCommand(ctx, project, "symbolic-ref", "--quiet", "HEAD")
	baseBranch, onBranch := strings.CutPrefix(head, "refs/heads/")
	if err != nil || !onBranch {
		return nil, fmt.Errorf("start a Run on a branch: deliver opens the pull request into the branch the Run started from")
	}
	if err := preflight(ctx, project, base, baseBranch); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(run.runDir), 0700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(run.runDir, 0700); err != nil {
		return nil, fmt.Errorf("create Run (choose a different feature description for an existing Run): %w", err)
	}
	unlock, err := lockRun(run.runDir)
	if err != nil {
		return nil, err
	}
	if _, err := gitCommand(ctx, project, "worktree", "add", "-b", "perch/"+run.slug, run.worktree, base); err != nil {
		unlock()
		return nil, err
	}
	if err := worktreeCheckpoints(run.worktree).start(ctx, redact(run.description), baseBranch); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

// resumeState restores an interrupted Run: the worktree from the branch, the
// ledger from state.json when it survived, and the developer's say over
// anything Perch didn't checkpoint.
func resumeState(ctx context.Context, options Options, run featureRun, project string, redact func(string) string) (runState, error) {
	if _, err := os.Stat(run.worktree); os.IsNotExist(err) {
		if _, err := gitCommand(ctx, project, "worktree", "prune"); err != nil {
			return runState{}, err
		}
		if _, err := gitCommand(ctx, project, "worktree", "add", run.worktree, "perch/"+run.slug); err != nil {
			return runState{}, err
		}
	}
	state := runState{}
	data, err := os.ReadFile(filepath.Join(run.runDir, "state.json"))
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &state); err != nil {
			return runState{}, fmt.Errorf("resume: read state.json: %w", err)
		}
	case os.IsNotExist(err):
		if err := options.Terminal.Show("state.json is missing; the report loses earlier detail, but no progress is lost.\n"); err != nil {
			return runState{}, err
		}
	default:
		return runState{}, err
	}
	if err := options.Terminal.Show(fmt.Sprintf("Resuming Run perch/%s.\n", run.slug)); err != nil {
		return runState{}, err
	}
	progress, err := worktreeCheckpoints(run.worktree).read(ctx)
	if err != nil {
		return runState{}, fmt.Errorf("resume: %w", err)
	}
	questions := newQuestionLog(options.Terminal, &state, filepath.Join(run.runDir, "state.json"), redact)
	err = reconcileWorktree(ctx, questions, run.worktree, nextStage(progress))
	return state, err
}

// interactiveStage runs grill or spec, one turn per developer answer, until
// the developer approves or quits.
func interactiveStage(ctx context.Context, s *stages, questions *questionLog, stage, prompt string) error {
	worktree := s.worktree()
	var spec string
	k := Skill{Stage: stage, Prompt: prompt, Number: 1}
	if stage == "spec" {
		k.Check = func(context.Context, Turn) error {
			var err error
			spec, err = readSpec(worktree)
			return err
		}
	}
	for {
		turn, err := s.Run(ctx, k)
		if err != nil {
			return err
		}
		question := turn.Text
		instructions := "Answer inline, /edit for $EDITOR, /approve to confirm our shared understanding, or /quit."
		if stage == "spec" {
			question = spec
			instructions = "Request changes inline or with /edit, /approve to approve the Spec including its test seams, or /quit."
		}
		answer, err := Ask(ctx, questions, Question{Stage: stage, Ask: question, Hint: "\n\n" + instructions + "\n"},
			func(answer string) (string, error) { return answer, nil })
		if err != nil {
			return err
		}
		switch answer {
		case "/approve":
			var with []artefact
			if stage == "spec" {
				with = append(with, approved(worktreeCheckpoints(worktree).scratch("spec.md"), question))
			}
			return s.Mark(ctx, stage, with...)
		case "/quit":
			return fmt.Errorf("%s stopped without approval; work is kept at %s", stage, worktree)
		case "":
			return fmt.Errorf("%s answer must not be empty", stage)
		}
		k.Number++
		k.Reply = &Reply{Session: turn.SessionID, Answer: answer}
	}
}
