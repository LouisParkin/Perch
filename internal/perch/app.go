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
	// A resumed Run keeps its Tier snapshot; one that lost state.json takes a new one.
	if state.Tier == "" {
		snapshot, err := snapshotTier(ctx, config, options, redact)
		if err != nil {
			return err
		}
		state.Tier, state.Local = snapshot.Tier, snapshot.Local
	} else if state.Local != nil && state.Local.Unavailable == "" && config.Local == nil {
		state.Local.Unavailable = "the machine config no longer has a Local endpoint"
		if err := options.Terminal.Show("Local endpoint: " + state.Local.Unavailable + "; this Run uses the cloud-only Tier.\n"); err != nil {
			return err
		}
	} else if state.Local != nil && state.Local.Unavailable == "" && config.Local != nil {
		if err := checkResumedSnapshot(ctx, config, state.Local, options, redact); err != nil {
			return err
		}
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
	options.Runner = &budgetRunner{inner: options.Runner, config: config, cap: cap, state: &state,
		clock: options.Clock, terminal: options.Terminal, stateFile: stateFile, redact: redact}
	done, _, err := runCheckpoints(ctx, run.worktree, "HEAD")
	if err != nil {
		return err
	}
	worktree, runDir := run.worktree, run.runDir
	questions := newQuestionLog(options.Terminal, &state, stateFile, redact)
	request := StageRequest{
		Stage: "grill", Directory: worktree, ConfigDirectory: filepath.Join(claudeDirectory, "grill"),
		SkillsDirectory: config.Skills.Directory, Slot: "frontier", Cloud: config.frontier(),
		Prompt: "Use /mattpocock-skills:grill-with-docs to design this feature:\n" + run.description + answersSoFar(questions.Answered("grill")),
	}
	if !done["grill"] {
		if err := interactiveStage(ctx, request, options, runDir, &state, redact); err != nil {
			return err
		}
	}
	dialogue, err := json.MarshalIndent(questions.Answered("grill"), "", "  ")
	if err != nil {
		return err
	}
	request.Stage = "spec"
	request.ConfigDirectory = filepath.Join(claudeDirectory, "spec")
	request.Prompt = fmt.Sprintf("Use /mattpocock-skills:to-spec to write %s with a Test seams section.\nFeature:\n%s\n\nApproved grill questions and answers:\n%s",
		specPath(worktree), run.description, dialogue) + answersSoFar(questions.Answered("spec"))
	if !done["spec"] {
		if err := interactiveStage(ctx, request, options, runDir, &state, redact); err != nil {
			return err
		}
	}
	if !done["plan"] {
		if err := planStage(ctx, config, request, options, runDir, &state, redact); err != nil {
			return err
		}
	}
	if err := implementStage(ctx, config, request, options, runDir, &state, done, redact); err != nil {
		return err
	}
	for _, stage := range []struct {
		name string
		run  func(context.Context, machineConfig, StageRequest, Options, string, *runState, func(string) string) error
	}{{"review", reviewStage}, {"fix", fixStage}, {"deliver", deliverStage}} {
		if done[stage.name] {
			continue
		}
		if err := stage.run(ctx, config, request, options, runDir, &state, redact); err != nil {
			return err
		}
	}
	return options.Terminal.Show(localSummary(config, state) + runReport(config, state))
}

