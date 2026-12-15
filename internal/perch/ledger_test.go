package perch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const ledgerKey = "sk-ant-ledger-private-value"

const ledgerPrices = "input_price = 1000.0\noutput_price = 1000.0\n"

// pricedConfig prices every slot at $1000 per million tokens, so a token
// costs $0.001.
const pricedConfig = "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_TEST_API_KEY\"\n" +
	"[slots.frontier]\nmodel = \"claude-opus-5-5\"\n" + ledgerPrices +
	"[slots.workhorse]\nmodel = \"claude-sonnet-5-5\"\n" + ledgerPrices +
	"[slots.fast]\nmodel = \"claude-haiku-5-5\"\n" + ledgerPrices

// listPricedConfig leaves the default models at Anthropic's list prices.
const listPricedConfig = "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_TEST_API_KEY\"\n" +
	"[slots.frontier]\nmodel = \"claude-opus-5-5\"\n[slots.workhorse]\nmodel = \"claude-sonnet-5-5\"\n[slots.fast]\nmodel = \"claude-haiku-5-5\"\n"

// ledgerClock is a Clock the tests advance, from any goroutine.
type ledgerClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *ledgerClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *ledgerClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type ledgerFixture struct {
	t        *testing.T
	runDir   string
	config   machineConfig
	cap      float64
	clock    *ledgerClock
	terminal *scriptedTerminal
	state    *runState
	ledger   *Ledger
	// budgets are the backstops the calls were given.
	budgets []float64
}

