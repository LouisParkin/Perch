package perch_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

const leaseCloud = "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_TEST_API_KEY\"\n" +
	"[slots.frontier]\nmodel = \"claude-opus-5-5\"\n[skills]\ndirectory = \"/fixture/skills\"\n"

// tierFixture is one Run's Tier on a managed or an external Local endpoint.
type tierFixture struct {
	t        *testing.T
	managed  bool
	config   string
	clock    *steppedClock
	endpoint *colibri
	colibri  *fakeColibri
	terminal *scriptedTerminal
	tier     *perch.RunTier
}

func newTierFixture(t *testing.T, managed bool) *tierFixture {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("PERCH_TEST_API_KEY", "sk-ant-test-private-value")
	f := &tierFixture{t: t, managed: managed, config: filepath.Join(root, "config.toml"),
		clock: &steppedClock{now: time.Unix(100, 0)}, terminal: &scriptedTerminal{}}
	if managed {
		f.colibri = newFakeColibri(t, f.clock)
		f.colibri.script = func(c *colibri) { c.reply = rateByTitle }
		write(t, f.config, leaseCloud+"[local]\n")
	} else {
		f.endpoint = newColibri(t, f.clock)
		f.endpoint.reply = rateByTitle
		write(t, f.config, leaseCloud+fmt.Sprintf("[local]\nmode = \"external\"\nurl = %q\n", f.endpoint.url))
	}
	return f
}

// open opens the Tier of a new Run, or of a resumed one whose state.json is state.
func (f *tierFixture) open(state string) {
	f.t.Helper()
	options := perch.Options{ConfigFile: f.config, Terminal: f.terminal, Clock: f.clock}
	if f.managed {
		options.Colibri = f.colibri
	}
	tier, err := perch.OpenRunTier(context.Background(), options, state)
	if tier != nil {
		f.t.Cleanup(func() { tier.Close(context.Background()) })
	}
	if err != nil {
		f.t.Fatal(err)
	}
	f.tier = tier
}

// measured is a resumed Run's state.json, measured on qwen36-35b.
func (f *tierFixture) measured() string {
	url := ""
	if !f.managed {
		url = f.endpoint.url
	}
	return fmt.Sprintf(`{"tier":"light","local":{"url":%q,"managed":%t,"model":"qwen36-35b","context_length":65536,`+
		`"prefill_tokens_per_second":160,"decode_tokens_per_second":8,"tier":"light"}}`, url, f.managed)
}

// serve has the endpoint, and any colibri started from now on, serve model.
func (f *tierFixture) serve(model string) {
	if !f.managed {
		f.endpoint.mu.Lock()
		f.endpoint.model = model
		f.endpoint.mu.Unlock()
		return
	}
	f.colibri.mu.Lock()
	defer f.colibri.mu.Unlock()
	script := f.colibri.script
	f.colibri.script = func(c *colibri) { script(c); c.model = model }
}

// restart resumes the Run on its measurement after a lease, then restarts the
// endpoint serving model.
func (f *tierFixture) restart(model string) {
	f.t.Helper()
	f.open(f.measured())
	if f.lease() == nil {
		f.t.Fatal("want a lease before the restart")
	}
	if f.managed {
		f.idle()
	}
	f.serve(model)
}

// answer has every short call answered with status.
func (f *tierFixture) answer(status int) {
	reply := func(string) (string, time.Duration, int) { return "", 0, status }
	if !f.managed {
		f.endpoint.reply = reply
		return
	}
	f.colibri.script = func(c *colibri) { c.reply = reply }
}

func (f *tierFixture) lease() *perch.LocalLease {
	f.t.Helper()
	lease, release, err := f.tier.Lease(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	release()
	return lease
}

func (f *tierFixture) call() perch.LocalCall {
	f.t.Helper()
	call, err := f.tier.Call(context.Background(), "Rate Ticket 01: Per-client limiter", 64)
	if err != nil {
		f.t.Fatal(err)
	}
	return call
}

// idle stops the managed colibri after ten idle minutes.
func (f *tierFixture) idle() {
	f.t.Helper()
	f.clock.Advance(10 * time.Minute)
	for deadline := time.Now().Add(5 * time.Second); f.colibri.running() != nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			f.t.Fatal("the managed colibri did not stop when idle")
		}
	}
}

