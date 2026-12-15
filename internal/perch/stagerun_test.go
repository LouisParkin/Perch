package perch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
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
	// during runs while the call is in progress.
	during func(StageRequest)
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
	if a.during != nil {
		a.during(request)
	}
	r.clock.advance(a.took)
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
	lost error
	// held counts the Local endpoint's holds not yet released.
	held int
	mu   sync.Mutex
	// replies answer Local short calls in order. "!<status>" answers with
	// that HTTP status, "!cut:" cuts the rest off at max_tokens, and
	// "!slow:" takes two minutes.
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
	var local *localRun
	l.state.Tier = tier
	if tier != tierCloudOnly {
		server := httptest.NewServer(http.HandlerFunc(f.serve))
		t.Cleanup(server.Close)
		l.state.Local = &tierMeasurement{localMeasurement: localMeasurement{URL: server.URL, Model: "qwen3-coder-30b",
			Context: 131072, Prefill: 2000, Decode: 50, Tier: tier}}
		binding := localSlotBinding{Endpoint: defaultLocalEndpoint, Model: "qwen3-coder-30b"}
		ep := &localEndpoint{name: defaultLocalEndpoint, config: &localConfig{URL: server.URL, TimeBudget: duration{time.Minute}}, adapter: f,
			state: l.state, terminal: l.terminal, clock: l.clock, redact: redactor("PERCH_TEST_API_KEY")}
		local = &localRun{general: binding, coder: binding, byName: map[string]*localEndpoint{defaultLocalEndpoint: ep}, state: l.state}
		ep.run = local
	}
	f.stages = newStages(f.runner, l.ledger, local, l.config,
		StageRequest{Directory: f.worktree, ConfigDirectory: filepath.Join(l.runDir, "claude"), SkillsDirectory: "/fixture/skills"},
		Options{Terminal: l.terminal, Clock: l.clock}, redactor("PERCH_TEST_API_KEY"))
	return f
}

func (f *stageFixture) hold(context.Context, *localMeasurement) (func(), error) {
	if f.lost != nil {
		return nil, f.lost
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held++
	return func() { f.mu.Lock(); defer f.mu.Unlock(); f.held-- }, nil
}

func (f *stageFixture) holding() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held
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
	reply, stop := f.replies[0], "end_turn"
	f.replies = f.replies[1:]
	if status, err := strconv.Atoi(strings.TrimPrefix(reply, "!")); err == nil {
		http.Error(w, "scripted failure", status)
		return
	}
	if text, ok := strings.CutPrefix(reply, "!cut:"); ok {
		reply, stop = text, "max_tokens"
	}
	if text, ok := strings.CutPrefix(reply, "!slow:"); ok {
		reply = text
		f.clock.advance(2 * time.Minute)
	}
	json.NewEncoder(w).Encode(map[string]any{"type": "message", "role": "assistant",
		"content": []any{map[string]any{"type": "text", "text": reply}}, "stop_reason": stop,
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

func failsWith(message string) func(context.Context, Turn) error {
	return func(context.Context, Turn) error { return errors.New(message) }
}

func TestAnAttemptIsClassifiedInOrder(t *testing.T) {
	broken := errors.New("stream-json ended early")
	for _, tt := range []struct {
		name    string
		answer  answer
		check   func(context.Context, Turn) error
		outcome Outcome
		reason  string
		// checked says the Check ran.
		checked bool
	}{
		{name: "a Done turn that passes its Check", answer: says("Done."), check: func(context.Context, Turn) error { return nil },
			outcome: Done, checked: true},
		{name: "runner error", answer: answer{err: broken}, outcome: Failed, reason: "the Stage runner failed: stream-json ended early"},
		{name: "incomplete turn", answer: answer{text: "Stopped at the turn limit.", incomplete: true}, outcome: Failed, reason: "incomplete turn"},
		{name: "failed Check", answer: says("Done."), check: failsWith("tests failed when Perch ran them"), outcome: Failed,
			reason: "tests failed when Perch ran them", checked: true},
		{name: "Refusal", answer: says("PERCH-REFUSAL: needs a lock-free design"),
			check:   func(context.Context, Turn) error { return refused("needs a lock-free design") },
			outcome: Refused, reason: "Refusal: needs a lock-free design", checked: true},
		{name: "the deadline before the runner error", answer: answer{err: broken, took: time.Hour}, outcome: Failed,
			reason: "deadline of 30m0s exceeded"},
		{name: "the runner error before the Check", answer: answer{err: broken}, check: failsWith("tests failed when Perch ran them"),
			outcome: Failed, reason: "the Stage runner failed: stream-json ended early"},
		{name: "an incomplete turn before the Check", answer: answer{incomplete: true}, check: failsWith("tests failed when Perch ran them"),
			outcome: Failed, reason: "incomplete turn"},
		{name: "a redacted runner error", answer: answer{err: errors.New("auth failed with token=sk-ant-private-value-1234")},
			outcome: Failed, reason: "the Stage runner failed: auth failed with token=[REDACTED]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newStageFixture(t, tierCloudOnly, tt.answer)
			checked := false
			k := Skill{Stage: "implement", Ticket: "01", Checkpoint: f.start}
			if tt.check != nil {
				k.Check = func(ctx context.Context, turn Turn) error { checked = true; return tt.check(ctx, turn) }
			}

			a, err := f.stages.Attempt(context.Background(), cloudAttempt("implement"), k)

			if err != nil {
				t.Fatal(err)
			}
			if a.Outcome != tt.outcome || a.Reason != tt.reason || checked != tt.checked {
				t.Fatalf("want %v %q (checked %v), got %v %q (checked %v)", tt.outcome, tt.reason, tt.checked, a.Outcome, a.Reason, checked)
			}
			if len(f.state.Escalations) != 0 {
				t.Fatalf("an Attempt recorded its own Escalation: %+v", f.state.Escalations)
			}
		})
	}
}

func TestACancelledStageRunStopsTheRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := newStageFixture(t, tierCloudOnly, answer{err: errors.New("killed"), during: func(StageRequest) { cancel() }})

	_, err := f.stages.Run(ctx, Skill{Stage: "plan"})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want the context's error, got %v", err)
	}
}

