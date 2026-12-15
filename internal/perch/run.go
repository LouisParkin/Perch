package perch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
)

var slugSeparators = regexp.MustCompile(`[^a-z0-9]+`)

type runState struct {
	Dialogue []exchange `json:"dialogue"`
	Usage    Usage      `json:"usage"`
	Calls    int        `json:"calls"`
	// Position is the implement Attempt about to run, written before it starts.
	Position    *attemptPosition `json:"position,omitempty"`
	Escalations []failedAttempt  `json:"escalations,omitempty"`
	Pause       *unchangedPause  `json:"pause,omitempty"`
	// Cost is the Run's Cloud spend in USD, from token usage × configured prices.
	Cost        float64       `json:"cost"`
	Cap         float64       `json:"cap,omitempty"`
	BudgetPause *budgetPause  `json:"budget_pause,omitempty"`
	Ledger      []ledgerEntry `json:"ledger,omitempty"`
	// CursorPools is the sticky 0-based index into each Cursor Cloud slot's
	// model pool (slot name → index). Absent keys mean index 0.
	CursorPools map[string]int `json:"cursor_pools,omitempty"`
	// Exhausted is the Ticket that failed at the top of the Escalation ladder,
	// saved so resume asks the developer before paying for another Attempt.
	Exhausted *attemptPosition `json:"exhausted,omitempty"`
	// Tier is the general Local slot's endpoint Tier at Run start (legacy field).
	Tier           string                      `json:"tier"`
	Local          *tierMeasurement            `json:"local,omitempty"`
	LocalEndpoints map[string]*tierMeasurement `json:"local_endpoints,omitempty"`
	LocalCalls     int                         `json:"local_calls"`
	LocalUsage     Usage                       `json:"local_usage"`
}

type exchange struct {
	Stage    string `json:"stage"`
	Question string `json:"question"`
	Answer   string `json:"answer"`
	Pause    bool   `json:"pause,omitempty"`
}

// gitOverrides stop git running programs the Project configures. A Ticket
// can edit a tracked core.hooksPath directory, such as husky's .husky/, and
// Perch's git runs outside Claude Code's deny list with the developer's
// credentials. Checkpoint commits therefore skip the Project's own hooks.
// git treats the empty diff.external as a program named "", so a patch
// without --no-ext-diff fails instead of running anything.
var gitOverrides = []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
	"-c", "diff.external=", "-c", "core.pager=cat", "--no-pager"}

// gitProcess is git args in dir, with gitOverrides and gitEnvironment.
func gitProcess(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := processCommand(ctx, "git", append(slices.Clone(gitOverrides), args...)...)
	cmd.Dir, cmd.Env = dir, gitEnvironment()
	return cmd
}

func gitCommand(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := gitProcess(ctx, dir, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return strings.TrimSpace(string(output)), nil
}

// gitStdout is gitCommand reading stdout only. git prints warnings, such as
// one about a missing directory in a pathspec, on stderr, and callers that
// compare the output with "" must not read a warning as a change.
func gitStdout(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := gitProcess(ctx, dir, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(output)), nil
}

// gitEnvironment drops the parent's GIT_ variables, which could redirect a
// command to another repository or index.
func gitEnvironment() []string {
	var env []string
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "GIT_") {
			env = append(env, value)
		}
	}
	return env
}

func preflight(ctx context.Context, project, base, baseBranch string) (err error) {
	dir, err := os.MkdirTemp("", "perch-preflight-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	defer func() {
		worktrees, cleanup := gitCommand(context.Background(), project, "worktree", "list", "--porcelain", "-z")
		if cleanup == nil && slices.Contains(strings.Split(worktrees, "\x00"), "worktree "+dir) {
			_, cleanup = gitCommand(context.Background(), project, "worktree", "remove", "--force", dir)
		}
		if cleanup != nil {
			err = fmt.Errorf("preflight cleanup: %v (test result: %v)", cleanup, err)
		}
	}()
	if _, err = gitCommand(ctx, project, "worktree", "add", "--detach", dir, base); err != nil {
		return err
	}
	if _, err := gitCommand(ctx, project, "remote", "get-url", deliverRemote); err != nil {
		return fmt.Errorf("the Project needs an %s remote: deliver pushes the Run's branch there: %w", deliverRemote, err)
	}
	if err := requireBaseOnRemote(ctx, project, base, baseBranch); err != nil {
		return err
	}
	for _, checkout := range []struct{ directory, name string }{
		{dir, "base commit"},
		{project, "developer checkout"},
	} {
		if err := ignoresRunState(ctx, checkout.directory); err != nil {
			return fmt.Errorf("the %s must ignore .perch/ before starting a Run: %w", checkout.name, err)
		}
	}
	config, err := readProjectConfig(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	test := config.Commands.Test
	if strings.TrimSpace(test) == "" {
		return fmt.Errorf("configure commands.test in the committed .perch.toml")
	}
	cmd := processCommand(ctx, "sh", "-c", test)
	cmd.Dir = dir
	cmd.Env = projectEnvironment()
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("Project tests failed on base commit %s: %w\n%s", base, err, output)
	}
	return nil
}

// requireBaseOnRemote refuses a base commit that origin's copy of the base
// branch lacks, as of the last fetch. deliver pushes the Run's branch with the
// base commit's whole history and opens the pull request into that branch, so
// origin must already have every commit before the Run's own.
func requireBaseOnRemote(ctx context.Context, project, base, baseBranch string) error {
	tracking := "refs/remotes/" + deliverRemote + "/" + baseBranch
	push := fmt.Sprintf("push it first (git push %s %s) so the draft pull request holds only this Run's changes", deliverRemote, baseBranch)
	if _, err := gitCommand(ctx, project, "rev-parse", "--verify", "--quiet", tracking); err != nil {
		return fmt.Errorf("the base branch %s is not on %s: %s", baseBranch, deliverRemote, push)
	}
	if _, err := gitCommand(ctx, project, "merge-base", "--is-ancestor", base, tracking); err != nil {
		return fmt.Errorf("the base commit %s is not on %s/%s: %s", base, deliverRemote, baseBranch, push)
	}
	return nil
}

// ignoresRunState fails unless git in dir ignores the .perch/ Run state.
func ignoresRunState(ctx context.Context, dir string) error {
	_, err := gitCommand(ctx, dir, "check-ignore", "--quiet", ".perch/")
	return err
}

func saveState(path string, state runState, redact func(string) string) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	temp := path + ".tmp"
	if err := os.WriteFile(temp, []byte(redact(string(data))), 0600); err != nil {
		return err
	}
	return os.Rename(temp, path)
}
