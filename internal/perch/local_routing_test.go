package perch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDualLocalSlotsRouteByEndpointTier(t *testing.T) {
	generalM := &tierMeasurement{localMeasurement: localMeasurement{
		Model: "qwen36-35b", Context: 65536, Prefill: 160, Decode: 8, Tier: tierLight,
	}}
	coderM := &tierMeasurement{localMeasurement: localMeasurement{
		Model: "qwen3-coder-30b", Context: 131072, Prefill: 2000, Decode: 50, Tier: tierFull,
	}}
	state := runState{
		Tier: tierLight, Local: generalM,
		LocalEndpoints: map[string]*tierMeasurement{"general": generalM, "coder": coderM},
	}
	lr := dualSlotLocalRun(&state, generalM, coderM)

	small := &Prompt{Chars: 300, MaxTokens: 64}
	if r := route(Call{Stage: "rate", Prompt: small}, lr.routing()); r.Slot != routeLocal || !r.Short {
		t.Fatalf("want a Local short rating on general, got %+v", r)
	}
	if r := route(Call{Stage: "implement", Ticket: "01", Difficulty: "easy"}, lr.routingImplement()); r.Slot != routeLocal {
		t.Fatalf("want easy implement on coder Local, got %+v", r)
	}
	if r := route(Call{Stage: "plan"}, lr.routing()); r.Slot != "workhorse" {
		t.Fatalf("want plan on workhorse on light general, got %+v", r)
	}
	if r := route(Call{Stage: "implement", Ticket: "01", Difficulty: "easy"}, lr.routing()); r.Slot != "workhorse" {
		t.Fatalf("want easy implement gated by general light Tier to workhorse, got %+v", r)
	}

	config := machineConfig{Local: &localConfig{}}
	ledger := newLedger(&state, t.TempDir(), func(string) string { return "" }, config, 0, WallClock{}, nil)
	report := ledger.Report(Scope{}).Lines
	for _, want := range []string{"Local endpoint Tiers:", "  coder: Tier full", "  general: Tier light"} {
		if !strings.Contains(report, want) {
			t.Fatalf("report missing %q:\n%s", want, report)
		}
	}
}

func TestLosingOneLocalEndpointRoutesOnlyItsSlots(t *testing.T) {
	generalSrv, general := newTierHTTPServer(t, "qwen36-35b", 65536)
	coderSrv, coder := newTierHTTPServer(t, "qwen3-coder-30b", 131072)
	generalM := &tierMeasurement{localMeasurement: localMeasurement{
		URL: generalSrv.URL, Model: "qwen36-35b", Context: 65536, Prefill: 160, Decode: 8, Tier: tierLight,
	}}
	coderM := &tierMeasurement{localMeasurement: localMeasurement{
		URL: coderSrv.URL, Model: "qwen3-coder-30b", Context: 131072, Prefill: 2000, Decode: 50, Tier: tierFull,
	}}
	state := runState{
		Tier: tierLight, Local: generalM,
		LocalEndpoints: map[string]*tierMeasurement{"general": generalM, "coder": coderM},
	}
	terminal := &scriptedTerminal{}
	clock := &ledgerClock{now: time.Unix(0, 0)}
	lr := dualSlotLocalRun(&state, generalM, coderM)
	lr.terminal, lr.redact = terminal, func(s string) string { return s }
	for name, h := range map[string]*tierHTTP{"general": general, "coder": coder} {
		ep := lr.byName[name]
		ep.adapter, ep.terminal, ep.clock, ep.redact = h, terminal, clock, func(s string) string { return s }
	}

	coder.lost = errors.New("engine down")
	r := route(Call{Stage: "implement", Ticket: "01", Difficulty: "easy"}, lr.routingImplement())
	a, err := newStages(nil, newLedger(&state, t.TempDir(), func(string) string { return "" }, machineConfig{}, 0, clock, nil),
		lr, machineConfig{}, StageRequest{}, Options{Terminal: terminal}, func(string) string { return "" }).
		Attempt(context.Background(), r, Skill{Stage: "implement", Ticket: "01"})
	if err != nil || a.Outcome != Unavailable {
		t.Fatalf("want implement Unavailable when coder is lost, got %v %v", a.Outcome, err)
	}
	if !strings.Contains(terminal.output.String(), `Local endpoint "coder" became unavailable`) {
		t.Fatalf("want a coder-only loss notice, got:\n%s", terminal.output.String())
	}
	if state.LocalEndpoints["general"].Unavailable != "" {
		t.Fatal("general endpoint should stay available")
	}
	r = route(Call{Stage: "implement", Ticket: "01", Difficulty: "easy"}, lr.routingImplement())
	if r.Slot != "workhorse" {
		t.Fatalf("want easy Tickets on workhorse after coder loss, got %+v", r)
	}
	if len(state.Escalations) != 0 {
		t.Fatalf("want no Escalation on endpoint loss, got %+v", state.Escalations)
	}

	runner := &fakeRunner{t: t, clock: clock, answers: []answer{says("easy: one module")}}
	reply, err := newStages(runner, newLedger(&state, t.TempDir(), func(string) string { return "" }, machineConfig{}, 0, clock, nil),
		lr, machineConfig{}, StageRequest{Directory: t.TempDir()}, Options{Terminal: terminal, Clock: clock}, func(string) string { return "" }).
		Short(context.Background(), ratingCall())
	if err != nil || reply != "easy: one module" {
		t.Fatalf("want general Local rating still working, got %q, %v", reply, err)
	}
}

func dualSlotLocalRun(state *runState, generalM, coderM *tierMeasurement) *localRun {
	binding := localSlotBinding{Endpoint: "general", Model: "qwen36-35b"}
	coderBinding := localSlotBinding{Endpoint: "coder", Model: "qwen3-coder-30b"}
	lr := &localRun{
		general: binding, coder: coderBinding, state: state,
		byName: map[string]*localEndpoint{},
	}
	lr.byName["general"] = &localEndpoint{
		name: "general", config: &localConfig{URL: generalM.URL, TimeBudget: duration{time.Minute}}, state: state, run: lr,
	}
	lr.byName["coder"] = &localEndpoint{
		name: "coder", config: &localConfig{URL: coderM.URL, TimeBudget: duration{time.Minute}}, state: state, run: lr,
	}
	return lr
}

type tierHTTP struct {
	model   string
	context int
	lost    error
}

func (h *tierHTTP) hold(context.Context, *localMeasurement) (func(), error) {
	if h.lost != nil {
		return nil, h.lost
	}
	return func() {}, nil
}

func (h *tierHTTP) probe(context.Context, *localMeasurement) error { return nil }

func newTierHTTPServer(t *testing.T, model string, context int) (*httptest.Server, *tierHTTP) {
	t.Helper()
	h := &tierHTTP{model: model, context: context}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			fmt.Fprint(w, `{"status":"ok"}`)
		case "/v1/models":
			fmt.Fprintf(w, `{"object":"list","data":[{"id":%q,"context_length":%d,"max_model_len":%d}]}`, model, context, context)
		case "/v1/messages":
			fmt.Fprintf(w, `{"content":[{"type":"text","text":"easy: one module"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, h
}
