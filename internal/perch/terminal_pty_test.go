package perch_test

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
	"github.com/creack/pty"
)

func TestFeatureEditorCanReadControllingTerminal(t *testing.T) {
	project, config := newProject(t, "true")
	editor := filepath.Join(t.TempDir(), "editor")
	write(t, editor, "#!/bin/sh\nprintf 'EDITOR_READY\\n'\nIFS= read -r answer < /dev/tty\nprintf '%s' \"$answer\" > \"$1\"\n")
	if err := os.Chmod(editor, 0700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestFeaturePTYChild$")
	cmd.Env = append(os.Environ(), "PERCH_PTY_CHILD=1", "PERCH_PTY_PROJECT="+project,
		"PERCH_PTY_CONFIG="+config, "PERCH_PTY_EDITOR="+editor)
	terminal, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.Close()
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(terminal)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if _, err := terminal.WriteString("/edit\n"); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	var waitErr error
	for lines != nil || done != nil {
		select {
		case line, ok := <-lines:
			if !ok {
				lines = nil
				continue
			}
			output.WriteString(line + "\n")
			if strings.Contains(line, "EDITOR_READY") {
				if _, err := terminal.WriteString("Use a per-client limit.\n"); err != nil {
					t.Fatal(err)
				}
			}
			if strings.Contains(line, "The design now specifies") || strings.Contains(line, "Request changes inline") ||
				strings.Contains(line, "Override a rating with") || strings.Contains(line, "open a draft pull request, or /quit") {
				if _, err := terminal.WriteString("/approve\n"); err != nil {
					t.Fatal(err)
				}
			}
		case waitErr = <-done:
			done = nil
		case <-ctx.Done():
			t.Fatalf("editor did not finish on its controlling terminal:\n%s", output.String())
		}
	}
	if waitErr != nil || !strings.Contains(output.String(), "Checkpoint: perch/pty-editor (grill)") {
		t.Fatalf("PTY-backed feature failed: %v\n%s", waitErr, output.String())
	}
}

func TestFeaturePTYChild(t *testing.T) {
	if os.Getenv("PERCH_PTY_CHILD") != "1" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := perch.Execute(ctx, []string{"feature", "pty editor"}, perch.Options{
		Directory: os.Getenv("PERCH_PTY_PROJECT"), ConfigFile: os.Getenv("PERCH_PTY_CONFIG"),
		Runner: &specFixtureRunner{t: t, grill: &replayRunner{t: t}}, Terminal: perch.NewConsole(os.Stdin, os.Stdout, os.Getenv("PERCH_PTY_EDITOR")),
		Clock: fixedClock{}, Forge: &recordingForge{t: t},
	})
	if err != nil {
		t.Fatal(err)
	}
}
