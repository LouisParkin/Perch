package perch_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

// fakeColibri is the Colibri port. Start launches a fake `coli serve` on
// whatever port its test server gets, never colibri's configured 8000, so
// Perch must use the URL colibri reports.
type fakeColibri struct {
	t     *testing.T
	clock *steppedClock
	// script configures each server Start launches.
	script func(*colibri)

	mu      sync.Mutex
	server  *colibri
	started []*colibri
	nextPID int
	tokens  []string
	stops   []perch.ColibriServer
	events  []string
	// loading is how many reports after Start say the model is still loading.
	loading int
	// crashWhileLoading makes the server exit before its model loads.
	crashWhileLoading bool
	setups            []perch.ColibriSetup
	setupErr          error
	// stopErr fails stopping any colibri but the one Start launched.
	stopErr error
	// startGate, when set, holds the next Start until it is closed, after
	// telling starting.
	startGate, starting chan struct{}
	// statuses is told of each Status.
	statuses chan struct{}
}

func (f *fakeColibri) Setup(_ context.Context, setup perch.ColibriSetup) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setups = append(f.setups, setup)
	return f.setupErr
}

func (f *fakeColibri) setupCalls() []perch.ColibriSetup {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]perch.ColibriSetup(nil), f.setups...)
}

func newFakeColibri(t *testing.T, clock *steppedClock) *fakeColibri {
	return &fakeColibri{t: t, clock: clock, nextPID: 4100}
}

func (f *fakeColibri) Start(_ context.Context, token string) (perch.ColibriServer, error) {
	f.mu.Lock()
	gate := f.startGate
	f.startGate = nil
	f.mu.Unlock()
	if gate != nil {
		f.starting <- struct{}{}
		<-gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, token)
	f.events = append(f.events, "start")
	if f.server == nil {
		f.server = newColibri(f.t, f.clock)
		f.server.apiKey = token
		if f.script != nil {
			f.script(f.server)
		}
		f.nextPID++
		f.server.pid = f.nextPID
		f.started = append(f.started, f.server)
	}
	if f.crashWhileLoading {
		return perch.ColibriServer{State: "loading", PID: f.server.pid, URL: f.server.url}, nil
	}
	return f.status(), nil
}

func (f *fakeColibri) Status(context.Context) (perch.ColibriServer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.statuses != nil {
		select {
		case f.statuses <- struct{}{}:
		default:
		}
	}
	return f.status(), nil
}

func (f *fakeColibri) status() perch.ColibriServer {
	if f.server == nil {
		return perch.ColibriServer{State: "stopped"}
	}
	if f.crashWhileLoading {
		return perch.ColibriServer{State: "stopped", URL: f.server.url}
	}
	state := "ready"
	if f.loading > 0 {
		f.loading--
		state = "loading"
	}
	return perch.ColibriServer{State: state, PID: f.server.pid, URL: f.server.url}
}

func (f *fakeColibri) Stop(ctx context.Context, server perch.ColibriServer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, server)
	f.events = append(f.events, fmt.Sprintf("stop %d", server.PID))
	if f.stopErr != nil && (f.server == nil || f.server.pid != server.PID) {
		return f.stopErr
	}
	if f.server != nil && f.server.pid == server.PID {
		f.server.close()
		f.server = nil
	}
	return nil
}

func (f *fakeColibri) running() *colibri {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.server
}

// managedMachine is a Project whose machine config has a [local] table
// without a mode: the managed Local endpoint.
type managedMachine struct {
	t        *testing.T
	project  string
	config   string
	clock    *steppedClock
	colibri  *fakeColibri
	tickets  map[string]string
	runner   func(*planRunner)
	terminal *scriptedTerminal
}

