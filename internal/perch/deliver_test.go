package perch_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LouisParkin/Perch/internal/perch"
)

const deliverFixtures = "../../testdata/fixtures/deliver/"

// recordingForge models GitHub: one open pull request per branch. It records
// every ensure-draft-PR call and the remote branch head it saw.
type recordingForge struct {
	t        *testing.T
	calls    []perch.DraftPR
	heads    []string
	prs      map[string]string
	failures []error
	url      string
}

func (f *recordingForge) EnsureDraftPR(_ context.Context, pr perch.DraftPR) (string, error) {
	f.calls = append(f.calls, pr)
	head, _, _ := strings.Cut(git(f.t, pr.Directory, "ls-remote", pr.Remote, "refs/heads/"+pr.Branch), "\t")
	f.heads = append(f.heads, head)
	if f.prs == nil {
		f.prs = map[string]string{}
	}
	url, ok := f.prs[pr.Branch]
	if !ok {
		url = fmt.Sprintf("https://forge.example/acme/project/pull/%d", len(f.prs)+1)
		if f.url != "" {
			url = f.url
		}
		f.prs[pr.Branch] = url
	}
	if len(f.failures) > 0 {
		err := f.failures[0]
		f.failures = f.failures[1:]
		return "", err
	}
	return url, nil
}

// replayDeliverFixture answers the PR-text call by writing the recorded pr.md.
func replayDeliverFixture(t *testing.T, request perch.StageRequest) perch.Turn {
	t.Helper()
	slug := filepath.Base(request.Directory)
	write(t, filepath.Join(request.Directory, ".scratch", slug, "pr.md"), read(t, deliverFixtures+"pr.md"))
	return recordedTurn(t, read(t, deliverFixtures+"deliver.jsonl"), slug)
}

// runFeatureToDeliver drives every Stage for one easy Ticket whose Attempt
// writes limiter.go; deliverAnswers answer the deliver approval.
func runFeatureToDeliver(t *testing.T, configure func(*stagesRunner, *recordingForge, *scriptedTerminal), deliverAnswers ...string) implementRun {
	t.Helper()
	return runFeatureToDeliverFrom(t, nil, configure, deliverAnswers...)
}

// runFeatureToDeliverFrom is runFeatureToDeliver with prepare run on the
// developer's checkout before the Run starts.
func runFeatureToDeliverFrom(t *testing.T, prepare func(project string), configure func(*stagesRunner, *recordingForge, *scriptedTerminal), deliverAnswers ...string) implementRun {
	t.Helper()
	project, config := newPlanProjectWithTests(t, "test ! -e FAIL")
	if prepare != nil {
		prepare(project)
	}
	tickets, ratings := oneTicket("easy: small")
	runner := newFeatureRunner(t, tickets, ratings...)
	runner.with("implement", script(t, green("limiter.go")))
	forge := &recordingForge{t: t}
	terminal := &scriptedTerminal{answers: append([]string{"Use a per-client limit.", "/approve", "/approve", "/approve"}, deliverAnswers...)}
	if configure != nil {
		configure(runner, forge, terminal)
	}
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: fixedClock{}, Forge: forge,
	})
	return implementRun{project: project, config: config, runner: runner, terminal: terminal, forge: forge, err: err}
}

func remoteBranch(t *testing.T, project string) string {
	t.Helper()
	return git(t, project, "ls-remote", "origin", "refs/heads/perch/add-rate-limiting")
}

