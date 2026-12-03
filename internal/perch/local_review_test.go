package perch_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

const (
	standardsPrompt = "Review this diff on the Standards axis only"
	prPrompt        = "Write the pull request description"
)

const localFindings = "1. `fixture.go`: possible Mysterious Name. `m` holds the counters. (Judgement call: smell baseline.)\n\n1 finding; worst: possible Mysterious Name in `fixture.go`."

const localPR = "# Limit Visits per client\n\n## Summary\n\n```diff\n GET /{code}\n+  limiter.Allow(client)\n```\n\n" +
	"## Evidence\n\n- **Before:** no limit.\n  **After:** `go test ./...` passes.\n\n## Merge Danger\n\n**Door:** two-way\n\n**Blast Radius:** Visits"

// localReplies answers each kind of Local short call; an unset kind gets a
// reply that passes its check.
type localReplies struct {
	rate, standards, pr func(string) (string, time.Duration, int)
}

func (l localReplies) reply(prompt string) (string, time.Duration, int) {
	pick := func(f func(string) (string, time.Duration, int), good string) (string, time.Duration, int) {
		if f == nil {
			return good, 0, 0
		}
		return f(prompt)
	}
	switch {
	case strings.Contains(prompt, standardsPrompt):
		return pick(l.standards, "## Standards\n\n"+localFindings)
	case strings.Contains(prompt, prPrompt):
		return pick(l.pr, localPR)
	}
	return pick(l.rate, "easy: one module")
}

func reply(text string, extra time.Duration) func(string) (string, time.Duration, int) {
	return func(string) (string, time.Duration, int) { return text, extra, 0 }
}

func localCalls(calls []colibriMessage, kind string) []colibriMessage {
	var matched []colibriMessage
	for _, call := range calls {
		if strings.Contains(call.Prompt, kind) {
			matched = append(matched, call)
		}
	}
	return matched
}

// runLocalStages runs every Stage for one Ticket against a fake Local
// endpoint; setup adjusts the endpoint and commits Project files first.
func runLocalStages(t *testing.T, extra string, setup func(project string, endpoint *colibri), replies localReplies) localRun {
	t.Helper()
	return runLocalStagesWithSkills(t, extra, skillsFixture(t), setup, replies)
}

func runLocalStagesWithSkills(t *testing.T, extra, skills string, setup func(project string, endpoint *colibri), replies localReplies) localRun {
	t.Helper()
	project, config, endpoint, clock := newLocalProject(t, extra)
	write(t, config, strings.Replace(read(t, config), fmt.Sprintf("directory = %q", skillsFixture(t)), fmt.Sprintf("directory = %q", skills), 1))
	if setup != nil {
		setup(project, endpoint)
	}
	endpoint.reply = replies.reply
	tickets, ratings := oneTicket("easy: small")
	runner := newPlanRunner(t, tickets, ratings...)
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: clock, Forge: &recordingForge{t: t},
	})
	return localRun{project: project, runner: runner, terminal: terminal, endpoint: endpoint, clock: clock, err: err}
}

