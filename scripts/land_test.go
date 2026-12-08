package scripts_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestLandRefusesWrongBranch(t *testing.T) {
	env := newLandEnv(t)
	env.ghPR = ghPR{branch: "fix/right-branch", oid: env.pushedOID, merge: "ok", state: "MERGED"}
	env.writeGhStub(t)

	// Worktree is on a different branch than the PR head, with its own upstream so pull succeeds.
	run(t, env.worktree, "git", "checkout", "-q", "-b", "fix/wrong-branch")
	run(t, env.worktree, "git", "push", "-q", "-u", "origin", "fix/wrong-branch")

	exit, stdout, _ := env.runLand(t)
	if exit != 6 {
		t.Fatalf("exit = %d, want 6 (branch/head mismatch); stdout:\n%s", exit, stdout)
	}
	if !strings.Contains(stdout, "mismatch") {
		t.Fatalf("stdout should name the mismatch; got:\n%s", stdout)
	}
}

func TestLandRefusesExtraLocalCommit(t *testing.T) {
	env := newLandEnv(t)
	writeFile(t, filepath.Join(env.worktree, "local-only"), "unpushed\n")
	run(t, env.worktree, "git", "add", "local-only")
	run(t, env.worktree, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "local only")

	exit, stdout, _ := env.runLand(t)
	if exit != 6 {
		t.Fatalf("exit = %d, want 6 (branch/head mismatch); stdout:\n%s", exit, stdout)
	}
	if !strings.Contains(stdout, "mismatch") {
		t.Fatalf("stdout should name the mismatch; got:\n%s", stdout)
	}
}

func TestLandUnsetsPerchLiveBeforeTests(t *testing.T) {
	env := newLandEnv(t)
	exit, _, stderr := env.runLand(t, "PERCH_LIVE=1", "PERCH_LIVE_LOCAL=1", "PERCH_LIVE_MODEL=x")
	if exit != 0 {
		t.Fatalf("exit = %d, want 0; stderr:\n%s", exit, stderr)
	}
	if body, err := os.ReadFile(env.liveLog); err == nil && len(body) > 0 {
		t.Fatalf("PERCH_LIVE* still set during go test:\n%s", body)
	}
}

func TestLandFailsOnMergeError(t *testing.T) {
	env := newLandEnv(t)
	env.ghPR.merge = "fail"
	env.ghPR.state = "OPEN"
	env.writeGhStub(t)

	exit, stdout, stderr := env.runLand(t)
	if exit != 7 {
		t.Fatalf("exit = %d, want 7 (merge failed); stdout:\n%s\nstderr:\n%s", exit, stdout, stderr)
	}
	if !strings.Contains(stdout, "merge failed") && !strings.Contains(stderr, "merge failed") {
		t.Fatalf("output should name the merge failure; stdout:\n%s\nstderr:\n%s", stdout, stderr)
	}
}

type ghPR struct {
	branch string
	oid    string
	merge  string // "ok", "fail"
	state  string // after merge: MERGED, OPEN, ...
}

type landEnv struct {
	root      string
	origin    string
	worktree  string
	bin       string
	script    string
	pushedOID string
	ghPR      ghPR
	liveLog   string
}

func newLandEnv(t *testing.T) *landEnv {
	t.Helper()
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	worktree := filepath.Join(root, "worktree")
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}

	run(t, root, "git", "init", "-q", "--bare", origin)
	run(t, root, "git", "clone", "-q", origin, worktree)
	run(t, worktree, "git", "checkout", "-q", "-b", "main")
	writeFile(t, filepath.Join(worktree, "README"), "main\n")
	run(t, worktree, "git", "add", "README")
	run(t, worktree, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "main")
	run(t, worktree, "git", "push", "-q", "-u", "origin", "main")

	run(t, worktree, "git", "checkout", "-q", "-b", "fix/right-branch")
	writeFile(t, filepath.Join(worktree, "feature"), "x\n")
	run(t, worktree, "git", "add", "feature")
	run(t, worktree, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "feature")
	run(t, worktree, "git", "push", "-q", "-u", "origin", "fix/right-branch")
	oid := strings.TrimSpace(runOut(t, worktree, "git", "rev-parse", "HEAD"))

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	script := filepath.Join(filepath.Dir(thisFile), "land.sh")

	liveLog := filepath.Join(root, "live.log")
	env := &landEnv{
		root:      root,
		origin:    origin,
		worktree:  worktree,
		bin:       bin,
		script:    script,
		pushedOID: oid,
		ghPR:      ghPR{branch: "fix/right-branch", oid: oid, merge: "ok", state: "MERGED"},
		liveLog:   liveLog,
	}
	env.writeToolStubs(t)
	env.writeGhStub(t)
	return env
}