func TestFeatureRunsEveryStageAndDeliversAnApprovedDraftPR(t *testing.T) {
	run := runFeatureToDeliver(t, nil, "/approve")

	if run.err != nil {
		t.Fatal(run.err)
	}
	delivers := run.runner.of("deliver")
	if len(delivers) != 1 || delivers[0].Stage != "deliver" || delivers[0].Slot != "fast" || delivers[0].Cloud.Model != "claude-haiku-5-5" {
		t.Fatalf("want one PR-text call on fast, got %+v", delivers)
	}
	start := checkpointCommit(t, run.project, "Perch: start")
	base := git(t, run.project, "rev-parse", start+"^")
	for _, want := range []string{"mattpocock-skills:pr", ".scratch/add-rate-limiting/pr.md", base} {
		if !strings.Contains(delivers[0].Prompt, want) {
			t.Errorf("deliver prompt lacks %q:\n%s", want, delivers[0].Prompt)
		}
	}
	subjects := git(t, run.project, "log", "--reverse", "--format=%s", "perch/add-rate-limiting", "^"+base)
	if subjects != "Perch: start\nPerch: grill\nPerch: spec\nPerch: plan\nPerch: implement/01\nPerch: review\nPerch: fix\nPerch: deliver" {
		t.Fatalf("want a Checkpoint for every Stage in order, got:\n%s", subjects)
	}
	delivered := checkpointCommit(t, run.project, "Perch: deliver")
	fixed := checkpointCommit(t, run.project, "Perch: fix")
	if git(t, run.project, "rev-parse", delivered+"^") != fixed {
		t.Fatal("want the deliver Checkpoint directly on the fix Checkpoint")
	}
	description := read(t, deliverFixtures+"pr.md")
	if got := git(t, run.project, "show", delivered+":.scratch/add-rate-limiting/pr.md"); got != strings.TrimSpace(description) {
		t.Fatalf("pr.md not committed with the deliver Checkpoint:\n%s", got)
	}
	url := "https://forge.example/acme/project/pull/1"
	if trailer := git(t, run.project, "log", "-1", "--format=%B", delivered); !strings.Contains(trailer, "Perch-Checkpoint: deliver") ||
		!strings.Contains(trailer, "Perch-PR: "+url) {
		t.Fatalf("deliver Checkpoint lacks its trailers:\n%s", trailer)
	}
	if got := remoteBranch(t, run.project); !strings.HasPrefix(got, delivered) {
		t.Fatalf("want the deliver Checkpoint pushed to origin, remote has %q", got)
	}
	calls := run.forge.calls
	if len(calls) != 1 || calls[0].Branch != "perch/add-rate-limiting" || calls[0].Remote != "origin" ||
		calls[0].Title != "Add per-Client Rate Limit to the Visit route" || !strings.HasPrefix(calls[0].Body, "## Summary") ||
		calls[0].Base != git(t, run.project, "branch", "--show-current") {
		t.Fatalf("want one ensure-draft-PR call for the pushed branch with the approved description, got %+v", calls)
	}
	if run.forge.heads[0] != fixed {
		t.Fatalf("the Forge was asked before the branch was pushed: remote head %q", run.forge.heads[0])
	}
	output := run.terminal.output.String()
	shown := output[strings.Index(output, "Checkpoint: perch/add-rate-limiting (fix)."):]
	for _, want := range []string{"limiter.go", "files changed", "# Add per-Client Rate Limit to the Visit route", "**Door:** two-way", "/approve", "/quit",
		"deliver: fast, 1 call, 10 input tokens, 3894 output tokens", "Draft PR: " + url, "Checkpoint: perch/add-rate-limiting (deliver)."} {
		if !strings.Contains(shown, want) {
			t.Errorf("deliver output lacks %q:\n%s", want, shown)
		}
	}
}