func TestEachStageWordsAFailedTopRungItsOwnWay(t *testing.T) {
	const reply = "Which tracker should I use?"
	quietly := func(context.Context, Turn) error { return quiet(errors.New("review-standards: limiter.go changed")) }
	for _, tt := range []struct {
		name   string
		stage  string
		answer answer
		check  func(context.Context, Turn) error
		want   string
		// shown says the model's reply is shown, as it may explain the failure.
		shown bool
	}{
		{name: "plan runner error", stage: "plan", answer: answer{text: reply, err: errors.New("throttled")}, want: "plan: throttled"},
		{name: "plan incomplete turn", stage: "plan", answer: answer{text: reply, incomplete: true}, want: "plan: incomplete turn", shown: true},
		{name: "plan check", stage: "plan", answer: says(reply), check: failsWith("plan: to-tickets wrote no Tickets"),
			want: "plan: to-tickets wrote no Tickets", shown: true},
		{name: "review incomplete turn", stage: "review-spec", answer: answer{text: reply, incomplete: true},
			want: "review-spec: incomplete turn", shown: true},
		{name: "review check", stage: "review-spec", answer: says(reply), check: failsWith("review-spec: findings are empty"),
			want: "review-spec: findings are empty", shown: true},
		{name: "review quiet check", stage: "review-standards", answer: says(reply), check: quietly,
			want: "review-standards: limiter.go changed"},
		{name: "grill turn without a session", stage: "grill", answer: answer{text: reply, noSession: true},
			want: "grill: incomplete turn or missing session ID"},
		{name: "spec check", stage: "spec", answer: says(reply), check: failsWith("spec: no Test seams"), want: "spec: no Test seams", shown: true},
		{name: "fix runner error", stage: "fix", answer: answer{text: reply, err: errors.New("throttled")},
			want: "fix: the Stage runner failed: throttled; the Run stopped at the review Checkpoint in "},
		{name: "fix check", stage: "fix", answer: says(reply), check: failsWith("tests failed when Perch ran them"),
			want: "fix: tests failed when Perch ran them; the Run stopped at the review Checkpoint in "},
		{name: "deliver accepts a turn that isn't Done", stage: "deliver", answer: answer{text: reply, incomplete: true}},
		{name: "deliver check", stage: "deliver", answer: says(reply), check: failsWith("deliver: pr.md is empty"),
			want: "deliver: pr.md is empty", shown: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newStageFixture(t, tierCloudOnly, tt.answer)

			_, err := f.stages.Run(context.Background(), Skill{Stage: tt.stage, Check: tt.check})

			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var failure *Failure
			if !errors.As(err, &failure) || failure.Stage != tt.stage || !strings.HasPrefix(err.Error(), tt.want) {
				t.Fatalf("want a %s Failure %q, got %v", tt.stage, tt.want, err)
			}
			if shown := strings.Contains(f.terminal.output.String(), reply); shown != tt.shown {
				t.Fatalf("want the reply shown %v, got output %q", tt.shown, f.terminal.output.String())
			}
			if len(f.state.Escalations) != 0 {
				t.Fatalf("a top-rung failure was recorded as an Escalation: %+v", f.state.Escalations)
			}
		})
	}
}

