package perch_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

// steppedClock is the Clock a fake Local endpoint advances by the time its
// scripted speeds say a call takes, so speeds and deadlines are measured
// without waiting.
type steppedClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *steppedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *steppedClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// colibri is a fake `coli serve`: /health, /v1/models and /v1/messages with
// scripted prefill and decode speed, context length, served model id and
// replies. A prompt counts one token per four characters.
type colibri struct {
	t       *testing.T
	url     string
	close   func()
	pid     int
	clock   *steppedClock
	model   string
	context int
	prefill float64
	decode  float64
	health  int
	apiKey  string
	// redirect sends every request to another address.
	redirect string
	// loaded, when set, says whether the model has loaded; until then every
	// request is answered 503.
	loaded func() bool
	// reply answers a prompt that is not a benchmark; nil fills max_tokens.
	reply func(prompt string) (text string, extra time.Duration, status int)

	mu       sync.Mutex
	messages []colibriMessage
	keys     []string
}

type colibriMessage struct {
	Prompt    string
	MaxTokens int
	Thinking  string
}

func newColibri(t *testing.T, clock *steppedClock) *colibri {
	t.Helper()
	c := &colibri{t: t, clock: clock, model: "qwen36-35b", context: 65536, prefill: 160, decode: 8}
	server := httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(server.Close)
	c.url, c.close = server.URL, server.Close
	return c
}