func TestFeatureDeliverGivesThePRTextCallTheDiffSoItNeedsNoGit(t *testing.T) {
	for _, tt := range []struct {
		name  string
		files map[string]string
		file  bool
	}{
		{name: "in the prompt", files: map[string]string{"limiter.go": "package limiter\n"}},
		{name: "in a diff file", files: map[string]string{"generated.go": strings.Repeat("// a long generated line that makes the diff too large to include\n", 1900)}, file: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var diffFile string
			run := runFeatureToDeliver(t, func(r *stagesRunner, _ *recordingForge, _ *scriptedTerminal) {
				r.with("implement", script(t, attempt{files: tt.files, reply: "Done."}))
				r.then("deliver", func(request perch.StageRequest, _ int) {
					if tt.file {
						diffFile = read(t, filepath.Join(request.Directory, ".perch/deliver.diff"))
					}
				})
			}, "/approve")

			if run.err != nil {
				t.Fatal(run.err)
			}
			start := checkpointCommit(t, run.project, "Perch: start")
			cmd := exec.Command("git", "diff", "--no-color", "--no-ext-diff", "--no-textconv", start+"^..."+checkpointCommit(t, run.project, "Perch: fix"))
			cmd.Dir = run.project
			diff, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			prompt := run.runner.of("deliver")[0].Prompt
			if !tt.file {
				if !strings.Contains(prompt, strings.TrimRight(string(diff), "\n")) {
					t.Fatalf("deliver prompt lacks the diff:\n%s", prompt)
				}
				return
			}
			if len(prompt) > 128<<10 || strings.Contains(prompt, "a long generated line") || !strings.Contains(prompt, ".perch/deliver.diff") ||
				strings.Contains(prompt, "git") {
				t.Fatalf("deliver prompt should name the diff file, not carry the diff or mention git:\n%s", prompt)
			}
			if diffFile != string(diff) {
				t.Fatal("the deliver diff file does not hold exactly the base-to-HEAD diff")
			}
			delivered := checkpointCommit(t, run.project, "Perch: deliver")
			if changed := git(t, run.project, "diff", "--name-only", delivered+"^", delivered); changed != ".scratch/add-rate-limiting/pr.md" {
				t.Fatalf("deliver Checkpoint holds more than pr.md:\n%s", changed)
			}
			if _, err := os.Lstat(filepath.Join(run.project, ".perch/worktrees/add-rate-limiting/.perch/deliver.diff")); !os.IsNotExist(err) {
				t.Fatalf("the diff file outlived the PR-text call: %v", err)
			}
		})
	}
}

func TestFeatureDeliverWithoutApprovalPushesNothingAndOpensNoPR(t *testing.T) {
	run := runFeatureToDeliver(t, nil, "/quit")

	if run.err == nil || !strings.Contains(run.err.Error(), "nothing was pushed") {
		t.Fatalf("want deliver to stop with nothing pushed, got %v", run.err)
	}
	if got := git(t, run.project, "ls-remote", "origin", "refs/heads/perch/*"); got != "" {
		t.Fatalf("pushed without approval:\n%s", got)
	}
	if len(run.forge.calls) != 0 {
		t.Fatalf("asked the Forge without approval: %+v", run.forge.calls)
	}
	if checkpointCommit(t, run.project, "Perch: deliver") != "" {
		t.Fatal("an unapproved deliver was checkpointed")
	}
	if checkpointCommit(t, run.project, "Perch: fix") == "" {
		t.Fatal("earlier Checkpoints were lost")
	}
}

func TestFeatureDeliverRetriedAfterAForgeFailureOpensExactlyOnePR(t *testing.T) {
	run := runFeatureToDeliver(t, func(_ *stagesRunner, forge *recordingForge, _ *scriptedTerminal) {
		forge.failures = []error{fmt.Errorf("gh: request timed out")}
	}, "/approve", "/approve")

	if run.err != nil {
		t.Fatal(run.err)
	}
	output := run.terminal.output.String()
	if !strings.Contains(output, "Delivery failed: ensure a draft pull request: gh: request timed out") {
		t.Fatalf("the Forge failure was not shown:\n%s", output)
	}
	calls := run.forge.calls
	if len(calls) != 2 || calls[0].Branch != calls[1].Branch || len(run.forge.prs) != 1 {
		t.Fatalf("want two ensure calls for one branch and one PR, got %+v and %v", calls, run.forge.prs)
	}
	if got := strings.Count(git(t, run.project, "log", "--format=%s", "perch/add-rate-limiting"), "Perch: deliver"); got != 1 {
		t.Fatalf("want one deliver Checkpoint, got %d", got)
	}
	if !strings.HasPrefix(remoteBranch(t, run.project), checkpointCommit(t, run.project, "Perch: deliver")) {
		t.Fatal("the deliver Checkpoint was not pushed after the retry")
	}
	if !strings.Contains(output, "Draft PR: https://forge.example/acme/project/pull/1") {
		t.Fatalf("report lacks the PR URL:\n%s", output)
	}
}

