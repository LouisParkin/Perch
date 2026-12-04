package perch

import (
	"context"
	"fmt"
	"strings"
)

// questionLog is the Question log: every question Perch asks the developer
// during a Run, saved to state.json before Perch waits for the answer and
// again with the answer before Perch acts on it (ADR-0005).
type questionLog struct {
	terminal  Terminal
	state     *runState
	stateFile string
	redact    func(string) string
}

// state == nil: no Run exists yet (the Run identity question), so nothing is recorded.
func newQuestionLog(t Terminal, state *runState, stateFile string, redact func(string) string) *questionLog {
	return &questionLog{terminal: t, state: state, stateFile: stateFile, redact: redact}
}

type Question struct {
	Stage string // Stage the exchange belongs to
	Ask   string // shown and recorded
	Hint  string // allowed answers; shown, not recorded
	Pause bool   // controls the Run rather than the Stage's dialogue; excluded from Answered
}

// inputError is a Terminal failure while Perch waits for an answer.
type inputError struct {
	stage string
	err   error
}

func (e *inputError) Error() string { return e.stage + " input: " + e.err.Error() }
func (e *inputError) Unwrap() error { return e.err }

// Ask asks q until parse accepts the trimmed answer. parse must be pure: a
// pause marker is set by the caller before Ask and cleared after it returns,
// so a crash in between asks again on resume.
func Ask[T any](ctx context.Context, l *questionLog, q Question, parse func(answer string) (T, error)) (T, error) {
	var zero T
	for {
		if err := l.record(exchange{Stage: q.Stage, Question: q.Ask, Pause: q.Pause}); err != nil {
			return zero, err
		}
		if err := l.terminal.Show(l.redact(q.Ask + q.Hint)); err != nil {
			return zero, err
		}
		answer, err := l.terminal.Answer(ctx)
		if err != nil {
			return zero, &inputError{stage: q.Stage, err: err}
		}
		answer = strings.TrimSpace(answer)
		if err := l.answer(answer); err != nil {
			return zero, err
		}
		value, err := parse(answer)
		if err == nil {
			return value, nil
		}
		if err := l.terminal.Show(l.redact(fmt.Sprintf("Not understood: %q. %v\n", answer, err))); err != nil {
			return zero, err
		}
	}
}

// OneOf accepts exactly one of the choices.
func OneOf(choices ...string) func(string) (string, error) {
	return func(answer string) (string, error) {
		for _, choice := range choices {
			if answer == choice {
				return choice, nil
			}
		}
		return "", fmt.Errorf("Answer one of: %s.", strings.Join(choices, ", "))
	}
}

// Answered lists the Stage's answered, non-Pause exchanges in order.
func (l *questionLog) Answered(stage string) []exchange {
	if l.state == nil {
		return nil
	}
	var answers []exchange
	for _, e := range l.state.Dialogue {
		if e.Stage == stage && e.Answer != "" && !e.Pause {
			answers = append(answers, e)
		}
	}
	return answers
}

func (l *questionLog) record(e exchange) error {
	if l.state == nil {
		return nil
	}
	l.state.Dialogue = append(l.state.Dialogue, e)
	return saveState(l.stateFile, *l.state, l.redact)
}

func (l *questionLog) answer(answer string) error {
	if l.state == nil {
		return nil
	}
	l.state.Dialogue[len(l.state.Dialogue)-1].Answer = answer
	return saveState(l.stateFile, *l.state, l.redact)
}