// contacts counts what the Run asked of the endpoint.
func (f *tierFixture) contacts() int {
	if !f.managed {
		f.endpoint.mu.Lock()
		defer f.endpoint.mu.Unlock()
		return len(f.endpoint.keys)
	}
	f.colibri.mu.Lock()
	defer f.colibri.mu.Unlock()
	n := len(f.colibri.events)
	for _, server := range f.colibri.started {
		server.mu.Lock()
		n += len(server.keys)
		server.mu.Unlock()
	}
	return n
}

// requireLeased checks the Run still routes to the measured model.
func (f *tierFixture) requireLeased() {
	f.t.Helper()
	routing := f.tier.Routing()
	if !routing.Available || routing.Tier != "light" || routing.Model != "qwen36-35b" || routing.Context != 65536 ||
		math.Round(routing.Prefill) != 160 || math.Round(routing.Decode) != 8 || routing.TimeBudget <= 0 {
		f.t.Fatalf("want routing on the light Tier measurement, got %+v", routing)
	}
	lease := f.lease()
	url := ""
	if f.managed {
		if server := f.colibri.running(); server != nil {
			url = server.url
		}
	} else {
		url = f.endpoint.url
	}
	if lease == nil || lease.Model != "qwen36-35b" || lease.URL != url || lease.URL == "" {
		f.t.Fatalf("want a lease on qwen36-35b at %s, got %+v", url, lease)
	}
	if call := f.call(); !call.Sent || call.Failure != nil || call.Text != "easy: one module" {
		f.t.Fatalf("want the short call answered, got %+v", call)
	}
	if state := f.tier.State(); strings.Contains(state, `"unavailable"`) {
		f.t.Fatalf("the Tier measurement records a loss:\n%s", state)
	}
}

// requireLost checks the rest of the Run is on the cloud-only Tier, without
// asking the endpoint anything more.
func (f *tierFixture) requireLost() {
	f.t.Helper()
	if routing := f.tier.Routing(); routing.Available {
		f.t.Fatalf("want the endpoint unavailable to the Router, got %+v", routing)
	}
	state := f.tier.State()
	before := f.contacts()
	if lease := f.lease(); lease != nil {
		f.t.Fatalf("want no lease on a lost endpoint, got %+v", lease)
	}
	if call := f.call(); call.Sent || !call.Lost {
		f.t.Fatalf("want a short call refused without sending, got %+v", call)
	}
	if after := f.contacts(); after != before {
		f.t.Fatalf("asked a lost endpoint %d more things", after-before)
	}
	if !strings.Contains(state, `"unavailable":"`) || f.tier.State() != state {
		f.t.Fatalf("want the loss recorded once in the Tier measurement:\n%s\n%s", state, f.tier.State())
	}
}

