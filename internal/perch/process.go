package perch

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// projectEnvironment is the environment for the Project's own commands.
// Model-written tests run in it, so it carries no developer secrets: only
// the basics and the Go toolchain's settings.
func projectEnvironment() []string {
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch {
		case key == "PATH", key == "HOME", key == "LANG", key == "TERM", key == "TMPDIR", key == "USER",
			strings.HasPrefix(key, "GO") && !strings.Contains(strings.ToUpper(key), "TOKEN"):
			env = append(env, entry)
		}
	}
	return env
}

func processCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	return cmd
}