func newManagedMachine(t *testing.T, local string) *managedMachine {
	t.Helper()
	project, config := newPlanProject(t)
	write(t, config, read(t, config)+"[local]\n"+local)
	clock := &steppedClock{now: time.Unix(100, 0)}
	fake := newFakeColibri(t, clock)
	fake.script = func(c *colibri) { c.reply = rateByTitle }
	return &managedMachine{t: t, project: project, config: config, clock: clock, colibri: fake, tickets: twoTickets()}
}

func (m *managedMachine) feature(description string) (*planRunner, error) {
	m.t.Helper()
	plan := newPlanRunner(m.t, m.tickets)
	if m.runner != nil {
		m.runner(plan)
	}
	m.terminal = &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}}
	return plan, perch.Execute(context.Background(), []string{"feature", description}, perch.Options{
		Directory: m.project, ConfigFile: m.config, Runner: plan, Terminal: m.terminal, Clock: m.clock, Forge: &recordingForge{t: m.t}, Colibri: m.colibri,
	})
}

func (m *managedMachine) featureAnswering(description string, answers ...string) error {
	m.t.Helper()
	m.terminal = &scriptedTerminal{answers: answers}
	return perch.Execute(context.Background(), []string{"feature", description}, perch.Options{
		Directory: m.project, ConfigFile: m.config, Runner: newPlanRunner(m.t, m.tickets), Terminal: m.terminal,
		Clock: m.clock, Forge: &recordingForge{t: m.t}, Colibri: m.colibri,
	})
}

type managedRun struct {
	*managedMachine
	runner *planRunner
	err    error
}

func runManagedFeature(t *testing.T, local string, setup func(*managedMachine)) managedRun {
	t.Helper()
	m := newManagedMachine(t, local)
	if setup != nil {
		setup(m)
	}
	runner, err := m.feature("Add rate limiting")
	return managedRun{managedMachine: m, runner: runner, err: err}
}

func (m *managedMachine) stateFile() string {
	return filepath.Join(filepath.Dir(m.config), "state", "perch", "local-endpoint.json")
}

func TestFeatureStartsManagedColibriAndUsesTheURLItReports(t *testing.T) {
	run := runManagedFeature(t, "", nil)

	if run.err != nil {
		t.Fatal(run.err)
	}
	if len(run.colibri.started) != 1 {
		t.Fatalf("want colibri started once, got %d", len(run.colibri.started))
	}
	server := run.colibri.started[0]
	if strings.HasSuffix(server.url, ":8000") {
		t.Fatal("the fake must not serve on colibri's configured port")
	}
	if rated := ratings(server.calls()); len(rated) != 2 {
		t.Fatalf("want both ratings on the managed endpoint, got %d", len(rated))
	}
	if len(run.runner.rates) != 0 {
		t.Fatalf("rated on a Cloud slot: %+v", run.runner.rates)
	}
	if out := run.terminal.output.String(); !strings.Contains(out, "managed colibri at "+server.url+" serves qwen36-35b") {
		t.Fatalf("the discovered URL is not reported:\n%s", out)
	}
}