func TestFeatureReviewsTheStandardsAxisWithALocalShortCallOnTheLightTier(t *testing.T) {
	run := runLocalStages(t, "", func(project string, _ *colibri) {
		write(t, filepath.Join(project, "CONTRIBUTING.md"), "Name every exported function's error cases.\n")
		write(t, filepath.Join(project, "AGENTS.md"), "Keep handlers thin.\n")
		git(t, project, "add", ".")
		git(t, project, "commit", "-qm", "Document standards")
		git(t, project, "push", "-q", "origin", "HEAD")
	}, localReplies{})

	if run.err != nil {
		t.Fatal(run.err)
	}
	for _, review := range run.runner.reviews {
		if review.Stage == "review-standards" {
			t.Fatalf("the Standards axis ran on %s on the light Tier", review.Slot)
		}
	}
	standards := localCalls(run.endpoint.calls(), standardsPrompt)
	if len(standards) != 1 {
		t.Fatalf("want one Local Standards call, got %d", len(standards))
	}
	planned := checkpointCommit(t, run.project, "Perch: plan")
	diff := git(t, run.project, "diff", planned+"..."+checkpointCommit(t, run.project, "Perch: implement/01"))
	// The smell baseline and the Standards brief come from the pinned code-review Skill.
	for _, want := range []string{"Name every exported function's error cases.", "Keep handlers thin.", "CONTRIBUTING.md", diff,
		"**Mysterious Name**: a name that hides what the fixture holds.", "**The repo overrides.**",
		"Report fixture Standards findings: cite the standard (file + the rule)"} {
		if !strings.Contains(standards[0].Prompt, want) {
			t.Errorf("Standards prompt lacks %q:\n%s", want, standards[0].Prompt)
		}
	}
	for _, unwanted := range []string{"Report fixture Spec findings.", "Search the repo for every file"} {
		if strings.Contains(standards[0].Prompt, unwanted) {
			t.Errorf("Standards prompt carries %q from outside the smell baseline and the Standards brief:\n%s", unwanted, standards[0].Prompt)
		}
	}
	if strings.Contains(standards[0].Prompt, "Limit each client to 60 requests per minute") {
		t.Error("the Standards prompt carries the Spec")
	}
	review := checkpointCommit(t, run.project, "Perch: review")
	if got := git(t, run.project, "show", review+":.scratch/add-rate-limiting/review-standards.md"); got != "## Standards\n\n"+localFindings {
		t.Fatalf("Local findings not committed under the axis heading:\n%s", got)
	}
	out := run.terminal.output.String()
	for _, want := range []string{"review-standards: local qwen36-35b, 1 call,", "review-spec: frontier, 1 call,", "Local endpoint: 3 calls,"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "review-standards: fast") || escalated(out) {
		t.Fatalf("Standards went to fast or escalated:\n%s", out)
	}
	if transcript := read(t, filepath.Join(run.project, ".perch/runs/add-rate-limiting/review-standards-local.jsonl")); !json.Valid([]byte(transcript)) ||
		!strings.Contains(transcript, "Keep handlers thin.") {
		t.Fatalf("Local Standards transcript not recorded:\n%s", transcript)
	}
}

