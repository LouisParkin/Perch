package perch

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// cursorRunner is the unexported Cursor SDK bridge backend for Cloud slots
// with auth = "cursor-api-key". It speaks the Connect unary+streaming
// protocol to the bridge process (or, in tests, to an httptest server).
type cursorRunner struct {
	// baseURL is the bridge's HTTP base URL, e.g. "http://127.0.0.1:43581".
	baseURL string
	// token is the CURSOR_API_KEY value (options.apiKey on RPCs).
	token string
	// bridgeAuth is the per-process Connect bearer from the bridge ready
	// line's authTokenFile. It is never the CURSOR_API_KEY.
	bridgeAuth string
	// skipStartupProbe disables GetVersion/Me/ListModels before CreateAgent.
	// Production always probes; a few unit tests that only exercise the stream
	// parser leave the probe on.
	skipStartupProbe bool
	// priceUsage prices Usage for the spending-cap backstop. Nil uses
	// cursorUsageCost against Cursor list prices for the request's model.
	priceUsage func(model string, fast bool, usage Usage) (float64, error)
	// bridgeBinary, when set, skips ensureBridge and spawns this path. Tests
	// use it with a fake ready-line script; production leaves it empty.
	bridgeBinary string
	// httpClient, when set, is used for Connect calls. Nil uses http.DefaultClient.
	httpClient *http.Client
	// customTools overrides the Stage catalog for tests and the live probe.
	// Production leaves this empty so shipped Stages register no custom tools.
	customTools cursorToolSelection
	// lastToolHost is the host from the latest connect (live probes assert calls).
	lastToolHost *cursorToolHost
}

// bridgeProcessCommand builds the production child process for the pinned
// bridge binary. Its Env is exactly bridgeEnv(...).
func bridgeProcessCommand(ctx context.Context, binary, workspace, stateRoot, jsonlRoot, home, tmpdir, apiKey, toolCallbackURL, toolCallbackAuth string, baseEnviron []string) *exec.Cmd {
	cmd := processCommand(ctx, binary, bridgeCommandArgs(workspace, stateRoot, jsonlRoot, toolCallbackURL, toolCallbackAuth)...)
	cmd.Env = bridgeEnv(baseEnviron, home, tmpdir, apiKey)
	return cmd
}

func (r *cursorRunner) Start(ctx context.Context, request StageRequest) (Turn, error) {
	if err := supportedCursorStage(request.Stage); err != nil {
		return Turn{}, err
	}
	if err := prepareCursorHOME(request); err != nil {
		return Turn{}, err
	}
	bridge, err := r.connect(ctx, request)
	if err != nil {
		return Turn{}, err
	}
	if bridge != nil {
		defer bridge.Stop(context.Background())
	}

	if !r.skipStartupProbe {
		if err := wrapCursorPoolError(probeBridgeStartup(ctx, r, r.token, []CloudSlotConfig{request.Cloud})); err != nil {
			return Turn{}, err
		}
	}

	agentID, err := r.createAgent(ctx, request)
	if err != nil {
		return Turn{}, wrapCursorPoolError(fmt.Errorf("cursor CreateAgent: %w", err))
	}

	prompt := request.Prompt
	if steering := cursorSteering(request.Stage); steering != "" {
		prompt = "<perch-steering>\n" + steering + "\n</perch-steering>\n\n" + prompt
	}

	turn, err := r.send(ctx, agentID, prompt, request)
	if err != nil {
		return turn, wrapCursorPoolError(err)
	}

	turn.SessionID = agentID
	return turn, nil
}

func (r *cursorRunner) Continue(ctx context.Context, request StageRequest, session, answer string) (Turn, error) {
	if err := supportedCursorStage(request.Stage); err != nil {
		return Turn{}, err
	}
	if session == "" {
		return Turn{}, fmt.Errorf("cannot continue without a session ID")
	}
	if err := prepareCursorHOME(request); err != nil {
		return Turn{}, err
	}
	bridge, err := r.connect(ctx, request)
	if err != nil {
		return Turn{}, err
	}
	if bridge != nil {
		defer bridge.Stop(context.Background())
	}
	if err := r.resumeAgent(ctx, session, request); err != nil {
		return Turn{}, wrapCursorPoolError(fmt.Errorf("cursor ResumeAgent: %w", err))
	}
	turn, err := r.send(ctx, session, answer, request)
	if err != nil {
		return turn, wrapCursorPoolError(err)
	}
	turn.SessionID = session
	return turn, nil
}

