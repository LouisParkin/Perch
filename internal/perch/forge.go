package perch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
)

// GitHubForge opens pull requests with the gh CLI already authenticated on
// the machine. Perch never handles GitHub credentials itself.
type GitHubForge struct {
	Executable string
}

func (f *GitHubForge) EnsureDraftPR(ctx context.Context, pr DraftPR) (string, error) {
	remote, err := gitCommand(ctx, pr.Directory, "remote", "get-url", pr.Remote)
	if err != nil {
		return "", err
	}
	repo, err := githubRepository(remote)
	if err != nil {
		return "", fmt.Errorf("%s: %w", pr.Remote, err)
	}
	// --head matches the branch name in any repository, so a fork's pull
	// request from a branch of the same name is listed too.
	listed, err := f.gh(ctx, pr.Directory, nil, "pr", "list", "--repo", repo, "--head", pr.Branch,
		"--state", "open", "--json", "url,headRepositoryOwner,isCrossRepository", "--limit", "100")
	if err != nil {
		return "", err
	}
	var open []struct {
		URL                 string `json:"url"`
		IsCrossRepository   bool   `json:"isCrossRepository"`
		HeadRepositoryOwner struct {
			Login string `json:"login"`
		} `json:"headRepositoryOwner"`
	}
	if err := json.Unmarshal([]byte(listed), &open); err != nil {
		return "", fmt.Errorf("parse gh pr list: %w", err)
	}
	owner := strings.Split(repo, "/")[1]
	for _, candidate := range open {
		if !candidate.IsCrossRepository && strings.EqualFold(candidate.HeadRepositoryOwner.Login, owner) {
			return candidate.URL, nil
		}
	}
	created, err := f.gh(ctx, pr.Directory, strings.NewReader(pr.Body), "pr", "create", "--repo", repo,
		"--head", pr.Branch, "--base", pr.Base, "--draft", "--title", pr.Title, "--body-file", "-")
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(created), "\n")
	return strings.TrimSpace(lines[len(lines)-1]), nil
}

func (f *GitHubForge) gh(ctx context.Context, dir string, stdin io.Reader, args ...string) (string, error) {
	executable := f.Executable
	if executable == "" {
		executable = "gh"
	}
	cmd := processCommand(ctx, executable, args...)
	cmd.Dir, cmd.Stdin = dir, stdin
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "NO_COLOR=1")
	var stdout bytes.Buffer
	stderr := &limitedBuffer{limit: 16 << 10}
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("gh %s %s: %w: %s", args[0], args[1], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// githubRepository turns a remote URL into gh's HOST/OWNER/REPO form,
// dropping any credentials embedded in it.
func githubRepository(remote string) (string, error) {
	var host, path string
	if strings.Contains(remote, "://") {
		parsed, err := url.Parse(remote)
		if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http" && parsed.Scheme != "ssh") {
			return "", fmt.Errorf("the remote URL is not a GitHub repository")
		}
		host, path = parsed.Hostname(), parsed.Path
	} else if before, after, ok := strings.Cut(remote, ":"); ok && !strings.Contains(before, "/") {
		_, host, _ = strings.Cut(before, "@")
		if host == "" {
			host = before
		}
		path = after
	}
	parts := strings.Split(strings.TrimSuffix(strings.Trim(path, "/"), ".git"), "/")
	if host == "" || len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", fmt.Errorf("the remote URL is not a GitHub repository")
	}
	return host + "/" + parts[0] + "/" + parts[1], nil
}