// snapshotTier starts a Run's state with the Local endpoint's Tier, measured
// now if the endpoint changed since perch init.
func snapshotTier(ctx context.Context, config machineConfig, options Options, redact func(string) string) (runState, error) {
	state := runState{Tier: tierCloudOnly}
	if config.Local == nil {
		return state, nil
	}
	// A measured managed colibri starts when a Local call first needs it.
	if saved, ok := loadMeasurement(); ok && saved.Managed && config.Local.managed != nil {
		saved.URL, saved.Tier = "", config.Local.Thresholds.tier(saved)
		state.Tier, state.Local = saved.Tier, &localSnapshot{localMeasurement: saved}
		config.Local.managed.measured = &saved
		return state, options.Terminal.Show(redact("Local endpoint: " + saved.String() + "\n"))
	}
	acquired, err := acquireLocal(ctx, config.Local, options.Clock, false)
	if err != nil {
		return state, err
	}
	if acquired.Unavailable != nil {
		return state, options.Terminal.Show(redact("Local endpoint: " + acquired.unavailableStatus(config.Local) + "; this Run uses the cloud-only Tier.\n"))
	}
	measured := acquired.localMeasurement
	state.Tier, state.Local = measured.Tier, &localSnapshot{localMeasurement: measured}
	if config.Local.managed != nil {
		config.Local.managed.measured = &measured
	}
	return state, options.Terminal.Show(redact("Local endpoint: " + measured.String() + "\n"))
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
	description, err := json.Marshal(redact(run.description))
	if err != nil {
		unlock()
		return nil, err
	}
	if err := checkpoint(ctx, run.worktree, "start", "Perch-Description: "+string(description), "Perch-Base: "+baseBranch); err != nil {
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
	done, _, err := runCheckpoints(ctx, run.worktree, "HEAD")
	if err != nil {
		return runState{}, err
	}
	questions := newQuestionLog(options.Terminal, &state, filepath.Join(run.runDir, "state.json"), redact)
	err = reconcileWorktree(ctx, questions, run.worktree, nextStage(done))
	return state, err
}

func specPath(worktree string) string {
	return filepath.Join(".scratch", filepath.Base(worktree), "spec.md")
}

func interactiveStage(ctx context.Context, request StageRequest, options Options, runDir string, state *runState, redact func(string) string) error {
	stateFile := filepath.Join(runDir, "state.json")
	questions := newQuestionLog(options.Terminal, state, stateFile, redact)
	start := options.Clock.Now()
	var calls int
	var usage Usage
	turn, turnErr := options.Runner.Start(ctx, request)
	for {
		calls++
		state.Calls++
		transcript := filepath.Join(runDir, fmt.Sprintf("%s-%03d.jsonl", request.Stage, calls))
		if err := os.WriteFile(transcript, []byte(redact(string(turn.Transcript))), 0600); err != nil {
			return err
		}
		usage.add(turn.Usage)
		state.Usage.add(turn.Usage)
		if err := saveState(stateFile, *state, redact); err != nil {
			return err
		}
		if turnErr != nil {
			return fmt.Errorf("%s: %w", request.Stage, turnErr)
		}
		if !turn.Done || turn.SessionID == "" {
			return fmt.Errorf("%s: incomplete turn or missing session ID", request.Stage)
		}
		question := turn.Text
		instructions := "Answer inline, /edit for $EDITOR, /approve to confirm our shared understanding, or /quit."
		if request.Stage == "spec" {
			spec, err := readSpec(request.Directory)
			if err != nil {
				// The model may have asked or refused instead of writing.
				return errors.Join(err, options.Terminal.Show(redact(turn.Text)+"\n"))
			}
			question = spec
			instructions = "Request changes inline or with /edit, /approve to approve the Spec including its test seams, or /quit."
		}
		answer, err := Ask(ctx, questions, Question{Stage: request.Stage, Ask: question, Hint: "\n\n" + instructions + "\n"},
			func(answer string) (string, error) { return answer, nil })
		if err != nil {
			return err
		}
		switch answer {
		case "/approve":
			if request.Stage == "spec" {
				spec, err := readSpec(request.Directory)
				if err != nil {
					return err
				}
				if spec != question {
					return fmt.Errorf("spec: Spec changed after it was shown; refusing to checkpoint unreviewed content")
				}
				reviewed := filepath.ToSlash(specPath(request.Directory))
				if err := refuseUnreviewedChanges(ctx, request.Directory, "spec", func(file string) bool { return file == reviewed }); err != nil {
					return err
				}
				// Projects often ignore .scratch; an approved Spec must still be
				// part of its Checkpoint, without force-adding other ignored files.
				if _, err := gitCommand(ctx, request.Directory, "add", "--force", "--", specPath(request.Directory)); err != nil {
					return err
				}
			}
			if err := checkpoint(ctx, request.Directory, request.Stage); err != nil {
				return err
			}
			noun := "calls"
			if calls == 1 {
				noun = "call"
			}
			return options.Terminal.Show(fmt.Sprintf(
				"%s: %s, %d %s, %d input tokens, %d output tokens, %d cache creation tokens, %d cache read tokens, %s\nCheckpoint: perch/%s (%s).\n",
				request.Stage, request.Slot, calls, noun, usage.Input, usage.Output, usage.CacheCreation,
				usage.CacheRead, options.Clock.Now().Sub(start), filepath.Base(request.Directory), request.Stage))
		case "/quit":
			return fmt.Errorf("%s stopped without approval; work is kept at %s", request.Stage, request.Directory)
		case "":
			return fmt.Errorf("%s answer must not be empty", request.Stage)
		}
		turn, turnErr = options.Runner.Continue(ctx, request, turn.SessionID, answer)
	}
}

// checkResumedSnapshot keeps a resumed Run on the Local model it measured.
// The managed colibri compares what it serves before every Local call; an
// external endpoint is checked once here.
func checkResumedSnapshot(ctx context.Context, config machineConfig, snapshot *localSnapshot, options Options, redact func(string) string) error {
	if managed := config.Local.managed; managed != nil {
		measured := snapshot.localMeasurement
		managed.measured = &measured
		return nil
	}
	model, contextLength, err := identify(ctx, config.Local)
	switch {
	case err != nil:
		snapshot.Unavailable = redact(err.Error())
	case model != snapshot.Model || contextLength != snapshot.Context:
		snapshot.Unavailable = fmt.Sprintf("%s now serves %s with a %d-token context, not the measured %s with a %d-token context",
			config.Local.name(), model, contextLength, snapshot.Model, snapshot.Context)
	default:
		return nil
	}
	return options.Terminal.Show(redact(fmt.Sprintf("Local endpoint became unavailable (%s); this Run uses the cloud-only Tier.\n", snapshot.Unavailable)))
}
