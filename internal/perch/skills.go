package perch

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// SkillsArchive pins the Skills fork to one commit and the SHA256 of its
// archive (ADR-0001).
type SkillsArchive struct {
	URL    string
	Commit string
	SHA256 string
}

const skillsRepository = "LouisParkin/skills"

var pinnedSkills = SkillsArchive{
	URL:    "https://codeload.github.com/LouisParkin/skills/tar.gz/255351f0a1d3a3a1b6fcf87200c1110f5e8c5777",
	Commit: "255351f0a1d3a3a1b6fcf87200c1110f5e8c5777",
	SHA256: "c9a9ef76cfc11cfc737084ba2db48eeb371e8194076bd2dd49e67603dd0f8f07",
}

const (
	defaultDownloadTimeout = 5 * time.Minute
	maxSkillsArchiveBytes  = 32 << 20
	maxSkillsTreeBytes     = 64 << 20
	skillsMarker           = ".perch-skills.json"
)

type skillsMarkerFile struct {
	Repository string `json:"repository"`
	Commit     string `json:"commit"`
	SHA256     string `json:"sha256"`
}

func perchDataDirectory() (string, error) {
	if dir := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(dir) {
		return filepath.Join(dir, "perch"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "perch"), nil
}

func skillsDirectory(pin SkillsArchive) (string, error) {
	data, err := perchDataDirectory()
	if err != nil {
		return "", err
	}
	return filepath.Join(data, "skills", pin.Commit), nil
}

// ensureSkills installs the pinned Skills unless a verified copy is already
// present. It reports whether it downloaded anything.
func ensureSkills(ctx context.Context, pin SkillsArchive, timeout time.Duration) (string, bool, error) {
	dir, err := skillsDirectory(pin)
	if err != nil {
		return "", false, err
	}
	if skillsVerified(dir, pin) {
		return dir, false, nil
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", false, err
	}
	unlock, err := lockInstall(ctx, filepath.Join(filepath.Dir(parent), ".skills.lock"), "the Skills", timeout)
	if err != nil {
		return "", false, err
	}
	defer unlock()
	if skillsVerified(dir, pin) {
		return dir, false, nil
	}
	// With the lock held no other init is running here, so any staging
	// directory is left over from a killed init. Nothing in it was ever
	// verified, so it is discarded rather than resumed.
	stale, err := filepath.Glob(filepath.Join(parent, ".partial-*"))
	if err != nil {
		return "", false, err
	}
	for _, leftover := range stale {
		if err := os.RemoveAll(leftover); err != nil {
			return "", false, err
		}
	}
	staging, err := os.MkdirTemp(parent, ".partial-")
	if err != nil {
		return "", false, err
	}
	defer os.RemoveAll(staging)
	archive := filepath.Join(staging, "archive.tar.gz")
	downloadCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	digest, err := download(downloadCtx, pin.URL, archive, maxSkillsArchiveBytes)
	if errors.Is(downloadCtx.Err(), context.DeadlineExceeded) {
		return "", false, fmt.Errorf("download Skills: no complete response within %s", timeout)
	}
	if err != nil {
		return "", false, fmt.Errorf("download Skills: %w", err)
	}
	// Nothing is extracted until the archive is known to be the pinned one.
	if err := checkSkillsRevision(archive, pin.Commit); err != nil {
		return "", false, err
	}
	if digest != pin.SHA256 {
		return "", false, fmt.Errorf("Skills archive SHA256 %s does not match the pinned %s; the download was changed or tampered with", digest, pin.SHA256)
	}
	tree := filepath.Join(staging, "tree")
	if err := extractTree(archive, tree, "Skills", true, maxSkillsTreeBytes); err != nil {
		return "", false, err
	}
	if info, err := os.Lstat(filepath.Join(tree, "LICENSE")); err != nil || !info.Mode().IsRegular() {
		return "", false, fmt.Errorf("Skills archive has no LICENSE file")
	}
	marker, err := json.Marshal(skillsMarkerFile{Repository: skillsRepository, Commit: pin.Commit, SHA256: pin.SHA256})
	if err != nil {
		return "", false, err
	}
	if err := os.WriteFile(filepath.Join(tree, skillsMarker), marker, 0600); err != nil {
		return "", false, err
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", false, err
	}
	if err := os.Rename(tree, dir); err != nil {
		return "", false, err
	}
	return dir, true, nil
}

// lockInstall takes the cross-process lock that serialises installing what,
// from cleaning up staging until publication. It polls so that cancelling ctx
// still stops a waiting init, and gives up after timeout.
func lockInstall(ctx context.Context, lock, what string, timeout time.Duration) (func(), error) {
	deadline := time.Now().Add(timeout)
	file, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { file.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			file.Close()
			return nil, fmt.Errorf("lock the installation of %s: %w", what, err)
		}
		if time.Now().After(deadline) {
			file.Close()
			return nil, fmt.Errorf("another perch init has been installing %s for over %s; rerun perch init once it has finished", what, timeout)
		}
		select {
		case <-ctx.Done():
			file.Close()
			return nil, fmt.Errorf("waiting for another perch init to finish installing %s: %w", what, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func skillsVerified(dir string, pin SkillsArchive) bool {
	data, err := os.ReadFile(filepath.Join(dir, skillsMarker))
	if err != nil {
		return false
	}
	var marker skillsMarkerFile
	if json.Unmarshal(data, &marker) != nil || marker.Commit != pin.Commit || marker.SHA256 != pin.SHA256 {
		return false
	}
	info, err := os.Lstat(filepath.Join(dir, "LICENSE"))
	return err == nil && info.Mode().IsRegular()
}

func download(ctx context.Context, url, file string, limit int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	out, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, hash), io.LimitReader(resp.Body, limit+1))
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if n > limit {
		return "", fmt.Errorf("archive is larger than %d bytes", limit)
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return "", fmt.Errorf("archive ended after %d of %d bytes", n, resp.ContentLength)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func openArchive(archive, what string) (*tar.Reader, func() error, error) {
	file, err := os.Open(archive)
	if err != nil {
		return nil, nil, err
	}
	gz, err := gzip.NewReader(file)
	if err != nil {
		file.Close()
		return nil, nil, fmt.Errorf("%s archive is not gzip: %w", what, err)
	}
	return tar.NewReader(gz), file.Close, nil
}

// checkSkillsRevision reads only the pax global header, where git archive
// records the commit id.
func checkSkillsRevision(archive, commit string) error {
	reader, closeArchive, err := openArchive(archive, "Skills")
	if err != nil {
		return err
	}
	defer closeArchive()
	header, err := reader.Next()
	if err != nil {
		return fmt.Errorf("read Skills archive: %w", err)
	}
	if header.Typeflag != tar.TypeXGlobalHeader || header.PAXRecords["comment"] != commit {
		return fmt.Errorf("Skills archive revision %q does not match the pinned commit %s", header.PAXRecords["comment"], commit)
	}
	return nil
}

// extractTree unpacks a tarball into tree, without its top-level directory
// when stripRoot is set (git archive's layout). Every entry must stay inside
// tree: symlink targets are relative with no ".." component, and no entry is
// created beneath a symlink, so link chains cannot climb out.
func extractTree(archive, tree, what string, stripRoot bool, limit int64) error {
	reader, closeArchive, err := openArchive(archive, what)
	if err != nil {
		return err
	}
	defer closeArchive()
	if err := os.Mkdir(tree, 0700); err != nil {
		return err
	}
	root := ""
	var total int64
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read %s archive: %w", what, err)
		}
		if header.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		rel := strings.TrimSuffix(strings.TrimPrefix(header.Name, "./"), "/")
		if stripRoot {
			var top string
			top, rel, _ = strings.Cut(header.Name, "/")
			if root == "" {
				root = top
			}
			rel = strings.TrimSuffix(rel, "/")
			if top != root {
				return fmt.Errorf("%s archive entry %q is outside its top-level directory", what, header.Name)
			}
		}
		if strings.HasPrefix(header.Name, "/") {
			return fmt.Errorf("%s archive entry %q is outside its top-level directory", what, header.Name)
		}
		if rel == "" {
			continue
		}
		if clean := path.Clean(rel); clean != rel || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("%s archive entry %q has an unsafe path", what, header.Name)
		}
		if err := refuseSymlinkedParents(tree, rel); err != nil {
			return fmt.Errorf("%s archive entry %q: %w", what, header.Name, err)
		}
		target := filepath.Join(tree, filepath.FromSlash(rel))
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
		case tar.TypeReg:
			total += header.Size
			if total > limit {
				return fmt.Errorf("%s archive expands beyond %d bytes", what, limit)
			}
			if err := writeArchiveFile(reader, target, header); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if path.IsAbs(header.Linkname) || slices.Contains(strings.Split(header.Linkname, "/"), "..") {
				return fmt.Errorf("%s archive link %q must point down into the archive, not to %q", what, header.Name, header.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			if err := os.Symlink(header.Linkname, target); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s archive entry %q has unsupported type %q", what, header.Name, header.Typeflag)
		}
	}
}

// refuseSymlinkedParents fails if any existing parent directory of rel inside
// tree is a symlink, so nothing is written through a link.
func refuseSymlinkedParents(tree, rel string) error {
	dir := tree
	parts := strings.Split(rel, "/")
	for _, part := range parts[:len(parts)-1] {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("is beneath the symlink %s", part)
		}
	}
	return nil
}

func writeArchiveFile(reader io.Reader, target string, header *tar.Header) error {
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	mode := os.FileMode(0644)
	if header.Mode&0111 != 0 {
		mode = 0755
	}
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.CopyN(out, reader, header.Size)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	return err
}

const maxSkillBytes = 256 << 10

// skillText is the pinned Skill's SKILL.md, wherever the fork files it.
func skillText(skillsDirectory, name string) (string, bool) {
	if skillsDirectory == "" {
		return "", false
	}
	matches, err := filepath.Glob(filepath.Join(skillsDirectory, "skills", "*", name, "SKILL.md"))
	if err != nil || len(matches) != 1 {
		return "", false
	}
	file, err := os.Open(matches[0])
	if err != nil {
		return "", false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxSkillBytes+1))
	if err != nil || len(data) > maxSkillBytes {
		return "", false
	}
	return string(data), true
}

