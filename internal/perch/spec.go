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

// maxSpecBytes bounds the model-written Spec, because Markdown parsing can be
// superlinear on adversarial input.
const maxSpecBytes = 256 << 10

// htmlMarkup matches what an HTML block renders without text: comments,
// including the empty <!--> and <!---> forms and an unclosed comment running
// to the end, and tags, CDATA sections and processing instructions.
var htmlMarkup = regexp.MustCompile(`(?s)<!--(?:>|->|.*?-->|.*)|<[^>]*>`)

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
		if i == len(parts)-1 && info.Size() > maxSpecBytes {
			return "", fmt.Errorf("spec: %s is larger than %d KiB", path, maxSpecBytes>>10)
		}
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return "", fmt.Errorf("spec: read Spec %s: %w", path, err)
	}
	if len(data) > maxSpecBytes {
		return "", fmt.Errorf("spec: %s is larger than %d KiB", path, maxSpecBytes>>10)
	}
	if !hasTestSeams(string(data)) {
		return "", fmt.Errorf("spec: %s must have a nonempty test-seams section under a Markdown heading named 'Test seams'", path)
	}
	return string(data), nil
}

// refuseUnreviewedChanges fails if the worktree holds any change besides the
// approved Spec, since approving the Spec must not commit unseen files.
// refuseUnreviewedChanges fails if the worktree has changed or new files
// other than those the developer reviewed for this Stage.
func refuseUnreviewedChanges(ctx context.Context, worktree, stage string, reviewed func(file string) bool) error {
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
		if file != "" && !reviewed(file) {
			unreviewed = append(unreviewed, file)
		}
	}
	if len(unreviewed) > 0 {
		return fmt.Errorf("%s: refusing to checkpoint changes the developer did not review: %s", stage, strings.Join(unreviewed, ", "))
	}
	return nil
}

// hasTestSeams reports whether text, read as CommonMark, has a top-level
// heading named "Test seams" followed by visible content before the next
// heading of the same or a higher level.
func hasTestSeams(text string) bool {
	source := []byte(text)
	document := goldmark.DefaultParser().Parse(mdtext.NewReader(source))
	var sectionLevel int
	for node := document.FirstChild(); node != nil; node = node.NextSibling() {
		if heading, ok := node.(*ast.Heading); ok {
			if heading.Level <= sectionLevel {
				sectionLevel = 0
			}
			title := strings.Join(strings.Fields(strings.ReplaceAll(visibleText(heading, source), "-", " ")), " ")
			if sectionLevel == 0 && strings.EqualFold(title, "test seams") {
				sectionLevel = heading.Level
			}
			continue
		}
		if sectionLevel > 0 && strings.TrimSpace(visibleText(node, source)) != "" {
			return true
		}
	}
	return false
}

// visibleText returns the text a block renders: inline text and code, but not
// markup, raw HTML or link reference definitions.
func visibleText(node ast.Node, source []byte) string {
	var text strings.Builder
	switch n := node.(type) {
	case *ast.FencedCodeBlock, *ast.CodeBlock:
		lines := n.Lines()
		for i := 0; i < lines.Len(); i++ {
			segment := lines.At(i)
			text.Write(segment.Value(source))
		}
	case *ast.HTMLBlock:
		var raw strings.Builder
		lines := n.Lines()
		for i := 0; i < lines.Len(); i++ {
			segment := lines.At(i)
			raw.Write(segment.Value(source))
		}
		if n.HasClosure() {
			raw.Write(n.ClosureLine.Value(source))
		}
		text.WriteString(htmlMarkup.ReplaceAllString(raw.String(), ""))
	case *ast.Text:
		text.Write(n.Segment.Value(source))
		if n.SoftLineBreak() || n.HardLineBreak() {
			text.WriteByte(' ')
		}
	case *ast.String:
		text.Write(n.Value)
	case *ast.AutoLink:
		text.Write(n.Label(source))
	}
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		text.WriteString(visibleText(child, source))
	}
	return text.String()
}