// connect attaches to an already-configured bridge (tests) or installs and
// spawns the pinned bridge, filling baseURL and bridgeAuth from the ready line.
func (r *cursorRunner) connect(ctx context.Context, request StageRequest) (*bridgeSession, error) {
	if r.baseURL != "" {
		if r.bridgeAuth == "" {
			return nil, fmt.Errorf("cursor bridge is connected but has no bearer token")
		}
		return nil, nil
	}
	if request.ConfigDirectory == "" {
		return nil, fmt.Errorf("cursor bridge needs ConfigDirectory for HOME and state")
	}
	home := request.ConfigDirectory
	binary := r.bridgeBinary
	if binary == "" {
		var err error
		binary, err = ensureBridge(ctx, pinnedBridge, 5*time.Minute)
		if err != nil {
			return nil, err
		}
	}
	sel := r.toolSelection(request)
	writePath := cursorHostWritePath(request.Directory, request.Stage, sel)
	host, err := listenCursorToolHost(request.Directory, request.AllowedCommands, sel, writePath)
	if err != nil {
		return nil, err
	}
	var toolURL, toolAuth string
	if host != nil {
		toolURL = host.baseURL
		toolAuth = host.auth
	}
	stateRoot := filepath.Join(home, "state")
	jsonlRoot := filepath.Join(stateRoot, "jsonl")
	session, err := startBridgeSession(ctx, binary, request.Directory, stateRoot, jsonlRoot, home, r.token, toolURL, toolAuth)
	if err != nil {
		if host != nil {
			host.Close()
		}
		return nil, err
	}
	session.toolHost = host
	r.lastToolHost = host
	r.baseURL = session.baseURL
	r.bridgeAuth = session.bridgeAuth
	if host != nil {
		// SetToolCallback after ready, in case launch flags alone are ignored.
		if host.auth == "" {
			session.Stop(context.Background())
			return nil, fmt.Errorf("cursor SetToolCallback: empty tool callback auth token")
		}
		body, err := json.Marshal(map[string]any{
			"url":       host.baseURL,
			"authToken": host.auth,
		})
		if err != nil {
			session.Stop(context.Background())
			return nil, err
		}
		if _, err := r.connectUnary(ctx, "/sdk.v1.SdkBridgeControlService/SetToolCallback", body); err != nil {
			session.Stop(context.Background())
			return nil, fmt.Errorf("cursor SetToolCallback: %w", err)
		}
	}
	return session, nil
}

func (r *cursorRunner) toolSelection(request StageRequest) cursorToolSelection {
	if !r.customTools.empty() {
		return resolveToolSelection(r.customTools, request.AllowedCommands)
	}
	return resolveToolSelection(cursorStageTools(request.Stage), request.AllowedCommands)
}

func (r *cursorRunner) createAgent(ctx context.Context, request StageRequest) (string, error) {
	body := map[string]any{"options": r.agentOptions(request)}
	data, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	resp, err := r.connectUnary(ctx, "/sdk.v1.SdkAgentService/CreateAgent", data)
	if err != nil {
		return "", err
	}
	var result struct {
		AgentID string `json:"agentId"`
	}
	if err := json.Unmarshal(resp, &result); err != nil {
		return "", fmt.Errorf("parse CreateAgent response: %w", err)
	}
	if result.AgentID == "" {
		return "", fmt.Errorf("CreateAgent returned no agent ID")
	}
	return result.AgentID, nil
}