var sectionNumber = regexp.MustCompile(`^\d+[.)][ \t]*`)

// markdownSection is what follows the first heading named heading, ignoring a
// leading number such as "3.", up to the next heading of the same or a
// higher level. Headings inside fenced blocks don't count.
func markdownSection(text, heading string) (string, bool) {
	var b strings.Builder
	level, fenced := 0, false
	for _, line := range strings.Split(text, "\n") {
		if fence(line) {
			fenced = !fenced
		}
		if match := markdownHeading.FindStringSubmatch(line); match != nil && !fenced {
			depth := len(match[1])
			if level > 0 && depth <= level {
				break
			}
			if level == 0 && strings.EqualFold(sectionNumber.ReplaceAllString(match[2], ""), heading) {
				level = depth
				continue
			}
		}
		if level > 0 {
			b.WriteString(line + "\n")
		}
	}
	section := strings.TrimSpace(b.String())
	return section, level > 0 && section != ""
}

func fence(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")
}

// fencedBlock is the content of the first fenced block with a line equal to
// want.
func fencedBlock(text, want string) (string, bool) {
	var block []string
	fenced, found := false, false
	for _, line := range strings.Split(text, "\n") {
		if fence(line) {
			if fenced && found {
				return strings.TrimSpace(strings.Join(block, "\n")), true
			}
			fenced, found, block = !fenced, false, nil
			continue
		}
		if fenced {
			block = append(block, line)
			found = found || strings.TrimSpace(line) == want
		}
	}
	return "", false
}

