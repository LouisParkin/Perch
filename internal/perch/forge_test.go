package perch_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LouisParkin/Perch/internal/perch"
)

// fakeGH puts a gh on PATH that keeps one open pull request in state and
// records each invocation's arguments, one per line, ending with "<end>".
const fakeGH = `#!/bin/sh
state="$PERCH_FAKE_GH_STATE"
for arg in "$@"; do printf '%s\n' "$arg"; done >> "$state/calls"
echo '<end>' >> "$state/calls"
echo "GH_PROMPT_DISABLED=$GH_PROMPT_DISABLED" >> "$state/env"
if [ -e "$state/fail" ]; then cat "$state/fail" >&2; exit 1; fi
case "$1 $2" in
"pr list")
  if [ -e "$state/pr" ]; then printf '[{"url":"%s"}]\n' "$(cat "$state/pr")"; else echo '[]'; fi ;;
"pr create")
  cat > "$state/body"
  echo 'https://github.com/acme/widgets/pull/7' > "$state/pr"
  echo 'Creating draft pull request for perch/add-rate-limiting into main in acme/widgets' >&2
  echo 'https://github.com/acme/widgets/pull/7' ;;
*) exit 2 ;;
esac
`

func newFakeGH(t *testing.T, origin string) (string, string) {
	t.Helper()
	bin, state := t.TempDir(), t.TempDir()
	write(t, filepath.Join(bin, "gh"), fakeGH)
	if err := os.Chmod(filepath.Join(bin, "gh"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PERCH_FAKE_GH_STATE", state)
	project := t.TempDir()
	git(t, project, "init", "-q")
	git(t, project, "remote", "add", "origin", origin)
	return project, state
}

func ghCalls(t *testing.T, state string) [][]string {
	t.Helper()
	var calls [][]string
	for _, call := range strings.Split(strings.TrimSuffix(read(t, filepath.Join(state, "calls")), "<end>\n"), "<end>\n") {
		calls = append(calls, strings.Split(strings.TrimSuffix(call, "\n"), "\n"))
	}
	return calls
}

func TestGitHubForgeOpensOneDraftPRPerBranch(t *testing.T) {
	project, state := newFakeGH(t, "https://x-access-token:ghp_privatevalue@github.com/acme/widgets.git")
	forge := &perch.GitHubForge{}
	pr := perch.DraftPR{Directory: project, Remote: "origin", Branch: "perch/add-rate-limiting",
		Title: "Rate-limit Visits per client", Body: "## Summary\n\nA limiter.\n"}

	first, err := forge.EnsureDraftPR(context.Background(), pr)
	if err != nil {
		t.Fatal(err)
	}
	second, err := forge.EnsureDraftPR(context.Background(), pr)
	if err != nil {
		t.Fatal(err)
	}

	if first != "https://github.com/acme/widgets/pull/7" || second != first {
		t.Fatalf("want the same PR URL twice, got %q and %q", first, second)
	}
	calls := ghCalls(t, state)
	var creates [][]string
	for _, call := range calls {
		if strings.Join(call[:2], " ") == "pr create" {
			creates = append(creates, call)
		}
		if strings.Contains(strings.Join(call, " "), "ghp_privatevalue") {
			t.Fatalf("passed the remote's credential to gh: %q", call)
		}
		if !strings.Contains("\n"+strings.Join(call, "\n")+"\n", "\n--repo\ngithub.com/acme/widgets\n") {
			t.Errorf("gh not pointed at origin's repository: %q", call)
		}
	}
	if len(creates) != 1 {
		t.Fatalf("want exactly one gh pr create, got %q", calls)
	}
	create := "\n" + strings.Join(creates[0], "\n") + "\n"
	for _, want := range []string{"\n--draft\n", "\n--head\nperch/add-rate-limiting\n", "\n--title\nRate-limit Visits per client\n", "\n--body-file\n-\n"} {
		if !strings.Contains(create, want) {
			t.Errorf("gh pr create lacks %q: %q", strings.TrimSpace(want), creates[0])
		}
	}
	if got := read(t, filepath.Join(state, "body")); got != pr.Body {
		t.Fatalf("gh got body %q", got)
	}
	if env := read(t, filepath.Join(state, "env")); strings.Contains(env, "GH_PROMPT_DISABLED=\n") {
		t.Fatal("gh may prompt on a terminal Perch owns")
	}
}

func TestGitHubForgeResolvesTheRepositoryFromTheRemote(t *testing.T) {
	for _, origin := range []string{"git@github.com:acme/widgets.git", "ssh://git@github.com/acme/widgets", "https://github.com/acme/widgets"} {
		t.Run(origin, func(t *testing.T) {
			project, state := newFakeGH(t, origin)
			if _, err := (&perch.GitHubForge{}).EnsureDraftPR(context.Background(), perch.DraftPR{
				Directory: project, Remote: "origin", Branch: "perch/x", Title: "T", Body: "B"}); err != nil {
				t.Fatal(err)
			}
			if call := ghCalls(t, state)[0]; !strings.Contains(strings.Join(call, "\n"), "--repo\ngithub.com/acme/widgets") {
				t.Fatalf("wrong repository: %q", call)
			}
		})
	}
}

func TestGitHubForgeReportsFailures(t *testing.T) {
	t.Run("gh fails", func(t *testing.T) {
		project, state := newFakeGH(t, "https://github.com/acme/widgets.git")
		write(t, filepath.Join(state, "fail"), "HTTP 401: Bad credentials\n")
		_, err := (&perch.GitHubForge{}).EnsureDraftPR(context.Background(), perch.DraftPR{
			Directory: project, Remote: "origin", Branch: "perch/x", Title: "T", Body: "B"})
		if err == nil || !strings.Contains(err.Error(), "HTTP 401: Bad credentials") {
			t.Fatalf("want gh's error reported, got %v", err)
		}
	})
	t.Run("not a GitHub remote", func(t *testing.T) {
		project, state := newFakeGH(t, filepath.Join(t.TempDir(), "remote.git"))
		_, err := (&perch.GitHubForge{}).EnsureDraftPR(context.Background(), perch.DraftPR{
			Directory: project, Remote: "origin", Branch: "perch/x", Title: "T", Body: "B"})
		if err == nil || !strings.Contains(err.Error(), "not a GitHub repository") {
			t.Fatalf("want a clear error, got %v", err)
		}
		if _, err := os.Stat(filepath.Join(state, "calls")); !os.IsNotExist(err) {
			t.Fatal("ran gh without a repository")
		}
	})
}
