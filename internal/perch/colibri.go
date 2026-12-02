package perch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// ColiCLI is the Colibri port over the `coli` CLI's JSON interface.
type ColiCLI struct {
	// Path is the coli executable; empty means the one perch init installed,
	// with its own setup home, or else coli on PATH.
	Path string
	// SetupHome is colibri's COLI_SETUP_HOME for Path; empty leaves colibri's
	// default.
	SetupHome string
}

// Setup runs `coli setup` non-interactively for a catalog model whose files
// are already complete in ModelsDir, so colibri only detects the hardware,
// picks the backend, builds the engine if it is a source checkout, and saves
// its run configuration.
func (c *ColiCLI) Setup(ctx context.Context, setup ColibriSetup) error {
	_, err := c.run(ctx, nil, "setup", "--model", setup.Model, "--dir", setup.ModelsDir,
		"--yes", "--no-start", "--no-browser", "--json")
	return err
}

type coliServerStatus struct {
	State string `json:"state"`
	PID   *int   `json:"pid"`
	URLs  struct {
		Anthropic string `json:"anthropic_base_url"`
	} `json:"urls"`
}

func (s coliServerStatus) server() ColibriServer {
	server := ColibriServer{State: s.State, URL: strings.TrimSuffix(s.URLs.Anthropic, "/")}
	if s.PID != nil {
		server.PID = *s.PID
	}
	return server
}

// Start runs `coli start --json`, which starts the server in the background
// and reports its status, usually while the model is still loading.
func (c *ColiCLI) Start(ctx context.Context, token string) (ColibriServer, error) {
	// `coli start` has no --api-key flag; the `coli web` it runs reads
	// COLI_API_KEY, and the environment keeps the token out of ps.
	out, err := c.run(ctx, []string{"COLI_API_KEY=" + token}, "start", "--json", "--no-browser", "--no-ui")
	if err != nil {
		return ColibriServer{}, err
	}
	var status coliServerStatus
	if err := decodeColi(out, &status); err != nil {
		return ColibriServer{}, fmt.Errorf("coli start --json: %w", err)
	}
	return status.server(), nil
}

func (c *ColiCLI) Status(ctx context.Context) (ColibriServer, error) {
	out, err := c.run(ctx, nil, "status", "--json")
	if err != nil {
		return ColibriServer{}, err
	}
	var report struct {
		Configured bool              `json:"configured"`
		Server     *coliServerStatus `json:"server"`
	}
	if err := decodeColi(out, &report); err != nil {
		return ColibriServer{}, fmt.Errorf("coli status --json: %w", err)
	}
	if !report.Configured {
		return ColibriServer{}, errors.New("colibri is not set up")
	}
	if report.Server == nil {
		return ColibriServer{State: "stopped"}, nil
	}
	return report.Server.server(), nil
}

// Stop runs `coli stop` for the server's port, which drains and stops the
// server and its engine, but only while server.PID is still that colibri
// server: a recorded pid may have been reused.
func (c *ColiCLI) Stop(ctx context.Context, server ColibriServer) error {
	endpoint, err := url.Parse(server.URL)
	if err != nil {
		return fmt.Errorf("colibri URL: %w", err)
	}
	port := endpoint.Port()
	if port == "" {
		port = "8000"
	}
	if !isColibriServer(server.PID, port) {
		return nil
	}
	_, err = c.run(ctx, nil, "stop", "--port", port)
	return err
}

func (c *ColiCLI) run(ctx context.Context, extraEnv []string, args ...string) ([]byte, error) {
	path, home := c.Path, c.SetupHome
	if path == "" {
		if installed, ok := installedColi(); ok {
			path = installed
			if dir, err := colibriDirectory(); err == nil {
				home = filepath.Join(dir, "home")
			}
		} else {
			found, err := exec.LookPath("coli")
			if err != nil {
				return nil, fmt.Errorf("colibri is not installed: %w", err)
			}
			path = found
		}
	}
	cmd := processCommand(ctx, path, args...)
	cmd.Env = append(colibriEnvironment(), extraEnv...)
	if home != "" {
		cmd.Env = append(cmd.Env, "COLI_SETUP_HOME="+home)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		reason := lastLine(stderr.String())
		if reason == "" {
			reason = lastLine(stdout.String())
		}
		return nil, fmt.Errorf("coli %s: %w: %s", args[0], err, reason)
	}
	return stdout.Bytes(), nil
}

// colibriEnvironment is Perch's environment without the developer's
// credentials, which colibri does not need.
func colibriEnvironment() []string {
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(key)
		if strings.Contains(upper, "TOKEN") || strings.Contains(upper, "SECRET") || strings.Contains(upper, "PASSWORD") ||
			strings.HasSuffix(upper, "_KEY") || strings.HasPrefix(upper, "AWS_") {
			continue
		}
		env = append(env, entry)
	}
	return env
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// decodeColi decodes the JSON object coli prints from the first line that
// opens one, in case anything was printed before it.
func decodeColi(out []byte, value any) error {
	start := 0
	if !bytes.HasPrefix(out, []byte("{")) {
		start = bytes.Index(out, []byte("\n{")) + 1
		if start == 0 {
			return errors.New("no JSON in the output")
		}
	}
	return json.Unmarshal(out[start:], value)
}

// isColibriServer reports whether pid runs `coli serve` or `coli web` (which
// `coli start` launches) on port, matching its command line as `coli stop`
// does.
func isColibriServer(pid int, port string) bool {
	if pid <= 0 {
		return false
	}
	var args []string
	if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil {
		args = strings.Split(strings.TrimRight(string(data), "\x00"), "\x00")
	} else if out, err := exec.Command("ps", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output(); err == nil {
		args = strings.Fields(string(out))
	}
	for i, arg := range args {
		if filepath.Base(arg) != "coli" || i+1 >= len(args) || (args[i+1] != "serve" && args[i+1] != "web") {
			continue
		}
		served := "8000"
		for j := i + 2; j < len(args); j++ {
			if args[j] == "--port" && j+1 < len(args) {
				served = args[j+1]
			} else if value, ok := strings.CutPrefix(args[j], "--port="); ok {
				served = value
			}
		}
		return served == port
	}
	return false
}