func TestFeatureWritesThePRTextWithALocalShortCall(t *testing.T) {
	for _, tt := range []struct {
		name                     string
		prefill, decode, context float64
		tier                     string
		standardsSlot            string
	}{
		{"light Tier", 160, 8, 65536, "Tier light.", ""},
		// The full Tier's Standards axis is a Local Skill run, which needs a
		// Local agentic runner; until then it stays on fast.
		{"full Tier", 2000, 50, 131072, "Tier full.", "fast"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run := runLocalStages(t, "", func(_ string, endpoint *colibri) {
				endpoint.prefill, endpoint.decode, endpoint.context = tt.prefill, tt.decode, int(tt.context)
			}, localReplies{pr: reply(localPR+"\n\nVerified with token=reply-private-value.", 0)})

			if run.err != nil {
				t.Fatal(run.err)
			}
			if len(run.runner.delivers) != 0 {
				t.Fatalf("the PR text ran on %s", run.runner.delivers[0].Slot)
			}
			var standards []string
			for _, review := range run.runner.reviews {
				if review.Stage == "review-standards" {
					standards = append(standards, review.Slot)
				}
			}
			if strings.Join(standards, ",") != tt.standardsSlot || len(localCalls(run.endpoint.calls(), standardsPrompt)) != 1-len(standards) {
				t.Fatalf("want the Standards Skill on %q, got %q", tt.standardsSlot, standards)
			}
			pr := localCalls(run.endpoint.calls(), prPrompt)
			if len(pr) != 1 {
				t.Fatalf("want one Local PR-text call, got %d", len(pr))
			}
			start := checkpointCommit(t, run.project, "Perch: start")
			stat := git(t, run.project, "diff", "--stat", start+"^.."+checkpointCommit(t, run.project, "Perch: fix"))
			for _, want := range []string{stat, "01: Per-client limiter", "Limit each client to 60 requests per minute on the Visit route.",
				"## Summary", "## Evidence", "## Merge Danger", "**Door:**", "**Blast Radius:** <one-word description of the fixture>",
				"(fixture guidance)", "Two-way doors are cheap to roll back.", `"# <title>"`} {
				if !strings.Contains(pr[0].Prompt, want) {
					t.Errorf("PR-text prompt lacks %q:\n%s", want, pr[0].Prompt)
				}
			}
			delivered := checkpointCommit(t, run.project, "Perch: deliver")
			committed := git(t, run.project, "show", delivered+":.scratch/add-rate-limiting/pr.md")
			if !strings.HasPrefix(committed, localPR) || strings.Contains(committed, "reply-private-value") {
				t.Fatalf("want the redacted Local PR text committed, got:\n%s", committed)
			}
			out := run.terminal.output.String()
			for _, want := range []string{tt.tier, "deliver: local qwen36-35b, 1 call,", "# Limit Visits per client", "Draft PR: https://forge.example/acme/project/pull/1"} {
				if !strings.Contains(out, want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
			if strings.Contains(out, "deliver: fast") || escalated(out) || strings.Contains(out, "reply-private-value") {
				t.Fatalf("PR text went to fast, escalated or leaked:\n%s", out)
			}
		})
	}
}

func standardsSlots(requests []perch.StageRequest) string {
	var s []string
	for _, r := range requests {
		if r.Stage == "review-standards" {
			s = append(s, r.Slot)
		}
	}
	return strings.Join(s, ",")
}

func TestFeatureSendsStandardsThatDoNotFitTheTimeBudgetToFast(t *testing.T) {
	// The default 60 s at 160 tok/s holds about 23,000 characters after the
	// safety margin.
	run := runLocalStages(t, "", func(project string, _ *colibri) {
		write(t, filepath.Join(project, "CONTRIBUTING.md"), strings.Repeat("Prefer small functions. ", 1000))
		git(t, project, "add", ".")
		git(t, project, "commit", "-qm", "Document standards")
		git(t, project, "push", "-q", "origin", "HEAD")
	}, localReplies{})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if n := len(localCalls(run.endpoint.calls(), standardsPrompt)); n != 0 {
		t.Fatalf("sent %d Standards prompts over the time budget to the Local model", n)
	}
	if got := standardsSlots(run.runner.reviews); got != "fast" {
		t.Fatalf("want the Standards Skill on fast, got %q", got)
	}
	review := checkpointCommit(t, run.project, "Perch: review")
	if got := git(t, run.project, "show", review+":.scratch/add-rate-limiting/review-standards.md"); got != strings.TrimSpace(read(t, reviewFixtures+"review-standards.md")) {
		t.Fatalf("fast findings not committed:\n%s", got)
	}
	out := run.terminal.output.String()
	if !strings.Contains(out, "review-standards: fast, 1 call,") || strings.Contains(out, "review-standards: local") || escalated(out) ||
		strings.Contains(out, "Escalation: review-standards") {
		t.Fatalf("want Standards routed to fast without an Escalation:\n%s", out)
	}
	if len(localCalls(run.endpoint.calls(), prPrompt)) != 1 {
		t.Fatal("the PR text left the Local model too")
	}
}

func TestFeatureEscalatesAFailedLocalStandardsReviewOnceToFast(t *testing.T) {
	for _, tt := range []struct {
		name   string
		local  func(string) (string, time.Duration, int)
		reason string
	}{
		{"malformed", reply("I can't review this without the Spec.", 0), "failed check: I can't review this without the Spec."},
		{"refusal under the heading", reply("## Standards\n\nPERCH-REFUSAL: too large.", 0), "failed check: ## Standards"},
		{"cut off at max_tokens", reply("## Standards\n\n"+strings.Repeat("1. `fixture.go`: possible Mysterious Name.\n", 120), 0),
			"reply cut off at the 1024-token limit"},
		// 60 s budget plus 1,024 tokens at 8 tok/s.
		{"deadline exceeded", reply("## Standards\n\nNo findings.", 5*time.Minute), "deadline of 3m8s exceeded"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run := runLocalStages(t, "", nil, localReplies{standards: tt.local})

			if run.err != nil {
				t.Fatal(run.err)
			}
			if n := len(localCalls(run.endpoint.calls(), standardsPrompt)); n != 1 {
				t.Fatalf("want one Local Standards call, got %d", n)
			}
			if got := standardsSlots(run.runner.reviews); got != "fast" {
				t.Fatalf("want one Escalation to the Standards Skill on fast, got %q", got)
			}
			for _, review := range run.runner.reviews {
				if review.Stage == "review-standards" && !strings.Contains(review.Prompt, "mattpocock-skills:code-review") {
					t.Fatalf("the Escalation is not the Skill run:\n%s", review.Prompt)
				}
			}
			review := checkpointCommit(t, run.project, "Perch: review")
			if got := git(t, run.project, "show", review+":.scratch/add-rate-limiting/review-standards.md"); got != strings.TrimSpace(read(t, reviewFixtures+"review-standards.md")) {
				t.Fatalf("the Escalation's findings were not committed:\n%s", got)
			}
			out := run.terminal.output.String()
			for _, want := range []string{"review-standards: local qwen36-35b, 1 call,", "review-standards: fast, 1 call,",
				"Escalation: review-standards on the Local model: " + tt.reason + "; escalated to fast"} {
				if !strings.Contains(out, want) {
					t.Errorf("report lacks %q:\n%s", want, out)
				}
			}
			if !regexp.MustCompile(`(?m)^implement  .*  0 Escalations  `).MatchString(out) {
				t.Errorf("a short-call Escalation was counted as an implement Escalation:\n%s", out)
			}
			if !regexp.MustCompile(`(?m)^review-standards  fast  1 call  .*  1 Escalation  `).MatchString(out) {
				t.Errorf("the run report's review-standards row lacks the Escalation:\n%s", out)
			}
			var state struct {
				Escalations []struct{ Stage, Slot, Next string }
			}
			if err := json.Unmarshal([]byte(read(t, filepath.Join(run.project, ".perch/runs/add-rate-limiting/state.json"))), &state); err != nil {
				t.Fatal(err)
			}
			if len(state.Escalations) != 1 || state.Escalations[0].Stage != "review-standards" || state.Escalations[0].Slot != "local" || state.Escalations[0].Next != "fast" {
				t.Fatalf("Escalation not in the Run's ledger: %+v", state.Escalations)
			}
		})
	}
}

