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
var markdownUnderline = regexp.MustCompile(`^ {0,3}(=+|-+)[ \t]*$`)
var markdownCommentBlock = regexp.MustCompile(`^ {0,3}<!--`)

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

// hasTestSeams reports whether text has nonempty content under a heading named
// "Test seams". It reads the CommonMark subset a Spec uses: ATX and setext
// headings, fenced code, and HTML comments as blocks or inline. Anything else,
// such as indented code, other HTML blocks, or headings nested in lists and
// block quotes, is read as paragraph text.
func hasTestSeams(text string) bool {
	lines := strings.Split(text, "\n")
	var fence string
	var sectionLevel int
	var inComment, inCommentBlock bool
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		marker := markdownFence.FindStringSubmatch(line)
		if fence != "" {
			if marker != nil && marker[1][0] == fence[0] && len(marker[1]) >= len(fence) && strings.TrimSpace(marker[2]) == "" {
				fence = ""
			} else if sectionLevel > 0 && strings.TrimSpace(line) != "" {
				return true
			}
			continue
		}
		if inCommentBlock {
			inCommentBlock = !strings.Contains(line, "-->")
			continue
		}
		if !inComment && markdownCommentBlock.MatchString(line) {
			inCommentBlock = !strings.Contains(line[strings.Index(line, "<!--")+4:], "-->")
			continue
		}
		line, inComment = withoutHTMLComments(line, inComment)
		if marker = markdownFence.FindStringSubmatch(line); marker != nil {
			fence = marker[1]
			continue
		}
		var level int
		var title string
		if heading := markdownHeading.FindStringSubmatch(line); heading != nil {
			level, title = len(heading[1]), strings.TrimSpace(heading[2])
			if index := strings.LastIndex(title, " #"); index >= 0 && strings.Trim(title[index+1:], "#") == "" {
				title = strings.TrimSpace(title[:index])
			}
		} else if strings.TrimSpace(line) == "" || markdownUnderline.MatchString(line) {
			continue
		} else {
			end := i + 1
			for !inComment && end < len(lines) && isParagraphContinuation(lines[end]) {
				end++
			}
			if !inComment && end < len(lines) && markdownUnderline.MatchString(lines[end]) {
				level = 1
				if strings.TrimSpace(lines[end])[0] == '-' {
					level = 2
				}
				parts := []string{strings.TrimSpace(line)}
				for _, continuation := range lines[i+1 : end] {
					parts = append(parts, strings.TrimSpace(continuation))
				}
				title, i = strings.Join(parts, " "), end
			} else if sectionLevel > 0 {
				return true
			} else {
				if !inComment {
					i = end - 1
				}
				continue
			}
		}
		if level <= sectionLevel {
			sectionLevel = 0
		}
		if strings.EqualFold(strings.ReplaceAll(title, "-", " "), "test seams") {
			sectionLevel = level
		}
	}
	return false
}

// isParagraphContinuation reports whether line continues a paragraph, so a
// setext underline after it makes the whole paragraph a heading.
func isParagraphContinuation(line string) bool {
	return strings.TrimSpace(line) != "" && !strings.Contains(line, "<!--") &&
		markdownFence.FindStringSubmatch(line) == nil && !markdownHeading.MatchString(line) &&
		!markdownUnderline.MatchString(line)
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
