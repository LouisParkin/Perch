package perch

import (
	"encoding/json"
	"os"
	"testing"
)

func TestParseCursorStreamFromSend1Fixture(t *testing.T) {
	data, err := os.ReadFile("../../testdata/fixtures/cursor-spike/send-1.json")
	if err != nil {
		t.Fatal(err)
	}
	var frames []json.RawMessage
	if err := json.Unmarshal(data, &frames); err != nil {
		t.Fatal(err)
	}

	turn, err := parseCursorStream(frames)
	if err != nil {
		t.Fatal(err)
	}

	if turn.Text != "SPIKE_OK" {
		t.Fatalf("want text SPIKE_OK, got %q", turn.Text)
	}
	if !turn.Done {
		t.Fatal("want Done=true for a FINISHED result")
	}
	// result.result.usage has string-encoded int64
	if turn.Usage.Input != 3476 {
		t.Fatalf("want Input 3476, got %d", turn.Usage.Input)
	}
	if turn.Usage.Output != 32 {
		t.Fatalf("want Output 32, got %d", turn.Usage.Output)
	}
	if turn.Usage.CacheRead != 512 {
		t.Fatalf("want CacheRead 512, got %d", turn.Usage.CacheRead)
	}
	if turn.Usage.CacheCreation != 0 {
		t.Fatalf("want CacheCreation 0, got %d", turn.Usage.CacheCreation)
	}
}

func TestParseCursorStreamFromSend2Fixture(t *testing.T) {
	data, err := os.ReadFile("../../testdata/fixtures/cursor-spike/send-2.json")
	if err != nil {
		t.Fatal(err)
	}
	var frames []json.RawMessage
	if err := json.Unmarshal(data, &frames); err != nil {
		t.Fatal(err)
	}

	turn, err := parseCursorStream(frames)
	if err != nil {
		t.Fatal(err)
	}

	if turn.Text != "SPIKE_TURN2" {
		t.Fatalf("want text SPIKE_TURN2, got %q", turn.Text)
	}
	if !turn.Done {
		t.Fatal("want Done=true")
	}
	if turn.Usage.Input != 3554 {
		t.Fatalf("want Input 3554, got %d", turn.Usage.Input)
	}
	if turn.Usage.Output != 56 {
		t.Fatalf("want Output 56, got %d", turn.Usage.Output)
	}
}

func TestParseCursorStreamCancelledRun(t *testing.T) {
	data, err := os.ReadFile("../../testdata/fixtures/cursor-spike/cancel-run.json")
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Stream []json.RawMessage `json:"stream"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}

	turn, err := parseCursorStream(envelope.Stream)
	if err != nil {
		t.Fatal(err)
	}

	if turn.Done {
		t.Fatal("want Done=false for a CANCELLED result")
	}
}

func TestParseCursorStreamNoResult(t *testing.T) {
	frames := []json.RawMessage{[]byte(`{"_eos":{}}`)}
	_, err := parseCursorStream(frames)
	if err == nil || err.Error() != "cursor stream ended without a result" {
		t.Fatalf("want missing result error, got %v", err)
	}
}

func TestParseCursorStreamFinishedWithoutUsage(t *testing.T) {
	frame := `{"result":{"agentId":"a","runId":"r","status":"RUN_LIFECYCLE_STATUS_FINISHED","result":{"agentId":"a","runId":"r","result":"ok","status":"RUN_LIFECYCLE_STATUS_FINISHED","usage":{}}}}`
	turn, err := parseCursorStream([]json.RawMessage{[]byte(frame)})
	if err != nil {
		t.Fatal(err)
	}
	if turn.Usage.Input != 0 && turn.Usage.Output != 0 {
		t.Fatalf("want zero usage, got %+v", turn.Usage)
	}
}

func TestFlexInt64DecodesNumberAndString(t *testing.T) {
	for _, tt := range []struct {
		input string
		want  int64
	}{
		{`42`, 42},
		{`"3476"`, 3476},
		{`0`, 0},
		{`"0"`, 0},
	} {
		var f flexInt64
		if err := json.Unmarshal([]byte(tt.input), &f); err != nil {
			t.Fatalf("unmarshal %s: %v", tt.input, err)
		}
		if int64(f) != tt.want {
			t.Fatalf("unmarshal %s: got %d, want %d", tt.input, f, tt.want)
		}
	}
}
