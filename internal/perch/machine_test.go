package perch_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LouisParkin/Perch/internal/perch"
)

func TestOfficialInstallerRunsTheScriptForTheRequestedVersionInIsolation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, name := range []string{"CLAUDECODE", "CLAUDE_CONFIG_DIR", "ANTHROPIC_API_KEY", "AWS_PROFILE", "AWS_SECRET_ACCESS_KEY"} {
		t.Setenv(name, "must-not-inherit")
	}
	installer := newInstallerServer(t, `printf '%s\n' "$@" > "$HOME/installer-args"; env > "$HOME/installer-env"`)

	if err := installer.InstallClaudeCode(context.Background(), "2.1.332"); err != nil {
		t.Fatal(err)
	}

	if got := read(t, filepath.Join(home, "installer-args")); got != "2.1.332\n" {
		t.Fatalf("installer arguments = %q, want only the version", got)
	}
	env := read(t, filepath.Join(home, "installer-env"))
	if strings.Contains(env, "must-not-inherit") {
		t.Fatalf("installer inherited the parent environment:\n%s", env)
	}
	if !strings.Contains(env, "HOME="+home) {
		t.Fatal("installer did not get HOME")
	}
}

func TestOfficialInstallerReportsFailures(t *testing.T) {
	t.Run("script cannot be downloaded", func(t *testing.T) {
		server := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(server.Close)

		err := (&perch.OfficialInstaller{ScriptURL: server.URL + "/install.sh"}).InstallClaudeCode(context.Background(), "2.1.332")

		if err == nil || !strings.Contains(err.Error(), "404") {
			t.Fatalf("want the download failure reported, got %v", err)
		}
	})
	t.Run("script fails", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		installer := newInstallerServer(t, `echo "no space left on device" >&2; exit 3`)

		err := installer.InstallClaudeCode(context.Background(), "2.1.332")

		if err == nil || !strings.Contains(err.Error(), "no space left on device") {
			t.Fatalf("want the installer's output in the error, got %v", err)
		}
	})
}

func newInstallerServer(t *testing.T, script string) *perch.OfficialInstaller {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/install.sh" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte("#!/bin/bash\n" + script + "\n"))
	}))
	t.Cleanup(server.Close)
	return &perch.OfficialInstaller{ScriptURL: server.URL + "/install.sh"}
}

func TestOfficialInstallerRunsOnlySudoPackageCommands(t *testing.T) {
	err := (&perch.OfficialInstaller{}).InstallPackages(context.Background(), []string{"sh", "-c", "true"})

	if err == nil || !strings.Contains(err.Error(), "sudo") {
		t.Fatalf("want a non-sudo command refused, got %v", err)
	}
}