func newLedgerFixture(t *testing.T, config string, cap float64, answers ...string) *ledgerFixture {
	t.Helper()
	t.Setenv("PERCH_TEST_API_KEY", ledgerKey)
	dir := t.TempDir()
	file := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	machine, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	f := &ledgerFixture{t: t, runDir: filepath.Join(dir, "run"), config: machine, cap: cap,
		clock: &ledgerClock{now: time.Unix(100, 0)}, terminal: &scriptedTerminal{answers: answers}}
	if err := os.Mkdir(f.runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.open(&runState{})
	return f
}

// open opens the Ledger on state, as a new perch process does.
func (f *ledgerFixture) open(state *runState) {
	f.state = state
	file := filepath.Join(f.runDir, "state.json")
	redact := redactor("PERCH_TEST_API_KEY")
	f.ledger = newLedger(state, f.runDir, redact, f.config, f.cap, f.clock, newQuestionLog(f.terminal, state, file, redact))
}

// resume opens the Ledger on the saved state.json with the developer's answers.
func (f *ledgerFixture) resume(answers ...string) {
	f.t.Helper()
	state, _ := savedState(f.t, filepath.Join(f.runDir, "state.json"))
	f.terminal = &scriptedTerminal{answers: answers}
	f.open(&state)
}

// call is one scripted model call: its route, usage, duration and error.
type call struct {
	stage, slot string
	short       bool
	usage       Usage
	took        time.Duration
	err         error
	transcript  string
}

func cloud(stage, slot string, usage Usage, took time.Duration) call {
	return call{stage: stage, slot: slot, usage: usage, took: took}
}

func onLocal(stage string, usage Usage, took time.Duration) call {
	return call{stage: stage, slot: routeLocal, usage: usage, took: took}
}

func (c call) asShort() call { c.short = true; return c }

func (f *ledgerFixture) charge(c call) (Turn, error) {
	f.t.Helper()
	label := c.slot
	if c.slot == routeLocal {
		label = "local qwen36-35b"
	}
	name := c.transcript
	if name == "" {
		name = fmt.Sprintf("%s-%d", c.stage, f.state.Calls+1)
	}
	return f.ledger.Charge(context.Background(), Charge{Stage: c.stage, Route: Route{Slot: c.slot, Label: label}, Short: c.short, Transcript: name},
		func(budget float64) (Turn, error) {
			f.budgets = append(f.budgets, budget)
			f.clock.advance(c.took)
			return Turn{Text: "reply", Usage: c.usage, Transcript: []byte(`{"type":"result"}`)}, c.err
		})
}

// step is a Charge, an Escalation, or time passing between calls.
type step struct {
	call     *call
	escalate *failedAttempt
	wait     time.Duration
}

func charged(c call) step              { return step{call: &c} }
func escalated(f failedAttempt) step   { return step{escalate: &f} }
func waited(d time.Duration) step      { return step{wait: d} }
func tokens(input, output int64) Usage { return Usage{Input: input, Output: output} }

func TestLedgerReports(t *testing.T) {
	for _, tt := range []struct {
		name   string
		config string
		steps  []step
		scope  Scope
		want   Report
	}{
		{
			name: "cache writes at 1.25× and reads at 0.1× the input price", config: pricedConfig,
			steps: []step{charged(cloud("implement", "workhorse", Usage{Input: 100, CacheCreation: 200, CacheRead: 300, Output: 50}, 3*time.Second))},
			want: Report{Lines: "Run report:\n" +
				"implement  workhorse  1 call  600 in  50 out  cache 50%  0 Escalations  $0.43  3s\n" +
				"Cloud cost: $0.43\n" +
				"Avoided spend: $0.0000 (Local tokens at workhorse rates)\n"},
		},
		{
			name: "the default models at Anthropic's list prices", config: listPricedConfig,
			steps: []step{
				charged(cloud("rate", "fast", tokens(1_000_000, 200_000), time.Second).asShort()),
				charged(cloud("implement", "workhorse", tokens(1_000_000, 100_000), time.Second)),
				charged(cloud("implement", "frontier", tokens(1_000_000, 100_000), time.Second)),
			},
			want: Report{Lines: "Run report:\n" +
				"rate  fast  1 call  1000000 in  200000 out  cache 0%  0 Escalations  $0.20  1s\n" +
				"implement  workhorse  1 call  1000000 in  100000 out  cache 0%  0 Escalations  $3.00  1s\n" +
				"implement  frontier  1 call  1000000 in  100000 out  cache 0%  0 Escalations  $6.00  1s\n" +
				"Cloud cost: $9.20\n" +
				"Avoided spend: $0.0000 (Local tokens at workhorse rates)\n"},
		},
		{
			name: "each Escalation once, on the row of the slot it left", config: pricedConfig,
			steps: []step{
				charged(onLocal("rate", tokens(1000, 10), time.Second).asShort()),
				escalated(failedAttempt{Stage: "rate", Ticket: "01", Slot: routeLocal, Attempt: 1, Reason: "failed check: maybe", Next: "fast"}),
				charged(cloud("rate", "fast", tokens(8, 4), time.Second).asShort()),
				charged(cloud("implement", "workhorse", tokens(100, 50), time.Second)),
				escalated(failedAttempt{Ticket: "01", Slot: "workhorse", Attempt: 1, Reason: "tests failed"}),
				charged(cloud("implement", "workhorse", tokens(100, 50), time.Second)),
				escalated(failedAttempt{Ticket: "01", Slot: "workhorse", Attempt: 2, Reason: "tests failed", Next: "frontier"}),
				charged(cloud("implement", "frontier", tokens(100, 50), time.Second)),
			},
			want: Report{Lines: "Run report:\n" +
				"rate  fast  1 call  8 in  4 out  cache 0%  1 Escalation  $0.01  1s\n" +
				"implement  workhorse  2 calls  200 in  100 out  cache 0%  1 Escalation  $0.30  2s\n" +
				"implement  frontier  1 call  100 in  50 out  cache 0%  0 Escalations  $0.15  1s\n" +
				"Cloud cost: $0.46\n" +
				"Avoided spend: $1.0100 (Local tokens at workhorse rates)\n",
				History: "Escalation history:\n" +
					"  Ticket 01, workhorse Attempt 1: tests failed\n" +
					"  Ticket 01, workhorse Attempt 2: tests failed; escalated to frontier\n"},
		},
		{
			name: "the Local share before the run report", config: listPricedConfig + "[local]\nmode = \"external\"\nurl = \"http://gpu-box:8000\"\nallow_plain_http = true\n",
			steps: []step{
				charged(onLocal("rate", tokens(1000, 100), time.Second).asShort()),
				charged(onLocal("deliver", tokens(3000, 200), time.Second).asShort()),
			},
			want: Report{Lines: "Local endpoint: 2 calls, 4000 input tokens, 300 output tokens.\n" +
				"Run report:\n" +
				"Cloud cost: $0.00\n" +
				"Avoided spend: $0.0110 (Local tokens at workhorse rates)\n"},
		},
		{
			name: "a Stage's short calls by route, Local first, then their Escalations", config: pricedConfig,
			steps: []step{
				charged(onLocal("rate", tokens(400, 6), 2*time.Second).asShort()),
				escalated(failedAttempt{Stage: "rate", Ticket: "01", Slot: routeLocal, Attempt: 1, Reason: "failed check: maybe", Next: "fast"}),
				charged(cloud("rate", "fast", tokens(8, 4), 3*time.Second).asShort()),
				charged(onLocal("rate", tokens(420, 8), time.Second).asShort()),
				charged(cloud("plan", "workhorse", tokens(40, 20), time.Second)),
			},
			scope: Scope{Stage: "rate"},
			want: Report{Lines: "rate: local qwen36-35b, 2 calls, 820 input tokens, 14 output tokens, 0 cache creation tokens, 0 cache read tokens, 3s\n" +
				"rate: fast, 1 call, 8 input tokens, 4 output tokens, 0 cache creation tokens, 0 cache read tokens, 3s\n" +
				"Escalation: rate Ticket 01 on the Local model: failed check: maybe; escalated to fast\n"},
		},
		{
			name: "each Skill run followed by the Escalation that left it", config: pricedConfig,
			steps: []step{
				charged(onLocal("plan", tokens(40, 20), 3*time.Second)),
				escalated(failedAttempt{Stage: "plan", Slot: routeLocal, Attempt: 1, Reason: "plan: no Tickets", Next: "workhorse"}),
				charged(cloud("plan", "workhorse", tokens(40, 20), 3*time.Second)),
			},
			scope: Scope{Stage: "plan"},
			want: Report{Lines: "plan: local qwen36-35b, 1 call, 40 input tokens, 20 output tokens, 0 cache creation tokens, 0 cache read tokens, 3s\n" +
				"Escalation: plan on the Local model: plan: no Tickets; escalated to workhorse\n" +
				"plan: workhorse, 1 call, 40 input tokens, 20 output tokens, 0 cache creation tokens, 0 cache read tokens, 3s\n"},
		},
		{
			name: "a short call's Escalation before the Skill run it moved to", config: pricedConfig,
			steps: []step{
				charged(onLocal("deliver", tokens(420, 57), 9*time.Second).asShort()),
				escalated(failedAttempt{Stage: "deliver", Slot: routeLocal, Attempt: 1, Reason: "failed check: # Limit Visits", Next: "fast"}),
				charged(cloud("deliver", "fast", Usage{Input: 10, Output: 3894, CacheRead: 100}, 3*time.Second)),
			},
			scope: Scope{Stage: "deliver"},
			want: Report{Lines: "deliver: local qwen36-35b, 1 call, 420 input tokens, 57 output tokens, 0 cache creation tokens, 0 cache read tokens, 9s\n" +
				"Escalation: deliver on the Local model: failed check: # Limit Visits; escalated to fast\n" +
				"deliver: fast, 1 call, 10 input tokens, 3894 output tokens, 0 cache creation tokens, 100 cache read tokens, 3s\n"},
		},
		{
			name: "implement's routes sorted, each with the Stage's span, and its history", config: pricedConfig,
			steps: []step{
				charged(onLocal("implement", tokens(100, 50), 2*time.Second)),
				escalated(failedAttempt{Ticket: "01", Slot: routeLocal, Attempt: 1, Reason: "tests failed"}),
				waited(time.Second),
				charged(onLocal("implement", tokens(100, 50), 2*time.Second)),
				escalated(failedAttempt{Ticket: "01", Slot: routeLocal, Attempt: 2, Reason: "Refusal: too hard", Next: "workhorse"}),
				waited(time.Second),
				charged(cloud("implement", "workhorse", tokens(100, 50), 3*time.Second)),
				charged(cloud("implement", "frontier", tokens(100, 50), 3*time.Second)),
				charged(cloud("review-spec", "frontier", tokens(10, 10), 3*time.Second)),
			},
			scope: Scope{Stage: "implement"},
			want: Report{Lines: "implement: frontier, 1 call, 100 input tokens, 50 output tokens, 0 cache creation tokens, 0 cache read tokens, 12s\n" +
				"implement: local qwen36-35b, 2 calls, 200 input tokens, 100 output tokens, 0 cache creation tokens, 0 cache read tokens, 12s\n" +
				"implement: workhorse, 1 call, 100 input tokens, 50 output tokens, 0 cache creation tokens, 0 cache read tokens, 12s\n",
				History: "Escalation history:\n" +
					"  Ticket 01, local Attempt 1: tests failed\n" +
					"  Ticket 01, local Attempt 2: Refusal: too hard; escalated to workhorse\n"},
		},
		{
			name: "a Ticket's records in every Stage, and its last reason", config: pricedConfig,
			steps: []step{
				escalated(failedAttempt{Stage: "rate", Ticket: "01", Slot: routeLocal, Attempt: 1, Reason: "failed check: maybe", Next: "fast"}),
				escalated(failedAttempt{Ticket: "01", Slot: "workhorse", Attempt: 1, Reason: "tests failed"}),
				escalated(failedAttempt{Ticket: "02", Slot: "workhorse", Attempt: 1, Reason: "incomplete turn"}),
				escalated(failedAttempt{Ticket: "01", Slot: "workhorse", Attempt: 2, Reason: "deadline exceeded", Next: "frontier"}),
			},
			scope: Scope{Ticket: "01"},
			want: Report{Records: 3, Reason: "deadline exceeded", History: "Escalation history:\n" +
				"  Ticket 01, workhorse Attempt 1: tests failed\n" +
				"  Ticket 02, workhorse Attempt 1: incomplete turn\n" +
				"  Ticket 01, workhorse Attempt 2: deadline exceeded; escalated to frontier\n"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newLedgerFixture(t, tt.config, 1000)
			for _, s := range tt.steps {
				switch {
				case s.call != nil:
					if _, err := f.charge(*s.call); err != nil {
						t.Fatal(err)
					}
				case s.escalate != nil:
					if err := f.ledger.Escalate(s.escalate); err != nil {
						t.Fatal(err)
					}
				default:
					f.clock.advance(s.wait)
				}
			}

			if got := f.ledger.Report(tt.scope); got != tt.want {
				t.Errorf("got\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
}

func TestLedgerKeepsEachCallsTranscriptAndCountsInState(t *testing.T) {
	f := newLedgerFixture(t, pricedConfig, 1000)
	secret := ledgerKey
	if _, err := f.ledger.Charge(context.Background(), Charge{Stage: "plan", Route: Route{Slot: "workhorse", Label: "workhorse"}, Transcript: "plan-001"},
		func(float64) (Turn, error) {
			return Turn{Usage: tokens(40, 20), Transcript: []byte(`{"key":"` + secret + `"}`)}, nil
		}); err != nil {
		t.Fatal(err)
	}
	lost := onLocal("rate", Usage{}, time.Second)
	lost.err, lost.transcript = fmt.Errorf("%w: connection refused", errLocalUnavailable), "rate-01"
	if _, err := f.charge(lost); !errors.Is(err, errLocalUnavailable) {
		t.Fatalf("want the lost call's error back, got %v", err)
	}
	unsent := onLocal("rate", Usage{}, 0)
	unsent.err, unsent.transcript = errUncharged, "rate-02"
	if _, err := f.charge(unsent); !errors.Is(err, errUncharged) {
		t.Fatalf("want errUncharged back, got %v", err)
	}
	answered := onLocal("rate", tokens(400, 6), time.Second).asShort()
	answered.transcript = "rate-03"
	if _, err := f.charge(answered); err != nil {
		t.Fatal(err)
	}

	saved, raw := savedState(t, filepath.Join(f.runDir, "state.json"))
	if saved.Calls != 3 || saved.Usage != tokens(440, 26) || saved.LocalCalls != 1 || saved.LocalUsage != tokens(400, 6) {
		t.Fatalf("want 3 Run calls, the lost one not Local and the unsent one not at all; got %+v", saved)
	}
	for _, name := range []string{"plan-001", "rate-01", "rate-03"} {
		transcript, err := os.ReadFile(filepath.Join(f.runDir, name+".jsonl"))
		if err != nil {
			t.Fatalf("missing transcript %s: %v", name, err)
		}
		if strings.Contains(string(transcript), secret) {
			t.Fatalf("transcript %s kept the secret", name)
		}
	}
	if _, err := os.Stat(filepath.Join(f.runDir, "rate-02.jsonl")); !os.IsNotExist(err) {
		t.Fatal("a call that reached no model has a transcript")
	}
	if strings.Contains(raw, secret) {
		t.Fatal("state.json kept the secret")
	}
	if got := f.ledger.Report(Scope{Stage: "rate"}).Lines; !strings.HasPrefix(got, "rate: local qwen36-35b, 1 call,") {
		t.Fatalf("want only the answered Local call in the Stage lines, got:\n%s", got)
	}
}

func TestLedgerRecordsNothingForANilEscalation(t *testing.T) {
	f := newLedgerFixture(t, pricedConfig, 1000)

	if err := f.ledger.Escalate(nil); err != nil {
		t.Fatal(err)
	}
	if len(f.state.Escalations) != 0 {
		t.Fatalf("recorded %+v", f.state.Escalations)
	}
	if _, err := os.Stat(filepath.Join(f.runDir, "state.json")); !os.IsNotExist(err) {
		t.Fatal("a nil Escalation saved state.json")
	}
}

func TestLedgerPausesAtTheCapBeforeACloudCallAndAsksAgainOnResume(t *testing.T) {
	f := newLedgerFixture(t, pricedConfig, 0.2, "stop")
	if _, err := f.charge(cloud("implement", "workhorse", tokens(200, 100), time.Second)); err != nil {
		t.Fatal(err)
	}

	_, err := f.charge(cloud("implement", "workhorse", tokens(200, 100), time.Second))

	if !errors.Is(err, errSpendingCap) {
		t.Fatalf("want errSpendingCap, got %v", err)
	}
	if len(f.budgets) != 1 || f.budgets[0] != 0.2 {
		t.Fatalf("want one call, given the whole $0.20 cap as its backstop; got %v", f.budgets)
	}
	if !strings.Contains(f.terminal.output.String(), "Spending cap of $0.20 reached: $0.30 spent.\nAnswer raise <USD>") {
		t.Fatalf("the developer was not asked at the cap:\n%s", f.terminal.output.String())
	}
	// A refused call still counts in Calls (#82).
	if f.state.Calls != 2 || f.state.BudgetPause == nil || len(f.state.Dialogue) != 1 || !f.state.Dialogue[0].Pause ||
		f.state.Dialogue[0].Stage != "implement" || f.state.Dialogue[0].Answer != "stop" {
		t.Fatalf("want the refusal counted and the pause recorded as an implement Pause, got %+v", *f.state)
	}
	if _, err := f.charge(onLocal("implement", tokens(100, 50), time.Second)); err != nil || f.budgets[1] != 0 {
		t.Fatalf("a Local call stopped at the cap or was given a backstop: %v, %v", err, f.budgets)
	}

	f.resume("raise 0.1", "raise 1")
	_, err = f.charge(cloud("implement", "workhorse", tokens(200, 100), time.Second))

	if err != nil {
		t.Fatal(err)
	}
	output := f.terminal.output.String()
	if !strings.Contains(output, "Spending cap of $0.20 reached: $0.30 spent.") || !strings.Contains(output, `Not understood: "raise 0.1". A raised cap must exceed $0.30.`) {
		t.Fatalf("resume did not ask again with the floor at the spend:\n%s", output)
	}
	if got := f.budgets[2]; got < 0.6999 || got > 0.7001 {
		t.Fatalf("want the rest of the raised cap, $0.70, as the backstop; got %v", got)
	}
	if f.state.Cap != 1 || f.state.BudgetPause != nil {
		t.Fatalf("want the raised cap saved and the pause cleared, got %+v", *f.state)
	}
}

func TestLedgerAsksWhenClaudeCodeStopsAtTheBackstop(t *testing.T) {
	stopped := cloud("implement", "workhorse", tokens(200, 100), time.Second)
	stopped.err = fmt.Errorf("Claude stopped at --max-budget-usd: %w", ErrBudgetStop)
	asked := "The runner stopped at the $5.00 spending cap; Perch counts $0.30 spent.\nAnswer raise <USD>"
	t.Run("raise reruns the call", func(t *testing.T) {
		f := newLedgerFixture(t, pricedConfig, 5, "raise 4", "raise 6")

		_, err := f.charge(stopped)

		if !errors.Is(err, errBudgetRaised) || !strings.Contains(err.Error(), "the cap is now $6.00; perch resume reruns the implement Stage") {
			t.Fatalf("want errBudgetRaised at $6.00, got %v", err)
		}
		output := f.terminal.output.String()
		if !strings.Contains(output, asked) || !strings.Contains(output, `Not understood: "raise 4". A raised cap must exceed $5.00.`) {
			t.Fatalf("the developer was not asked at the backstop:\n%s", output)
		}
		if f.state.Cost != 0.3 || f.state.Cap != 6 || f.state.BudgetPause != nil {
			t.Fatalf("want the stopped call charged and the raise saved, got %+v", *f.state)
		}
	})
	t.Run("stop pauses until resume asks again", func(t *testing.T) {
		f := newLedgerFixture(t, pricedConfig, 5, "stop")

		_, err := f.charge(stopped)

		if !errors.Is(err, errSpendingCap) || f.state.BudgetPause == nil || !f.state.BudgetPause.Backstop {
			t.Fatalf("want the Run paused at the backstop, got %v and %+v", err, f.state.BudgetPause)
		}
		f.resume("raise 1000")
		if _, err := f.charge(cloud("implement", "workhorse", tokens(200, 100), time.Second)); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(f.terminal.output.String(), asked) {
			t.Fatalf("resume ran the call without asking:\n%s", f.terminal.output.String())
		}
	})
}

func TestLedgerFailsFatallyWhenItCannotWrite(t *testing.T) {
	f := newLedgerFixture(t, pricedConfig, 1000)
	if err := os.RemoveAll(f.runDir); err != nil {
		t.Fatal(err)
	}

	_, err := f.charge(cloud("fix", "workhorse", tokens(10, 10), time.Second))

	if !ledgerFailed(err) {
		t.Fatalf("want a ledgerError, got %v", err)
	}
}

func TestLedgerRefusesAChargeWithoutATranscriptName(t *testing.T) {
	f := newLedgerFixture(t, pricedConfig, 1000)
	if _, err := f.charge(call{stage: "fix", slot: "workhorse", usage: tokens(10, 10), transcript: "fix-001"}); err != nil {
		t.Fatal(err)
	}
	called := false

	_, err := f.ledger.Charge(context.Background(), Charge{Stage: "fix", Route: Route{Slot: "workhorse", Label: "workhorse"}},
		func(float64) (Turn, error) { called = true; return Turn{Transcript: []byte("unnamed")}, nil })

	if !ledgerFailed(err) || called {
		t.Fatalf("want a ledgerError before the call, got %v (called: %v)", err, called)
	}
	if _, err := os.Stat(filepath.Join(f.runDir, ".jsonl")); !os.IsNotExist(err) {
		t.Fatalf("an unnamed transcript was written: %v", err)
	}
	if f.state.Calls != 1 {
		t.Fatalf("the refused call was counted: %d calls", f.state.Calls)
	}
}