func TestFeatureSendsTheManagedColibriItsPerMachineTokenAndNeverWritesItOut(t *testing.T) {
	m := newManagedMachine(t, "")
	m.colibri.script = func(c *colibri) {
		c.reply = func(string) (string, time.Duration, int) { return "easy: echoes " + c.apiKey, 0, 0 }
	}
	if _, err := m.feature("Add rate limiting"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.feature("Add request logging"); err != nil {
		t.Fatal(err)
	}

	tokens := m.colibri.tokens
	if len(tokens) != 2 || len(tokens[0]) < 32 || tokens[1] != tokens[0] {
		t.Fatalf("want one random per-machine token for both starts, got %d tokens", len(tokens))
	}
	token := tokens[0]
	for _, server := range m.colibri.started {
		for _, key := range server.keys {
			if key != token {
				t.Fatalf("a request went to the managed colibri without its token: %q", key)
			}
		}
	}
	if info, err := os.Stat(m.stateFile()); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("machine state holding the token must be 0600: %v %v", info, err)
	}
	if strings.Contains(m.terminal.output.String(), token) || strings.Contains(read(t, m.config), token) {
		t.Fatal("the token reached the terminal or the config")
	}
	runs := filepath.Join(m.project, ".perch", "runs")
	err := filepath.WalkDir(runs, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if strings.Contains(read(t, path), token) {
			t.Errorf("%s retained the token", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if transcript := read(t, filepath.Join(runs, "add-rate-limiting", "rate-01.jsonl")); !strings.Contains(transcript, "easy: echoes [REDACTED]") {
		t.Fatalf("the Local reply was not recorded redacted:\n%s", transcript)
	}
}

func TestFeatureStopsTheManagedColibriItStartedWhenItExits(t *testing.T) {
	for _, tt := range []struct {
		name    string
		answers []string
		wantErr string
	}{
		{"after a finished Run", nil, ""},
		{"after an error return", []string{"/quit"}, "grill stopped without approval"},
		{"after Ctrl+C", []string{}, "grill input"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newManagedMachine(t, "")
			var err error
			switch {
			case tt.answers == nil:
				_, err = m.feature("Add rate limiting")
			case len(tt.answers) == 0:
				ctx, cancel := context.WithCancel(context.Background())
				m.terminal = &scriptedTerminal{beforeAnswer: cancel}
				err = perch.Execute(ctx, []string{"feature", "Add rate limiting"}, perch.Options{
					Directory: m.project, ConfigFile: m.config, Runner: newPlanRunner(t, m.tickets),
					Terminal: m.terminal, Clock: m.clock, Forge: &recordingForge{t: t}, Colibri: m.colibri,
				})
			default:
				err = m.featureAnswering("Add rate limiting", tt.answers...)
			}
			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("want error %q, got %v", tt.wantErr, err)
			}
			if len(m.colibri.started) != 1 {
				t.Fatalf("want colibri started once, got %d", len(m.colibri.started))
			}
			if stops := m.colibri.stops; len(stops) != 1 || stops[0].PID != m.colibri.started[0].pid {
				t.Fatalf("want the started colibri stopped once on exit, got %+v", stops)
			}
			if m.colibri.running() != nil {
				t.Fatal("colibri still runs after Perch exited")
			}
			if strings.Contains(read(t, m.stateFile()), `"running"`) {
				t.Fatalf("machine state still records a running colibri:\n%s", read(t, m.stateFile()))
			}
		})
	}
}

func (f *fakeColibri) stopCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.stops)
}

