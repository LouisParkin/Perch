package perch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// answer is one scripted runner call: the files it writes in the worktree,
// how long the Clock says it took, and how it ends.
type answer struct {
	files      map[string]string
	text       string
	took       time.Duration
	err        error
	incomplete bool
	noSession  bool
}

func says(text string) answer { return answer{text: text} }

// runnerCall is one call the Stage run made: the request, the developer's
// reply it continued with, and the time its context had left, or 0 without
// a deadline.
type runnerCall struct {
	request StageRequest
	reply   *Reply
	budget  time.Duration
}

// fakeRunner is the Stage runner: it answers each call with the next
// scripted answer and records the call.
type fakeRunner struct {
	t       *testing.T
	clock   *ledgerClock
	answers []answer
	calls   []runnerCall
}

func (r *fakeRunner) Start(ctx context.Context, request StageRequest) (Turn, error) {
	return r.next(ctx, request, nil)
}

func (r *fakeRunner) Continue(ctx context.Context, request StageRequest, session, answer string) (Turn, error) {
	return r.next(ctx, request, &Reply{Session: session, Answer: answer})
}

func (r *fakeRunner) next(ctx context.Context, request StageRequest, reply *Reply) (Turn, error) {
	call := runnerCall{request: request, reply: reply}
	if deadline, ok := ctx.Deadline(); ok {
		call.budget = time.Until(deadline)
	}
	r.calls = append(r.calls, call)
	if len(r.calls) > len(r.answers) {
		r.t.Fatalf("unexpected runner call %d for %s on %s", len(r.calls), request.Stage, request.Slot)
	}
	a := r.answers[len(r.calls)-1]
	for name, content := range a.files {
		writeIn(r.t, request.Directory, name, content)
	}
	r.clock.now = r.clock.now.Add(a.took)
	turn := Turn{Text: a.text, Done: a.err == nil && !a.incomplete, SessionID: "session", Usage: Usage{Input: 10, Output: 5},
		Transcript: []byte(`{"type":"result"}`)}
	if a.noSession {
		turn.SessionID = ""
	}
	return turn, a.err
}

func (r *fakeRunner) slots() string {
	var s []string
	for _, c := range r.calls {
		s = append(s, c.request.Slot)
	}
	return strings.Join(s, ",")
}

// stageFixture is a Stage run on a Run's worktree, with its Ledger, the fake
// Stage runner and, on the light or full Tier, a Local endpoint whose short
// calls answer replies in order.
type stageFixture struct {
	*ledgerFixture
	worktree, start string
	runner          *fakeRunner
	stages          *stages
	// lost makes taking the Local endpoint fail.
	lost    error
	mu      sync.Mutex
	replies []string
	prompts []string
}

func newStageFixture(t *testing.T, tier string, answers ...answer) *stageFixture {
	t.Helper()
	return newStageFixtureWith(t, tier, nil, answers...)
}

// newStageFixtureWith also scripts the developer's answers.
func newStageFixtureWith(t *testing.T, tier string, developer []string, answers ...answer) *stageFixture {
	t.Helper()
	l := newLedgerFixture(t, pricedConfig, 1000, developer...)
	record, _ := newRunRepo(t)
	f := &stageFixture{ledgerFixture: l, worktree: record.dir, start: head(t, record.dir),
		runner: &fakeRunner{t: t, clock: l.clock, answers: answers}}
	var local *localEndpoint
	l.state.Tier = tier
	if tier != tierCloudOnly {
		server := httptest.NewServer(http.HandlerFunc(f.serve))
		t.Cleanup(server.Close)
		l.state.Local = &tierMeasurement{localMeasurement: localMeasurement{URL: server.URL, Model: "qwen3-coder-30b",
			Context: 131072, Prefill: 2000, Decode: 50, Tier: tier}}
		local = &localEndpoint{config: &localConfig{URL: server.URL, TimeBudget: duration{time.Minute}}, adapter: f,
			state: l.state, terminal: l.terminal, clock: l.clock, redact: redactor("PERCH_TEST_API_KEY")}
	}
	f.stages = newStages(f.runner, l.ledger, local, l.config,
		StageRequest{Directory: f.worktree, ConfigDirectory: filepath.Join(l.runDir, "claude"), SkillsDirectory: "/fixture/skills"},
		Options{Terminal: l.terminal, Clock: l.clock}, redactor("PERCH_TEST_API_KEY"))
	return f
}

func (f *stageFixture) hold(context.Context, *localMeasurement) (func(), error) {
	return func() {}, f.lost
}

func (f *stageFixture) probe(context.Context, *localMeasurement) error { return nil }

