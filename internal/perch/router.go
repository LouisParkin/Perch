package perch

import "fmt"

const routeLocal = "local"

const (
	// charsPerToken undercounts the ~4 characters per token of English so
	// code and markup are not underestimated.
	charsPerToken = 3
	fitMargin     = 1.25
)

// implementLadder is the order an implement Ticket climbs on failure.
var implementLadder = []string{routeLocal, "workhorse", "frontier"}

// Prompt is the size of a Perch-built short prompt and its reply bound.
type Prompt struct{ Chars, MaxTokens int }

// Call is one call the Router routes.
type Call struct {
	Stage, Ticket, Difficulty string
	// Prompt is nil when the short prompt is not built yet, or none can be.
	Prompt *Prompt
	// At resumes a Ticket: the Attempts already taken at At.Slot. The slot
	// is taken as saved; a lease at it finds a lost endpoint.
	At *attemptPosition
}

// Route is where a call goes, and the rest of its Escalation ladder.
type Route struct {
	// Slot is routeLocal, a Cloud slot, or "" when the ladder is exhausted.
	Slot string
	// Attempt is 1-based, at Slot.
	Attempt int
	// Short says the Local model takes the Prompt, not the Skill.
	Short bool
	// Offer says a fitting Prompt would move this call to the Local model:
	// build it and route again.
	Offer bool
	// Label names the route in reports: "local <model>" or the slot.
	Label string
	// Top says there is no higher rung, so escalate is not offered.
	Top bool
	// Note is a routing note to show once, not an Escalation.
	Note string

	stage, ticket, model string
	rungs                []string
	perRung              int
}

// Outcome is how an Attempt at a Route ended.
type Outcome int

const (
	// Unavailable: the Local endpoint stopped answering. That is routing,
	// not Escalation.
	Unavailable Outcome = iota
	Failed
	Refused
	// Escalate is the developer's choice to take the next rung.
	Escalate
	// Retry runs the same Attempt again, uncounted.
	Retry
	Done
)

// route is the Router (#8): the Local model or the Cloud slot for a call,
// from its Stage, the Tier, the Ticket's rated difficulty, whether its Prompt
// fits the time budget and whether the Local endpoint is available.
func route(c Call, e localRouting) Route {
	column := e.Tier
	if !e.Available {
		column = tierCloudOnly
	}
	r := Route{stage: c.Stage, ticket: c.Ticket, model: e.Model, perRung: 1}
	// short is the rungs of a Stage whose Local call is a Perch-built prompt.
	short := func() []string {
		switch {
		case column == tierCloudOnly:
		case c.Prompt == nil:
			r.Offer = true
		case fitsBudget(*c.Prompt, e):
			r.Short = true
			return []string{routeLocal, "fast"}
		}
		return []string{"fast"}
	}
	switch c.Stage {
	case "grill", "spec", "review-spec":
		r.rungs = []string{"frontier"}
	case "fix":
		r.rungs = []string{"workhorse"}
	case "plan":
		r.rungs = []string{"workhorse"}
		if column == tierFull {
			r.rungs = []string{routeLocal, "workhorse"}
		}
	case "rate", "deliver":
		r.rungs = short()
	case "review-standards":
		switch column {
		case tierFull:
			r.rungs = []string{routeLocal, "fast"}
		case tierLight:
			r.rungs = short()
		default:
			r.rungs = []string{"fast"}
		}
	case "implement":
		// Implement Escalations carry no Stage.
		r.stage, r.perRung = "", 2
		r.rungs = implementLadder[1:]
		switch {
		case c.Difficulty == "hard":
			r.rungs = implementLadder[2:]
		case c.Difficulty == "easy" && column == tierFull:
			// Easy Tickets run on Local on Qwen3-Coder or Qwen4 (#20, #136).
			if !takesEasyTickets(e.Model) {
				r.Note = fmt.Sprintf("The Local endpoint serves %s, not %s or %s; easy Tickets start on workhorse, which is routing, not Escalation.", localModels[e.Model], coderModel, qwen4Model)
			} else {
				r.rungs = implementLadder
			}
		}
		if c.At != nil {
			for i, slot := range implementLadder {
				if slot == c.At.Slot {
					r.rungs = implementLadder[i:]
				}
			}
		}
	default:
		panic("route: unknown Stage " + c.Stage)
	}
	r.Attempt = 1
	if c.At != nil && r.rungs[0] == c.At.Slot {
		r.Attempt = c.At.Attempt + 1
	}
	return r.at(r.rungs)
}

// fitsBudget says whether a short prompt fits the time budget and, when the
// endpoint reports one, its context. Prompts are never split.
func fitsBudget(p Prompt, e localRouting) bool {
	if e.TimeBudget <= 0 {
		return false
	}
	tokens := float64((p.Chars+charsPerToken-1)/charsPerToken) * fitMargin
	if e.Context > 0 && tokens+float64(p.MaxTokens) > float64(e.Context) {
		return false
	}
	return tokens <= e.TimeBudget.Seconds()*e.Prefill
}

// at is the route on the first of rungs, keeping its Attempt.
func (r Route) at(rungs []string) Route {
	r.rungs = rungs
	if len(rungs) == 0 {
		r.Slot, r.Attempt, r.Label, r.Top = "", 0, "", true
	} else {
		r.Slot, r.Label, r.Top = rungs[0], rungs[0], len(rungs) == 1
	}
	if r.Slot == routeLocal {
		r.Label = routeLocal + " " + r.model
	} else {
		r.Short = false
	}
	if r.Slot != "fast" || r.Short {
		r.Offer = false
	}
	return r
}

// climb is the first Attempt on the next rung.
func (r Route) climb() Route {
	r.Short, r.Offer, r.Attempt = false, false, 1
	return r.at(r.rungs[1:])
}

// Next is the route after an Attempt at r ended in o, and the Escalation
// record for reason. Next is set on the record only when the route moves up
// a rung; an exhausted ladder has Slot "".
//
// The record is nil when there is nothing to record: reason is "", o is
// Unavailable, or r's ladder was already exhausted. Otherwise it is never
// nil. Callers hand it to Ledger.Escalate, for which nil does nothing, and
// read the rung an Attempt left from r, not from the record.
func (r Route) Next(o Outcome, reason string) (Route, *failedAttempt) {
	if r.Slot == "" {
		return r, nil
	}
	if o == Unavailable {
		if r.Slot == routeLocal {
			return r.climb(), nil
		}
		return r, nil
	}
	var record *failedAttempt
	if reason != "" {
		record = &failedAttempt{Stage: r.stage, Ticket: r.ticket, Slot: r.Slot, Attempt: r.Attempt, Reason: reason}
	}
	next := r
	switch o {
	case Retry, Done:
		return r, record
	case Refused:
		if !r.Top {
			next = r.climb()
			break
		}
		fallthrough
	case Failed:
		if r.Attempt < r.perRung {
			next.Attempt++
			return next, record
		}
		next = r.climb()
	case Escalate:
		next = r.climb()
	}
	if record != nil {
		record.Next = next.Slot
	}
	return next, record
}
