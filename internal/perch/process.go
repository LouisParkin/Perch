package perch

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// projectVariables are passed through to the Project's own commands: the
// basics and Go's documented settings by exact name. A prefix would also pass
// unrelated credentials such as GOOGLE_API_KEY; GOAUTH is left out because
// it names credential commands.
var projectVariables = map[string]bool{
	"PATH": true, "HOME": true, "LANG": true, "TERM": true, "TMPDIR": true, "USER": true,
	"GOPATH": true, "GOCACHE": true, "GOMODCACHE": true, "GOFLAGS": true, "GOTOOLCHAIN": true,
	"GOROOT": true, "GOBIN": true, "GOENV": true, "GOTMPDIR": true, "GOWORK": true,
	"GOPROXY": true, "GONOPROXY": true, "GOPRIVATE": true, "GONOSUMDB": true, "GOSUMDB": true,
	"GOINSECURE": true, "GOVCS": true, "GO111MODULE": true, "GOTELEMETRY": true,
	"GOOS": true, "GOARCH": true, "GOAMD64": true, "GOARM64": true, "GOEXPERIMENT": true,
	"GODEBUG": true, "GOMAXPROCS": true, "GOGC": true, "CGO_ENABLED": true,
}

// projectEnvironment is the environment for the Project's own commands.
// Model-written tests run in it, so it carries no developer secrets: only
// the basics and the Go toolchain's settings.
func projectEnvironment() []string {
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if projectVariables[key] {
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
