package perch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	mdtext "github.com/yuin/goldmark/text"
)

var htmlComment = regexp.MustCompile(`(?s)<!--(?:>|->|.*?-->|.*)`)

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

// hasTestSeams reports whether text, read as CommonMark, has a top-level
// heading named "Test seams" followed by visible content before the next
// heading of the same or a higher level. HTML comments, thematic breaks and
// empty blocks are not content.
func hasTestSeams(text string) bool {
	source := []byte(text)
	document := goldmark.DefaultParser().Parse(mdtext.NewReader(source))
	var sectionLevel int
	for node := document.FirstChild(); node != nil; node = node.NextSibling() {
		if heading, ok := node.(*ast.Heading); ok {
			if heading.Level <= sectionLevel {
				sectionLevel = 0
			}
			title := strings.ReplaceAll(blockText(heading, source), "-", " ")
			if sectionLevel == 0 && strings.EqualFold(title, "test seams") {
				sectionLevel = heading.Level
			}
			continue
		}
		if sectionLevel > 0 && node.Kind() != ast.KindThematicBreak && blockText(node, source) != "" {
			return true
		}
	}
	return false
}

// blockText returns the source text of a block and its nested blocks with HTML
// comments removed and surrounding whitespace trimmed.
func blockText(node ast.Node, source []byte) string {
	var text strings.Builder
	if node.Type() == ast.TypeBlock && node.Kind() != ast.KindThematicBreak {
		lines := node.Lines()
		for i := 0; i < lines.Len(); i++ {
			segment := lines.At(i)
			text.Write(segment.Value(source))
		}
		if block, ok := node.(*ast.HTMLBlock); ok && block.HasClosure() {
			text.Write(block.ClosureLine.Value(source))
		}
	}
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		if child.Type() == ast.TypeBlock {
			text.WriteString(" " + blockText(child, source))
		}
	}
	return strings.TrimSpace(htmlComment.ReplaceAllString(text.String(), ""))
}
