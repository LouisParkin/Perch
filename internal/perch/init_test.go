package perch_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

// TestMain lets the test binary stand in for the perch executable when
// perch re-runs itself for the isolated Bedrock credential check, and when
// Cursor USER hooks invoke `perch hook cursor-guard` during live probes.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "__perch-check-bedrock" {
		if err := perch.Execute(context.Background(), os.Args[1:], perch.Options{}); err != nil {
			fmt.Fprintln(os.Stderr, "perch:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) == 3 && os.Args[1] == "hook" && os.Args[2] == "cursor-guard" {
		if err := perch.Execute(context.Background(), os.Args[1:], perch.Options{}); err != nil {
			fmt.Fprintln(os.Stderr, "perch:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	recordGoToolchain()
	os.Exit(m.Run())
}

func TestInitAcceptsSupportedClaudeCodeWithoutInstalling(t *testing.T) {
	for _, version := range []string{"2.1.332", "2.1.333"} {
		t.Run(version, func(t *testing.T) {
			m := newMachine(t)
			m.installClaude(version)

			err := m.init()

			if err != nil {
				t.Fatal(err)
			}
			if len(m.machine.installs) != 0 {
				t.Fatalf("installed Claude Code although a supported version was present: %v", m.machine.installs)
			}
			if !strings.Contains(m.terminal.output.String(), "Claude Code: "+version+", supported") {
				t.Fatalf("missing Claude Code status: %s", m.terminal.output.String())
			}
		})
	}
}

func TestInitAcceptsAnUnverifiedPatchReleaseInGoodFaith(t *testing.T) {
	m := newMachine(t)
	m.installClaude("2.1.340")

	err := m.init()

	if err != nil {
		t.Fatal(err)
	}
	if len(m.machine.installs) != 0 {
		t.Fatalf("changed the developer's Claude Code installation: %v", m.machine.installs)
	}
	if !strings.Contains(m.terminal.output.String(), "Claude Code: 2.1.340, supported as a 2.1 patch release; not verified with this Perch release") {
		t.Fatalf("missing the unverified Claude Code status: %s", m.terminal.output.String())
	}
}

func TestInitInstallsTheSupportedClaudeCodeWhenMissing(t *testing.T) {
	m := newMachine(t)

	err := m.init()

	if err != nil {
		t.Fatal(err)
	}
	if len(m.machine.installs) != 1 || m.machine.installs[0] != "2.1.333" {
		t.Fatalf("want exactly one install of 2.1.333, got %v", m.machine.installs)
	}
	if !strings.Contains(m.terminal.output.String(), "Claude Code: 2.1.333, supported") {
		t.Fatalf("missing Claude Code status: %s", m.terminal.output.String())
	}
}

func TestInitReportsAnUnsupportedClaudeCodeWithoutChangingIt(t *testing.T) {
	for _, version := range []string{"2.2.0", "3.0.0", "2.1.331"} {
		t.Run(version, func(t *testing.T) {
			m := newMachine(t)
			m.installClaude(version)

			err := m.init()

			if err == nil {
				t.Fatal("accepted an unsupported Claude Code version")
			}
			for _, want := range []string{version, "supports 2.1.332 and later 2.1 patch releases", "claude install 2.1.333"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %q", err, want)
				}
			}
			if len(m.machine.installs) != 0 {
				t.Fatalf("changed the developer's Claude Code installation: %v", m.machine.installs)
			}
		})
	}
}

func TestInitResumesAfterAFailedClaudeCodeInstall(t *testing.T) {
	m := newMachine(t)
	m.machine.fail = errors.New("installer download interrupted")

	if err := m.init(); err == nil || !strings.Contains(err.Error(), "installer download interrupted") {
		t.Fatalf("want the installer failure reported, got %v", err)
	}

	m.machine.fail = nil
	if err := m.init(); err != nil {
		t.Fatal(err)
	}
	if len(m.machine.installs) != 2 {
		t.Fatalf("want the rerun to retry the install once, got %v", m.machine.installs)
	}
}

func TestInitRedactsCredentialsInStepFailures(t *testing.T) {
	m := newMachine(t)
	m.machine.fail = errors.New("installer said token=fixture-private-value and failed")

	err := m.init()

	if err == nil {
		t.Fatal("accepted a failed install")
	}
	if strings.Contains(m.terminal.output.String(), "fixture-private-value") || strings.Contains(err.Error(), "fixture-private-value") {
		t.Fatalf("printed a credential from the installer's output:\n%s", m.terminal.output.String())
	}
}

func TestInitRedactsTheConfiguredCredentialEverywhere(t *testing.T) {
	m := newMachine(t)
	write(t, m.config, "[cloud]\nauth = \"api-key\"\napi_key_env = \"CLAUDE_CREDS\"\n[slots.frontier]\nmodel = \"claude-opus-5-5\"\n")
	t.Setenv("CLAUDE_CREDS", "opaque-fixture-credential-42")
	m.machine.fail = errors.New("installer echoed opaque-fixture-credential-42 and failed")

	err := m.init()

	if err == nil {
		t.Fatal("accepted a failed install")
	}
	if strings.Contains(err.Error(), "opaque-fixture-credential-42") {
		t.Fatalf("returned error contains the configured credential: %v", err)
	}
	if strings.Contains(m.terminal.output.String(), "opaque-fixture-credential-42") {
		t.Fatal("terminal output contains the configured credential")
	}
}

func TestInitExplainsAClaudeCodeInstalledOutsidePath(t *testing.T) {
	m := newMachine(t)
	m.machine.installInto = filepath.Join(m.home, ".local", "bin")

	err := m.init()

	if err == nil || !strings.Contains(err.Error(), filepath.Join(m.home, ".local", "bin")) || !strings.Contains(err.Error(), "PATH") {
		t.Fatalf("want advice to add the install directory to PATH, got %v", err)
	}
}

func TestInitProbesClaudeCodeInAnIsolatedEnvironment(t *testing.T) {
	m := newMachine(t)
	m.installClaude("2.1.332")
	for _, name := range []string{"CLAUDECODE", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CONFIG_DIR", "ANTHROPIC_MODEL",
		"ANTHROPIC_BASE_URL", "AWS_PROFILE", "AWS_ACCESS_KEY_ID"} {
		t.Setenv(name, "must-not-inherit")
	}

	if err := m.init(); err != nil {
		t.Fatal(err)
	}

	env := read(t, filepath.Join(m.home, "claude-env"))
	if strings.Contains(env, "must-not-inherit") || strings.Contains(env, "sk-ant-init-private-value") {
		t.Fatalf("version probe inherited the parent environment:\n%s", env)
	}
	if !strings.Contains(env, "CLAUDE_CONFIG_DIR=") {
		t.Fatal("version probe did not get its own Claude config directory")
	}
}

func TestInitFetchesThePinnedSkillsWithTheirLicence(t *testing.T) {
	m := newMachine(t)
	m.installClaude("2.1.332")

	if err := m.init(); err != nil {
		t.Fatal(err)
	}

	installed := filepath.Join(m.home, ".local/share/perch/skills", m.skills.pin.Commit)
	if got := read(t, filepath.Join(installed, "LICENSE")); got != "MIT fixture licence\n" {
		t.Fatalf("licence not preserved: %q", got)
	}
	if got := read(t, filepath.Join(installed, ".claude-plugin/plugin.json")); !strings.Contains(got, "mattpocock-skills") {
		t.Fatalf("plugin manifest missing: %q", got)
	}
	if target, err := os.Readlink(filepath.Join(installed, "AGENTS.md")); err != nil || target != "CLAUDE.md" {
		t.Fatalf("in-tree symlink not preserved: %q %v", target, err)
	}
	if !strings.Contains(m.terminal.output.String(), "Skills: LouisParkin/skills@"+m.skills.pin.Commit[:7]) {
		t.Fatalf("missing Skills status: %s", m.terminal.output.String())
	}
}

func TestInitRerunDoesNoSetupWorkAgain(t *testing.T) {
	m := newMachine(t)
	if err := m.init(); err != nil {
		t.Fatal(err)
	}
	installs, downloads := len(m.machine.installs), m.skills.requests

	m.terminal.output.Reset()
	if err := m.init(); err != nil {
		t.Fatal(err)
	}

	if len(m.machine.installs) != installs || m.skills.requests != downloads {
		t.Fatalf("rerun repeated setup: installs %d→%d, Skills downloads %d→%d",
			installs, len(m.machine.installs), downloads, m.skills.requests)
	}
	if !strings.Contains(m.terminal.output.String(), "already verified") {
		t.Fatalf("rerun did not report the existing Skills: %s", m.terminal.output.String())
	}
}

func TestInitRejectsATamperedSkillsArchive(t *testing.T) {
	m := newMachine(t)
	m.skills.archive = regzip(t, m.skills.archive, func(tar []byte) []byte {
		return bytes.Replace(tar, []byte("MIT fixture licence"), []byte("MIT fixture licencf"), 1)
	})

	err := m.init()

	if err == nil || !strings.Contains(err.Error(), "SHA256") || !strings.Contains(err.Error(), "tampered") {
		t.Fatalf("want a tampered-download error, got %v", err)
	}
	m.assertNoSkillsInstalled()
}

func TestInitRejectsSkillsFromTheWrongCommit(t *testing.T) {
	m := newMachine(t)
	other := newSkillsServerAt(t, "a later commit")
	if other.pin.Commit == m.skills.pin.Commit {
		t.Fatal("fixture commits must differ")
	}
	m.skills.archive = other.archive

	err := m.init()

	if err == nil || !strings.Contains(err.Error(), "revision") || !strings.Contains(err.Error(), m.skills.pin.Commit) {
		t.Fatalf("want a wrong-revision error, got %v", err)
	}
	m.assertNoSkillsInstalled()
}

func TestInitResumesAnInterruptedSkillsDownload(t *testing.T) {
	m := newMachine(t)
	crashed := filepath.Join(m.home, ".local/share/perch/skills/.partial-crashed")
	write(t, filepath.Join(crashed, "archive.tar.gz"), "half an archive from a killed init")
	m.skills.serve = func(w http.ResponseWriter, body []byte) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.Write(body[:len(body)/2])
	}

	if err := m.init(); err == nil {
		t.Fatal("accepted a truncated Skills download")
	}
	if _, err := os.Stat(filepath.Join(m.home, ".local/share/perch/skills", m.skills.pin.Commit)); !os.IsNotExist(err) {
		t.Fatalf("installed Skills from a truncated download: %v", err)
	}

	m.skills.serve = func(w http.ResponseWriter, body []byte) { w.Write(body) }
	if err := m.init(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(m.home, ".local/share/perch/skills"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != m.skills.pin.Commit {
		t.Fatalf("want only the verified Skills after resuming, got %v", entries)
	}
}

func TestInitRejectsSkillsArchivesThatEscapeTheirDirectory(t *testing.T) {
	for name, hostile := range map[string]tar.Header{
		"parent path":       {Name: "skills-x/../../escape", Typeflag: tar.TypeReg, Mode: 0644, Size: 4},
		"escaping symlink":  {Name: "skills-x/link", Typeflag: tar.TypeSymlink, Linkname: "../../outside"},
		"absolute symlink":  {Name: "skills-x/passwd", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		"hard link":         {Name: "skills-x/hard", Typeflag: tar.TypeLink, Linkname: "skills-x/LICENSE"},
		"second top folder": {Name: "other/LICENSE", Typeflag: tar.TypeReg, Mode: 0644, Size: 4},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMachine(t)
			m.skills.archive = craftArchive(t, m.skills.pin.Commit, hostile)
			sum := sha256.Sum256(m.skills.archive)
			m.skills.pin.SHA256 = hex.EncodeToString(sum[:])

			err := m.init()

			if err == nil || !strings.Contains(err.Error(), "Skills archive") {
				t.Fatalf("want the hostile entry rejected, got %v", err)
			}
			if _, err := os.Lstat(filepath.Join(m.home, ".local/share/perch/escape")); !os.IsNotExist(err) {
				t.Fatal("wrote outside the Skills directory")
			}
			m.assertNoSkillsInstalled()
		})
	}
}

func TestInitRejectsChainedSymlinksThatEscapeTheSkills(t *testing.T) {
	m := newMachine(t)
	m.skills.archive = craftArchive(t, m.skills.pin.Commit,
		tar.Header{Name: "skills-x/a", Typeflag: tar.TypeSymlink, Linkname: "."},
		tar.Header{Name: "skills-x/b", Typeflag: tar.TypeSymlink, Linkname: "a/.."},
		tar.Header{Name: "skills-x/c", Typeflag: tar.TypeSymlink, Linkname: "b/.."},
		tar.Header{Name: "skills-x/c/escape", Typeflag: tar.TypeReg, Mode: 0644, Size: 4},
	)
	sum := sha256.Sum256(m.skills.archive)
	m.skills.pin.SHA256 = hex.EncodeToString(sum[:])

	err := m.init()

	if err == nil || !strings.Contains(err.Error(), "Skills archive") {
		t.Fatalf("want the chained symlinks rejected, got %v", err)
	}
	escaped, _ := filepath.Glob(filepath.Join(m.home, ".local/share/perch/**", "escape"))
	more, _ := filepath.Glob(filepath.Join(m.home, ".local/share/perch/skills/escape"))
	if len(escaped)+len(more) != 0 {
		t.Fatalf("wrote outside the Skills tree: %v %v", escaped, more)
	}
	m.assertNoSkillsInstalled()
}

// craftArchive builds a git-archive-shaped tarball with extra entries.
func craftArchive(t *testing.T, commit string, extras ...tar.Header) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	w := tar.NewWriter(gz)
	entries := []struct {
		header tar.Header
		body   string
	}{
		{tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": commit}}, ""},
		{tar.Header{Name: "skills-x/", Typeflag: tar.TypeDir, Mode: 0755}, ""},
		{tar.Header{Name: "skills-x/LICENSE", Typeflag: tar.TypeReg, Mode: 0644, Size: 4}, "MIT\n"},
	}
	for _, extra := range extras {
		entries = append(entries, struct {
			header tar.Header
			body   string
		}{extra, "evil"[:extra.Size]})
	}
	for _, e := range entries {
		header := e.header
		if err := w.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestInitVerifiesTheAnthropicAPIKey(t *testing.T) {
	m := newMachine(t)

	if err := m.init(); err != nil {
		t.Fatal(err)
	}

	if len(m.anthropic.keys) != 1 || m.anthropic.keys[0] != "sk-ant-init-private-value" {
		t.Fatalf("want one models request with the configured key, got %d", len(m.anthropic.keys))
	}
	output := m.terminal.output.String()
	if !strings.Contains(output, "Anthropic API key from PERCH_INIT_KEY: accepted") {
		t.Fatalf("missing credential status: %s", output)
	}
	if strings.Contains(output, "sk-ant-init-private-value") {
		t.Fatal("printed the API key")
	}
}

func TestInitReportsRejectedOrMissingAPIKeys(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		m := newMachine(t)
		m.anthropic.status = http.StatusUnauthorized

		err := m.init()

		if err == nil || !strings.Contains(err.Error(), "rejected the API key from PERCH_INIT_KEY") {
			t.Fatalf("want the rejected key reported, got %v", err)
		}
		if strings.Contains(err.Error(), "sk-ant-init-private-value") {
			t.Fatal("error contains the API key")
		}
	})
	t.Run("missing", func(t *testing.T) {
		m := newMachine(t)
		t.Setenv("PERCH_INIT_KEY", "")

		err := m.init()

		if err == nil || !strings.Contains(err.Error(), "PERCH_INIT_KEY is empty") {
			t.Fatalf("want the missing key reported, got %v", err)
		}
		if len(m.anthropic.keys) != 0 {
			t.Fatal("sent a request without a key")
		}
	})
}

func TestInitVerifiesBedrockCredentialsFromTheConfiguredProfileOnly(t *testing.T) {
	m := newMachine(t)
	m.useBedrock("perch-init", "eu-central-1")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIAMUSTNOTINHERIT00")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "must-not-inherit")
	t.Setenv("AWS_PROFILE", "must-not-inherit")
	t.Setenv("AWS_REGION", "us-west-2")

	if err := m.init(); err != nil {
		t.Fatal(err)
	}

	if len(m.sts.signers) != 1 || m.sts.signers[0] != "AKIAPERCHINITPROFILE/eu-central-1/sts" {
		t.Fatalf("want one STS call signed by the profile's key in its region, got %v", m.sts.signers)
	}
	if !strings.Contains(m.terminal.output.String(), "Bedrock profile perch-init in eu-central-1: authenticated") {
		t.Fatalf("missing credential status: %s", m.terminal.output.String())
	}
}

func TestInitResolvesBedrockCredentialsInTheRunsIsolatedEnvironment(t *testing.T) {
	m := newMachine(t)
	m.useBedrock("perch-proc", "eu-central-1")
	process := filepath.Join(m.home, "credential-process")
	write(t, process, "#!/bin/sh\nenv > \"$HOME/credential-process-env\"\n"+
		`echo '{"Version":1,"AccessKeyId":"AKIAPERCHPROCESSKEY0","SecretAccessKey":"process-fixture-secret"}'`+"\n")
	if err := os.Chmod(process, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(m.home, ".aws/config"), "[profile perch-proc]\ncredential_process = "+process+
		"\nendpoint_url = "+m.sts.url+"\n")
	write(t, filepath.Join(m.home, ".aws/credentials"), "")
	for _, name := range []string{"AWS_ACCESS_KEY_ID", "AWS_PROFILE", "CLAUDECODE", "ANTHROPIC_MODEL"} {
		t.Setenv(name, "must-not-inherit")
	}

	if err := m.init(); err != nil {
		t.Fatal(err)
	}

	env := read(t, filepath.Join(m.home, "credential-process-env"))
	if strings.Contains(env, "must-not-inherit") || strings.Contains(env, "sk-ant-init-private-value") {
		t.Fatalf("credential_process ran with Perch's environment instead of a Run's:\n%s", env)
	}
	if !strings.Contains(env, "AWS_PROFILE=perch-proc") {
		t.Fatal("credential_process did not see the configured profile")
	}
	if len(m.sts.signers) != 1 || !strings.HasPrefix(m.sts.signers[0], "AKIAPERCHPROCESSKEY0/") {
		t.Fatalf("want one STS call signed by the credential_process key, got %v", m.sts.signers)
	}
}

func TestBedrockCheckRunsInTheSameEnvironmentAsARun(t *testing.T) {
	m := newMachine(t)
	m.useBedrock("perch-proc", "eu-central-1")
	process := filepath.Join(m.home, "credential-process")
	write(t, process, "#!/bin/sh\nenv > \"$HOME/credential-process-env\"\n"+
		`echo '{"Version":1,"AccessKeyId":"AKIAPERCHPROCESSKEY0","SecretAccessKey":"process-fixture-secret"}'`+"\n")
	if err := os.Chmod(process, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(m.home, ".aws/config"), "[profile perch-proc]\ncredential_process = "+process+
		"\nendpoint_url = "+m.sts.url+"\n")
	write(t, filepath.Join(m.home, ".aws/credentials"), "")
	if err := m.init(); err != nil {
		t.Fatal(err)
	}
	check := comparableEnv(strings.Split(strings.TrimSpace(read(t, filepath.Join(m.home, "credential-process-env"))), "\n"))

	runner, req := newClaudeProcess(t)
	req.Cloud = perch.CloudSlotConfig{Auth: "bedrock", Model: "eu.anthropic.claude-opus-5-5", Profile: "perch-proc", Region: "eu-central-1"}
	if _, err := runner.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	run := comparableEnv(processRecord(t, req.Directory).Env)

	if !reflect.DeepEqual(check, run) {
		t.Fatalf("the Bedrock check's environment differs from a Run's:\ncheck: %v\nrun:   %v", check, run)
	}
}

// comparableEnv drops the per-process config directory and variables the
// shell sets for itself, leaving what Perch chose to pass.
func comparableEnv(entries []string) map[string]string {
	env := map[string]string{}
	for _, entry := range entries {
		key, value, _ := strings.Cut(entry, "=")
		switch key {
		case "CLAUDE_CONFIG_DIR", "PWD", "OLDPWD", "SHLVL", "_":
			continue
		}
		env[key] = value
	}
	return env
}

func TestInitReportsBedrockCredentialFailures(t *testing.T) {
	t.Run("rejected by AWS", func(t *testing.T) {
		m := newMachine(t)
		m.useBedrock("perch-init", "eu-central-1")
		m.sts.reject = "InvalidClientTokenId"

		err := m.init()

		if err == nil || !strings.Contains(err.Error(), "did not authenticate Bedrock profile perch-init") ||
			!strings.Contains(err.Error(), "InvalidClientTokenId") {
			t.Fatalf("want the rejection reported, got %v", err)
		}
		if strings.Contains(err.Error(), "perch-init-profile-secret") {
			t.Fatal("error contains the secret key")
		}
	})
	t.Run("profile without a region", func(t *testing.T) {
		m := newMachine(t)
		m.useBedrock("perch-init", "")
		t.Setenv("AWS_REGION", "us-west-2")

		err := m.init()

		if err == nil || !strings.Contains(err.Error(), "has no region") {
			t.Fatalf("want the missing region reported, got %v", err)
		}
		if len(m.sts.signers) != 0 {
			t.Fatal("used the parent shell's AWS_REGION")
		}
	})
}

func TestInitReportsEveryFailingStepAndKeepsTheRest(t *testing.T) {
	m := newMachine(t)
	m.installClaude("2.2.0")
	m.anthropic.status = http.StatusUnauthorized

	err := m.init()

	if err == nil || !strings.Contains(err.Error(), "supports 2.1.332 and later 2.1 patch releases") ||
		!strings.Contains(err.Error(), "rejected the API key") {
		t.Fatalf("want both the Claude Code and credential problems, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(m.home, ".local/share/perch/skills", m.skills.pin.Commit, "LICENSE")); err != nil {
		t.Fatalf("a failing step stopped the independent Skills step: %v", err)
	}
}

func TestInitWaitsForAnotherInitBeforeTouchingItsStaging(t *testing.T) {
	m := newMachine(t)
	m.installClaude("2.1.332")
	data := filepath.Join(m.home, ".local/share/perch")
	live := filepath.Join(data, "skills/.partial-live")
	write(t, filepath.Join(live, "archive.tar.gz"), "another perch init is still downloading this")
	// Stand in for a concurrent perch init by holding its lock.
	lock, err := os.OpenFile(filepath.Join(data, ".skills.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- m.init() }()

	select {
	case err := <-done:
		t.Fatalf("init finished while another init held the Skills lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := os.Stat(live); err != nil {
		t.Fatalf("deleted another init's live staging directory: %v", err)
	}

	lock.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(data, "skills", m.skills.pin.Commit, "LICENSE")); err != nil {
		t.Fatalf("Skills not installed once the lock was free: %v", err)
	}
}

func TestInitBoundsAStalledSkillsDownload(t *testing.T) {
	m := newMachine(t)
	m.installClaude("2.1.332")
	m.downloadTimeout = 200 * time.Millisecond
	stalled := make(chan struct{})
	t.Cleanup(func() { close(stalled) })
	m.skills.serve = func(w http.ResponseWriter, body []byte) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.Write(body[:10])
		w.(http.Flusher).Flush()
		<-stalled
	}

	err := m.initWithin(t, 10*time.Second)

	if err == nil || !strings.Contains(err.Error(), "Skills") {
		t.Fatalf("want the stalled download reported, got %v", err)
	}
	if !strings.Contains(m.terminal.output.String(), "Cloud credentials: Anthropic API key from PERCH_INIT_KEY: accepted") {
		t.Fatalf("a stalled download stopped the credential step:\n%s", m.terminal.output.String())
	}
	m.assertNoSkillsInstalled()
}

func TestInitStopsWaitingForAStuckInit(t *testing.T) {
	m := newMachine(t)
	m.installClaude("2.1.332")
	m.downloadTimeout = 200 * time.Millisecond
	data := filepath.Join(m.home, ".local/share/perch")
	write(t, filepath.Join(data, "skills/.keep-parent"), "")
	lock, err := os.OpenFile(filepath.Join(data, ".skills.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() })
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	err = m.initWithin(t, 10*time.Second)

	if err == nil || !strings.Contains(err.Error(), "another perch init") {
		t.Fatalf("want a clear report that another init holds the Skills lock, got %v", err)
	}
	if !strings.Contains(m.terminal.output.String(), "Cloud credentials: Anthropic API key from PERCH_INIT_KEY: accepted") {
		t.Fatalf("waiting for the lock stopped the credential step:\n%s", m.terminal.output.String())
	}
}

// initWithin runs init but fails the test instead of hanging if init does
// not return within limit.
func (m *machineFixture) initWithin(t *testing.T, limit time.Duration) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- m.init() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("perch init did not return within %s", limit)
		return nil
	}
}

func (m *machineFixture) assertNoSkillsInstalled() {
	m.t.Helper()
	entries, err := os.ReadDir(filepath.Join(m.home, ".local/share/perch/skills"))
	if err != nil && !os.IsNotExist(err) {
		m.t.Fatal(err)
	}
	if len(entries) != 0 {
		m.t.Fatalf("left Skills files behind: %v", entries)
	}
}

// regzip rewrites the tar stream inside a gzip archive.
func regzip(t *testing.T, archive []byte, edit func([]byte) []byte) []byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	if _, err := w.Write(edit(raw)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

type machineFixture struct {
	t               *testing.T
	home            string
	bin             string
	config          string
	machine         *recordingMachine
	terminal        *scriptedTerminal
	skills          *skillsServer
	anthropic       *anthropicServer
	downloadTimeout time.Duration
	sts             *stsServer
	clock           perch.Clock
	colibri         perch.Colibri
	release         *releaseServer
	models          *modelServer
	osRelease       string
	freeSpace       func(string) (int64, error)
	// directory is where perch init runs; outside any git repository unless
	// a test sets it, so machine tests never set up a Project.
	directory string
}

// newMachine isolates HOME and PATH so the developer's own Claude Code,
// AWS profiles and Perch data are never read or changed.
func newMachine(t *testing.T) *machineFixture {
	t.Helper()
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	m := &machineFixture{t: t, home: home, bin: bin, config: filepath.Join(home, "config.toml"),
		terminal: &scriptedTerminal{}, directory: home}
	m.machine = &recordingMachine{fixture: m}
	m.skills = newSkillsServer(t)
	m.anthropic = newAnthropicServer(t)
	m.sts = newSTSServer(t)
	m.release = newReleaseServer(t)
	m.models = newModelServer(t)
	m.osRelease = filepath.Join(home, "os-release")
	write(t, m.osRelease, "NAME=\"openSUSE Tumbleweed\"\nID=\"opensuse-tumbleweed\"\nID_LIKE=\"opensuse suse\"\n")
	write(t, m.config, "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_INIT_KEY\"\n[slots.frontier]\nmodel = \"claude-opus-5-5\"\n")
	t.Setenv("PERCH_INIT_KEY", "sk-ant-init-private-value")
	return m
}

// installClaude puts a fake claude on PATH that reports version and records
// the environment it was started with.
func (m *machineFixture) installClaude(version string) {
	m.installClaudeInto(m.bin, version)
}

func (m *machineFixture) installClaudeInto(dir, version string) {
	m.t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		m.t.Fatal(err)
	}
	script := filepath.Join(dir, "claude")
	write(m.t, script, "#!/bin/sh\nenv > \"$HOME/claude-env\"\nif [ \"$1\" = --version ]; then echo '"+version+" (Claude Code)'; exit 0; fi\nexit 2\n")
	if err := os.Chmod(script, 0700); err != nil {
		m.t.Fatal(err)
	}
}

func (m *machineFixture) init(flags ...string) error {
	var clock perch.Clock = fixedClock{}
	if m.clock != nil {
		clock = m.clock
	}
	return perch.Execute(context.Background(), append([]string{"init"}, flags...), perch.Options{
		Directory: m.directory, ConfigFile: m.config, Machine: m.machine, Terminal: m.terminal, Clock: clock, Colibri: m.colibri,
		SkillsArchive: &m.skills.pin, AnthropicURL: m.anthropic.url, DownloadTimeout: m.downloadTimeout,
		ColibriRelease: &m.release.pin, LocalModels: m.models.models, ModelURL: m.models.url, OSRelease: m.osRelease,
		FreeSpace: m.freeSpace,
	})
}

type recordingMachine struct {
	fixture     *machineFixture
	installs    []string
	fail        error
	installInto string
	packages    [][]string
	packageFail error
}

func (r *recordingMachine) InstallPackages(_ context.Context, command []string) error {
	r.packages = append(r.packages, command)
	return r.packageFail
}

func (r *recordingMachine) InstallClaudeCode(_ context.Context, version string) error {
	r.installs = append(r.installs, version)
	if r.fail != nil {
		return r.fail
	}
	if r.installInto != "" {
		r.fixture.installClaudeInto(r.installInto, version)
		return nil
	}
	r.fixture.installClaude(version)
	return nil
}

// skillsServer serves a Skills archive made by git archive, which records the
// commit id in the pax global header exactly like GitHub's codeload archives.
type skillsServer struct {
	pin      perch.SkillsArchive
	archive  []byte
	requests int
	serve    func(http.ResponseWriter, []byte)
}

func newSkillsServer(t *testing.T) *skillsServer {
	t.Helper()
	return newSkillsServerAt(t, "fixture")
}

func newSkillsServerAt(t *testing.T, message string) *skillsServer {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	write(t, filepath.Join(repo, "LICENSE"), "MIT fixture licence\n")
	write(t, filepath.Join(repo, ".claude-plugin/plugin.json"), `{"name":"mattpocock-skills"}`+"\n")
	write(t, filepath.Join(repo, "CLAUDE.md"), "fixture instructions\n")
	write(t, filepath.Join(repo, "skills/engineering/grilling/SKILL.md"), "---\nname: grilling\n---\n")
	for name, text := range setupTemplates {
		write(t, filepath.Join(repo, "skills/engineering/setup-matt-pocock-skills", name), text)
	}
	if err := os.Symlink("CLAUDE.md", filepath.Join(repo, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "-A")
	git(t, repo, "-c", "user.name=fixture", "-c", "user.email=fixture@example.com", "commit", "-qm", message)
	commit := git(t, repo, "rev-parse", "HEAD")
	archive, err := exec.Command("git", "-C", repo, "archive", "--format=tar.gz", "--prefix=skills-"+commit+"/", commit).Output()
	if err != nil {
		t.Fatal(err)
	}
	s := &skillsServer{archive: archive, serve: func(w http.ResponseWriter, body []byte) { w.Write(body) }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests++
		if r.URL.Path != "/tar.gz/"+commit {
			http.NotFound(w, r)
			return
		}
		s.serve(w, s.archive)
	}))
	t.Cleanup(server.Close)
	sum := sha256.Sum256(archive)
	s.pin = perch.SkillsArchive{URL: server.URL + "/tar.gz/" + commit, Commit: commit, SHA256: hex.EncodeToString(sum[:])}
	return s
}

// anthropicServer stands in for the free models endpoint used to check keys.
type anthropicServer struct {
	url    string
	keys   []string
	status int
}

func newAnthropicServer(t *testing.T) *anthropicServer {
	t.Helper()
	a := &anthropicServer{status: http.StatusOK}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.Header.Get("anthropic-version") == "" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		a.keys = append(a.keys, r.Header.Get("x-api-key"))
		w.WriteHeader(a.status)
		w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(server.Close)
	a.url = server.URL
	return a
}

// useBedrock switches the machine config to Bedrock with a static-key profile
// in the isolated HOME's AWS shared files.
func (m *machineFixture) useBedrock(profile, region string) {
	m.t.Helper()
	write(m.t, m.config, fmt.Sprintf("[cloud]\nauth = \"bedrock\"\nprofile = %q\nregion = %q\n[slots.frontier]\nmodel = \"eu.anthropic.claude-opus-5-5\"\n", profile, region))
	write(m.t, filepath.Join(m.home, ".aws/credentials"),
		"["+profile+"]\naws_access_key_id = AKIAPERCHINITPROFILE\naws_secret_access_key = perch-init-profile-secret\n")
	write(m.t, filepath.Join(m.home, ".aws/config"), "[profile "+profile+"]\nendpoint_url = "+m.sts.url+"\n")
}

// stsServer answers GetCallerIdentity and records which key signed each call.
type stsServer struct {
	url     string
	signers []string
	reject  string
}

var credentialScope = regexp.MustCompile(`Credential=([A-Z0-9]+)/[0-9]{8}/([a-z0-9-]+)/([a-z]+)/aws4_request`)

func newSTSServer(t *testing.T) *stsServer {
	t.Helper()
	s := &stsServer{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if scope := credentialScope.FindStringSubmatch(r.Header.Get("Authorization")); scope != nil {
			s.signers = append(s.signers, scope[1]+"/"+scope[2]+"/"+scope[3])
		}
		w.Header().Set("Content-Type", "text/xml")
		if strings.Contains(string(body), "Action=AssumeRole") {
			fmt.Fprint(w, `<AssumeRoleResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleResult><Credentials><AccessKeyId>ASIAPERCHROLEFIXTURE</AccessKeyId><SecretAccessKey>role-fixture-secret</SecretAccessKey><SessionToken>role-fixture-token</SessionToken><Expiration>2099-01-01T00:00:00Z</Expiration></Credentials><AssumedRoleUser><Arn>arn:aws:sts::000000000000:assumed-role/perch/fixture</Arn><AssumedRoleId>AROAFIXTURE:fixture</AssumedRoleId></AssumedRoleUser></AssumeRoleResult><ResponseMetadata><RequestId>fixture</RequestId></ResponseMetadata></AssumeRoleResponse>`)
			return
		}
		if !strings.Contains(string(body), "Action=GetCallerIdentity") {
			http.Error(w, "unexpected STS action", http.StatusBadRequest)
			return
		}
		if s.reject != "" {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintf(w, `<ErrorResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><Error><Type>Sender</Type><Code>%s</Code><Message>rejected by fixture</Message></Error><RequestId>fixture</RequestId></ErrorResponse>`, s.reject)
			return
		}
		fmt.Fprint(w, `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult><Arn>arn:aws:iam::000000000000:user/perch</Arn><UserId>AIDAFIXTURE</UserId><Account>000000000000</Account></GetCallerIdentityResult><ResponseMetadata><RequestId>fixture</RequestId></ResponseMetadata></GetCallerIdentityResponse>`)
	}))
	t.Cleanup(server.Close)
	s.url = server.URL
	return s
}

func TestFeatureUsesTheSkillsInstalledByInitByDefault(t *testing.T) {
	project, config := newProject(t, "true")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	write(t, config, "[cloud]\nauth = \"api-key\"\napi_key_env = \"PERCH_TEST_API_KEY\"\n[slots.frontier]\nmodel = \"claude-opus-5-5\"\n")
	grill := &replayRunner{t: t}
	runner := &specFixtureRunner{t: t, grill: grill}

	err := perch.Execute(context.Background(), []string{"feature", "Add rate limiting"}, perch.Options{
		Directory: project, ConfigFile: config, Runner: runner, Clock: fixedClock{}, Forge: &recordingForge{t: t},
		Terminal: &scriptedTerminal{answers: []string{"Use a per-client limit.", "/approve", "/approve", "/approve", "/approve"}},
	})

	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".local/share/perch/skills/255351f0a1d3a3a1b6fcf87200c1110f5e8c5777")
	requests := append(append([]perch.StageRequest{}, grill.requests...), runner.requests...)
	if len(grill.requests) == 0 || len(runner.requests) == 0 {
		t.Fatalf("want both grill and spec Stage requests, got %d grill and %d spec", len(grill.requests), len(runner.requests))
	}
	for _, request := range requests {
		if request.SkillsDirectory != want {
			t.Fatalf("want every Stage to use the pinned Skills installed by perch init (%s), got %q", want, request.SkillsDirectory)
		}
	}
}
