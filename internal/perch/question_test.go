package perch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type scriptedTerminal struct {
	answers      []string
	output       strings.Builder
	beforeAnswer func()
	err          error
}

func (s *scriptedTerminal) Show(text string) error {
	s.output.WriteString(text)
	return nil
}

func (s *scriptedTerminal) Answer(context.Context) (string, error) {
	if s.beforeAnswer != nil {
		s.beforeAnswer()
	}
	if s.err != nil {
		return "", s.err
	}
	if len(s.answers) == 0 {
		return "", fmt.Errorf("no scripted answers left")
	}
	answer := s.answers[0]
	s.answers = s.answers[1:]
	return answer, nil
}

func asIs(answer string) (string, error) { return answer, nil }

func savedState(t *testing.T, file string) (runState, string) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var state runState
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	return state, string(data)
}

func TestAskRecordsTheQuestionBeforeWaitingAndTheAnswerBeforeReturning(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state.json")
	terminal := &scriptedTerminal{answers: []string{"  Use a per-client limit.\n"}}
	terminal.beforeAnswer = func() {
		saved, data := savedState(t, file)
		if !slices.Equal(saved.Dialogue, []exchange{{Stage: "grill", Question: "Global or per client?"}}) {
			t.Fatalf("the question was not saved before waiting: %+v", saved.Dialogue)
		}
		if strings.Contains(data, "Answer inline") {
			t.Fatal("the hint was recorded")
		}
	}
	log := newQuestionLog(terminal, &runState{}, file, redactor())

	got, err := Ask(context.Background(), log, Question{Stage: "grill", Ask: "Global or per client?", Hint: "\n\nAnswer inline.\n"}, asIs)

	if err != nil {
		t.Fatal(err)
	}
	if got != "Use a per-client limit." {
		t.Fatalf("want the trimmed answer, got %q", got)
	}
	if saved, _ := savedState(t, file); !slices.Equal(saved.Dialogue, []exchange{{Stage: "grill", Question: "Global or per client?", Answer: "Use a per-client limit."}}) {
		t.Fatalf("the answer was not saved: %+v", saved.Dialogue)
	}
	if got := terminal.output.String(); got != "Global or per client?\n\nAnswer inline.\n" {
		t.Fatalf("want the question and its hint shown, got %q", got)
	}
}

func TestAskAsksAgainInANewExchangeUntilTheAnswerParses(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state.json")
	terminal := &scriptedTerminal{answers: []string{"maybe", "discard"}}
	log := newQuestionLog(terminal, &runState{}, file, redactor())

	got, err := Ask(context.Background(), log, Question{Stage: "implement", Ask: "Keep or discard?\n", Pause: true}, OneOf("keep", "discard"))

	if err != nil {
		t.Fatal(err)
	}
	if got != "discard" {
		t.Fatalf("want discard, got %q", got)
	}
	saved, _ := savedState(t, file)
	if !slices.Equal(saved.Dialogue, []exchange{
		{Stage: "implement", Question: "Keep or discard?\n", Answer: "maybe", Pause: true},
		{Stage: "implement", Question: "Keep or discard?\n", Answer: "discard", Pause: true},
	}) {
		t.Fatalf("want one exchange per round: %+v", saved.Dialogue)
	}
	if got := terminal.output.String(); got != "Keep or discard?\n"+`Not understood: "maybe". Answer one of: keep, discard.`+"\nKeep or discard?\n" {
		t.Fatalf("unexpected rounds:\n%s", got)
	}
}

func TestAskRedactsWhatItShowsAndSavesButReturnsTheAnswerUnredacted(t *testing.T) {
	const secret = "sk-ant-question-private-value"
	file := filepath.Join(t.TempDir(), "state.json")
	terminal := &scriptedTerminal{answers: []string{"maybe " + secret, "use " + secret}}
	log := newQuestionLog(terminal, &runState{}, file, redactor())
	parse := func(answer string) (string, error) {
		if !strings.HasPrefix(answer, "use ") {
			return "", errors.New("Say use <key>.")
		}
		return answer, nil
	}

	got, err := Ask(context.Background(), log, Question{Stage: "plan", Ask: "Which key? Not " + secret + "\n"}, parse)

	if err != nil {
		t.Fatal(err)
	}
	if got != "use "+secret {
		t.Fatal("redaction changed the answer Perch acts on")
	}
	output := terminal.output.String()
	if strings.Contains(output, secret) || !strings.Contains(output, `Not understood: "maybe [REDACTED]". Say use <key>.`) {
		t.Fatalf("the terminal was shown a credential:\n%s", output)
	}
	if _, data := savedState(t, file); strings.Contains(data, secret) || !strings.Contains(data, "use [REDACTED]") {
		t.Fatalf("state.json kept a credential:\n%s", data)
	}
}