func TestTheSpendingCapStopsOrRerunsAStageRunWithoutAStrike(t *testing.T) {
	ctx := context.Background()
	backstop := answer{files: map[string]string{"half.go": "half done\n"}, err: fmt.Errorf("claude: %w", ErrBudgetStop)}
	for _, tt := range []struct {
		name      string
		spent     float64
		answer    answer
		developer string
		run       func(*stageFixture) error
		want      string
		calls     int
	}{
		{name: "an Attempt stopped before its call", spent: 1000, developer: "stop", calls: 0, want: "spending cap reached",
			run: func(f *stageFixture) error {
				_, err := f.stages.Attempt(ctx, cloudAttempt("implement"), Skill{Stage: "implement", Ticket: "01", Checkpoint: f.start})
				return err
			}},
		{name: "an Attempt stopped at the backstop resets to its Checkpoint", answer: backstop, developer: "stop", calls: 1,
			want: "spending cap reached",
			run: func(f *stageFixture) error {
				_, err := f.stages.Attempt(ctx, cloudAttempt("implement"), Skill{Stage: "implement", Ticket: "01", Checkpoint: f.start})
				return err
			}},
		{name: "an Attempt reruns after the cap is raised", answer: backstop, developer: "raise 2000", calls: 1,
			run: func(f *stageFixture) error {
				a, err := f.stages.Attempt(ctx, cloudAttempt("implement"), Skill{Stage: "implement", Ticket: "01", Checkpoint: f.start})
				if err == nil && a.Outcome != Retry {
					err = fmt.Errorf("want Retry, got %v", a.Outcome)
				}
				return err
			}},
		{name: "a Skill run stops its Stage", spent: 1000, developer: "stop", calls: 0, want: "plan: spending cap reached",
			run: func(f *stageFixture) error { _, err := f.stages.Run(ctx, Skill{Stage: "plan"}); return err }},
		{name: "a raised cap stops the Stage for perch resume to rerun", answer: backstop, developer: "raise 2000", calls: 1,
			want: "review-spec: spending cap raised after the runner stopped at it: the cap is now $2000.00; perch resume reruns the review-spec Stage",
			run:  func(f *stageFixture) error { _, err := f.stages.Run(ctx, Skill{Stage: "review-spec"}); return err }},
		{name: "a Cloud short call", spent: 1000, developer: "stop", calls: 0, want: "spending cap reached",
			run: func(f *stageFixture) error { _, err := f.stages.Short(ctx, ratingCall()); return err }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newStageFixtureWith(t, tierCloudOnly, []string{tt.developer}, tt.answer)
			f.state.Cost = tt.spent

			err := tt.run(f)

			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.HasPrefix(err.Error(), tt.want)) {
				t.Fatalf("want %q, got %v", tt.want, err)
			}
			if len(f.runner.calls) != tt.calls {
				t.Fatalf("want %d runner calls, got %d", tt.calls, len(f.runner.calls))
			}
			if len(f.state.Escalations) != 0 {
				t.Fatalf("a cap stop was a strike: %+v", f.state.Escalations)
			}
			if tt.want == "spending cap reached" && strings.HasPrefix(tt.name, "an Attempt") {
				if status := gitIn(t, f.worktree, nil, "status", "--porcelain"); status != "" {
					t.Fatalf("the stopped Attempt left work behind:\n%s", status)
				}
			}
		})
	}
}