func (e *landEnv) writeToolStubs(t *testing.T) {
	t.Helper()
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(e.bin, "go"), `#!/usr/bin/env bash
set -e
real_go=`+shellQuote(realGo)+`
live_log=`+shellQuote(e.liveLog)+`
case "$1" in
test|vet|mod)
	compgen -e PERCH_LIVE 2>/dev/null | while read -r v; do
		echo "$v=${!v}" >>"$live_log"
	done
	exit 0
	;;
esac
exec "$real_go" "$@"
`)
	writeExecutable(t, filepath.Join(e.bin, "gofmt"), `#!/usr/bin/env bash
exit 0
`)
	writeExecutable(t, filepath.Join(e.bin, "sleep"), `#!/usr/bin/env bash
exit 0
`)
}

func (e *landEnv) writeGhStub(t *testing.T) {
	t.Helper()
	mergeExit := 0
	if e.ghPR.merge == "fail" {
		mergeExit = 1
	}
	state := e.ghPR.state
	if state == "" {
		state = "MERGED"
	}
	writeExecutable(t, filepath.Join(e.bin, "gh"), `#!/usr/bin/env bash
set -e
case "$1 $2" in
"pr edit")
	exit 0
	;;
"pr view")
	if [[ "$*" == *"--json headRefName"* ]]; then
		if [[ "$*" == *"-q"* ]] || [[ "$*" == *"--jq"* ]]; then
			printf '%s\n' `+shellQuote(e.ghPR.branch)+`
		else
			printf '{"headRefName":"%s"}\n' `+shellQuote(e.ghPR.branch)+`
		fi
		exit 0
	fi
	if [[ "$*" == *"--json headRefOid"* ]]; then
		if [[ "$*" == *"-q"* ]] || [[ "$*" == *"--jq"* ]]; then
			printf '%s\n' `+shellQuote(e.ghPR.oid)+`
		else
			printf '{"headRefOid":"%s"}\n' `+shellQuote(e.ghPR.oid)+`
		fi
		exit 0
	fi
	if [[ "$*" == *"--json state"* ]]; then
		if [[ "$*" == *"-q"* ]] || [[ "$*" == *"--jq"* ]]; then
			printf '%s\n' `+shellQuote(state)+`
		else
			printf '{"state":"%s"}\n' `+shellQuote(state)+`
		fi
		exit 0
	fi
	exit 1
	;;
"pr checks")
	exit 0
	;;
"pr merge")
	exit `+itoa(mergeExit)+`
	;;
esac
echo "unexpected gh $*" >&2
exit 1
`)
}

func (e *landEnv) runLand(t *testing.T, extraEnv ...string) (exit int, stdout, stderr string) {
	t.Helper()
	cmd := exec.Command("bash", e.script, "1", e.worktree)
	cmd.Env = append(os.Environ(),
		"PATH="+e.bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GIT_AUTHOR_NAME=t",
		"GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@t",
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	exit = 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exit = ee.ExitCode()
		} else {
			t.Fatalf("run land.sh: %v", err)
		}
	}
	return exit, outBuf.String(), errBuf.String()
}

func run(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	_ = runOut(t, dir, name, args...)
}

func runOut(t *testing.T, dir string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t",
		"GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@t",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return string(out)
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func shellQuote(s string) string {
	return `'` + strings.ReplaceAll(s, `'`, `'\''`) + `'`
}

func itoa(n int) string {
	return strconv.Itoa(n)
}