func (c *colibri) serve(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.keys = append(c.keys, r.Header.Get("x-api-key"))
	c.mu.Unlock()
	if c.loaded != nil && !c.loaded() {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"status":"loading"}`)
		return
	}
	if c.redirect != "" {
		http.Redirect(w, r, c.redirect+r.URL.Path, http.StatusTemporaryRedirect)
		return
	}
	if r.URL.Path == "/health" {
		if c.health != 0 {
			w.WriteHeader(c.health)
			fmt.Fprint(w, `{"status":"engine_down"}`)
			return
		}
		fmt.Fprint(w, `{"status":"ok"}`)
		return
	}
	if c.apiKey != "" && r.Header.Get("x-api-key") != c.apiKey {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"type":"error","error":{"type":"authentication_error","message":"Invalid or missing API key."}}`)
		return
	}
	switch r.URL.Path {
	case "/v1/models":
		entry := map[string]any{"id": c.model, "object": "model", "owned_by": "colibri"}
		if c.context > 0 {
			entry["context_length"] = c.context
			entry["max_model_len"] = c.context
		}
		json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []any{entry}})
	case "/v1/messages":
		var body struct {
			MaxTokens int `json:"max_tokens"`
			Messages  []struct {
				Content string `json:"content"`
			} `json:"messages"`
			Thinking struct {
				Type string `json:"type"`
			} `json:"thinking"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 1 || body.MaxTokens < 1 {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		prompt := body.Messages[0].Content
		c.mu.Lock()
		c.messages = append(c.messages, colibriMessage{Prompt: prompt, MaxTokens: body.MaxTokens, Thinking: body.Thinking.Type})
		c.mu.Unlock()
		input := len(prompt) / 4
		text, output, extra := strings.TrimSpace(strings.Repeat("7 ", body.MaxTokens)), body.MaxTokens, time.Duration(0)
		if c.reply != nil && !strings.Contains(prompt, "benchmark") {
			var status int
			text, extra, status = c.reply(prompt)
			if status != 0 {
				w.WriteHeader(status)
				fmt.Fprint(w, `{"type":"error","error":{"type":"overloaded_error","message":"engine down"}}`)
				return
			}
			output = len(text)/4 + 1
		}
		stop := "end_turn"
		if output >= body.MaxTokens {
			stop, output = "max_tokens", body.MaxTokens
			text = text[:min(len(text), 4*body.MaxTokens)]
		}
		seconds := float64(input)/c.prefill + float64(output)/c.decode
		c.clock.Advance(time.Duration(seconds*float64(time.Second)) + extra)
		json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_fixture", "type": "message", "role": "assistant", "model": c.model,
			"content":     []any{map[string]any{"type": "text", "text": text}},
			"stop_reason": stop, "usage": map[string]any{"input_tokens": input, "output_tokens": output},
		})
	default:
		http.NotFound(w, r)
	}
}

func (c *colibri) calls() []colibriMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]colibriMessage(nil), c.messages...)
}

// useLocal adds an external Local endpoint to the machine config.
func useLocal(t *testing.T, config, url, extra string) {
	t.Helper()
	data := read(t, config)
	write(t, config, data+fmt.Sprintf("[local]\nmode = \"external\"\nurl = %q\n%s", url, extra))
}

func machineState(t *testing.T, home string) map[string]any {
	t.Helper()
	var state map[string]any
	if err := json.Unmarshal([]byte(read(t, filepath.Join(home, ".local/state/perch/local-endpoint.json"))), &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestInitMeasuresTheExternalLocalEndpointAndAssignsTheTier(t *testing.T) {
	m := newMachine(t)
	m.installClaude("2.1.332")
	clock := &steppedClock{now: time.Unix(100, 0)}
	m.clock = clock
	endpoint := newColibri(t, clock)
	useLocal(t, m.config, endpoint.url, "")

	err := m.init()

	if err != nil {
		t.Fatal(err)
	}
	want := "Local endpoint: " + endpoint.url + " serves qwen36-35b with a 65536-token context; prefill 160 tok/s, decode 8.0 tok/s: Tier light."
	if !strings.Contains(m.terminal.output.String(), want) {
		t.Fatalf("missing %q in:\n%s", want, m.terminal.output.String())
	}
	calls := endpoint.calls()
	if len(calls) == 0 || len(calls[0].Prompt) < 30000 {
		t.Fatalf("want a benchmark of about 8k tokens, got %d calls", len(calls))
	}
	for _, call := range calls {
		if call.Thinking != "disabled" {
			t.Fatalf("benchmark call did not disable thinking: %+v", call.Thinking)
		}
	}
	if state := machineState(t, m.home); state["tier"] != "light" || state["url"] != endpoint.url || state["model"] != "qwen36-35b" {
		t.Fatalf("Tier not saved in machine state: %v", state)
	}
	if _, err := os.Stat(filepath.Join(m.home, ".config/perch")); err == nil {
		t.Fatal("the measured Tier was written to the config directory")
	}
}

func TestInitRemeasuresOnlyWhenTheEndpointChangesOrWhenAsked(t *testing.T) {
	m := newMachine(t)
	m.installClaude("2.1.332")
	clock := &steppedClock{now: time.Unix(100, 0)}
	m.clock = clock
	first := newColibri(t, clock)
	config := read(t, m.config)
	useLocal(t, m.config, first.url, "")
	if err := m.init(); err != nil {
		t.Fatal(err)
	}
	measured := len(first.calls())

	first.decode = 40
	if err := m.init(); err != nil {
		t.Fatal(err)
	}
	if len(first.calls()) != measured || !strings.Contains(m.terminal.output.String(), "decode 8.0 tok/s: Tier light. Measured earlier") {
		t.Fatalf("an unchanged endpoint was measured again:\n%s", m.terminal.output.String())
	}

	if err := m.init("--remeasure"); err != nil {
		t.Fatal(err)
	}
	if len(first.calls()) != 2*measured || machineState(t, m.home)["decode_tokens_per_second"] != 40.0 {
		t.Fatalf("--remeasure did not measure again: %d calls, state %v", len(first.calls()), machineState(t, m.home))
	}

	second := newColibri(t, clock)
	second.prefill, second.decode = 2000, 50
	write(t, m.config, config)
	useLocal(t, m.config, second.url, "")
	if err := m.init(); err != nil {
		t.Fatal(err)
	}
	if len(second.calls()) != measured || machineState(t, m.home)["url"] != second.url {
		t.Fatalf("a changed endpoint was not measured: %d calls", len(second.calls()))
	}
	if !strings.Contains(m.terminal.output.String(), second.url+" serves qwen36-35b with a 65536-token context; prefill 2000 tok/s, decode 50.0 tok/s: Tier full.") {
		t.Fatalf("missing the new endpoint's Tier:\n%s", m.terminal.output.String())
	}
}

func TestInitAssignsTheTierFromMeasuredSpeedAgainstTheThresholds(t *testing.T) {
	for _, tt := range []struct {
		name            string
		prefill, decode float64
		context         int
		thresholds      string
		want            string
	}{
		{"slow decode", 160, 4, 65536, "", "Tier cloud-only."},
		{"laptop", 160, 8, 65536, "", "Tier light."},
		{"fast but small context", 2000, 50, 32768, "", "Tier light."},
		{"fast with one token under 64k", 2000, 50, 65535, "", "Tier light."},
		{"fast with exactly 64k", 2000, 50, 65536, "", "Tier full."},
		{"no reported context", 2000, 50, 0, "", "with an unreported context; prefill 2000 tok/s, decode 50.0 tok/s: Tier light."},
		{"slow prefill", 500, 50, 131072, "", "Tier light."},
		{"discrete GPU", 2000, 50, 131072, "", "Tier full."},
		{"configured thresholds", 900, 20, 32768, "[local.thresholds]\nlight_min_decode = 25\n", "Tier cloud-only."},
		{"configured full Tier", 900, 20, 32768, "[local.thresholds]\nfull_min_prefill = 800\nfull_min_decode = 15\nfull_min_context = 32768\n", "Tier full."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newMachine(t)
			m.installClaude("2.1.332")
			clock := &steppedClock{now: time.Unix(100, 0)}
			m.clock = clock
			endpoint := newColibri(t, clock)
			endpoint.prefill, endpoint.decode, endpoint.context = tt.prefill, tt.decode, tt.context
			useLocal(t, m.config, endpoint.url, tt.thresholds)

			if err := m.init(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(m.terminal.output.String(), tt.want) {
				t.Fatalf("want %q in:\n%s", tt.want, m.terminal.output.String())
			}
		})
	}
}

func TestInitTreatsAnEndpointFailingTheIdentityCheckAsUnavailable(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup func(*colibri)
		want  string
	}{
		{"unhealthy", func(c *colibri) { c.health = http.StatusServiceUnavailable }, "/health answered 503"},
		{"model outside the allowlist", func(c *colibri) { c.model = "llama-3.3-70b-colibri" }, "lists no allowlisted model (served: llama-3.3-70b-colibri)"},
		{"wrong API key", func(c *colibri) { c.apiKey = "a-different-key" }, "/v1/models answered 401"},
		{"redirect elsewhere", func(c *colibri) {
			elsewhere := newColibri(c.t, c.clock)
			c.redirect = elsewhere.url
			c.t.Cleanup(func() {
				elsewhere.mu.Lock()
				defer elsewhere.mu.Unlock()
				if len(elsewhere.keys) != 0 {
					c.t.Error("followed a redirect away from the configured endpoint")
				}
			})
		}, "/health answered 307"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newMachine(t)
			m.installClaude("2.1.332")
			clock := &steppedClock{now: time.Unix(100, 0)}
			m.clock = clock
			endpoint := newColibri(t, clock)
			tt.setup(endpoint)
			useLocal(t, m.config, endpoint.url, "")

			err := m.init()

			if err != nil {
				t.Fatalf("an unavailable Local endpoint must not fail perch init: %v", err)
			}
			want := "Local endpoint: " + endpoint.url + " is unavailable ("
			if out := m.terminal.output.String(); !strings.Contains(out, want) || !strings.Contains(out, tt.want) ||
				!strings.Contains(out, "Tier cloud-only.") {
				t.Fatalf("want %q and %q in:\n%s", want, tt.want, out)
			}
			if calls := endpoint.calls(); len(calls) != 0 {
				t.Fatalf("sent %d prompts to an unavailable endpoint", len(calls))
			}
			if _, err := os.Stat(filepath.Join(m.home, ".local/state/perch/local-endpoint.json")); !os.IsNotExist(err) {
				t.Fatal("saved a Tier for an unavailable endpoint")
			}
		})
	}
}

func TestInitSendsTheLocalAPIKeyFromItsEnvironmentVariableOnly(t *testing.T) {
	m := newMachine(t)
	m.installClaude("2.1.332")
	clock := &steppedClock{now: time.Unix(100, 0)}
	m.clock = clock
	endpoint := newColibri(t, clock)
	secret := "coli-private-value-1234"
	endpoint.apiKey = secret
	t.Setenv("LAN_COLI", secret)
	useLocal(t, m.config, endpoint.url, "api_key_env = \"LAN_COLI\"\n")

	if err := m.init(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.terminal.output.String(), "Tier light.") {
		t.Fatalf("the key was not accepted:\n%s", m.terminal.output.String())
	}
	for _, key := range endpoint.keys {
		if key != secret {
			t.Fatalf("a request went without the configured key: %q", key)
		}
	}
	if strings.Contains(m.terminal.output.String(), secret) || strings.Contains(read(t, filepath.Join(m.home, ".local/state/perch/local-endpoint.json")), secret) ||
		strings.Contains(read(t, m.config), secret) {
		t.Fatal("the Local API key was written out")
	}

	t.Setenv("LAN_COLI", "")
	m.terminal.output.Reset()
	if err := m.init(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.terminal.output.String(), "unavailable (local.api_key_env LAN_COLI is empty)") {
		t.Fatalf("an empty key variable was not reported:\n%s", m.terminal.output.String())
	}
}

type localRun struct {
	project  string
	runner   *planRunner
	terminal *scriptedTerminal
	endpoint *colibri
	clock    *steppedClock
	err      error
}

// newLocalProject is a Project whose machine config prices the workhorse
// slot and points at a fake external Local endpoint.
// skillsFixture holds the sections of the pinned Skills that Local short
// calls read.
func skillsFixture(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../../testdata/fixtures/skills")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func newLocalProject(t *testing.T, extra string) (string, string, *colibri, *steppedClock) {
	t.Helper()
	project, config := newPlanProject(t)
	write(t, config, "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_TEST_API_KEY\"\n"+
		"[slots.frontier]\nmodel = \"claude-opus-5-5\"\n[slots.workhorse]\nmodel = \"claude-sonnet-5-5\"\ninput_price = 3\noutput_price = 15\n"+
		"[slots.fast]\nmodel = \"claude-haiku-5-5\"\n"+fmt.Sprintf("[skills]\ndirectory = %q\n", skillsFixture(t)))
	clock := &steppedClock{now: time.Unix(100, 0)}
	endpoint := newColibri(t, clock)
	useLocal(t, config, endpoint.url, extra)
	return project, config, endpoint, clock
}

func runLocalFeature(t *testing.T, extra string, tickets map[string]string, cloudRatings []string, reply func(string) (string, time.Duration, int)) localRun {
	t.Helper()
	project, config, endpoint, clock := newLocalProject(t, extra)
	endpoint.reply = localReplies{rate: reply}.reply
	return runFeature(t, project, config, endpoint, clock, tickets, cloudRatings)
}

func runFeature(t *testing.T, project, config string, endpoint *colibri, clock *steppedClock, tickets map[string]string, cloudRatings []string) localRun {
	t.Helper()
	runner := newPlanRunner(t, tickets, cloudRatings...)
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}
	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: clock, Forge: &recordingForge{t: t},
	})
	return localRun{project: project, runner: runner, terminal: terminal, endpoint: endpoint, clock: clock, err: err}
}

func ratings(calls []colibriMessage) []colibriMessage {
	var rated []colibriMessage
	for _, call := range calls {
		if strings.Contains(call.Prompt, "Rate this Ticket") {
			rated = append(rated, call)
		}
	}
	return rated
}

func rateByTitle(prompt string) (string, time.Duration, int) {
	if strings.Contains(prompt, "Per-client limiter") {
		return "easy: one module", 0, 0
	}
	return "hard: touches concurrency", 0, 0
}

func TestFeatureRatesTicketsWithLocalShortCallsOnTheLightTier(t *testing.T) {
	run := runLocalFeature(t, "", twoTickets(), nil, rateByTitle)

	if run.err != nil {
		t.Fatal(run.err)
	}
	if len(run.runner.rates) != 0 {
		t.Fatalf("rated on a Cloud slot on the light Tier: %+v", run.runner.rates)
	}
	rated := ratings(run.endpoint.calls())
	if len(rated) != 2 || !strings.Contains(rated[0].Prompt, "Per-client limiter") || !strings.Contains(rated[1].Prompt, "Apply the limiter") {
		t.Fatalf("want one Local rating call per Ticket, got %+v", rated)
	}
	for i, call := range rated {
		if !strings.Contains(call.Prompt, "The approved Spec, for the risks it flags:") {
			t.Fatalf("Local rating call %d can't see the Spec", i)
		}
	}
	issues := "perch/add-rate-limiting:.scratch/add-rate-limiting/issues/"
	if got := git(t, run.project, "show", issues+"01-limiter.md"); !strings.Contains(got, "**Rating:** easy — one module") {
		t.Fatalf("Local rating not checkpointed:\n%s", got)
	}
	if got := git(t, run.project, "show", issues+"02-wire-handler.md"); !strings.Contains(got, "**Rating:** hard — touches concurrency") {
		t.Fatalf("Local rating not checkpointed:\n%s", got)
	}
	var input, output int
	for _, call := range rated {
		input += len(call.Prompt) / 4
	}
	output = (len("easy: one module")/4 + 1) + (len("hard: touches concurrency")/4 + 1)
	// The Standards findings and the PR text are Local short calls too.
	runInput, runOutput := input, output+(len("## Standards\n\n"+localFindings)/4+1)+(len(localPR)/4+1)
	for _, kind := range []string{standardsPrompt, prPrompt} {
		for _, call := range localCalls(run.endpoint.calls(), kind) {
			runInput += len(call.Prompt) / 4
		}
	}
	out := run.terminal.output.String()
	for _, want := range []string{
		"Local endpoint: " + run.endpoint.url + " serves qwen36-35b with a 65536-token context; prefill 160 tok/s, decode 8.0 tok/s: Tier light.",
		fmt.Sprintf("rate: local qwen36-35b, 2 calls, %d input tokens, %d output tokens", input, output),
		fmt.Sprintf("Local endpoint: 4 calls, %d input tokens, %d output tokens.", runInput, runOutput),
		fmt.Sprintf("Avoided spend: $%.4f (Local tokens at workhorse rates)", float64(runInput)*3/1e6+float64(runOutput)*15/1e6),
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	runDir := filepath.Join(run.project, ".perch/runs/add-rate-limiting")
	var state struct {
		Tier  string
		Local struct {
			Model string
			Tier  string
		}
	}
	if err := json.Unmarshal([]byte(read(t, filepath.Join(runDir, "state.json"))), &state); err != nil {
		t.Fatal(err)
	}
	if state.Tier != "light" || state.Local.Model != "qwen36-35b" {
		t.Fatalf("the Run did not snapshot the Tier: %+v", state)
	}
	if transcript := read(t, filepath.Join(runDir, "rate-01.jsonl")); !strings.Contains(transcript, "Per-client limiter") || !strings.Contains(transcript, "easy: one module") {
		t.Fatalf("Local transcript not recorded:\n%s", transcript)
	}
}

func TestFeatureSendsARatingThatDoesNotFitToFast(t *testing.T) {
	for _, tt := range []struct {
		name, budget, padding string
		context               int
	}{
		// At 160 tok/s a 3 s budget holds 480 tokens, about 1,150 characters
		// after the safety margin.
		{"configured budget", "time_budget = \"3s\"\n", strings.Repeat("More detail. ", 120), 0},
		// The default 60 s holds 9,600 tokens: about 28,800 characters
		// without the safety margin and 23,000 with it.
		{"inside the safety margin", "", strings.Repeat("x", 24400), 0},
		// A 4,096-token context holds the 128-token reply and about 9,500
		// characters of prompt after the safety margin, well inside the 60 s
		// time budget.
		{"over the reported context", "", strings.Repeat("x", 16000), 4096},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tickets := twoTickets()
			tickets["02-wire-handler.md"] += tt.padding
			project, config, endpoint, clock := newLocalProject(t, tt.budget)
			if tt.context != 0 {
				endpoint.context = tt.context
			}
			endpoint.reply = localReplies{rate: rateByTitle}.reply
			run := runFeature(t, project, config, endpoint, clock, tickets, []string{"medium: several files"})

			if run.err != nil {
				t.Fatal(run.err)
			}
			rated := ratings(run.endpoint.calls())
			if len(rated) != 1 || !strings.Contains(rated[0].Prompt, "Per-client limiter") {
				t.Fatalf("want only the fitting Ticket rated Local, got %d Local ratings", len(rated))
			}
			if len(run.runner.rates) != 1 || run.runner.rates[0].Slot != "fast" || !strings.Contains(run.runner.rates[0].Prompt, "Apply the limiter") ||
				!strings.Contains(run.runner.rates[0].Prompt, tt.padding) {
				t.Fatalf("want the whole unfitting Ticket rated on fast, got %d fast ratings", len(run.runner.rates))
			}
			out := run.terminal.output.String()
			for _, want := range []string{"rate: local qwen36-35b, 1 call,", "rate: fast, 1 call,"} {
				if !strings.Contains(out, want) {
					t.Errorf("report lacks %q:\n%s", want, out)
				}
			}
			if escalated(out) {
				t.Fatalf("routing to fast up front was reported as an Escalation:\n%s", out)
			}
			if got := git(t, run.project, "show", "perch/add-rate-limiting:.scratch/add-rate-limiting/issues/02-wire-handler.md"); !strings.Contains(got, "**Rating:** medium — several files") {
				t.Fatalf("fast rating not checkpointed:\n%s", got)
			}
		})
	}
}

func TestFeatureEscalatesAFailedLocalRatingOnceToFast(t *testing.T) {
	for _, tt := range []struct {
		name      string
		local     func(string) (string, time.Duration, int)
		fast      string
		want      string
		reason    string
		escalated bool
	}{
		{"unparseable", func(string) (string, time.Duration, int) { return "It depends on how you look at it.", 0, 0 },
			"easy: small", "**Rating:** easy — small", "failed check: It depends on how you look at it.", true},
		{"deadline exceeded", func(string) (string, time.Duration, int) { return "easy: too late", 2 * time.Minute, 0 },
			"hard: concurrency", "**Rating:** hard — concurrency", "deadline of 1m16s exceeded", true},
		{"unparseable on fast too", func(string) (string, time.Duration, int) { return "No idea.", 0, 0 },
			"Still no idea.", "**Rating:** medium — unparseable rating, treated as medium", "failed check: No idea.", true},
		{"cut off at max_tokens", func(string) (string, time.Duration, int) { return "easy: " + strings.Repeat("one module ", 100), 0, 0 },
			"easy: small", "**Rating:** easy — small", "reply cut off at the 128-token limit", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tickets, _ := oneTicket("")
			run := runLocalFeature(t, "", tickets, []string{tt.fast}, tt.local)

			if run.err != nil {
				t.Fatal(run.err)
			}
			if len(ratings(run.endpoint.calls())) != 1 {
				t.Fatalf("want one Local rating call, got %d", len(ratings(run.endpoint.calls())))
			}
			if len(run.runner.rates) != 1 || run.runner.rates[0].Slot != "fast" || run.runner.rates[0].Cloud.Model != "claude-haiku-5-5" {
				t.Fatalf("want one Escalation to fast, got %+v", run.runner.rates)
			}
			if got := git(t, run.project, "show", "perch/add-rate-limiting:.scratch/add-rate-limiting/issues/01-limiter.md"); !strings.Contains(got, tt.want) {
				t.Fatalf("want %q committed:\n%s", tt.want, got)
			}
			out := run.terminal.output.String()
			want := "Escalation: rate Ticket 01 on the Local model: " + tt.reason + "; escalated to fast"
			if !strings.Contains(out, want) || !strings.Contains(out, "rate: local qwen36-35b, 1 call,") || !strings.Contains(out, "rate: fast, 1 call,") {
				t.Fatalf("report lacks %q or the per-route calls:\n%s", want, out)
			}
			if !regexp.MustCompile(`(?m)^rate  fast  1 call  .*  1 Escalation  `).MatchString(out) {
				t.Errorf("the run report's rate row lacks the Escalation:\n%s", out)
			}
			runDir := filepath.Join(run.project, ".perch/runs/add-rate-limiting")
			var state struct {
				Escalations []struct{ Stage, Ticket, Slot, Next string }
			}
			if err := json.Unmarshal([]byte(read(t, filepath.Join(runDir, "state.json"))), &state); err != nil {
				t.Fatal(err)
			}
			if len(state.Escalations) != 1 || state.Escalations[0].Stage != "rate" || state.Escalations[0].Slot != "local" || state.Escalations[0].Next != "fast" {
				t.Fatalf("Escalation not in the Run's ledger: %+v", state.Escalations)
			}
			for _, name := range []string{"rate-01.jsonl", "rate-01-fast.jsonl"} {
				if _, err := os.Stat(filepath.Join(runDir, name)); err != nil {
					t.Fatalf("missing transcript %s: %v", name, err)
				}
			}
		})
	}
}

func TestFeatureEscalatesALocalRatingTheEndpointRejectsAndKeepsLocalOn(t *testing.T) {
	run := runLocalFeature(t, "", twoTickets(), []string{"easy: small"}, func(prompt string) (string, time.Duration, int) {
		if strings.Contains(prompt, "Per-client limiter") {
			return "", 0, http.StatusBadRequest
		}
		return "hard: touches concurrency", 0, 0
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if rated := ratings(run.endpoint.calls()); len(rated) != 2 || !strings.Contains(rated[1].Prompt, "Apply the limiter") {
		t.Fatalf("want the next rating still sent Local, got %d Local ratings", len(rated))
	}
	if len(run.runner.rates) != 1 || run.runner.rates[0].Slot != "fast" || !strings.Contains(run.runner.rates[0].Prompt, "Per-client limiter") {
		t.Fatalf("want only the rejected rating on fast, got %q", slots(run.runner.rates))
	}
	out := run.terminal.output.String()
	if want := "Escalation: rate Ticket 01 on the Local model: /v1/messages answered 400 Bad Request; escalated to fast"; !strings.Contains(out, want) {
		t.Fatalf("report lacks %q:\n%s", want, out)
	}
	if strings.Contains(out, "became unavailable") {
		t.Fatalf("a rejected call turned the Local endpoint off:\n%s", out)
	}
	if got := git(t, run.project, "show", "perch/add-rate-limiting:.scratch/add-rate-limiting/issues/02-wire-handler.md"); !strings.Contains(got, "**Rating:** hard — touches concurrency") {
		t.Fatalf("Local rating not checkpointed:\n%s", got)
	}
}

func TestFeatureUsesTheCloudOnlyColumnWhenTheLocalEndpointIsUnavailable(t *testing.T) {
	t.Run("at the start of the Run", func(t *testing.T) {
		project, config, endpoint, clock := newLocalProject(t, "")
		endpoint.health = http.StatusServiceUnavailable
		runner := newPlanRunner(t, twoTickets(), "easy: small", "hard: concurrency")
		terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

		err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
			Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: clock, Forge: &recordingForge{t: t},
		})

		if err != nil {
			t.Fatal(err)
		}
		if calls := endpoint.calls(); len(calls) != 0 {
			t.Fatalf("sent %d prompts to an unavailable endpoint", len(calls))
		}
		if slots(runner.rates) != "fast,fast" {
			t.Fatalf("want both ratings on fast, got %q", slots(runner.rates))
		}
		out := terminal.output.String()
		if !strings.Contains(out, "is unavailable (/health answered 503 Service Unavailable); this Run uses the cloud-only Tier.") || escalated(out) {
			t.Fatalf("unavailability not reported as routing:\n%s", out)
		}
		if state := read(t, filepath.Join(project, ".perch/runs/add-rate-limiting/state.json")); !strings.Contains(state, `"tier":"cloud-only"`) {
			t.Fatalf("the Run did not snapshot the cloud-only Tier:\n%s", state)
		}
	})
	t.Run("measured too slow", func(t *testing.T) {
		project, config, endpoint, clock := newLocalProject(t, "")
		endpoint.decode = 3
		runner := newPlanRunner(t, twoTickets(), "easy: small", "hard: concurrency")
		terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

		err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
			Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: clock, Forge: &recordingForge{t: t},
		})

		if err != nil {
			t.Fatal(err)
		}
		if rated := ratings(endpoint.calls()); len(rated) != 0 || slots(runner.rates) != "fast,fast" {
			t.Fatalf("want both ratings on fast on the cloud-only Tier, got %d Local and %q", len(rated), slots(runner.rates))
		}
		if !strings.Contains(terminal.output.String(), "decode 3.0 tok/s: Tier cloud-only.") {
			t.Fatalf("missing the measured Tier:\n%s", terminal.output.String())
		}
	})
	t.Run("during the Run", func(t *testing.T) {
		run := runLocalFeature(t, "", twoTickets(), []string{"easy: small", "hard: concurrency"},
			func(string) (string, time.Duration, int) { return "", 0, http.StatusServiceUnavailable })

		if run.err != nil {
			t.Fatal(run.err)
		}
		if rated := ratings(run.endpoint.calls()); len(rated) != 1 {
			t.Fatalf("want the Local endpoint tried once, then left alone; got %d Local ratings", len(rated))
		}
		if slots(run.runner.rates) != "fast,fast" {
			t.Fatalf("want both ratings on fast, got %q", slots(run.runner.rates))
		}
		out := run.terminal.output.String()
		if !strings.Contains(out, "Local endpoint became unavailable (Local endpoint unavailable: /v1/messages answered 503 Service Unavailable); the rest of the Run uses the cloud-only Tier.") ||
			escalated(out) {
			t.Fatalf("unavailability not reported as routing:\n%s", out)
		}
		state := read(t, filepath.Join(run.project, ".perch/runs/add-rate-limiting/state.json"))
		if !strings.Contains(state, `"unavailable":"Local endpoint unavailable: /v1/messages answered 503 Service Unavailable"`) {
			t.Fatalf("unavailability not saved with the Run:\n%s", state)
		}
	})
}

func TestFeatureRejectsUnsupportedOrUnsafeLocalConfiguration(t *testing.T) {
	for _, tt := range []struct{ name, local, want string }{
		{"a URL for the managed colibri", "[local]\nurl = \"http://gpu-box:8000\"\n", `local.url and local.api_key_env are for local.mode = "external"`},
		{"a key for the managed colibri", "[local]\nmode = \"managed\"\napi_key_env = \"LAN_COLI\"\n", `local.url and local.api_key_env are for local.mode = "external"`},
		{"unknown mode", "[local]\nmode = \"lan\"\n", "local.mode must be managed or external"},
		{"credentials in the URL", "[local]\nmode = \"external\"\nurl = \"http://user:secret@gpu-box:8000\"\n", "local.url must be an http or https URL without credentials"},
		{"not HTTP", "[local]\nmode = \"external\"\nurl = \"gpu-box:8000\"\n", "local.url must be an http or https URL"},
		{"key value instead of a variable", "[local]\nmode = \"external\"\nurl = \"http://gpu-box:8000\"\napi_key_env = \"coli-key-value\"\n", "local.api_key_env must be an environment variable name"},
		{"unknown key", "[local]\nmode = \"external\"\nurl = \"http://gpu-box:8000\"\napi_key = \"x\"\n", "machine config"},
		{"bad time budget", "[local]\nmode = \"external\"\nurl = \"http://gpu-box:8000\"\ntime_budget = \"soon\"\n", "machine config"},
		{"negative price", "[slots.workhorse]\nmodel = \"claude-sonnet-5-5\"\ninput_price = -1\n", "slots.workhorse prices must not be negative"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			project, config := newProject(t, "true")
			write(t, config, read(t, config)+tt.local)
			runner := &replayRunner{t: t}
			err := perch.Execute(context.Background(), []string{"feature", "config"}, perch.Options{
				Directory: project, ConfigFile: config, Runner: runner,
				Terminal: &scriptedTerminal{answers: []string{"/approve"}}, Clock: fixedClock{}, Forge: &recordingForge{t: t},
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want %q, got %v", tt.want, err)
			}
			if len(runner.requests) != 0 {
				t.Fatal("a Stage ran with an invalid machine config")
			}
		})
	}
}

func TestFeatureRedactsLocalTranscripts(t *testing.T) {
	tickets, _ := oneTicket("")
	tickets["01-limiter.md"] += "\nConnect with password=ticket-private-value.\n"
	t.Setenv("LAN_COLI", "coli-private-value-5678")
	project, config, endpoint, clock := newLocalProject(t, "api_key_env = \"LAN_COLI\"\n")
	endpoint.apiKey = "coli-private-value-5678"
	endpoint.reply = func(string) (string, time.Duration, int) {
		return "easy: echoes coli-private-value-5678 and token=reply-private-value", 0, 0
	}
	runner := newPlanRunner(t, tickets)
	terminal := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: clock, Forge: &recordingForge{t: t},
	})

	if err != nil {
		t.Fatal(err)
	}
	if len(ratings(endpoint.calls())) != 1 {
		t.Fatal("the rating did not go to the Local endpoint")
	}
	runDir := filepath.Join(project, ".perch/runs/add-rate-limiting")
	transcript := read(t, filepath.Join(runDir, "rate-01.jsonl"))
	if !json.Valid([]byte(transcript)) || !strings.Contains(transcript, "Per-client limiter") {
		t.Fatalf("Local transcript is not the recorded exchange:\n%s", transcript)
	}
	for _, file := range []string{"rate-01.jsonl", "state.json"} {
		text := read(t, filepath.Join(runDir, file))
		for _, secret := range []string{"ticket-private-value", "reply-private-value", "coli-private-value-5678"} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s retained %s", file, secret)
			}
		}
	}
	if strings.Contains(terminal.output.String(), "coli-private-value-5678") {
		t.Fatal("the Local API key reached the terminal")
	}
}

// escalated reports whether output records an Escalation; the run report's
// "0 Escalations" counts don't.
func escalated(out string) bool {
	return regexp.MustCompile(`Escalation history|escalated to|\b[1-9][0-9]* Escalations?\b`).MatchString(out)
}

func TestResumeChecksTheExternalEndpointAgainstTheRunsSnapshot(t *testing.T) {
	project, config, endpoint, clock := newLocalProject(t, "")
	endpoint.reply = rateByTitle
	interrupted := &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve"}}
	if err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: newPlanRunner(t, twoTickets()), Terminal: interrupted, Clock: clock, Forge: &recordingForge{t: t},
	}); err == nil {
		t.Fatal("want the Run interrupted at spec approval")
	}
	before := len(endpoint.calls())
	endpoint.mu.Lock()
	endpoint.model = "qwen3-coder-30b"
	endpoint.mu.Unlock()
	runner := newPlanRunner(t, twoTickets(), "easy: small", "hard: concurrency")
	terminal := &scriptedTerminal{answers: []string{"discard", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"resume"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: clock, Forge: &recordingForge{t: t},
	})

	if err != nil {
		t.Fatal(err)
	}
	if after := len(endpoint.calls()); after != before {
		t.Fatalf("resumed Run sent %d prompts to an endpoint that now serves another model", after-before)
	}
	if slots(runner.rates) != "fast,fast" {
		t.Fatalf("want both ratings on fast, got %q", slots(runner.rates))
	}
	if !strings.Contains(terminal.output.String(), "now serves qwen3-coder-30b") {
		t.Fatalf("missing why the Local endpoint is unavailable:\n%s", terminal.output.String())
	}
}

func TestResumeUsesTheCloudOnlyTierWhenTheLocalEndpointWasRemoved(t *testing.T) {
	project, config, endpoint, clock := newLocalProject(t, "")
	endpoint.reply = rateByTitle
	withLocal := read(t, config)
	if err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: newPlanRunner(t, twoTickets()),
		Terminal: &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve"}}, Clock: clock, Forge: &recordingForge{t: t},
	}); err == nil {
		t.Fatal("want the Run interrupted at spec approval")
	}
	write(t, config, withLocal[:strings.Index(withLocal, "[local]")])
	runner := newPlanRunner(t, twoTickets(), "easy: small", "hard: concurrency")
	terminal := &scriptedTerminal{answers: []string{"discard", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"resume"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Terminal: terminal, Clock: clock, Forge: &recordingForge{t: t},
	})

	if err != nil {
		t.Fatal(err)
	}
	if slots(runner.rates) != "fast,fast" {
		t.Fatalf("want both ratings on fast, got %q", slots(runner.rates))
	}
	if !strings.Contains(terminal.output.String(), "the machine config no longer has a Local endpoint; this Run uses the cloud-only Tier") {
		t.Fatalf("missing why the Run uses the cloud-only Tier:\n%s", terminal.output.String())
	}
}