func TestALocalRunPassesAReachedSpendingCap(t *testing.T) {
	f := newStageFixture(t, tierFull, says("Wrote the Tickets."))
	f.state.Cost = 1000

	if _, err := f.stages.Run(context.Background(), Skill{Stage: "plan"}); err != nil {
		t.Fatal(err)
	}
	if f.runner.slots() != "local" || f.runner.calls[0].request.MaxBudgetUSD != 0 {
		t.Fatalf("want the split on Local with no backstop, got %s with $%.2f", f.runner.slots(), f.runner.calls[0].request.MaxBudgetUSD)
	}
	if strings.Contains(f.terminal.output.String(), "Spending cap") {
		t.Fatalf("a Local run asked about the cap:\n%s", f.terminal.output.String())
	}
}

func TestALostLocalEndpointMovesTheStageRunToTheCloud(t *testing.T) {
	ctx := context.Background()
	lost := "Local endpoint became unavailable (colibri exited); the rest of the Run uses the cloud-only Tier.\n"
	t.Run("a Skill run takes the next rung", func(t *testing.T) {
		f := newStageFixture(t, tierFull, says("Wrote the Tickets."))
		f.lost = errors.New("colibri exited")

		if _, err := f.stages.Run(ctx, Skill{Stage: "plan"}); err != nil {
			t.Fatal(err)
		}
		if got := f.runner.slots(); got != "workhorse" || f.runner.calls[0].request.Local != nil {
			t.Fatalf("want the split on workhorse without a Lease, got %s", got)
		}
		if f.terminal.output.String() != lost || f.state.Local.Unavailable != "colibri exited" || len(f.state.Escalations) != 0 {
			t.Fatalf("losing the endpoint was not routing: %q, %+v", f.terminal.output.String(), f.state.Escalations)
		}
	})
	t.Run("an Attempt runs nothing", func(t *testing.T) {
		f := newStageFixture(t, tierFull)
		f.lost = errors.New("colibri exited")
		r := route(Call{Stage: "implement", Ticket: "01", Difficulty: "easy"}, f.stages.local.routingImplement())

		a, err := f.stages.Attempt(ctx, r, Skill{Stage: "implement", Ticket: "01", Checkpoint: f.start})

		if err != nil || a.Outcome != Unavailable || len(f.runner.calls) != 0 {
			t.Fatalf("want Unavailable with no runner call, got %v %v after %d calls", a.Outcome, err, len(f.runner.calls))
		}
	})
	t.Run("a short call goes to its Cloud slot", func(t *testing.T) {
		f := newStageFixture(t, tierLight, says("easy: small"))
		f.replies = []string{"!503"}

		reply, err := f.stages.Short(ctx, ratingCall())

		if err != nil || reply != "easy: small" || f.runner.slots() != "fast" {
			t.Fatalf("want the rating from fast, got %q, %v on %s", reply, err, f.runner.slots())
		}
		if len(f.state.Escalations) != 0 || f.state.Local.Unavailable == "" {
			t.Fatalf("losing the endpoint was not routing: %+v", f.state.Escalations)
		}
	})
	t.Run("a Local run holds one Lease until the runner returns", func(t *testing.T) {
		var held int
		f := newStageFixture(t, tierFull)
		f.runner.answers = []answer{{text: "Wrote the Tickets.", during: func(StageRequest) { held = f.holding() }}}

		if _, err := f.stages.Run(ctx, Skill{Stage: "plan"}); err != nil {
			t.Fatal(err)
		}
		lease := f.runner.calls[0].request.Local
		if held != 1 || f.holding() != 0 || lease == nil || lease.Model != "qwen3-coder-30b" {
			t.Fatalf("want one Lease held during the run and released after, got %d then %d with %+v", held, f.holding(), lease)
		}
	})
}

