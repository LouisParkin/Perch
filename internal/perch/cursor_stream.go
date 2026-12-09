package perch

// Cursor SDK bridge stream parsing.
//
// The bridge frames its Connect stream as application/connect+json:
// 0x00 + big-endian u32 len + JSON for each message, 0x02 for end-of-stream.
// Each JSON envelope is one of: sdkMessage (status, thinking, assistant,
// usage), result, done, or keepalive. Perch reads only the usage, result
// and done envelopes; everything else is kept for the transcript.

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// cursorUsage maps the bridge's camelCase usage fields to Perch's Usage.
// The bridge emits int64 values as JSON numbers in sdkMessage.usage and as
// JSON strings in result.result.usage; both must decode.
type cursorUsage struct {
	InputTokens      flexInt64 `json:"inputTokens"`
	OutputTokens     flexInt64 `json:"outputTokens"`
	CacheReadTokens  flexInt64 `json:"cacheReadTokens"`
	CacheWriteTokens flexInt64 `json:"cacheWriteTokens"`
}

func (u cursorUsage) toUsage() Usage {
	return Usage{
		Input:         int64(u.InputTokens),
		Output:        int64(u.OutputTokens),
		CacheRead:     int64(u.CacheReadTokens),
		CacheCreation: int64(u.CacheWriteTokens),
	}
}

// flexInt64 decodes a JSON number or a JSON string holding a number, as the
// Cursor bridge emits both forms for int64 token counts.
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(data []byte) error {
	if len(data) == 0 {
		return fmt.Errorf("empty flex int64")
	}
	if data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return fmt.Errorf("flex int64 string %q: %w", s, err)
		}
		*f = flexInt64(n)
		return nil
	}
	var n int64
	if err := json.Unmarshal(data, &n); err != nil {
		return fmt.Errorf("flex int64: %w", err)
	}
	*f = flexInt64(n)
	return nil
}

// cursorStreamFrame is one JSON envelope from the bridge stream.
type cursorStreamFrame struct {
	// sdkMessage envelope
	SDKMessage *struct {
		Type    string          `json:"type"`
		Message json.RawMessage `json:"message"`
	} `json:"sdkMessage,omitempty"`

	// result envelope
	Result *cursorResult `json:"result,omitempty"`

	// done envelope
	Done *struct {
		AgentID string `json:"agentId"`
		RunID   string `json:"runId"`
	} `json:"done,omitempty"`

	// end-of-stream marker (ignored)
	EOS *struct{} `json:"_eos,omitempty"`

	// offset (present on most frames)
	Offset string `json:"offset,omitempty"`
}

type cursorResult struct {
	AgentID string             `json:"agentId"`
	RunID   string             `json:"runId"`
	Status  string             `json:"status"`
	Result  *cursorResultInner `json:"result"`
}

type cursorResultInner struct {
	AgentID string      `json:"agentId"`
	RunID   string      `json:"runId"`
	Result  string      `json:"result"`
	Status  string      `json:"status"`
	Usage   cursorUsage `json:"usage"`
}

// parseCursorStream parses the bridge's JSON array of stream frames
// (as captured in the spike fixtures) into a Turn. It accumulates assistant
// text from sdkMessage assistant messages, takes the final result, and merges
// usage from both sdkMessage usage and result.result.usage (preferring the
// result's).
func parseCursorStream(frames []json.RawMessage) (Turn, error) {
	var turn Turn
	var resultSeen bool
	var lastUsage Usage

	for _, raw := range frames {
		var frame cursorStreamFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			return turn, fmt.Errorf("parse cursor stream frame: %w", err)
		}

		if frame.SDKMessage != nil {
			switch frame.SDKMessage.Type {
			case "usage":
				var msg struct {
					Usage cursorUsage `json:"usage"`
				}
				if err := json.Unmarshal(frame.SDKMessage.Message, &msg); err != nil {
					return turn, fmt.Errorf("parse cursor usage message: %w", err)
				}
				lastUsage = msg.Usage.toUsage()
			case "assistant":
				var msg struct {
					Message struct {
						Content []struct {
							Text string `json:"text"`
							Type string `json:"type"`
						} `json:"content"`
					} `json:"message"`
				}
				if err := json.Unmarshal(frame.SDKMessage.Message, &msg); err == nil {
					for _, c := range msg.Message.Content {
						if c.Type == "text" {
							turn.Text += c.Text
						}
					}
				}
			}
			continue
		}

		if frame.Result != nil {
			resultSeen = true
			r := frame.Result
			if r.Result != nil {
				turn.Text = r.Result.Result
				turn.Usage = r.Result.Usage.toUsage()
				turn.SessionID = r.Result.AgentID
				switch r.Result.Status {
				case "RUN_LIFECYCLE_STATUS_FINISHED":
					turn.Done = true
				case "RUN_LIFECYCLE_STATUS_CANCELLED":
					turn.Done = false
				case "RUN_LIFECYCLE_STATUS_ERROR":
					turn.Done = false
				}
			}
			if turn.Usage == (Usage{}) {
				turn.Usage = lastUsage
			}
			continue
		}
	}

	if !resultSeen {
		return turn, fmt.Errorf("cursor stream ended without a result")
	}

	return turn, nil
}
