package perch

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var (
	cloudOnlyEndpoint = localRouting{Tier: tierCloudOnly}
	lightEndpoint     = localRouting{Tier: tierLight, Available: true, Model: "qwen36-35b",
		Prefill: 160, Decode: 8, Context: 65536, TimeBudget: time.Minute}
	fullEndpoint = localRouting{Tier: tierFull, Available: true, Model: "qwen3-coder-30b",
		Prefill: 2000, Decode: 50, Context: 131072, TimeBudget: time.Minute}
	// lostEndpoint keeps its measured full Tier after the endpoint was lost.
	lostEndpoint = func() localRouting { e := fullEndpoint; e.Available = false; return e }()
)

func with(e localRouting, change func(*localRouting)) localRouting {
	change(&e)
	return e
}

// small fits every Tier's time budget.
var small = &Prompt{Chars: 3000, MaxTokens: 128}

const coderNote = "The Local endpoint serves Qwen3.6-35B-A3B, not Qwen3-Coder-30B-A3B or Qwen4-35B-A3B; easy Tickets start on workhorse, which is routing, not Escalation."

func TestTheRouterRoutesEachCallUpItsEscalationLadder(t *testing.T) {
	rows := []struct {
		name     string
		call     Call
		endpoint localRouting
		outcomes []Outcome
		// want is the route before and after each outcome, as slot:attempt;
		// "-" is the exhausted ladder.
		want string
		// records are the Escalation records, as slot:attempt>next.
		records           []string
		short, offer, top bool
		label, note       string
	}{
		// Spec #8's routing table, one row per cell.
		{name: "grill/cloud-only", call: Call{Stage: "grill"}, endpoint: cloudOnlyEndpoint, want: "frontier:1", top: true, label: "frontier"},
		{name: "grill/light", call: Call{Stage: "grill"}, endpoint: lightEndpoint, want: "frontier:1", top: true, label: "frontier"},
		{name: "grill/full", call: Call{Stage: "grill"}, endpoint: fullEndpoint, want: "frontier:1", top: true, label: "frontier"},
		{name: "spec/cloud-only", call: Call{Stage: "spec"}, endpoint: cloudOnlyEndpoint, want: "frontier:1", top: true, label: "frontier"},
		{name: "spec/light", call: Call{Stage: "spec"}, endpoint: lightEndpoint, want: "frontier:1", top: true, label: "frontier"},
		{name: "spec/full", call: Call{Stage: "spec"}, endpoint: fullEndpoint, want: "frontier:1", top: true, label: "frontier"},
		{name: "plan split/cloud-only", call: Call{Stage: "plan"}, endpoint: cloudOnlyEndpoint, want: "workhorse:1", top: true, label: "workhorse"},
		{name: "plan split/light", call: Call{Stage: "plan"}, endpoint: lightEndpoint, want: "workhorse:1", top: true, label: "workhorse"},
		{name: "plan split/full", call: Call{Stage: "plan"}, endpoint: fullEndpoint, want: "local:1", label: "local qwen3-coder-30b"},
		{name: "plan rate/cloud-only", call: Call{Stage: "rate", Prompt: small}, endpoint: cloudOnlyEndpoint, want: "fast:1", top: true, label: "fast"},
		{name: "plan rate/light", call: Call{Stage: "rate", Prompt: small}, endpoint: lightEndpoint, want: "local:1", short: true, label: "local qwen36-35b"},
		{name: "plan rate/full", call: Call{Stage: "rate", Prompt: small}, endpoint: fullEndpoint, want: "local:1", short: true, label: "local qwen3-coder-30b"},
		{name: "implement easy/cloud-only", call: Call{Stage: "implement", Difficulty: "easy"}, endpoint: cloudOnlyEndpoint, want: "workhorse:1", label: "workhorse"},
		{name: "implement easy/light", call: Call{Stage: "implement", Difficulty: "easy"}, endpoint: lightEndpoint, want: "workhorse:1", label: "workhorse"},
		{name: "implement easy/full", call: Call{Stage: "implement", Difficulty: "easy"}, endpoint: fullEndpoint, want: "local:1", label: "local qwen3-coder-30b"},
		{name: "implement medium/cloud-only", call: Call{Stage: "implement", Difficulty: "medium"}, endpoint: cloudOnlyEndpoint, want: "workhorse:1", label: "workhorse"},
		{name: "implement medium/light", call: Call{Stage: "implement", Difficulty: "medium"}, endpoint: lightEndpoint, want: "workhorse:1", label: "workhorse"},
		{name: "implement medium/full", call: Call{Stage: "implement", Difficulty: "medium"}, endpoint: fullEndpoint, want: "workhorse:1", label: "workhorse"},
		{name: "implement hard/cloud-only", call: Call{Stage: "implement", Difficulty: "hard"}, endpoint: cloudOnlyEndpoint, want: "frontier:1", top: true, label: "frontier"},
		{name: "implement hard/light", call: Call{Stage: "implement", Difficulty: "hard"}, endpoint: lightEndpoint, want: "frontier:1", top: true, label: "frontier"},
		{name: "implement hard/full", call: Call{Stage: "implement", Difficulty: "hard"}, endpoint: fullEndpoint, want: "frontier:1", top: true, label: "frontier"},
		{name: "review Standards/cloud-only", call: Call{Stage: "review-standards", Prompt: small}, endpoint: cloudOnlyEndpoint, want: "fast:1", top: true, label: "fast"},
		{name: "review Standards/light", call: Call{Stage: "review-standards", Prompt: small}, endpoint: lightEndpoint, want: "local:1", short: true, label: "local qwen36-35b"},
		{name: "review Standards/full", call: Call{Stage: "review-standards"}, endpoint: fullEndpoint, want: "local:1", label: "local qwen3-coder-30b"},
		{name: "review Spec/cloud-only", call: Call{Stage: "review-spec"}, endpoint: cloudOnlyEndpoint, want: "frontier:1", top: true, label: "frontier"},
		{name: "review Spec/light", call: Call{Stage: "review-spec"}, endpoint: lightEndpoint, want: "frontier:1", top: true, label: "frontier"},
		{name: "review Spec/full", call: Call{Stage: "review-spec"}, endpoint: fullEndpoint, want: "frontier:1", top: true, label: "frontier"},
		{name: "fix/cloud-only", call: Call{Stage: "fix"}, endpoint: cloudOnlyEndpoint, want: "workhorse:1", top: true, label: "workhorse"},
		{name: "fix/light", call: Call{Stage: "fix"}, endpoint: lightEndpoint, want: "workhorse:1", top: true, label: "workhorse"},
		{name: "fix/full", call: Call{Stage: "fix"}, endpoint: fullEndpoint, want: "workhorse:1", top: true, label: "workhorse"},
		{name: "deliver PR text/cloud-only", call: Call{Stage: "deliver", Prompt: small}, endpoint: cloudOnlyEndpoint, want: "fast:1", top: true, label: "fast"},
		{name: "deliver PR text/light", call: Call{Stage: "deliver", Prompt: small}, endpoint: lightEndpoint, want: "local:1", short: true, label: "local qwen36-35b"},
		{name: "deliver PR text/full", call: Call{Stage: "deliver", Prompt: small}, endpoint: fullEndpoint, want: "local:1", short: true, label: "local qwen3-coder-30b"},

		// A short call whose Prompt is not built yet is offered Local only
		// where a fitting Prompt would take it there.
		{name: "offer rate", call: Call{Stage: "rate"}, endpoint: lightEndpoint, want: "fast:1", offer: true, top: true, label: "fast"},
		{name: "offer Standards on light", call: Call{Stage: "review-standards"}, endpoint: lightEndpoint, want: "fast:1", offer: true, top: true, label: "fast"},
		{name: "offer PR text on full", call: Call{Stage: "deliver"}, endpoint: fullEndpoint, want: "fast:1", offer: true, top: true, label: "fast"},
		{name: "no offer on cloud-only", call: Call{Stage: "deliver"}, endpoint: cloudOnlyEndpoint, want: "fast:1", top: true, label: "fast"},
		{name: "no offer once lost", call: Call{Stage: "review-standards"}, endpoint: with(lightEndpoint, func(e *localRouting) { e.Available = false }),
			want: "fast:1", top: true, label: "fast"},

		// Fit: ceil(chars / 3) tokens with a 1.25 margin, within the time
		// budget × prefill and, with the reply, the reported context.
		{name: "fits a 3 s budget", call: Call{Stage: "rate", Prompt: &Prompt{Chars: 1152, MaxTokens: 128}},
			endpoint: with(lightEndpoint, func(e *localRouting) { e.TimeBudget = 3 * time.Second }), want: "local:1", short: true, label: "local qwen36-35b"},
		{name: "over a 3 s budget", call: Call{Stage: "rate", Prompt: &Prompt{Chars: 1153, MaxTokens: 128}},
			endpoint: with(lightEndpoint, func(e *localRouting) { e.TimeBudget = 3 * time.Second }), want: "fast:1", top: true, label: "fast"},
		{name: "fits the 60 s budget with the margin", call: Call{Stage: "deliver", Prompt: &Prompt{Chars: 23040, MaxTokens: 1024}},
			endpoint: lightEndpoint, want: "local:1", short: true, label: "local qwen36-35b"},
		{name: "inside the safety margin", call: Call{Stage: "deliver", Prompt: &Prompt{Chars: 23041, MaxTokens: 1024}},
			endpoint: lightEndpoint, want: "fast:1", top: true, label: "fast"},
		{name: "fits the reported context", call: Call{Stage: "rate", Prompt: &Prompt{Chars: 9522, MaxTokens: 128}},
			endpoint: with(lightEndpoint, func(e *localRouting) { e.Context = 4096 }), want: "local:1", short: true, label: "local qwen36-35b"},
		{name: "over the reported context", call: Call{Stage: "rate", Prompt: &Prompt{Chars: 9523, MaxTokens: 128}},
			endpoint: with(lightEndpoint, func(e *localRouting) { e.Context = 4096 }), want: "fast:1", top: true, label: "fast"},
		{name: "no reported context", call: Call{Stage: "rate", Prompt: &Prompt{Chars: 23040, MaxTokens: 1 << 20}},
			endpoint: with(lightEndpoint, func(e *localRouting) { e.Context = 0 }), want: "local:1", short: true, label: "local qwen36-35b"},
		{name: "zero time budget", call: Call{Stage: "rate", Prompt: &Prompt{Chars: 1, MaxTokens: 1}},
			endpoint: with(lightEndpoint, func(e *localRouting) { e.TimeBudget = 0 }), want: "fast:1", top: true, label: "fast"},
		// A live demo rating includes the approved Spec (~13,600 chars). At
		// Qwen4's laptop prefill that misses the 60 s default and fits 4 m.
		{name: "Qwen4 laptop rating misses 60 s", call: Call{Stage: "rate", Prompt: &Prompt{Chars: 13600, MaxTokens: 128}},
			endpoint: localRouting{Tier: tierLight, Available: true, Model: "qwen4-35b-a3b-colibri",
				Prefill: 27, Decode: 8, Context: 65536, TimeBudget: time.Minute},
			want: "fast:1", top: true, label: "fast"},
		{name: "Qwen4 laptop rating fits 4 m", call: Call{Stage: "rate", Prompt: &Prompt{Chars: 13600, MaxTokens: 128}},
			endpoint: localRouting{Tier: tierLight, Available: true, Model: "qwen4-35b-a3b-colibri",
				Prefill: 27, Decode: 8, Context: 65536, TimeBudget: 4 * time.Minute},
			want: "local:1", short: true, label: "local qwen4-35b-a3b-colibri"},
		{name: "Qwen4 live Spec rating misses 4 m", call: Call{Stage: "rate", Prompt: &Prompt{Chars: 17057, MaxTokens: 128}},
			endpoint: localRouting{Tier: tierLight, Available: true, Model: "qwen4-35b-a3b-colibri",
				Prefill: 27, Decode: 8, Context: 65536, TimeBudget: 4 * time.Minute},
			want: "fast:1", top: true, label: "fast"},
		{name: "Qwen4 live Spec rating fits 8 m", call: Call{Stage: "rate", Prompt: &Prompt{Chars: 17057, MaxTokens: 128}},
			endpoint: localRouting{Tier: tierLight, Available: true, Model: "qwen4-35b-a3b-colibri",
				Prefill: 27, Decode: 8, Context: 65536, TimeBudget: 8 * time.Minute},
			want: "local:1", short: true, label: "local qwen4-35b-a3b-colibri"},

		// A lost endpoint is the cloud-only column, whatever Tier was measured.
		{name: "lost/rate", call: Call{Stage: "rate", Prompt: small}, endpoint: lostEndpoint, want: "fast:1", top: true, label: "fast"},
		{name: "lost/plan split", call: Call{Stage: "plan"}, endpoint: lostEndpoint, want: "workhorse:1", top: true, label: "workhorse"},
		{name: "lost/implement easy", call: Call{Stage: "implement", Difficulty: "easy"}, endpoint: lostEndpoint, want: "workhorse:1", label: "workhorse"},
		{name: "lost/review Standards", call: Call{Stage: "review-standards"}, endpoint: lostEndpoint, want: "fast:1", top: true, label: "fast"},

		// Easy Tickets take Local on Qwen3-Coder or Qwen4; Qwen3.6 still goes to workhorse.
		{name: "model mismatch/implement easy", call: Call{Stage: "implement", Difficulty: "easy"},
			endpoint: with(fullEndpoint, func(e *localRouting) { e.Model = "qwen36-35b" }), want: "workhorse:1", label: "workhorse", note: coderNote},
		{name: "Qwen4/implement easy", call: Call{Stage: "implement", Difficulty: "easy"},
			endpoint: with(fullEndpoint, func(e *localRouting) { e.Model = "qwen4-35b" }), want: "local:1", label: "local qwen4-35b"},
		{name: "Qwen4 registry id/implement easy", call: Call{Stage: "implement", Difficulty: "easy"},
			endpoint: with(fullEndpoint, func(e *localRouting) { e.Model = "qwen4-35b-a3b-colibri" }), want: "local:1", label: "local qwen4-35b-a3b-colibri"},
		{name: "model mismatch/plan split", call: Call{Stage: "plan"},
			endpoint: with(fullEndpoint, func(e *localRouting) { e.Model = "qwen36-35b" }), want: "local:1", label: "local qwen36-35b"},
		{name: "Qwen4/plan split", call: Call{Stage: "plan"},
			endpoint: with(fullEndpoint, func(e *localRouting) { e.Model = "qwen4-35b" }), want: "local:1", label: "local qwen4-35b"},
		{name: "Qwen4/review Standards", call: Call{Stage: "review-standards"},
			endpoint: with(fullEndpoint, func(e *localRouting) { e.Model = "qwen4-35b" }), want: "local:1", label: "local qwen4-35b"},

		// The implement ladder: two Attempts at each rung.
		{name: "implement climbs the ladder", call: Call{Stage: "implement", Ticket: "01", Difficulty: "easy"}, endpoint: fullEndpoint,
			outcomes: []Outcome{Failed, Failed, Failed, Failed, Failed, Failed},
			want:     "local:1 local:2 workhorse:1 workhorse:2 frontier:1 frontier:2 -",
			records:  []string{"local:1", "local:2>workhorse", "workhorse:1", "workhorse:2>frontier", "frontier:1", "frontier:2"},
			label:    "local qwen3-coder-30b"},
		{name: "implement passes", call: Call{Stage: "implement", Ticket: "01", Difficulty: "medium"}, endpoint: cloudOnlyEndpoint,
			outcomes: []Outcome{Failed, Done}, want: "workhorse:1 workhorse:2 workhorse:2", records: []string{"workhorse:1", "workhorse:2"}, label: "workhorse"},
		{name: "implement hard exhausts frontier", call: Call{Stage: "implement", Ticket: "01", Difficulty: "hard"}, endpoint: lightEndpoint,
			outcomes: []Outcome{Failed, Failed}, want: "frontier:1 frontier:2 -", records: []string{"frontier:1", "frontier:2"}, top: true, label: "frontier"},
		{name: "Local stops answering", call: Call{Stage: "implement", Ticket: "01", Difficulty: "easy"}, endpoint: fullEndpoint,
			outcomes: []Outcome{Failed, Unavailable, Failed}, want: "local:1 local:2 workhorse:1 workhorse:2",
			records: []string{"local:1", "workhorse:1"}, label: "local qwen3-coder-30b"},

		// A Refusal below frontier escalates at once; at frontier it fails.
		{name: "Local Refusal", call: Call{Stage: "implement", Ticket: "01", Difficulty: "easy"}, endpoint: fullEndpoint,
			outcomes: []Outcome{Refused}, want: "local:1 workhorse:1", records: []string{"local:1>workhorse"}, label: "local qwen3-coder-30b"},
		{name: "Refusal up to frontier", call: Call{Stage: "implement", Ticket: "01", Difficulty: "medium"}, endpoint: lightEndpoint,
			outcomes: []Outcome{Failed, Refused, Refused, Refused}, want: "workhorse:1 workhorse:2 frontier:1 frontier:2 -",
			records: []string{"workhorse:1", "workhorse:2>frontier", "frontier:1", "frontier:2"}, label: "workhorse"},

		// The developer's choices on an unchanged Attempt.
		{name: "another attempt", call: Call{Stage: "implement", Ticket: "01", Difficulty: "medium"}, endpoint: lightEndpoint,
			outcomes: []Outcome{Retry, Failed}, want: "workhorse:1 workhorse:1 workhorse:2", records: []string{"workhorse:1", "workhorse:1"}, label: "workhorse"},
		{name: "escalate", call: Call{Stage: "implement", Ticket: "01", Difficulty: "medium"}, endpoint: lightEndpoint,
			outcomes: []Outcome{Escalate}, want: "workhorse:1 frontier:1", records: []string{"workhorse:1>frontier"}, label: "workhorse"},

		// Local short calls and Skills get one Local Attempt, then the Stage's
		// cloud-only slot.
		{name: "short call fails", call: Call{Stage: "rate", Ticket: "02", Prompt: small}, endpoint: lightEndpoint,
			outcomes: []Outcome{Failed, Failed}, want: "local:1 fast:1 -", records: []string{"local:1>fast", "fast:1"}, short: true, label: "local qwen36-35b"},
		{name: "short call loses the endpoint", call: Call{Stage: "deliver", Prompt: small}, endpoint: fullEndpoint,
			outcomes: []Outcome{Unavailable}, want: "local:1 fast:1", short: true, label: "local qwen3-coder-30b"},
		{name: "Standards Skill fails", call: Call{Stage: "review-standards"}, endpoint: fullEndpoint,
			outcomes: []Outcome{Failed}, want: "local:1 fast:1", records: []string{"local:1>fast"}, label: "local qwen3-coder-30b"},
		{name: "plan split fails", call: Call{Stage: "plan"}, endpoint: fullEndpoint,
			outcomes: []Outcome{Failed}, want: "local:1 workhorse:1", records: []string{"local:1>workhorse"}, label: "local qwen3-coder-30b"},

		// Resume takes the Attempts already taken at At.Slot.
		{name: "resume the saved position", call: Call{Stage: "implement", Ticket: "02", Difficulty: "easy", At: &attemptPosition{Slot: "workhorse", Attempt: 1}},
			endpoint: lightEndpoint, outcomes: []Outcome{Failed}, want: "workhorse:2 frontier:1", records: []string{"workhorse:2>frontier"}, label: "workhorse"},
		{name: "another attempt after the ladder ran out", call: Call{Stage: "implement", Ticket: "01", Difficulty: "hard", At: &attemptPosition{Slot: "frontier", Attempt: 2}},
			endpoint: lightEndpoint, outcomes: []Outcome{Failed}, want: "frontier:3 -", records: []string{"frontier:3"}, top: true, label: "frontier"},
		{name: "resume an unchanged pause below frontier", call: Call{Stage: "implement", Ticket: "01", Difficulty: "easy", At: &attemptPosition{Slot: "local", Attempt: 1}},
			endpoint: fullEndpoint, outcomes: []Outcome{Escalate}, want: "local:2 workhorse:1", records: []string{"local:2>workhorse"}, label: "local qwen3-coder-30b"},
		// The saved position stays as saved; the lease finds the lost endpoint.
		{name: "resume on Local after the endpoint was lost", call: Call{Stage: "implement", Ticket: "01", Difficulty: "easy", At: &attemptPosition{Slot: "local", Attempt: 1}},
			endpoint: lostEndpoint, outcomes: []Outcome{Unavailable}, want: "local:2 workhorse:1", label: "local qwen3-coder-30b"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := route(row.call, row.endpoint)

			if r.Slot == "" {
				t.Fatal("route returned an empty Slot")
			}
			if r.Short != row.short || r.Offer != row.offer || r.Top != row.top || r.Label != row.label || r.Note != row.note {
				t.Fatalf("want short %t, offer %t, top %t, label %q, note %q; got %+v", row.short, row.offer, row.top, row.label, row.note, r)
			}
			trace := []string{position(r)}
			var records []string
			for i, o := range row.outcomes {
				reason := fmt.Sprintf("reason %d", i)
				var record *failedAttempt
				r, record = r.Next(o, reason)
				trace = append(trace, position(r))
				if r.Short && r.Slot != routeLocal || r.Offer {
					t.Fatalf("after %v: a Short route off Local or an Offer: %+v", o, r)
				}
				if o == Unavailable {
					if record != nil {
						t.Fatalf("an unavailable endpoint was recorded as an Escalation: %+v", *record)
					}
					continue
				}
				if record == nil {
					t.Fatalf("after %v: no record for reason %q", o, reason)
				}
				stage := row.call.Stage
				if stage == "implement" {
					stage = ""
				}
				if record.Stage != stage || record.Ticket != row.call.Ticket || record.Reason != reason {
					t.Fatalf("want a record of %q Ticket %q for %q, got %+v", stage, row.call.Ticket, reason, *record)
				}
				entry := fmt.Sprintf("%s:%d", record.Slot, record.Attempt)
				if record.Next != "" {
					entry += ">" + record.Next
				}
				records = append(records, entry)
			}
			if got := strings.Join(trace, " "); got != row.want {
				t.Errorf("want %s, got %s", row.want, got)
			}
			if got, want := strings.Join(records, " "), strings.Join(row.records, " "); got != want {
				t.Errorf("want records %q, got %q", want, got)
			}
		})
	}
}