// standIn is a review-standards stand-in that writes its reply as the findings.
func standIn(f *stageFixture) func(context.Context) (shortCall, bool, error) {
	return func(context.Context) (shortCall, bool, error) {
		return shortCall{stage: "review-standards", name: "review-standards-local", prompt: "Review the diff.", maxTokens: 128,
			check: func(reply string) bool { return strings.HasPrefix(reply, "## Standards") },
			write: func(reply string) error { writeIn(f.t, f.worktree, "findings.md", reply); return nil }}, true, nil
	}
}

func TestAFailedLocalRunEscalatesOnceAndIsRecorded(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name    string
		tier    string
		answers []answer
		replies []string
		run     func(*stageFixture) error
		record  failedAttempt
		// slots and transcripts are the runs taken, in order.
		slots       string
		transcripts []string
	}{
		{name: "a Skill run that fails its Check", tier: tierFull,
			answers: []answer{says("Asked a question instead."), says("Wrote the Tickets.")},
			run: func(f *stageFixture) error {
				first := true
				_, err := f.stages.Run(ctx, Skill{Stage: "plan", Check: func(context.Context, Turn) error {
					if first {
						first = false
						return errors.New("plan: to-tickets wrote no Tickets")
					}
					return nil
				}})
				return err
			},
			record: failedAttempt{Stage: "plan", Slot: "local", Attempt: 1, Reason: "plan: to-tickets wrote no Tickets", Next: "workhorse"},
			slots:  "local,workhorse", transcripts: []string{"plan-local", "plan-001"}},
		{name: "a Skill run's incomplete turn", tier: tierFull,
			answers: []answer{{text: "Stopped.", incomplete: true}, says("Reviewed.")},
			run:     func(f *stageFixture) error { _, err := f.stages.Run(ctx, Skill{Stage: "review-standards"}); return err },
			record:  failedAttempt{Stage: "review-standards", Slot: "local", Attempt: 1, Reason: "review-standards: incomplete turn", Next: "fast"},
			slots:   "local,fast", transcripts: []string{"review-standards-local", "review-standards-001"}},
		{name: "a short call that fails its check", tier: tierLight, answers: []answer{says("easy: small")},
			replies: []string{"It depends on how you look at it.\nMore."},
			run:     func(f *stageFixture) error { _, err := f.stages.Short(ctx, ratingCall()); return err },
			record:  failedAttempt{Stage: "rate", Ticket: "01", Slot: "local", Attempt: 1, Reason: "failed check: It depends on how you look at it.", Next: "fast"},
			slots:   "fast", transcripts: []string{"rate-01", "rate-01-fast"}},
		{name: "a short call cut off at its reply bound", tier: tierLight, answers: []answer{says("easy: small")},
			replies: []string{"!cut:easy: one module"},
			run:     func(f *stageFixture) error { _, err := f.stages.Short(ctx, ratingCall()); return err },
			record:  failedAttempt{Stage: "rate", Ticket: "01", Slot: "local", Attempt: 1, Reason: "reply cut off at the 128-token limit", Next: "fast"},
			slots:   "fast", transcripts: []string{"rate-01", "rate-01-fast"}},
		// A one-minute budget plus 128 tokens at 50 tok/s.
		{name: "a short call past its deadline", tier: tierLight, answers: []answer{says("easy: small")},
			replies: []string{"!slow:easy: one module"},
			run:     func(f *stageFixture) error { _, err := f.stages.Short(ctx, ratingCall()); return err },
			record:  failedAttempt{Stage: "rate", Ticket: "01", Slot: "local", Attempt: 1, Reason: "deadline of 1m3s exceeded", Next: "fast"},
			slots:   "fast", transcripts: []string{"rate-01", "rate-01-fast"}},
		{name: "a short call the endpoint rejects", tier: tierLight, answers: []answer{says("easy: small")},
			replies: []string{"!400"},
			run:     func(f *stageFixture) error { _, err := f.stages.Short(ctx, ratingCall()); return err },
			record:  failedAttempt{Stage: "rate", Ticket: "01", Slot: "local", Attempt: 1, Reason: "/v1/messages answered 400 Bad Request", Next: "fast"},
			slots:   "fast", transcripts: []string{"rate-01", "rate-01-fast"}},
		{name: "a stand-in that fails its check", tier: tierLight, answers: []answer{says("Reviewed.")},
			replies: []string{"I need the Spec first."},
			run: func(f *stageFixture) error {
				_, err := f.stages.Run(ctx, Skill{Stage: "review-standards", StandIn: standIn(f)})
				return err
			},
			record: failedAttempt{Stage: "review-standards", Slot: "local", Attempt: 1, Reason: "failed check: I need the Spec first.", Next: "fast"},
			slots:  "fast", transcripts: []string{"review-standards-local", "review-standards-001"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newStageFixture(t, tt.tier, tt.answers...)
			f.replies = tt.replies

			if err := tt.run(f); err != nil {
				t.Fatal(err)
			}
			if got := f.runner.slots(); got != tt.slots {
				t.Fatalf("want runs on %s, got %s", tt.slots, got)
			}
			if saved, _ := savedState(t, filepath.Join(f.runDir, "state.json")); len(saved.Escalations) != 1 || saved.Escalations[0] != tt.record {
				t.Fatalf("want %+v saved, got %+v", tt.record, saved.Escalations)
			}
			for _, name := range tt.transcripts {
				if _, err := os.Stat(filepath.Join(f.runDir, name+".jsonl")); err != nil {
					t.Fatalf("missing transcript %s: %v", name, err)
				}
			}
		})
	}
}

