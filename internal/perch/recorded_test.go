package perch_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LouisParkin/Perch/internal/perch"
)

func TestFeatureReplaysRecordedLiveGrill(t *testing.T) {
	const fixture = "../../testdata/fixtures/grill-live"
	project, config := newProject(t, "true")
	if err := filepath.WalkDir(filepath.Join(fixture, "base"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(filepath.Join(fixture, "base"), path)
		if err != nil {
			return err
		}
		write(t, filepath.Join(project, relative), read(t, path))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	git(t, project, "add", ".")
	git(t, project, "commit", "-qm", "Seed recorded Project design")
	var recording struct {
		Description string
		Answers     []string
		Turns       int
	}
	if err := json.Unmarshal([]byte(read(t, filepath.Join(fixture, "recording.json"))), &recording); err != nil {
		t.Fatal(err)
	}
	runner := &recordedRunner{t: t, fixture: fixture}
	terminal := &scriptedTerminal{answers: append(slices.Clone(recording.Answers), "/approve")}
	err := perch.Execute(context.Background(), []string{"feature", recording.Description}, perch.Options{
		Directory: project, ConfigFile: config, Runner: &specFixtureRunner{t: t, grill: runner}, Terminal: terminal, Clock: fixedClock{},
	})
	if err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(project, ".perch/worktrees/add-per-client-rate-limiting")
	if !strings.Contains(read(t, filepath.Join(worktree, "GLOSSARY.md")), "**Rate limit**") {
		t.Fatal("recorded glossary edits missing")
	}
	if !strings.Contains(read(t, filepath.Join(worktree, "docs/adr/0002-per-client-fixed-window-rate-limit.md")),
		"Following a Link (`GET /{code}`) is limited to 60 requests per minute for each Client.") {
		t.Fatal("recorded ADR missing")
	}
	if !slices.Equal(runner.answers, recording.Answers[:recording.Turns-1]) {
		t.Fatal("recorded answer did not reach the Stage runner")
	}
	if runner.calls != recording.Turns || !strings.Contains(terminal.output.String(), "Checkpoint: perch/add-per-client-rate-limiting (grill)") {
		t.Fatal("recorded Run did not complete")
	}
	if !strings.Contains(git(t, worktree, "log", "-2", "--format=%B"), "Perch-Checkpoint: grill") {
		t.Fatal("recorded design was not checkpointed")
	}
}

type recordedRunner struct {
	t       *testing.T
	fixture string
	calls   int
	session string
	answers []string
}

func (r *recordedRunner) Start(_ context.Context, request perch.StageRequest) (perch.Turn, error) {
	return r.replay(request)
}

func (r *recordedRunner) Continue(_ context.Context, request perch.StageRequest, session, answer string) (perch.Turn, error) {
	if session != r.session {
		return perch.Turn{}, fmt.Errorf("recorded session was not continued")
	}
	r.answers = append(r.answers, answer)
	return r.replay(request)
}

func (r *recordedRunner) replay(request perch.StageRequest) (perch.Turn, error) {
	r.calls++
	data, err := os.ReadFile(filepath.Join(r.fixture, fmt.Sprintf("turn-%d.jsonl", r.calls)))
	if err != nil {
		return perch.Turn{}, err
	}
	var turn perch.Turn
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var event struct {
			Type      string
			Result    string
			SessionID string `json:"session_id"`
			Usage     perch.Usage
		}
		if err := json.Unmarshal(line, &event); err != nil {
			return turn, err
		}
		if event.Type == "result" {
			turn = perch.Turn{Text: event.Result, SessionID: event.SessionID, Usage: event.Usage, Done: true, Transcript: data}
		}
	}
	path, err := filepath.Abs(filepath.Join(r.fixture, fmt.Sprintf("turn-%d.patch", r.calls)))
	if err != nil {
		return turn, err
	}
	if strings.TrimSpace(read(r.t, path)) != "" {
		git(r.t, request.Directory, "apply", path)
	}
	r.session = turn.SessionID
	return turn, nil
}
