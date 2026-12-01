package perch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var markdownHeading = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.+?)\s*$`)
var markdownFence = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})(.*)$")

func readSpec(worktree string) (string, error) {
	path := specPath(worktree)
	full := worktree
	parts := strings.Split(path, string(filepath.Separator))
	for i, part := range parts {
		full = filepath.Join(full, part)
		info, err := os.Lstat(full)
		if err != nil {
			return "", fmt.Errorf("spec: read Spec %s: %w", path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("spec: Spec path %s must not contain a symlink", path)
		}
		if (i < len(parts)-1 && !info.IsDir()) || (i == len(parts)-1 && !info.Mode().IsRegular()) {
			return "", fmt.Errorf("spec: %s must be a regular file beneath real directories", path)
		}
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return "", fmt.Errorf("spec: read Spec %s: %w", path, err)
	}
	if !hasTestSeams(string(data)) {
		return "", fmt.Errorf("spec: %s must have a nonempty test-seams section under a Markdown heading named 'Test seams'", path)
	}
	return string(data), nil
}

// refuseUnreviewedChanges fails if the worktree holds any change besides the
// approved Spec, since approving the Spec must not commit unseen files.
func refuseUnreviewedChanges(ctx context.Context, worktree, spec string) error {
	// Without --no-renames, a staged rename onto the Spec path would hide the
	// source file's deletion behind the Spec's own name.
	changed, err := gitCommand(ctx, worktree, "diff", "--name-only", "--no-renames", "-z", "HEAD")
	if err != nil {
		return err
	}
	untracked, err := gitCommand(ctx, worktree, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return err
	}
	var unreviewed []string
	for _, file := range strings.Split(changed+"\x00"+untracked, "\x00") {
		if file != "" && file != filepath.ToSlash(spec) {
			unreviewed = append(unreviewed, file)
		}
	}
	if len(unreviewed) > 0 {
		return fmt.Errorf("spec: refusing to checkpoint changes the developer did not review: %s", strings.Join(unreviewed, ", "))
	}
	return nil
}

func hasTestSeams(text string) bool {
	var fence string
	var sectionLevel int
	var inComment bool
	for _, line := range strings.Split(text, "\n") {
		marker := markdownFence.FindStringSubmatch(line)
		if fence != "" {
			if marker != nil && marker[1][0] == fence[0] && len(marker[1]) >= len(fence) && strings.TrimSpace(marker[2]) == "" {
				fence = ""
			} else if sectionLevel > 0 && strings.TrimSpace(line) != "" {
				return true
			}
			continue
		}
		line, inComment = withoutHTMLComments(line, inComment)
		marker = markdownFence.FindStringSubmatch(line)
		if marker != nil {
			fence = marker[1]
			continue
		}
		heading := markdownHeading.FindStringSubmatch(line)
		if heading != nil {
			if len(heading[1]) <= sectionLevel {
				sectionLevel = 0
			}
			title := strings.TrimSpace(heading[2])
			if index := strings.LastIndex(title, " #"); index >= 0 && strings.Trim(title[index+1:], "#") == "" {
				title = strings.TrimSpace(title[:index])
			}
			if strings.EqualFold(strings.ReplaceAll(title, "-", " "), "test seams") {
				sectionLevel = len(heading[1])
			}
		} else if sectionLevel > 0 && strings.TrimSpace(line) != "" {
			return true
		}
	}
	return false
}

// withoutHTMLComments removes comment text from a line outside fences, since
// comments render nothing and must not count as headings or content.
func withoutHTMLComments(line string, inComment bool) (string, bool) {
	var kept strings.Builder
	for line != "" {
		if inComment {
			end := strings.Index(line, "-->")
			if end < 0 {
				return kept.String(), true
			}
			line, inComment = line[end+3:], false
			continue
		}
		start := strings.Index(line, "<!--")
		if start < 0 {
			kept.WriteString(line)
			break
		}
		kept.WriteString(line[:start])
		line, inComment = line[start+4:], true
	}
	return kept.String(), inComment
}