func TestFeatureDeliverStageCheckRequiresAPullRequestURL(t *testing.T) {
	run := runFeatureToDeliver(t, func(_ *stagesRunner, forge *recordingForge, _ *scriptedTerminal) {
		forge.url = "Created a pull request."
	}, "/approve", "/quit")

	if run.err == nil || !strings.Contains(run.err.Error(), "no draft pull request was recorded") {
		t.Fatalf("want deliver to stop without a PR, got %v", run.err)
	}
	if !strings.Contains(run.terminal.output.String(), "the Forge returned no pull request URL") {
		t.Fatalf("the missing URL was not reported:\n%s", run.terminal.output.String())
	}
	if checkpointCommit(t, run.project, "Perch: deliver") != "" {
		t.Fatal("deliver was checkpointed without a PR URL")
	}
}

func TestFeatureDeliverRetriedAfterTheCheckpointPushFailsKeepsOneCheckpoint(t *testing.T) {
	run := runFeatureToDeliver(t, func(r *stagesRunner, _ *recordingForge, _ *scriptedTerminal) {
		r.then("deliver", func(request perch.StageRequest, _ int) {
			// Perch's git runs no local hooks, so the remote rejects the first
			// push that carries the deliver Checkpoint.
			hook := filepath.Join(git(t, request.Directory, "remote", "get-url", "origin"), "hooks", "pre-receive")
			write(t, hook, "#!/bin/sh\nwhile read old sha ref; do\n"+
				"  if [ \"$(git log -1 --format=%s \"$sha\")\" = \"Perch: deliver\" ] && [ ! -e \"$0.done\" ]; then\n"+
				"    touch \"$0.done\"; echo 'remote: hook declined' >&2; exit 1\n  fi\ndone\n")
			if err := os.Chmod(hook, 0700); err != nil {
				t.Fatal(err)
			}
		})
	}, "/approve", "/approve")

	if run.err != nil {
		t.Fatal(run.err)
	}
	if !strings.Contains(run.terminal.output.String(), "Delivery failed: push perch/add-rate-limiting to origin") {
		t.Fatalf("the failed push was not shown:\n%s", run.terminal.output.String())
	}
	if got := strings.Count(git(t, run.project, "log", "--format=%s", "perch/add-rate-limiting"), "Perch: deliver"); got != 1 {
		t.Fatalf("want one deliver Checkpoint after the retry, got %d", got)
	}
	if !strings.HasPrefix(remoteBranch(t, run.project), checkpointCommit(t, run.project, "Perch: deliver")) {
		t.Fatal("the deliver Checkpoint was not pushed after the retry")
	}
	if len(run.forge.prs) != 1 {
		t.Fatalf("want one PR, got %v", run.forge.prs)
	}
}

func TestFeatureDeliverCommitsTheRedactedDescription(t *testing.T) {
	pr := ".scratch/add-rate-limiting/pr.md"
	secret := "sk-ant-private-example"
	run := runFeatureToDeliver(t, func(r *stagesRunner, _ *recordingForge, _ *scriptedTerminal) {
		r.with("deliver", script(t, attempt{files: map[string]string{pr: "# Rate-limit Visits\n\n## Summary\n\nTested with " + secret + ".\n"}, reply: "Done."}))
	}, "/approve")

	if run.err != nil {
		t.Fatal(run.err)
	}
	committed := git(t, run.project, "show", checkpointCommit(t, run.project, "Perch: deliver")+":"+pr)
	if strings.Contains(committed, secret) || !strings.Contains(committed, "[REDACTED]") {
		t.Fatalf("pr.md was committed unredacted:\n%s", committed)
	}
	if strings.Contains(run.terminal.output.String(), secret) || strings.Contains(run.forge.calls[0].Body, secret) {
		t.Fatal("the credential reached the developer or the Forge")
	}
}