func TestFeatureStopsTheManagedColibriAfterTenIdleMinutesAndRestartsItWhenNeeded(t *testing.T) {
	run := runManagedFeature(t, "", func(m *managedMachine) {
		m.runner = func(r *planRunner) {
			r.after = func(perch.StageRequest) {
				m.clock.Advance(10*time.Minute - time.Second)
				time.Sleep(time.Second)
				if m.colibri.stopCount() != 0 {
					t.Error("colibri stopped before 10 idle minutes")
				}
				m.clock.Advance(time.Second)
				for deadline := time.Now().Add(5 * time.Second); m.colibri.stopCount() == 0 && time.Now().Before(deadline); {
					time.Sleep(10 * time.Millisecond)
				}
				if m.colibri.stopCount() != 1 || m.colibri.running() != nil {
					t.Error("colibri was not stopped after 10 idle minutes while Perch ran")
				}
			}
		}
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	started := run.colibri.started
	if len(started) != 2 {
		t.Fatalf("want colibri restarted for the ratings after the idle stop, got %d starts", len(started))
	}
	if rated := ratings(started[1].calls()); len(rated) != 2 {
		t.Fatalf("want both ratings on the restarted colibri, got %d", len(rated))
	}
	if stops := run.colibri.stops; len(stops) != 2 || stops[0].PID != started[0].pid || stops[1].PID != started[1].pid {
		t.Fatalf("want each colibri stopped once, got %+v", stops)
	}
}

// crashedPerch writes the machine state a Perch that crashed while colibri
// ran leaves behind, with owner as the crashed Perch's pid.
func (m *managedMachine) crashedPerch(owner int) {
	m.t.Helper()
	if err := os.MkdirAll(filepath.Dir(m.stateFile()), 0700); err != nil {
		m.t.Fatal(err)
	}
	write(m.t, m.stateFile(), fmt.Sprintf(`{"running":{"url":"http://127.0.0.1:8001","pid":4242,"owner_pid":%d}}`, owner))
}

func exitedPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func TestFeatureStopsTheColibriACrashedPerchLeftRunning(t *testing.T) {
	for _, tt := range []struct{ name, local string }{
		{"managed", ""},
		{"since switched to an external endpoint", "mode = \"external\"\nurl = \"http://gpu-box:8000\"\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := newManagedMachine(t, tt.local)
			m.crashedPerch(exitedPID(t))

			m.featureAnswering("Add rate limiting", "/quit")

			if len(m.colibri.events) == 0 || m.colibri.events[0] != "stop 4242" {
				t.Fatalf("want the orphan stopped first, got %v", m.colibri.events)
			}
			if orphan := m.colibri.stops[0]; orphan.URL != "http://127.0.0.1:8001" {
				t.Fatalf("the orphan was stopped without its recorded URL: %+v", orphan)
			}
			if strings.Contains(read(t, m.stateFile()), "4242") {
				t.Fatalf("machine state still records the orphan:\n%s", read(t, m.stateFile()))
			}
		})
	}
}

func TestFeatureLeavesTheColibriOfAnotherRunningPerch(t *testing.T) {
	other := exec.Command("sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Process.Kill(); other.Wait() })
	m := newManagedMachine(t, "mode = \"external\"\nurl = \"http://gpu-box:8000\"\n")
	m.crashedPerch(other.Process.Pid)

	m.featureAnswering("Add rate limiting", "/quit")

	if len(m.colibri.stops) != 0 {
		t.Fatalf("stopped the colibri of a Perch that is still running: %+v", m.colibri.stops)
	}
}

func TestFeatureNeverStartsOrStopsAnExternalEndpoint(t *testing.T) {
	var external *colibri
	run := runManagedFeature(t, "", func(m *managedMachine) {
		external = newColibri(t, m.clock)
		external.reply = rateByTitle
		write(t, m.config, strings.TrimSuffix(read(t, m.config), "[local]\n")+fmt.Sprintf("[local]\nmode = \"external\"\nurl = %q\n", external.url))
		m.runner = func(r *planRunner) {
			r.after = func(perch.StageRequest) {
				m.clock.Advance(11 * time.Minute)
				time.Sleep(500 * time.Millisecond)
			}
		}
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if rated := ratings(external.calls()); len(rated) != 2 {
		t.Fatalf("want both ratings on the external endpoint, got %d", len(rated))
	}
	if len(run.colibri.events) != 0 {
		t.Fatalf("Perch started or stopped colibri for an external endpoint: %v", run.colibri.events)
	}
}

func TestFeatureNeverAdoptsOrStopsAColibriItDidNotStart(t *testing.T) {
	m := newManagedMachine(t, "")
	foreign := newColibri(t, m.clock)
	foreign.pid = 777
	m.colibri.server = foreign
	m.runner = func(r *planRunner) { r.ratings = []string{"easy: small", "hard: concurrency"} }

	_, err := m.feature("Add rate limiting")

	if err != nil {
		t.Fatal(err)
	}
	if len(m.colibri.events) != 0 || m.colibri.running() != foreign {
		t.Fatalf("Perch started or stopped a colibri it did not start: %v", m.colibri.events)
	}
	if len(foreign.keys) != 0 {
		t.Fatal("Perch sent requests to a colibri it did not start")
	}
	if out := m.terminal.output.String(); !strings.Contains(out, "managed colibri is unavailable (colibri is already running (pid 777) but Perch did not start it") {
		t.Fatalf("missing why the managed endpoint is unavailable:\n%s", out)
	}
}

func TestFeatureStartsTheMeasuredManagedColibriOnlyWhenALocalCallNeedsIt(t *testing.T) {
	m := newManagedMachine(t, "")
	if _, err := m.feature("Add rate limiting"); err != nil {
		t.Fatal(err)
	}
	var runningBeforeRatings bool
	m.runner = func(r *planRunner) {
		r.after = func(perch.StageRequest) { runningBeforeRatings = m.colibri.running() != nil }
	}

	if _, err := m.feature("Add request logging"); err != nil {
		t.Fatal(err)
	}

	if runningBeforeRatings {
		t.Fatal("colibri ran before the Run needed the Local endpoint")
	}
	if len(m.colibri.started) != 2 {
		t.Fatalf("want colibri started for the second Run's ratings, got %d starts", len(m.colibri.started))
	}
	second := m.colibri.started[1].calls()
	if rated := ratings(second); len(rated) != 2 {
		t.Fatalf("want the two ratings on the second colibri, got %d of %d calls", len(rated), len(second))
	}
	// The prefill benchmark asks for a single output token; short calls ask for more.
	for _, call := range second {
		if call.MaxTokens == 1 {
			t.Fatal("the second colibri was benchmarked again")
		}
	}
	if out := m.terminal.output.String(); !strings.Contains(out, "Local endpoint: managed colibri (started when needed) serves qwen36-35b with a 65536-token context; prefill 160 tok/s, decode 8.0 tok/s: Tier light.") {
		t.Fatalf("missing the measured Tier:\n%s", out)
	}
}

func TestFeatureChecksTheIdentityOfAManagedColibriStartedOnDemand(t *testing.T) {
	m := newManagedMachine(t, "")
	if _, err := m.feature("Add rate limiting"); err != nil {
		t.Fatal(err)
	}
	m.colibri.script = func(c *colibri) { c.model = "llama-3.3-70b-colibri" }
	m.runner = func(r *planRunner) { r.ratings = []string{"easy: small", "hard: concurrency"} }

	runner, err := m.feature("Add request logging")

	if err != nil {
		t.Fatal(err)
	}
	if calls := m.colibri.started[1].calls(); len(calls) != 0 {
		t.Fatalf("sent %d prompts to a colibri that failed the identity check", len(calls))
	}
	if slots(runner.rates) != "fast,fast" {
		t.Fatalf("want both ratings on fast, got %q", slots(runner.rates))
	}
	if out := m.terminal.output.String(); !strings.Contains(out, "Local endpoint became unavailable (/v1/models lists no allowlisted model (served: llama-3.3-70b-colibri)); the rest of the Run uses the cloud-only Tier.") {
		t.Fatalf("missing why the Local endpoint is unavailable:\n%s", out)
	}
	if m.colibri.running() != nil {
		t.Fatal("colibri still runs")
	}
}

func TestFeatureWaitsForTheManagedColibriToLoadItsModel(t *testing.T) {
	run := runManagedFeature(t, "", func(m *managedMachine) {
		m.colibri.loading = 1
		m.colibri.script = func(c *colibri) {
			c.reply = rateByTitle
			c.loaded = func() bool {
				m.colibri.mu.Lock()
				defer m.colibri.mu.Unlock()
				return m.colibri.loading == 0
			}
		}
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if rated := ratings(run.colibri.started[0].calls()); len(rated) != 2 {
		t.Fatalf("want both ratings on the managed colibri once it loaded, got %d", len(rated))
	}
}

func TestInitMeasuresTheManagedColibriAndStopsItWhenDone(t *testing.T) {
	m := newMachine(t)
	fake := m.useManaged("")
	m.terminal.answers = []string{"yes"}

	if err := m.init(); err != nil {
		t.Fatal(err)
	}

	if len(fake.started) != 1 || len(fake.started[0].calls()) == 0 {
		t.Fatal("init did not measure the managed colibri")
	}
	want := "Local endpoint: managed colibri at " + fake.started[0].url + " serves qwen36-35b with a 65536-token context; prefill 160 tok/s, decode 8.0 tok/s: Tier light."
	if !strings.Contains(m.terminal.output.String(), want) {
		t.Fatalf("missing %q in:\n%s", want, m.terminal.output.String())
	}
	if len(fake.stops) != 1 || fake.running() != nil {
		t.Fatal("init left the managed colibri running")
	}
}

func TestFeatureFallsBackToFastWhenTheManagedColibriExitsWhileLoading(t *testing.T) {
	run := runManagedFeature(t, "", func(m *managedMachine) {
		m.colibri.crashWhileLoading = true
		m.runner = func(r *planRunner) { r.ratings = []string{"easy: small", "hard: concurrency"} }
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if slots(run.runner.rates) != "fast,fast" {
		t.Fatalf("want both ratings on fast, got %q", slots(run.runner.rates))
	}
	if out := run.terminal.output.String(); !strings.Contains(out, "managed colibri is unavailable (colibri stopped while loading); this Run uses the cloud-only Tier.") {
		t.Fatalf("missing why the managed colibri is unavailable:\n%s", out)
	}
	if stops := run.colibri.stops; len(stops) != 1 || stops[0].PID != run.colibri.started[0].pid {
		t.Fatalf("want the colibri Perch started stopped, got %+v", stops)
	}
	if strings.Contains(read(t, run.stateFile()), `"running"`) {
		t.Fatal("machine state still records the colibri")
	}
}

func TestACorruptMachineStateFileDoesNotBreakPerch(t *testing.T) {
	const warning = "Warning: ignoring the unreadable machine state"
	t.Run("perch feature, cloud-only", func(t *testing.T) {
		m := newManagedMachine(t, "")
		write(t, m.config, strings.TrimSuffix(read(t, m.config), "[local]\n"))
		write(t, m.stateFile(), "{not json")
		m.runner = func(r *planRunner) { r.ratings = []string{"easy: small", "hard: concurrency"} }

		if _, err := m.feature("Add rate limiting"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(m.terminal.output.String(), warning) {
			t.Fatalf("missing the warning:\n%s", m.terminal.output.String())
		}
		if len(m.colibri.events) != 0 {
			t.Fatalf("Perch started or stopped colibri for a cloud-only config: %v", m.colibri.events)
		}
	})
	t.Run("perch feature, managed", func(t *testing.T) {
		m := newManagedMachine(t, "")
		write(t, m.stateFile(), "{not json")

		if _, err := m.feature("Add rate limiting"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(m.terminal.output.String(), warning) {
			t.Fatalf("missing the warning:\n%s", m.terminal.output.String())
		}
		if len(m.colibri.started) != 1 || len(ratings(m.colibri.started[0].calls())) != 2 {
			t.Fatal("want both ratings on the managed colibri")
		}
	})
	t.Run("perch init, cloud-only", func(t *testing.T) {
		m := newMachine(t)
		m.installClaude("2.1.332")
		m.colibri = newFakeColibri(t, &steppedClock{now: time.Unix(100, 0)})
		write(t, filepath.Join(m.home, ".local", "state", "perch", "local-endpoint.json"), "{not json")

		if err := m.init(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(m.terminal.output.String(), warning) {
			t.Fatalf("missing the warning:\n%s", m.terminal.output.String())
		}
	})
}

func TestFeatureWarnsAndCarriesOnWhenTheOrphanCannotBeStopped(t *testing.T) {
	m := newManagedMachine(t, "")
	m.crashedPerch(exitedPID(t))
	m.colibri.stopErr = fmt.Errorf("coli stop: permission denied")
	m.runner = func(r *planRunner) { r.ratings = []string{"easy: small", "hard: concurrency"} }

	if _, err := m.feature("Add rate limiting"); err != nil {
		t.Fatal(err)
	}
	if out := m.terminal.output.String(); !strings.Contains(out, "Warning: could not stop the colibri (pid 4242) a crashed Perch left running: coli stop: permission denied") {
		t.Fatalf("missing the warning:\n%s", out)
	}
}

func TestAnUnreadableMachineStateFileMakesTheManagedColibriUnavailable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	m := newManagedMachine(t, "")
	write(t, m.stateFile(), "{}")
	if err := os.Chmod(m.stateFile(), 0); err != nil {
		t.Fatal(err)
	}
	m.runner = func(r *planRunner) { r.ratings = []string{"easy: small", "hard: concurrency"} }

	runner, err := m.feature("Add rate limiting")

	if err != nil {
		t.Fatal(err)
	}
	out := m.terminal.output.String()
	if !strings.Contains(out, "Warning: ignoring the unreadable machine state") ||
		!strings.Contains(out, "managed colibri is unavailable (machine state: unreadable machine state") {
		t.Fatalf("missing why the managed colibri is unavailable:\n%s", out)
	}
	if slots(runner.rates) != "fast,fast" || len(m.colibri.events) != 0 {
		t.Fatalf("want both ratings on fast without colibri, got %q and %v", slots(runner.rates), m.colibri.events)
	}
}

func TestFeatureRemeasuresTheManagedColibriWhenItsModelChanged(t *testing.T) {
	m := newManagedMachine(t, "")
	if _, err := m.feature("Add rate limiting"); err != nil {
		t.Fatal(err)
	}
	m.colibri.script = func(c *colibri) { c.reply, c.model, c.context = rateByTitle, "qwen3-coder-30b", 262144 }
	m.runner = func(r *planRunner) { r.ratings = []string{"easy: small", "hard: concurrency"} }

	runner, err := m.feature("Add request logging")

	if err != nil {
		t.Fatal(err)
	}
	if calls := m.colibri.started[1].calls(); len(calls) != 0 {
		t.Fatalf("sent %d prompts to a colibri measured with another model", len(calls))
	}
	if slots(runner.rates) != "fast,fast" {
		t.Fatalf("want both ratings on fast, got %q", slots(runner.rates))
	}
	if out := m.terminal.output.String(); !strings.Contains(out, "Local endpoint became unavailable (managed colibri now serves qwen3-coder-30b with a 262144-token context, "+
		"not the measured qwen36-35b with a 65536-token context; the next Run or perch init measures it again); the rest of the Run uses the cloud-only Tier.") {
		t.Fatalf("missing why the managed colibri is unavailable:\n%s", out)
	}
	if m.colibri.running() != nil {
		t.Fatal("colibri still runs")
	}
	m.runner = nil

	if _, err := m.feature("Add request tracing"); err != nil {
		t.Fatal(err)
	}

	if len(m.colibri.started) != 3 || len(m.colibri.started[2].calls()) != 4 {
		t.Fatalf("want the next Run to benchmark the new model and rate on it, got %d starts", len(m.colibri.started))
	}
	if out := m.terminal.output.String(); !strings.Contains(out, "serves qwen3-coder-30b with a 262144-token context") {
		t.Fatalf("missing the new measurement:\n%s", out)
	}
}

func TestFeatureStopsRoutingToTheManagedColibriWhenItRestartsWithAnotherModel(t *testing.T) {
	run := runManagedFeature(t, "", func(m *managedMachine) {
		m.runner = func(r *planRunner) {
			r.ratings = []string{"easy: small", "hard: concurrency"}
			r.after = func(perch.StageRequest) {
				m.clock.Advance(10 * time.Minute)
				for deadline := time.Now().Add(5 * time.Second); m.colibri.running() != nil && time.Now().Before(deadline); {
					time.Sleep(10 * time.Millisecond)
				}
				m.colibri.mu.Lock()
				m.colibri.script = func(c *colibri) { c.reply, c.model = rateByTitle, "qwen3-coder-30b" }
				m.colibri.mu.Unlock()
			}
		}
	})

	if run.err != nil {
		t.Fatal(run.err)
	}
	if len(run.colibri.started) != 2 || len(run.colibri.started[1].calls()) != 0 {
		t.Fatal("want no prompts on the colibri restarted with another model")
	}
	if slots(run.runner.rates) != "fast,fast" {
		t.Fatalf("want both ratings on fast, got %q", slots(run.runner.rates))
	}
	if out := run.terminal.output.String(); !strings.Contains(out, "managed colibri now serves qwen3-coder-30b with a 65536-token context, not the measured qwen36-35b") {
		t.Fatalf("missing why the managed colibri is unavailable:\n%s", out)
	}
}

func TestConcurrentPerchProcessesNeverBothClaimOneColibriStart(t *testing.T) {
	first := newManagedMachine(t, "")
	second := newManagedMachine(t, "")
	fake := first.colibri
	second.colibri = fake
	cloudRatings := func(r *planRunner) { r.ratings = []string{"easy: small", "hard: concurrency"} }
	first.runner, second.runner = cloudRatings, cloudRatings
	gate := make(chan struct{})
	fake.startGate, fake.starting, fake.statuses = gate, make(chan struct{}, 1), make(chan struct{}, 64)
	done := make(chan error, 1)
	go func() { _, err := first.feature("Add rate limiting"); done <- err }()
	<-fake.starting
	for len(fake.statuses) > 0 {
		<-fake.statuses
	}
	secondDone := make(chan error, 1)
	go func() { _, err := second.feature("Add request logging"); secondDone <- err }()

	select {
	case <-fake.statuses:
	case <-time.After(500 * time.Millisecond):
	}
	close(gate)

	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-secondDone; err != nil {
		t.Fatal(err)
	}
	if starts := strings.Count(strings.Join(fake.events, ","), "start"); starts != 1 {
		t.Fatalf("want one Perch to start colibri, got %d starts: %v", starts, fake.events)
	}
}

func TestResumeChecksTheManagedColibriAgainstTheRunsSnapshot(t *testing.T) {
	m := newManagedMachine(t, "")
	if err := m.featureAnswering("Add rate limiting", "Use a per-client limit.", "/approve"); err == nil {
		t.Fatal("want the Run interrupted at spec approval")
	}
	m.colibri.script = func(c *colibri) { c.reply, c.model = rateByTitle, "qwen3-coder-30b" }
	runner := newPlanRunner(t, m.tickets, "easy: small", "hard: concurrency")
	m.terminal = &scriptedTerminal{answers: []string{"discard", "/approve", "/approve", "/approve"}}

	err := perch.Execute(context.Background(), []string{"resume"}, perch.Options{
		Directory: m.project, ConfigFile: m.config, Runner: runner, Terminal: m.terminal,
		Clock: m.clock, Forge: &recordingForge{t: t}, Colibri: m.colibri,
	})

	if err != nil {
		t.Fatal(err)
	}
	for i, started := range m.colibri.started[1:] {
		if calls := started.calls(); len(calls) != 0 {
			t.Fatalf("resumed Run sent %d prompts to colibri start %d, which serves another model", len(calls), i+2)
		}
	}
	if slots(runner.rates) != "fast,fast" {
		t.Fatalf("want both ratings on fast, got %q", slots(runner.rates))
	}
	if out := m.terminal.output.String(); !strings.Contains(out, "managed colibri now serves qwen3-coder-30b") {
		t.Fatalf("missing why the managed colibri is unavailable:\n%s", out)
	}
}