func (r *cursorRunner) resumeAgent(ctx context.Context, agentID string, request StageRequest) error {
	body := map[string]any{
		"agentId": agentID,
		"options": r.agentOptions(request),
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	_, err = r.connectUnary(ctx, "/sdk.v1.SdkAgentService/ResumeAgent", data)
	return err
}

func (r *cursorRunner) send(ctx context.Context, agentID, message string, request StageRequest) (Turn, error) {
	body := map[string]any{
		"agentId": agentID,
		"message": map[string]any{"text": message},
		"options": map[string]any{
			"apiKey": r.token,
			"model":  r.modelSpec(request),
		},
	}

	data, err := json.Marshal(body)
	if err != nil {
		return Turn{}, err
	}

	frames, transcript, cancelled, err := r.connectStream(ctx, "/sdk.v1.SdkAgentService/Send", data, request, agentID)
	if err != nil {
		return Turn{}, fmt.Errorf("cursor Send: %w", err)
	}

	parsed, err := parseCursorStream(frames)
	parsed.Transcript = transcript
	if err != nil {
		return parsed.Turn, fmt.Errorf("cursor Send stream: %w", err)
	}

	if cancelled {
		return parsed.Turn, fmt.Errorf("the runner stopped at the spending cap: %w", ErrBudgetStop)
	}

	switch parsed.Status {
	case "RUN_LIFECYCLE_STATUS_FINISHED":
		if parsed.Usage == (Usage{}) ||
			parsed.Usage.Input < 0 || parsed.Usage.Output < 0 ||
			parsed.Usage.CacheRead < 0 || parsed.Usage.CacheCreation < 0 {
			return parsed.Turn, fmt.Errorf("cursor result has missing or invalid usage")
		}
		return parsed.Turn, nil
	case "RUN_LIFECYCLE_STATUS_ERROR":
		msg := parsed.Text
		if msg == "" {
			msg = "unknown error"
		}
		return parsed.Turn, fmt.Errorf("cursor turn failed: %s", msg)
	case "RUN_LIFECYCLE_STATUS_CANCELLED":
		return parsed.Turn, fmt.Errorf("cursor turn cancelled")
	default:
		return parsed.Turn, fmt.Errorf("cursor turn ended with status %q", parsed.Status)
	}
}

func (r *cursorRunner) price(request StageRequest, usage Usage) (float64, error) {
	if r.priceUsage != nil {
		return r.priceUsage(request.Cloud.Model, request.Cloud.Fast, usage)
	}
	return cursorUsageCost(request.Cloud.Model, request.Cloud.Fast, usage)
}

func (r *cursorRunner) modelSpec(request StageRequest) map[string]any {
	spec := map[string]any{"id": request.Cloud.Model}
	if request.Cloud.Fast {
		spec["params"] = []map[string]string{{"id": "fast", "value": "true"}}
	}
	return spec
}

func cursorDisallowedTools() []string {
	return []string{
		"shell", "task", "webSearch", "webFetch", "askQuestion",
		"execute", "delete", "mcpAuth", "computerUse",
		"generateImage", "generateVideo",
	}
}

func (r *cursorRunner) getVersion(ctx context.Context) (bridgeVersionInfo, error) {
	data, err := r.connectUnary(ctx, "/sdk.v1.SdkBridgeControlService/GetVersion", []byte(`{}`))
	if err != nil {
		return bridgeVersionInfo{}, err
	}
	var ver bridgeVersionInfo
	if err := json.Unmarshal(data, &ver); err != nil {
		return bridgeVersionInfo{}, fmt.Errorf("parse GetVersion: %w", err)
	}
	return ver, nil
}

func (r *cursorRunner) me(ctx context.Context, apiKey string) error {
	body, err := json.Marshal(map[string]any{"options": map[string]any{"apiKey": apiKey}})
	if err != nil {
		return err
	}
	_, err = r.connectUnary(ctx, "/sdk.v1.SdkCursorService/Me", body)
	if err != nil && connectHTTPUnauthorized(err) {
		return fmt.Errorf("%w: %v", errCursorUnauthorized, err)
	}
	return err
}

func connectHTTPUnauthorized(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "401") ||
		strings.Contains(msg, "403") ||
		strings.Contains(strings.ToLower(msg), "unauthorized") ||
		strings.Contains(strings.ToLower(msg), "forbidden")
}