func position(r Route) string {
	if r.Slot == "" {
		return "-"
	}
	return fmt.Sprintf("%s:%d", r.Slot, r.Attempt)
}

func TestTheRouterRecordsNothingWithoutAReason(t *testing.T) {
	r := route(Call{Stage: "implement", Ticket: "01", Difficulty: "medium"}, lightEndpoint)

	// A raised spending cap reruns the stopped Attempt.
	retried, record := r.Next(Retry, "")

	if record != nil || position(retried) != "workhorse:1" {
		t.Fatalf("want the same Attempt again without a record, got %s and %+v", position(retried), record)
	}
}

func TestTheRouterLabelsTheTopOfEachRung(t *testing.T) {
	r := route(Call{Stage: "implement", Difficulty: "easy"}, fullEndpoint)
	var labels []string
	for r.Slot != "" {
		labels = append(labels, fmt.Sprintf("%s/%t", r.Label, r.Top))
		r, _ = r.Next(Escalate, "")
	}

	if got := strings.Join(labels, ","); got != "local qwen3-coder-30b/false,workhorse/false,frontier/true" {
		t.Fatalf("got %s", got)
	}
}

func TestTheRouterPanicsOnAnUnknownStage(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("want a panic")
		}
	}()
	route(Call{Stage: "deploy"}, fullEndpoint)
}
