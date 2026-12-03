package perch

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

type Console struct {
	reader *bufio.Reader
	input  io.Reader
	output io.Writer
	editor string
}

func NewConsole(input io.Reader, output io.Writer, editor string) *Console {
	return &Console{reader: bufio.NewReader(input), input: input, output: output, editor: editor}
}

func (c *Console) Show(text string) error {
	_, err := io.WriteString(c.output, text)
	return err
}

func (c *Console) Answer(ctx context.Context) (string, error) {
	for {
		if err := c.Show("> "); err != nil {
			return "", err
		}
		answer, err := c.AnswerLine(ctx)
		if err != nil {
			return "", err
		}
		if answer == "/edit" {
			answer, err = c.edit(ctx)
			if err != nil {
				return "", err
			}
		}
		if answer != "" {
			return answer, nil
		}
		if err := c.Show("Empty answer; enter text, /edit, /approve or /quit.\n"); err != nil {
			return "", err
		}
	}
}

// AnswerLine reads one line, which may be empty, for questions where Enter
// accepts an offered value.
func (c *Console) AnswerLine(ctx context.Context) (string, error) {
	type lineResult struct {
		text string
		err  error
	}
	lines := make(chan lineResult, 1)
	go func() {
		text, err := c.reader.ReadString('\n')
		lines <- lineResult{text, err}
	}()
	var line lineResult
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case line = <-lines:
	}
	if line.err != nil && (line.err != io.EOF || line.text == "") {
		return "", fmt.Errorf("read answer: %w", line.err)
	}
	return strings.TrimSpace(line.text), nil
}

func (c *Console) edit(ctx context.Context) (string, error) {
	if strings.TrimSpace(c.editor) == "" {
		return "", fmt.Errorf("$EDITOR is not set")
	}
	file, err := os.CreateTemp("", "perch-answer-*.txt")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	if err := file.Close(); err != nil {
		return "", err
	}
	// Keep the editor in the terminal's foreground group. exec replaces the
	// shell so cancellation targets the editor; the path stays a separate argument.
	cmd := exec.CommandContext(ctx, "sh", "-c", "exec "+c.editor+` "$1"`, "perch-editor", file.Name())
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin, cmd.Stdout, cmd.Stderr = c.input, c.output, c.output
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("$EDITOR failed: %w", err)
	}
	data, err := os.ReadFile(file.Name())
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}