// serve answers a Local short call with the next scripted reply.
func (f *stageFixture) serve(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Messages []struct{ Content string } `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 1 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prompts = append(f.prompts, body.Messages[0].Content)
	if len(f.replies) == 0 {
		http.Error(w, "no scripted reply", http.StatusBadRequest)
		return
	}
	reply := f.replies[0]
	f.replies = f.replies[1:]
	json.NewEncoder(w).Encode(map[string]any{"type": "message", "role": "assistant",
		"content": []any{map[string]any{"type": "text", "text": reply}}, "stop_reason": "end_turn",
		"usage": map[string]any{"input_tokens": 20, "output_tokens": 4}})
}

func (f *stageFixture) questions() *questionLog { return f.ledger.questions }

func (f *stageFixture) checkpointed(stage string) bool {
	return strings.Contains(gitIn(f.t, f.worktree, nil, "log", "--format=%B"), "Perch-Checkpoint: "+stage+"\n")
}

// ratingCall is a short call that fits every Tier's time budget.
func ratingCall() shortCall {
	return shortCall{stage: "rate", name: "rate-01", ticket: "01", prompt: "Rate Ticket 01.", maxTokens: 128,
		check: func(reply string) bool { _, _, ok := readRating(reply); return ok }}
}

func cloudAttempt(stage string) Route {
	return route(Call{Stage: stage, Ticket: "01", Difficulty: "medium"}, localRouting{Tier: tierCloudOnly})
}

func TestEveryStageRunHasADeadline(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name  string
		limit time.Duration
		// turns are the runner calls before the one that runs out of time.
		turns     []answer
		developer []string
		run       func(*stageFixture) error
		want      string
		// stage is checked to have no Checkpoint after its turn expired.
		stage string
	}{
		{name: "implement Attempt", limit: 30 * time.Minute, want: "deadline of 30m0s exceeded",
			run: func(f *stageFixture) error {
				a, err := f.stages.Attempt(ctx, cloudAttempt("implement"), Skill{Stage: "implement", Ticket: "01", Checkpoint: f.start})
				if err == nil && a.Outcome == Failed {
					err = errors.New(a.Reason)
				}
				return err
			}},
		{name: "review-standards", limit: 30 * time.Minute, want: "review-standards: deadline of 30m0s exceeded",
			run: func(f *stageFixture) error { _, err := f.stages.Run(ctx, Skill{Stage: "review-standards"}); return err }},
		{name: "review-spec", limit: 30 * time.Minute, want: "review-spec: deadline of 30m0s exceeded",
			run: func(f *stageFixture) error { _, err := f.stages.Run(ctx, Skill{Stage: "review-spec"}); return err }},
		{name: "fix", limit: 30 * time.Minute, want: "fix: deadline of 30m0s exceeded; the Run stopped at the review Checkpoint",
			run: func(f *stageFixture) error { _, err := f.stages.Run(ctx, Skill{Stage: "fix"}); return err }},
		{name: "plan", limit: 30 * time.Minute, want: "plan: deadline of 30m0s exceeded",
			run: func(f *stageFixture) error { _, err := f.stages.Run(ctx, Skill{Stage: "plan"}); return err }},
		{name: "deliver", limit: 30 * time.Minute, want: "deliver: deadline of 30m0s exceeded",
			run: func(f *stageFixture) error { _, err := f.stages.Run(ctx, Skill{Stage: "deliver"}); return err }},
		{name: "grill turn", limit: 30 * time.Minute, stage: "grill", want: "grill: deadline of 30m0s exceeded; nothing was checkpointed",
			run: func(f *stageFixture) error {
				return interactiveStage(ctx, f.stages, f.questions(), "grill", "Grill this.")
			}},
		{name: "grill's second turn", limit: 30 * time.Minute, stage: "grill", turns: []answer{says("Global or per client?")},
			developer: []string{"Per client."}, want: "grill: deadline of 30m0s exceeded; nothing was checkpointed",
			run: func(f *stageFixture) error {
				return interactiveStage(ctx, f.stages, f.questions(), "grill", "Grill this.")
			}},
		{name: "spec turn", limit: 30 * time.Minute, stage: "spec", want: "spec: deadline of 30m0s exceeded; nothing was checkpointed",
			run: func(f *stageFixture) error {
				return interactiveStage(ctx, f.stages, f.questions(), "spec", "Write the Spec.")
			}},
		{name: "Cloud short call", limit: 5 * time.Minute, want: "deadline of 5m0s exceeded",
			run: func(f *stageFixture) error { _, err := f.stages.Short(ctx, ratingCall()); return err }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, c := range []struct {
				name    string
				took    time.Duration
				expires bool
			}{
				{"within the deadline", tt.limit, false},
				{"past it by the Clock", tt.limit + time.Second, true},
			} {
				t.Run(c.name, func(t *testing.T) {
					last := answer{text: "easy: small", took: c.took}
					f := newStageFixtureWith(t, tierCloudOnly, tt.developer, append(append([]answer{}, tt.turns...), last)...)

					err := tt.run(f)

					calls := f.runner.calls
					if len(calls) != len(tt.turns)+1 {
						t.Fatalf("want %d runner calls, got %d (%v)", len(tt.turns)+1, len(calls), err)
					}
					if budget := calls[len(calls)-1].budget; budget <= 0 || budget > tt.limit {
						t.Fatalf("the call's context has %s left, want a deadline of %s", budget, tt.limit)
					}
					if expired := err != nil && strings.Contains(err.Error(), "deadline of"); expired != c.expires {
						t.Fatalf("want expired %v, got %v", c.expires, err)
					}
					if c.expires && !strings.Contains(err.Error(), tt.want) {
						t.Fatalf("want %q, got %q", tt.want, err)
					}
					if tt.stage != "" && f.checkpointed(tt.stage) {
						t.Fatalf("an expired %s turn was checkpointed", tt.stage)
					}
				})
			}
		})
	}
}

var _ = os.Stat