func TestAnsweredListsAStagesAnsweredDialogueWithoutPauses(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state.json")
	terminal := &scriptedTerminal{answers: []string{"Per client.", "raise 1000", "/approve"}}
	log := newQuestionLog(terminal, &runState{}, file, redactor())
	for _, q := range []Question{
		{Stage: "grill", Ask: "Global or per client?"},
		{Stage: "grill", Ask: "Spending cap reached.", Pause: true},
		{Stage: "spec", Ask: "The Spec."},
		{Stage: "grill", Ask: "Interrupted?"},
	} {
		_, _ = Ask(context.Background(), log, q, asIs)
	}

	got := log.Answered("grill")

	if !slices.Equal(got, []exchange{{Stage: "grill", Question: "Global or per client?", Answer: "Per client."}}) {
		t.Fatalf("want only the answered grill dialogue, got %+v", got)
	}
}

func TestAnsweredReadsExchangesFromAnOlderStateFile(t *testing.T) {
	var state runState
	if err := json.Unmarshal([]byte(`{"dialogue":[{"stage":"grill","question":"Global?","answer":"Per client."}]}`), &state); err != nil {
		t.Fatal(err)
	}

	got := newQuestionLog(&scriptedTerminal{}, &state, "", redactor()).Answered("grill")

	if !slices.Equal(got, []exchange{{Stage: "grill", Question: "Global?", Answer: "Per client."}}) {
		t.Fatalf("an older exchange was lost: %+v", got)
	}
}

func TestAskWrapsATerminalFailureWithItsStageAndKeepsTheCallersMarker(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state.json")
	closed := errors.New("terminal closed")
	state := &runState{BudgetPause: &budgetPause{Spent: 11, Cap: 10}}
	log := newQuestionLog(&scriptedTerminal{err: closed}, state, file, redactor())

	_, err := Ask(context.Background(), log, Question{Stage: "implement", Ask: "Spending cap reached.", Pause: true}, asIs)

	if !errors.Is(err, closed) || err.Error() != "implement input: terminal closed" {
		t.Fatalf("want the Stage's input error, got %v", err)
	}
	saved, _ := savedState(t, file)
	if saved.BudgetPause == nil || !slices.Equal(saved.Dialogue, []exchange{{Stage: "implement", Question: "Spending cap reached.", Pause: true}}) {
		t.Fatalf("want the marker and the unanswered question kept: %+v", saved)
	}
}

func TestAskReturnsASaveFailureUnchangedBeforeAsking(t *testing.T) {
	terminal := &scriptedTerminal{answers: []string{"keep"}}
	log := newQuestionLog(terminal, &runState{}, filepath.Join(t.TempDir(), "missing", "state.json"), redactor())

	_, err := Ask(context.Background(), log, Question{Stage: "implement", Ask: "Keep?"}, asIs)

	if !errors.Is(err, fs.ErrNotExist) || strings.Contains(err.Error(), "input") {
		t.Fatalf("want the save failure itself, got %v", err)
	}
	if terminal.output.Len() != 0 || len(terminal.answers) != 1 {
		t.Fatal("asked a question that was not recorded")
	}
}

func TestAskWithoutARunRecordsNothing(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state.json")
	terminal := &scriptedTerminal{answers: []string{"new"}}
	log := newQuestionLog(terminal, nil, file, redactor())

	got, err := Ask(context.Background(), log, Question{Stage: "start", Ask: "Resume or new?\n"}, OneOf("resume", "new"))

	if err != nil || got != "new" {
		t.Fatalf("want new, got %q, %v", got, err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("the Run identity question was recorded")
	}
	if log.Answered("start") != nil {
		t.Fatal("a log without a Run has answers")
	}
}