func TestTheLeaseKeepsTheRunOnItsTierMeasurement(t *testing.T) {
	const restLost = "; the rest of the Run uses the cloud-only Tier.\n"
	restarted := map[bool]string{
		true: "Local endpoint became unavailable (managed colibri now serves qwen3-coder-30b with a 65536-token context, " +
			"not the measured qwen36-35b with a 65536-token context; the next Run or perch init measures it again)" + restLost,
		false: " now serves qwen3-coder-30b with a 65536-token context, not the measured qwen36-35b with a 65536-token context)" + restLost,
	}
	rows := []struct {
		name  string
		drive func(*tierFixture)
		// notice is the managed and external endpoint's loss notice; "" is none.
		notice map[bool]string
		lost   map[bool]bool
	}{{
		name:  "start",
		drive: func(f *tierFixture) { f.open("") },
		notice: map[bool]string{
			true:  "serves qwen36-35b with a 65536-token context; prefill 160 tok/s, decode 8.0 tok/s: Tier light.\n",
			false: "serves qwen36-35b with a 65536-token context; prefill 160 tok/s, decode 8.0 tok/s: Tier light.\n",
		},
	}, {
		name:  "resume match",
		drive: func(f *tierFixture) { f.open(f.measured()) },
	}, {
		name: "resume mismatch",
		drive: func(f *tierFixture) {
			f.serve("qwen3-coder-30b")
			f.open(f.measured())
			if f.managed && f.colibri.running() != nil {
				f.t.Fatal("colibri started before a Local call needed it")
			}
			f.lease()
		},
		notice: map[bool]string{
			true: "Local endpoint became unavailable (managed colibri now serves qwen3-coder-30b with a 65536-token context, " +
				"not the measured qwen36-35b with a 65536-token context; the next Run or perch init measures it again)" + restLost,
			false: " now serves qwen3-coder-30b with a 65536-token context, not the measured qwen36-35b with a 65536-token context); " +
				"this Run uses the cloud-only Tier.\n",
		},
		lost: map[bool]bool{true: true, false: true},
	}, {
		name: "removed from config",
		drive: func(f *tierFixture) {
			write(f.t, f.config, leaseCloud)
			f.open(f.measured())
		},
		notice: map[bool]string{
			true:  "Local endpoint: the machine config no longer has a Local endpoint; this Run uses the cloud-only Tier.\n",
			false: "Local endpoint: the machine config no longer has a Local endpoint; this Run uses the cloud-only Tier.\n",
		},
		lost: map[bool]bool{true: true, false: true},
	}, {
		name: "lost before a lease",
		drive: func(f *tierFixture) {
			f.open(f.measured())
			if f.managed {
				f.colibri.crashWhileLoading = true
			} else {
				f.endpoint.health = http.StatusServiceUnavailable
			}
			f.lease()
		},
		notice: map[bool]string{
			true:  "Local endpoint became unavailable (colibri stopped while loading)" + restLost,
			false: "Local endpoint became unavailable (/health answered 503 Service Unavailable)" + restLost,
		},
		lost: map[bool]bool{true: true, false: true},
	}, {
		name: "lost during a call",
		drive: func(f *tierFixture) {
			f.answer(http.StatusServiceUnavailable)
			f.open(f.measured())
			if call := f.call(); !call.Sent || !call.Lost {
				f.t.Fatalf("want the call sent and the endpoint lost, got %+v", call)
			}
		},
		notice: map[bool]string{
			true:  "Local endpoint became unavailable (Local endpoint unavailable: /v1/messages answered 503 Service Unavailable)" + restLost,
			false: "Local endpoint became unavailable (Local endpoint unavailable: /v1/messages answered 503 Service Unavailable)" + restLost,
		},
		lost: map[bool]bool{true: true, false: true},
	}, {
		name: "restarted with another model before a lease",
		drive: func(f *tierFixture) {
			f.restart("qwen3-coder-30b")
			if lease := f.lease(); lease != nil {
				f.t.Fatalf("want no lease on another model, got %+v", lease)
			}
		},
		notice: restarted,
		lost:   map[bool]bool{true: true, false: true},
	}, {
		name: "restarted with another model before a short call",
		drive: func(f *tierFixture) {
			f.restart("qwen3-coder-30b")
			if call := f.call(); call.Sent || !call.Lost {
				f.t.Fatalf("want a short call refused without sending to another model, got %+v", call)
			}
		},
		notice: restarted,
		lost:   map[bool]bool{true: true, false: true},
	}}
	for _, row := range rows {
		for _, managed := range []bool{true, false} {
			mode := map[bool]string{true: "managed", false: "external"}[managed]
			t.Run(row.name+"/"+mode, func(t *testing.T) {
				f := newTierFixture(t, managed)

				row.drive(f)

				out := f.terminal.output.String()
				if want := row.notice[managed]; want == "" && out != "" {
					t.Fatalf("want no notice, got:\n%s", out)
				} else if !strings.Contains(out, want) || strings.Count(out, "\n") > 1 {
					t.Fatalf("want the one notice %q, got:\n%s", want, out)
				}
				if row.lost[managed] {
					f.requireLost()
				} else {
					f.requireLeased()
				}
			})
		}
	}
}

func TestACancelledShortCallIsRecordedAndKeepsTheEndpoint(t *testing.T) {
	f := newTierFixture(t, false)
	f.open(f.measured())
	ctx, cancel := context.WithCancel(context.Background())
	f.endpoint.reply = func(prompt string) (string, time.Duration, int) {
		cancel()
		return rateByTitle(prompt)
	}

	call, err := f.tier.Call(ctx, "Rate Ticket 01: Per-client limiter", 64)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want the cancellation, got %v", err)
	}
	if !call.Sent || call.Lost {
		t.Fatalf("want the cancelled call recorded and the endpoint kept, got %+v", call)
	}
	if f.terminal.output.String() != "" {
		t.Fatalf("a cancelled call was reported:\n%s", f.terminal.output.String())
	}
	f.requireLeased()
}