func TestFeatureDeliverDefusesMentionsBeforeApproval(t *testing.T) {
	pr := ".scratch/add-rate-limiting/pr.md"
	written := "# Bump @types/node for @someone\n\n## Summary\n\nThanks @someone (dev@example.com); see `@inside-code`.\nAlso \\@escaped, &#64;entity and &commat;named.\n\n```\n@fenced\n```\n"
	run := runFeatureToDeliver(t, func(r *stagesRunner, _ *recordingForge, _ *scriptedTerminal) {
		r.with("deliver", script(t, attempt{files: map[string]string{pr: written}, reply: "Done."}))
	}, "/approve")

	if run.err != nil {
		t.Fatal(run.err)
	}
	title := "Bump `@types/node` for `@someone`"
	body := "## Summary\n\nThanks `@someone` (dev@example.com); see `@inside-code`.\nAlso `@escaped`, `@entity` and `@named`.\n\n```\n@fenced\n```"
	if call := run.forge.calls[0]; call.Title != title || call.Body != body {
		t.Fatalf("want the published title and body defused, got %q and:\n%s", call.Title, call.Body)
	}
	want := "# " + title + "\n\n" + body
	if !strings.Contains(run.terminal.output.String(), want) {
		t.Fatalf("the developer was not shown the defused description:\n%s", run.terminal.output.String())
	}
	if committed := git(t, run.project, "show", checkpointCommit(t, run.project, "Perch: deliver")+":"+pr); committed != want {
		t.Fatalf("pr.md was committed with live mentions:\n%s", committed)
	}
}

func TestFeatureDeliverRefusesAnUnusableDescription(t *testing.T) {
	pr := ".scratch/add-rate-limiting/pr.md"
	for _, tt := range []struct {
		name string
		run  attempt
		edit string
		want string
	}{
		{name: "no description", run: attempt{reply: "Which base branch should I compare against?"}, want: "pr.md"},
		{name: "no title", run: attempt{files: map[string]string{pr: "## Summary\n\nAdds a limiter.\n"}, reply: "Done."}, want: `"# <title>"`},
		{name: "no body", run: attempt{files: map[string]string{pr: "# Rate-limit Visits\n\n"}, reply: "Done."}, want: "no body"},
		{name: "edits code", run: attempt{files: map[string]string{pr: "# Title\n\nBody.\n", "limiter.go": "rewritten\n"}, reply: "Done."},
			want: "limiter.go"},
		{name: "edited after it was shown", run: attempt{files: map[string]string{pr: "# Title\n\nBody.\n"}, reply: "Done."},
			edit: "# Title\n\nA different body.\n", want: "changed after it was shown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run := runFeatureToDeliver(t, func(r *stagesRunner, _ *recordingForge, terminal *scriptedTerminal) {
				r.with("deliver", script(t, tt.run))
				r.then("deliver", func(request perch.StageRequest, _ int) {
					if tt.edit != "" {
						terminal.beforeAnswer = func() { write(t, filepath.Join(request.Directory, pr), tt.edit) }
					}
				})
			}, "/approve")

			if run.err == nil || !strings.Contains(run.err.Error(), tt.want) {
				t.Fatalf("want an error containing %q, got %v", tt.want, run.err)
			}
			if got := git(t, run.project, "ls-remote", "origin", "refs/heads/perch/*"); got != "" || len(run.forge.calls) != 0 {
				t.Fatal("an unusable description was delivered")
			}
			if checkpointCommit(t, run.project, "Perch: deliver") != "" {
				t.Fatal("an unusable description was checkpointed")
			}
			if tt.name == "no description" && !strings.Contains(run.terminal.output.String(), tt.run.reply) {
				t.Fatal("the model's reply was not shown when it wrote no description")
			}
		})
	}
}

