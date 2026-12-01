package perch

import (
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
		return "", fmt.Errorf("spec: %s must have a nonempty test-seams section headed '## Test seams'", path)
	}
	return string(data), nil
}

func hasTestSeams(text string) bool {
	var fence string
	var sectionLevel int
	for _, line := range strings.Split(text, "\n") {
		marker := markdownFence.FindStringSubmatch(line)
		if fence != "" {
			if marker != nil && marker[1][0] == fence[0] && len(marker[1]) >= len(fence) && strings.TrimSpace(marker[2]) == "" {
				fence = ""
			}
			continue
		}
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