func (r *cursorRunner) listModels(ctx context.Context, apiKey string) ([]bridgeModel, error) {
	body, err := json.Marshal(map[string]any{"options": map[string]any{"apiKey": apiKey}})
	if err != nil {
		return nil, err
	}
	data, err := r.connectUnary(ctx, "/sdk.v1.SdkCursorService/ListModels", body)
	if err != nil {
		return nil, err
	}
	var result struct {
		Items []bridgeModel `json:"items"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("parse ListModels: %w", err)
	}
	return result.Items, nil
}

func (r *cursorRunner) cancelRun(ctx context.Context, runID string) error {
	body, err := json.Marshal(map[string]any{"runId": runID})
	if err != nil {
		return err
	}
	_, err = r.connectUnary(ctx, "/sdk.v1.SdkAgentService/CancelRun", body)
	return err
}

// connectUnary makes a Connect unary POST and returns the response body.
func (r *cursorRunner) connectUnary(ctx context.Context, path string, body []byte) ([]byte, error) {
	url := strings.TrimSuffix(r.baseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	if r.bridgeAuth != "" {
		req.Header.Set("Authorization", "Bearer "+r.bridgeAuth)
	}

	resp, err := r.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("connect %s: %s: %s", path, resp.Status, string(data))
	}
	return data, nil
}

func (r *cursorRunner) client() *http.Client {
	if r != nil && r.httpClient != nil {
		return r.httpClient
	}
	return http.DefaultClient
}

// frameConnectJSON wraps a JSON body in one Connect envelope (flag 0x00 +
// big-endian length + payload), as required for application/connect+json
// request streams.
func frameConnectJSON(body []byte) []byte {
	framed := make([]byte, 5+len(body))
	framed[0] = 0x00
	binary.BigEndian.PutUint32(framed[1:5], uint32(len(body)))
	copy(framed[5:], body)
	return framed
}

// connectStream makes a Connect streaming POST and returns the parsed frames.
// When MaxBudgetUSD is set, cumulative priced usage triggers CancelRun and
// cancelled is true once the stream ends.
func (r *cursorRunner) connectStream(ctx context.Context, path string, body []byte, request StageRequest, agentID string) ([]json.RawMessage, []byte, bool, error) {
	url := strings.TrimSuffix(r.baseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(frameConnectJSON(body)))
	if err != nil {
		return nil, nil, false, err
	}
	req.Header.Set("Content-Type", "application/connect+json")
	req.Header.Set("Connect-Protocol-Version", "1")
	if r.bridgeAuth != "" {
		req.Header.Set("Authorization", "Bearer "+r.bridgeAuth)
	}

	resp, err := r.client().Do(req)
	if err != nil {
		return nil, nil, false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, nil, false, fmt.Errorf("connect stream %s: %s: %s", path, resp.Status, string(errBody))
	}

	var frames []json.RawMessage
	var transcript bytes.Buffer
	var runID string
	var cancelled bool

	reader := io.LimitReader(resp.Body, 64<<20)
	for {
		var flags byte
		if err := binary.Read(reader, binary.BigEndian, &flags); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return frames, transcript.Bytes(), cancelled, fmt.Errorf("read frame flag: %w", err)
		}

		var length uint32
		if err := binary.Read(reader, binary.BigEndian, &length); err != nil {
			return frames, transcript.Bytes(), cancelled, fmt.Errorf("read frame length: %w", err)
		}

		if length > 16<<20 {
			return frames, transcript.Bytes(), cancelled, fmt.Errorf("frame too large: %d bytes", length)
		}

		payload := make([]byte, length)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return frames, transcript.Bytes(), cancelled, fmt.Errorf("read frame payload: %w", err)
		}

		transcript.Write(payload)
		transcript.WriteByte('\n')

		if flags == 0x02 {
			break
		}
		if flags != 0x00 {
			continue
		}

		raw := json.RawMessage(payload)
		frames = append(frames, raw)

		if id := cursorFrameRunID(raw); id != "" {
			runID = id
		}

		if cancelled || request.MaxBudgetUSD <= 0 || runID == "" {
			continue
		}
		usage, ok := cursorFrameUsage(raw)
		if !ok {
			continue
		}
		cost, err := r.price(request, usage)
		if err != nil {
			return frames, transcript.Bytes(), false, fmt.Errorf("cannot enforce spending cap: %w", err)
		}
		if cost < request.MaxBudgetUSD {
			continue
		}
		if err := r.cancelRun(ctx, runID); err != nil {
			return frames, transcript.Bytes(), false, fmt.Errorf("cursor CancelRun: %w", err)
		}
		cancelled = true
		_ = agentID
	}

	return frames, transcript.Bytes(), cancelled, nil
}

func cursorFrameRunID(raw json.RawMessage) string {
	var frame struct {
		SDKMessage *struct {
			Message json.RawMessage `json:"message"`
		} `json:"sdkMessage"`
		Result *struct {
			RunID string `json:"runId"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &frame); err != nil {
		return ""
	}
	if frame.Result != nil && frame.Result.RunID != "" {
		return frame.Result.RunID
	}
	if frame.SDKMessage == nil {
		return ""
	}
	var msg struct {
		RunID string `json:"run_id"`
	}
	_ = json.Unmarshal(frame.SDKMessage.Message, &msg)
	return msg.RunID
}

func cursorFrameUsage(raw json.RawMessage) (Usage, bool) {
	var frame cursorStreamFrame
	if err := json.Unmarshal(raw, &frame); err != nil || frame.SDKMessage == nil || frame.SDKMessage.Type != "usage" {
		return Usage{}, false
	}
	var msg struct {
		Usage cursorUsage `json:"usage"`
	}
	if err := json.Unmarshal(frame.SDKMessage.Message, &msg); err != nil {
		return Usage{}, false
	}
	return msg.Usage.toUsage(), true
}