func TestAStandInThatPassesItsCheckReplacesTheSkill(t *testing.T) {
	f := newStageFixture(t, tierLight)
	f.replies = []string{"## Standards\n\nNo findings."}

	if _, err := f.stages.Run(context.Background(), Skill{Stage: "review-standards", StandIn: standIn(f)}); err != nil {
		t.Fatal(err)
	}
	if len(f.runner.calls) != 0 || len(f.state.Escalations) != 0 {
		t.Fatalf("the Skill ran after a passing stand-in: %d calls, %+v", len(f.runner.calls), f.state.Escalations)
	}
	if got, err := os.ReadFile(filepath.Join(f.worktree, "findings.md")); err != nil || string(got) != "## Standards\n\nNo findings." {
		t.Fatalf("the stand-in's reply was not written: %q, %v", got, err)
	}
}

func TestTheLedgerRecordsARunBeforeItIsClassified(t *testing.T) {
	f := newStageFixture(t, tierCloudOnly, says("Done."))
	var recorded error

	_, err := f.stages.Run(context.Background(), Skill{Stage: "deliver", Check: func(context.Context, Turn) error {
		_, recorded = os.Stat(filepath.Join(f.runDir, "deliver-001.jsonl"))
		return nil
	}})

	if err != nil || recorded != nil || f.state.Calls != 1 {
		t.Fatalf("want the transcript and call recorded before the Check, got %v, %v, %d calls", err, recorded, f.state.Calls)
	}
}

