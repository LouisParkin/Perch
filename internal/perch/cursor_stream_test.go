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

	parsed, err := parseCursorStream(frames)
	if err != nil {
		t.Fatal(err)
	}

	if parsed.Text != "SPIKE_OK" {
		t.Fatalf("want text SPIKE_OK, got %q", parsed.Text)
	}
	if !parsed.Done {
		t.Fatal("want Done=true for a FINISHED result")
	}
	if parsed.Usage.Input != 3476 {
		t.Fatalf("want Input 3476, got %d", parsed.Usage.Input)
	}
	if parsed.Usage.Output != 32 {
		t.Fatalf("want Output 32, got %d", parsed.Usage.Output)
	}
	if parsed.Usage.CacheRead != 512 {
		t.Fatalf("want CacheRead 512, got %d", parsed.Usage.CacheRead)
	}
	if parsed.Usage.CacheCreation != 0 {
		t.Fatalf("want CacheCreation 0, got %d", parsed.Usage.CacheCreation)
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

	parsed, err := parseCursorStream(frames)
	if err != nil {
		t.Fatal(err)
	}

	if parsed.Text != "SPIKE_TURN2" {
		t.Fatalf("want text SPIKE_TURN2, got %q", parsed.Text)
	}
	if !parsed.Done {
		t.Fatal("want Done=true")
	}
	if parsed.Usage.Input != 3554 {
		t.Fatalf("want Input 3554, got %d", parsed.Usage.Input)
	}
	if parsed.Usage.Output != 56 {
		t.Fatalf("want Output 56, got %d", parsed.Usage.Output)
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

	parsed, err := parseCursorStream(envelope.Stream)
	if err != nil {
		t.Fatal(err)
	}

	if parsed.Done {
		t.Fatal("want Done=false for a CANCELLED result")
	}
	if parsed.Status != "RUN_LIFECYCLE_STATUS_CANCELLED" {
		t.Fatalf("want CANCELLED status, got %q", parsed.Status)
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
	frame := `{"result":{"agentId":"a","runId":"r","status":"RUN_LIFECYCLE_STATUS_FINISHED","result":{"agentId":"a","runId":"r","result":"ok","status":"RUN_LIFECYCLE_STATUS_FINISHED"}}}`
	parsed, err := parseCursorStream([]json.RawMessage{[]byte(frame)})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Usage != (Usage{}) {
		t.Fatalf("want empty usage when field omitted, got %+v", parsed.Usage)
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