func TestFeatureEscalatesFailedLocalPRTextOnceToFast(t *testing.T) {
	for _, tt := range []struct {
		name   string
		local  func(string) (string, time.Duration, int)
		reason string
	}{
		{"no title", reply("Here is the description:\n\n## Summary\n\nAdds a limiter.", 0), "failed check: Here is the description:"},
		{"title only", reply("# Limit Visits", 0), "failed check: # Limit Visits"},
		{"cut off at max_tokens", reply(localPR+"\n\n"+strings.Repeat("The limiter keeps one bucket per client. ", 120), 0),
			"reply cut off at the 1024-token limit"},
		{"deadline exceeded", reply(localPR, 5*time.Minute), "deadline of 3m8s exceeded"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run := runLocalStages(t, "", nil, localReplies{pr: tt.local})

			if run.err != nil {
				t.Fatal(run.err)
			}
			if n := len(localCalls(run.endpoint.calls(), prPrompt)); n != 1 {
				t.Fatalf("want one Local PR-text call, got %d", n)
			}
			delivers := run.runner.delivers
			if len(delivers) != 1 || delivers[0].Slot != "fast" || !strings.Contains(delivers[0].Prompt, "mattpocock-skills:pr") {
				t.Fatalf("want one Escalation to the pr Skill on fast, got %+v", delivers)
			}
			committed := git(t, run.project, "show", checkpointCommit(t, run.project, "Perch: deliver")+":.scratch/add-rate-limiting/pr.md")
			if committed != strings.TrimSpace(read(t, deliverFixtures+"pr.md")) {
				t.Fatalf("the Escalation's PR text was not committed:\n%s", committed)
			}
			out := run.terminal.output.String()
			for _, want := range []string{"deliver: local qwen36-35b, 1 call,", "deliver: fast, 1 call,",
				"Escalation: deliver on the Local model: " + tt.reason + "; escalated to fast", "Draft PR: "} {
				if !strings.Contains(out, want) {
					t.Errorf("report lacks %q:\n%s", want, out)
				}
			}
			if !regexp.MustCompile(`(?m)^deliver  fast  1 call  .*  1 Escalation  `).MatchString(out) {
				t.Errorf("the run report's deliver row lacks the Escalation:\n%s", out)
			}
		})
	}
}