func TestAStageRunResetsOnlyBeforeARerun(t *testing.T) {
	ctx := context.Background()
	ignored := filepath.Join(".scratch", "add-a-feature", "issues", "notes.md")
	debris := map[string]string{"debris.txt": "from a failed run\n", ignored: "ignored debris\n"}
	exists := func(f *stageFixture, name string) bool {
		_, err := os.Stat(filepath.Join(f.worktree, name))
		return err == nil
	}
	for _, tt := range []struct {
		name string
		tier string
		// kept is uncommitted developer work in the worktree before the run.
		kept    bool
		answers func(f *stageFixture) []answer
		run     func(*stageFixture) error
		after   func(t *testing.T, f *stageFixture)
	}{
		{name: "the first run keeps the developer's work", tier: tierCloudOnly, kept: true,
			answers: func(*stageFixture) []answer { return []answer{says("Wrote the Tickets.")} },
			run:     func(f *stageFixture) error { _, err := f.stages.Run(ctx, Skill{Stage: "plan"}); return err },
			after: func(t *testing.T, f *stageFixture) {
				if !exists(f, "kept.go") {
					t.Fatal("the first run reset the developer's work away")
				}
			}},
		{name: "a rerun follows the Escalation, a clean and a reset", tier: tierFull,
			answers: func(f *stageFixture) []answer {
				return []answer{{files: debris, text: "Asked a question.", incomplete: true},
					{text: "Wrote the Tickets.", during: func(StageRequest) {
						if exists(f, "debris.txt") || exists(f, ignored) {
							f.t.Error("the rerun started on the failed run's debris")
						}
						if saved, _ := savedState(f.t, filepath.Join(f.runDir, "state.json")); len(saved.Escalations) != 1 {
							f.t.Error("the rerun started before the Escalation was saved")
						}
					}}}
			},
			run: func(f *stageFixture) error {
				_, err := f.stages.Run(ctx, Skill{Stage: "plan", Clean: []string{filepath.Dir(ignored)}})
				return err
			}},
		{name: "a failed top rung leaves its work", tier: tierCloudOnly,
			answers: func(*stageFixture) []answer { return []answer{{files: debris, incomplete: true}} },
			run:     func(f *stageFixture) error { _, err := f.stages.Run(ctx, Skill{Stage: "plan"}); return err },
			after: func(t *testing.T, f *stageFixture) {
				if !exists(f, "debris.txt") {
					t.Fatal("plan reset after its top rung failed")
				}
			}},
		{name: "fix resets to the commit it started from when it fails", tier: tierCloudOnly,
			answers: func(f *stageFixture) []answer {
				return []answer{{files: debris, err: errors.New("throttled"), during: func(StageRequest) {
					gitIn(f.t, f.worktree, nil, "add", "debris.txt")
					gitIn(f.t, f.worktree, nil, "commit", "-qm", "Half a fix")
				}}}
			},
			run: func(f *stageFixture) error { _, err := f.stages.Run(ctx, Skill{Stage: "fix"}); return err },
			after: func(t *testing.T, f *stageFixture) {
				if head(t, f.worktree) != f.start || exists(f, "debris.txt") {
					t.Fatal("the failed fix was not reset to the commit it started from")
				}
			}},
		{name: "an Attempt starts from its Checkpoint", tier: tierCloudOnly, kept: true,
			answers: func(f *stageFixture) []answer {
				return []answer{{text: "Done.", during: func(StageRequest) {
					if exists(f, "kept.go") {
						f.t.Error("the Attempt started without resetting to its Checkpoint")
					}
				}}}
			},
			run: func(f *stageFixture) error {
				_, err := f.stages.Attempt(ctx, cloudAttempt("implement"), Skill{Stage: "implement", Ticket: "01", Checkpoint: f.start})
				return err
			}},
		{name: "the diff file exists only while the run does", tier: tierCloudOnly,
			answers: func(f *stageFixture) []answer {
				return []answer{{text: "Reviewed.", during: func(StageRequest) {
					if got, err := os.ReadFile(filepath.Join(f.worktree, ".perch", "review.diff")); err != nil || string(got) != "+a line\n" {
						f.t.Errorf("the run can't read its diff file: %q, %v", got, err)
					}
				}}}
			},
			run: func(f *stageFixture) error {
				_, err := f.stages.Run(ctx, Skill{Stage: "review-spec", Diff: stageDiff{file: filepath.Join(".perch", "review.diff"), diff: "+a line"}})
				return err
			},
			after: func(t *testing.T, f *stageFixture) {
				if exists(f, filepath.Join(".perch", "review.diff")) {
					t.Fatal("the diff file outlived the run")
				}
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newStageFixture(t, tt.tier)
			f.runner.answers = tt.answers(f)
			if tt.kept {
				writeIn(t, f.worktree, "kept.go", "package kept\n")
			}

			err := tt.run(f)

			var failure *Failure
			if err != nil && !errors.As(err, &failure) {
				t.Fatal(err)
			}
			if tt.after != nil {
				tt.after(t, f)
			}
		})
	}
}