func TestFeatureRefusesToStartWithoutAnOriginToDeliverTo(t *testing.T) {
	project, config := newProject(t, "true")
	git(t, project, "remote", "remove", "origin")
	runner := &replayRunner{t: t}

	err := perch.Execute(context.Background(), []string{"feature", "no remote"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: &scriptedTerminal{}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})

	if err == nil || !strings.Contains(err.Error(), "origin remote") {
		t.Fatalf("want a missing origin refused up front, got %v", err)
	}
	if len(runner.requests) != 0 || git(t, project, "branch", "--list", "perch/*") != "" {
		t.Fatal("a Run started without a remote to deliver to")
	}
}

// A Run's branch carries the base commit's whole history, so deliver could
// publish commits the developer never approved unless origin already has them.
func TestFeatureRefusesToStartFromABaseOriginDoesNotHave(t *testing.T) {
	for _, tt := range []struct {
		name    string
		prepare func(t *testing.T, project string)
		want    string
	}{
		{name: "unpushed feature branch", want: "feat/x is not on origin", prepare: func(t *testing.T, project string) {
			git(t, project, "switch", "-q", "-c", "feat/x")
			write(t, filepath.Join(project, "draft.go"), "package draft\n")
			git(t, project, "add", "draft.go")
			git(t, project, "commit", "-qm", "Unreviewed work")
		}},
		{name: "feature branch ahead of origin", want: "not on origin/feat/x", prepare: func(t *testing.T, project string) {
			git(t, project, "switch", "-q", "-c", "feat/x")
			git(t, project, "push", "-q", "origin", "HEAD")
			write(t, filepath.Join(project, "draft.go"), "package draft\n")
			git(t, project, "add", "draft.go")
			git(t, project, "commit", "-qm", "Unreviewed work")
		}},
		{name: "detached HEAD", want: "on a branch", prepare: func(t *testing.T, project string) {
			git(t, project, "switch", "-q", "--detach")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project, config := newProject(t, "true")
			tt.prepare(t, project)
			runner := &replayRunner{t: t}

			err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
				Directory: project, ConfigFile: config, Runner: runner, Terminal: &scriptedTerminal{}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
			})

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want an error containing %q, got %v", tt.want, err)
			}
			if len(runner.requests) != 0 || git(t, project, "branch", "--list", "perch/*") != "" {
				t.Fatal("a Run started from a base origin does not have")
			}
		})
	}
}

func TestFeatureDeliverFromAFeatureBranchOpensThePRIntoItAndPushesOnlyTheRun(t *testing.T) {
	run := runFeatureToDeliverFrom(t, func(project string) {
		git(t, project, "switch", "-q", "-c", "feat/x")
		write(t, filepath.Join(project, "earlier.go"), "package earlier\n")
		git(t, project, "add", "earlier.go")
		git(t, project, "commit", "-qm", "Earlier reviewed work")
		git(t, project, "push", "-q", "origin", "HEAD")
	}, nil, "/approve")

	if run.err != nil {
		t.Fatal(run.err)
	}
	if calls := run.forge.calls; len(calls) != 1 || calls[0].Base != "feat/x" {
		t.Fatalf("want the draft PR into feat/x, got %+v", calls)
	}
	git(t, run.project, "fetch", "-q", "origin")
	for _, subject := range strings.Split(git(t, run.project, "log", "--format=%s", "origin/perch/add-rate-limiting", "^origin/feat/x"), "\n") {
		if !strings.HasPrefix(subject, "Perch: ") {
			t.Fatalf("pushed a commit the Run did not make: %q", subject)
		}
	}
	if output := run.terminal.output.String(); !strings.Contains(output, "open a draft pull request into feat/x") {
		t.Fatalf("the approval did not name the pull request's base:\n%s", output)
	}
}