func TestFeatureKeepsReviewAndDeliverOnTheCloudOnlyTier(t *testing.T) {
	run := runLocalStages(t, "", func(_ string, endpoint *colibri) { endpoint.decode = 3 }, localReplies{})

	if run.err != nil {
		t.Fatal(run.err)
	}
	for _, call := range run.endpoint.calls() {
		if !strings.Contains(call.Prompt, "benchmark") {
			t.Fatalf("sent a short call to the Local model on the cloud-only Tier:\n%s", call.Prompt)
		}
	}
	if got := standardsSlots(run.runner.reviews); got != "fast" {
		t.Fatalf("want the Standards Skill on fast, got %q", got)
	}
	if len(run.runner.delivers) != 1 || run.runner.delivers[0].Slot != "fast" {
		t.Fatalf("want the pr Skill on fast, got %+v", run.runner.delivers)
	}
	out := run.terminal.output.String()
	for _, want := range []string{"Tier cloud-only.", "review-standards: fast, 1 call,", "deliver: fast, 1 call,", "Local endpoint: 0 calls,"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, ": local ") || escalated(out) {
		t.Fatalf("the cloud-only Tier used or escalated from the Local model:\n%s", out)
	}
}

func TestFeatureRunsTheSkillsOnFastWhenTheirShortCallSectionsAreMissing(t *testing.T) {
	skills := t.TempDir()
	write(t, filepath.Join(skills, "skills/engineering/code-review/SKILL.md"), "---\nname: code-review\n---\n\n## Process\n\nReview the diff.\n")
	write(t, filepath.Join(skills, "skills/engineering/pr/SKILL.md"), "---\nname: pr\n---\n\n## Sections\n\nKeep prose brief.\n")
	run := runLocalStagesWithSkills(t, "", skills, nil, localReplies{})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if n := len(localCalls(run.endpoint.calls(), standardsPrompt)) + len(localCalls(run.endpoint.calls(), prPrompt)); n != 0 {
		t.Fatalf("sent %d short calls without the Skill sections to the Local model", n)
	}
	if got := standardsSlots(run.runner.reviews); got != "fast" {
		t.Fatalf("want the Standards Skill on fast, got %q", got)
	}
	if len(run.runner.delivers) != 1 || run.runner.delivers[0].Slot != "fast" {
		t.Fatalf("want the pr Skill on fast, got %+v", run.runner.delivers)
	}
	out := run.terminal.output.String()
	for _, want := range []string{"review-standards: fast, 1 call,", "deliver: fast, 1 call,", "rate: local qwen36-35b, 1 call,"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if escalated(out) {
		t.Fatalf("a missing Skill section was reported as an Escalation:\n%s", out)
	}
}
