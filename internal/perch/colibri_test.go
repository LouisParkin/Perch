package perch_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

const coliFixtures = "../../testdata/fixtures/coli"

// fakeColi is a `coli` executable that answers with the recorded fixtures
// and records its arguments and environment. Run as `coli web --port N` it
// sleeps, so its command line is that of the server `coli start` launches.
type fakeColi struct {
	t   *testing.T
	dir string
}

func newFakeColi(t *testing.T, start, startStderr string, startExit int, status string) *fakeColi {
	t.Helper()
	dir := t.TempDir()
	fixture := func(name string) string {
		if name == "" {
			return "/dev/null"
		}
		path, err := filepath.Abs(filepath.Join(coliFixtures, name))
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >> " + dir + "/calls\n" +
		"env > " + dir + "/env-$1\n" +
		"case \"$1\" in\n" +
		"start) cat " + fixture(start) + "; cat " + fixture(startStderr) + " >&2; exit " + strconv.Itoa(startExit) + " ;;\n" +
		"status) cat " + fixture(status) + " ;;\n" +
		"stop) cat " + fixture("stop.txt") + " ;;\n" +
		"web|serve|chat) sleep 30 ;;\n" +
		"esac\n"
	write(t, filepath.Join(dir, "coli"), script)
	if err := os.Chmod(filepath.Join(dir, "coli"), 0700); err != nil {
		t.Fatal(err)
	}
	return &fakeColi{t: t, dir: dir}
}

func (f *fakeColi) cli() *perch.ColiCLI { return &perch.ColiCLI{Path: filepath.Join(f.dir, "coli")} }

func (f *fakeColi) calls() []string {
	data, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func (f *fakeColi) stops() []string {
	var stops []string
	for _, call := range f.calls() {
		if strings.HasPrefix(call, "stop") {
			stops = append(stops, call)
		}
	}
	return stops
}

func (f *fakeColi) env(command string) map[string]string {
	return comparableEnv(strings.Split(strings.TrimSpace(read(f.t, filepath.Join(f.dir, "env-"+command))), "\n"))
}

// serve launches a process whose command line is a colibri server's.
func (f *fakeColi) serve(args ...string) int {
	f.t.Helper()
	cmd := exec.Command(filepath.Join(f.dir, "coli"), args...)
	if err := cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if data, err := os.ReadFile("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/cmdline"); err != nil || strings.Contains(string(data), "coli") {
			break
		}
	}
	return cmd.Process.Pid
}

func TestColiCLIStartsColibriInTheBackgroundWithTheTokenInItsEnvironmentOnly(t *testing.T) {
	coli := newFakeColi(t, "start-moved-port.json", "", 0, "")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-developer-private-value")
	t.Setenv("COLI_API_KEY", "developer-coli-key")
	token := "perch-managed-token-0123456789abcdef"

	server, err := coli.cli().Start(context.Background(), token)

	if err != nil {
		t.Fatal(err)
	}
	if want := (perch.ColibriServer{State: "loading", PID: 48213, URL: "http://127.0.0.1:8001"}); server != want {
		t.Fatalf("want %+v from the recorded output, got %+v", want, server)
	}
	if calls := coli.calls(); len(calls) != 1 || calls[0] != "start --json --no-browser --no-ui" {
		t.Fatalf("want one background start without the browser or chat UI, got %q", calls)
	}
	env := coli.env("start")
	if env["COLI_API_KEY"] != token {
		t.Fatal("colibri was not started with Perch's token as its API key")
	}
	if _, ok := env["ANTHROPIC_API_KEY"]; ok {
		t.Fatal("colibri inherited the developer's Cloud credential")
	}
}

func TestColiCLIReportsTheServerStatus(t *testing.T) {
	for _, tt := range []struct {
		fixture string
		want    perch.ColibriServer
	}{
		{"status-ready.json", perch.ColibriServer{State: "ready", PID: 48213, URL: "http://127.0.0.1:8001"}},
		{"status-stopped.json", perch.ColibriServer{State: "stopped", URL: "http://127.0.0.1:8000"}},
	} {
		t.Run(tt.fixture, func(t *testing.T) {
			server, err := newFakeColi(t, "", "", 0, tt.fixture).cli().Status(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if server != tt.want {
				t.Fatalf("want %+v, got %+v", tt.want, server)
			}
		})
	}
}

func TestColiCLIReportsColibriThatIsNotSetUp(t *testing.T) {
	coli := newFakeColi(t, "", "start-not-set-up.stderr", 1, "status-not-set-up.json")

	if _, err := coli.cli().Status(context.Background()); err == nil || !strings.Contains(err.Error(), "colibri is not set up") {
		t.Fatalf("want colibri reported as not set up, got %v", err)
	}
	if _, err := coli.cli().Start(context.Background(), "token"); err == nil || !strings.Contains(err.Error(), "setup stopped: nothing is set up yet") {
		t.Fatalf("want coli's reason, got %v", err)
	}
}

func TestColiCLIStopsOnlyTheColibriServerItWasGiven(t *testing.T) {
	coli := newFakeColi(t, "", "", 0, "")
	server := coli.serve("web", "--model", "/models/qwen36", "--port", "8001", "--no-browser")
	elsewhere := coli.serve("web", "--model", "/models/qwen36", "--port", "8002")
	client := coli.serve("chat", "--port", "8001")
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Process.Kill(); other.Wait() })

	for _, tt := range []struct {
		name string
		pid  int
	}{
		{"a pid reused by another program", other.Process.Pid},
		{"a colibri server on another port", elsewhere},
		{"a coli command that is not a server", client},
		{"an exited process", exitedPID(t)},
	} {
		if err := coli.cli().Stop(context.Background(), perch.ColibriServer{PID: tt.pid, URL: "http://127.0.0.1:8001"}); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if stops := coli.stops(); len(stops) != 0 {
			t.Fatalf("%s was stopped: %q", tt.name, stops)
		}
	}

	if err := coli.cli().Stop(context.Background(), perch.ColibriServer{PID: server, URL: "http://127.0.0.1:8001"}); err != nil {
		t.Fatal(err)
	}
	if stops := coli.stops(); len(stops) != 1 || stops[0] != "stop --port 8001" {
		t.Fatalf("want the colibri server on port 8001 stopped, got %q", stops)
	}
}