var standardsSubAgentBrief = regexp.MustCompile(`(?m)^[ \t]*- The brief: "(.+)"[ \t]*$`)

// codeReviewStandards is the code-review Skill's smell baseline and the brief
// it gives its Standards sub-agent.
func codeReviewStandards(skillsDirectory string) (baseline, brief string, ok bool) {
	text, ok := skillText(skillsDirectory, "code-review")
	if !ok {
		return "", "", false
	}
	sources, ok := markdownSection(text, "Identify the standards sources")
	at := strings.Index(sources, "smell baseline")
	if !ok || at < 0 {
		return "", "", false
	}
	// The baseline starts with the paragraph that introduces it.
	baseline = strings.TrimSpace(sources[strings.LastIndex(sources[:at], "\n\n")+1:])
	spawn, ok := markdownSection(text, "Spawn both sub-agents in parallel")
	_, standards, found := strings.Cut(spawn, "**Standards sub-agent prompt**")
	if !ok || !found {
		return "", "", false
	}
	standards, _, _ = strings.Cut(standards, "sub-agent prompt**")
	match := standardsSubAgentBrief.FindStringSubmatch(standards)
	if match == nil {
		return "", "", false
	}
	return baseline, match[1], true
}

// prTemplate is the pr Skill's PR body template and its guidance on the
// template's sections.
func prTemplate(skillsDirectory string) (template, guidance string, ok bool) {
	text, ok := skillText(skillsDirectory, "pr")
	if !ok {
		return "", "", false
	}
	template, ok = fencedBlock(text, "## Summary")
	if !ok {
		return "", "", false
	}
	guidance, ok = markdownSection(text, "Sections")
	return template, guidance, ok
}
