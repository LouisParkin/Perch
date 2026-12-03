package perch

import (
	"bufio"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

// ColibriRelease pins the colibri engine: the upstream release archives
// mirrored unchanged on the fork, with their SHA256 per platform, and the
// fork's commit to build from when no archive suits the machine (ADR-0001).
type ColibriRelease struct {
	// URL is the mirror's download prefix; an archive is at
	// URL/<Tag>/colibri-<Tag>-<platform>.tar.gz.
	URL string
	Tag string
	// Assets maps a platform, as colibri names it (linux-x86_64,
	// linux-aarch64), to its archive's SHA256.
	Assets       map[string]string
	SourceURL    string
	SourceCommit string
	// NoticeURL serves colibri's NOTICE at SourceCommit, which the release
	// archives lack, and NoticeSHA256 pins it.
	NoticeURL    string
	NoticeSHA256 string
}

// LocalModel is an allowlisted Local model pinned to a repository commit and
// the hash of every file.
type LocalModel struct {
	// ID is colibri's catalog id.
	ID       string
	Name     string
	Repo     string
	Revision string
	Files    []ModelFile
}

// ModelFile is pinned by SHA256 or, for a file outside Git LFS, by its git
// blob id.
type ModelFile struct {
	Path   string
	Size   int64
	SHA256 string `json:",omitempty"`
	GitOID string `json:",omitempty"`
}

const colibriRepository = "LouisParkin/colibri"

var pinnedColibri = ColibriRelease{
	URL: "https://github.com/LouisParkin/colibri/releases/download",
	Tag: "v2.2.0",
	// GitHub's asset digests of upstream JustVugg/colibri v2.2.0, built from
	// SourceCommit; the mirror must serve these bytes unchanged.
	Assets: map[string]string{
		"linux-x86_64":  "b1e2bc8a650b2b216e17357614cfcb4355a83fb9d3077d61f8e1d63beea14d72",
		"linux-aarch64": "1e340e5bda50863303e7d2b3e2cd530f48926967c1bb390049c2df4dd43af602",
	},
	SourceURL:    "https://github.com/LouisParkin/colibri.git",
	SourceCommit: "e479104ae01bdc40ce81e675299b1d230891b321",
	NoticeURL:    "https://raw.githubusercontent.com/LouisParkin/colibri/e479104ae01bdc40ce81e675299b1d230891b321/NOTICE",
	NoticeSHA256: "c8a3ae98b85c30294ac8adeea94360dc25264dea0786a3d1ab0b48a4bc31b001",
}

const (
	defaultLocalModel     = "qwen36-35b"
	huggingFaceURL        = "https://huggingface.co"
	maxEngineArchiveBytes = 256 << 20
	maxEngineTreeBytes    = 1 << 30
	maxNoticeBytes        = 64 << 10
	engineMarker          = "engine.json"
	modelMarker           = ".perch-model.json"
	setupMarker           = "setup.json"
	// colibriManifest is the file `coli setup` reads to skip a finished
	// download.
	colibriManifest = ".colibri-download.json"
)

var (
	hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hexSHA1   = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func colibriDirectory() (string, error) {
	data, err := perchDataDirectory()
	if err != nil {
		return "", err
	}
	return filepath.Join(data, "colibri"), nil
}

// engineRecord is what Perch installed; Coli is relative to the colibri
// directory.
type engineRecord struct {
	Tag      string `json:"tag,omitempty"`
	Platform string `json:"platform,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
	Notice   string `json:"notice_sha256,omitempty"`
	Commit   string `json:"source_commit,omitempty"`
	Coli     string `json:"coli"`
}

func (r engineRecord) matches(pin ColibriRelease) bool {
	if r.Platform != "" {
		return r.Tag == pin.Tag && r.SHA256 != "" && pin.Assets[r.Platform] == r.SHA256 && r.Notice == pin.NoticeSHA256
	}
	return r.Commit != "" && r.Commit == pin.SourceCommit
}

// installedColi is the coli of the engine Perch installed, if any.
func installedColi() (string, bool) {
	dir, err := colibriDirectory()
	if err != nil {
		return "", false
	}
	record, ok := readEngineRecord(dir)
	if !ok {
		return "", false
	}
	coli := filepath.Join(dir, filepath.FromSlash(record.Coli))
	info, err := os.Lstat(coli)
	return coli, err == nil && info.Mode().IsRegular()
}

func readEngineRecord(dir string) (engineRecord, bool) {
	var record engineRecord
	data, err := os.ReadFile(filepath.Join(dir, engineMarker))
	if err != nil || json.Unmarshal(data, &record) != nil || !filepath.IsLocal(filepath.FromSlash(record.Coli)) {
		return engineRecord{}, false
	}
	return record, true
}

func writeJSON(file string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	temp := file + ".tmp"
	if err := os.WriteFile(temp, data, 0600); err != nil {
		return err
	}
	return os.Rename(temp, file)
}

func downloadTimeout(options Options) time.Duration {
	if options.DownloadTimeout > 0 {
		return options.DownloadTimeout
	}
	return defaultDownloadTimeout
}

// managedInstall is what the colibri and Local model steps of perch init
// left in place for the Local endpoint step.
type managedInstall struct {
	coli  string
	model *LocalModel
}

func (m *managedInstall) ready() bool { return m.coli != "" && m.model != nil }

func consent(ctx context.Context, terminal Terminal, question string) (bool, error) {
	if err := terminal.Show(question + " [y/N]\n"); err != nil {
		return false, err
	}
	answer, err := terminal.Answer(ctx)
	if err != nil {
		return false, err
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes", nil
}

// installEngine places the pinned colibri engine: the mirrored release archive
// for this machine, verified against its SHA256, or else the fork's source,
// which `coli setup` builds once the developer has agreed to install the
// build packages.
func (m *managedInstall) installEngine(ctx context.Context, options Options) (string, error) {
	pin := pinnedColibri
	if options.ColibriRelease != nil {
		pin = *options.ColibriRelease
	}
	dir, err := colibriDirectory()
	if err != nil {
		return "", err
	}
	if record, ok := readEngineRecord(dir); ok && record.matches(pin) {
		if coli, ok := installedColi(); ok {
			m.coli = coli
			return fmt.Sprintf("%s already verified in %s.", engineName(record), filepath.Dir(coli)), nil
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	timeout := downloadTimeout(options)
	unlock, err := lockInstall(ctx, filepath.Join(dir, ".install.lock"), "colibri", timeout)
	if err != nil {
		return "", err
	}
	defer unlock()
	stale, err := filepath.Glob(filepath.Join(dir, ".partial-*"))
	if err != nil {
		return "", err
	}
	for _, leftover := range stale {
		if err := os.RemoveAll(leftover); err != nil {
			return "", err
		}
	}
	platform, unsuitable := enginePlatform(pin)
	var record engineRecord
	if unsuitable == "" {
		record, err = fetchEngineArchive(ctx, pin, platform, dir, timeout)
	} else {
		var declined string
		record, declined, err = m.buildFromSource(ctx, options, pin, dir, unsuitable)
		if declined != "" {
			return declined, nil
		}
	}
	if err != nil {
		return "", err
	}
	if err := writeJSON(filepath.Join(dir, engineMarker), record); err != nil {
		return "", err
	}
	m.coli = filepath.Join(dir, filepath.FromSlash(record.Coli))
	if record.Platform != "" {
		return fmt.Sprintf("%s downloaded and verified in %s.", engineName(record), filepath.Dir(m.coli)), nil
	}
	return fmt.Sprintf("%s fetched into %s; coli setup builds the engine.", engineName(record), filepath.Dir(filepath.Dir(m.coli))), nil
}

func engineName(record engineRecord) string {
	if record.Platform != "" {
		return fmt.Sprintf("%s %s %s", colibriRepository, record.Tag, record.Platform)
	}
	return fmt.Sprintf("%s@%s source", colibriRepository, record.Commit[:7])
}

// enginePlatform names the release archive for this machine, or why none
// suits it, by colibri's own rules (setup_flow.release_asset_suffix and
// setup_hw.missing_for_prebuilt).
func enginePlatform(pin ColibriRelease) (string, string) {
	var platform string
	switch {
	case runtime.GOOS == "linux" && runtime.GOARCH == "amd64":
		platform = "linux-x86_64"
		// The x86-64 archive is built for x86-64-v3 and stops at its first
		// AVX2 instruction on an older processor.
		if !cpuHasAVX2() {
			return "", "this processor has no AVX2, which the prebuilt engine needs"
		}
	case runtime.GOOS == "linux" && runtime.GOARCH == "arm64":
		platform = "linux-aarch64"
	default:
		return "", fmt.Sprintf("colibri publishes no prebuilt engine for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	if pin.Assets[platform] == "" {
		return "", fmt.Sprintf("colibri %s has no %s archive", pin.Tag, platform)
	}
	return platform, ""
}

func cpuHasAVX2() bool {
	file, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return true
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), ":")
		if ok && strings.TrimSpace(key) == "flags" {
			return slices.Contains(strings.Fields(value), "avx2")
		}
	}
	return true
}

func fetchEngineArchive(ctx context.Context, pin ColibriRelease, platform, dir string, timeout time.Duration) (engineRecord, error) {
	staging, err := os.MkdirTemp(dir, ".partial-")
	if err != nil {
		return engineRecord{}, err
	}
	defer os.RemoveAll(staging)
	asset := fmt.Sprintf("colibri-%s-%s.tar.gz", pin.Tag, platform)
	archive := filepath.Join(staging, asset)
	downloadCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	digest, err := download(downloadCtx, strings.TrimSuffix(pin.URL, "/")+"/"+url.PathEscape(pin.Tag)+"/"+asset, archive, maxEngineArchiveBytes)
	if errors.Is(downloadCtx.Err(), context.DeadlineExceeded) {
		return engineRecord{}, fmt.Errorf("download %s: no complete response within %s", asset, timeout)
	}
	if err != nil {
		return engineRecord{}, fmt.Errorf("download %s: %w", asset, err)
	}
	if digest != pin.Assets[platform] {
		return engineRecord{}, fmt.Errorf("%s SHA256 %s does not match the pinned %s; the download was changed or tampered with", asset, digest, pin.Assets[platform])
	}
	tree := filepath.Join(staging, "tree")
	if err := extractTree(archive, tree, "colibri", false, maxEngineTreeBytes); err != nil {
		return engineRecord{}, err
	}
	for _, name := range []string{"coli", "LICENSE"} {
		if info, err := os.Lstat(filepath.Join(tree, name)); err != nil || !info.Mode().IsRegular() {
			return engineRecord{}, fmt.Errorf("%s has no %s file", asset, name)
		}
	}
	if err := fetchNotice(downloadCtx, pin, staging, tree); err != nil {
		return engineRecord{}, err
	}
	name := pin.Tag + "-" + platform
	if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
		return engineRecord{}, err
	}
	if err := os.Rename(tree, filepath.Join(dir, name)); err != nil {
		return engineRecord{}, err
	}
	return engineRecord{Tag: pin.Tag, Platform: platform, SHA256: digest, Notice: pin.NoticeSHA256, Coli: name + "/coli"}, nil
}

// fetchNotice places colibri's pinned NOTICE beside the archive's LICENSE
// (ADR-0001).
func fetchNotice(ctx context.Context, pin ColibriRelease, staging, tree string) error {
	if !hexSHA256.MatchString(pin.NoticeSHA256) || pin.NoticeURL == "" {
		return fmt.Errorf("colibri %s's NOTICE is not hash-pinned", pin.Tag)
	}
	notice := filepath.Join(staging, "NOTICE")
	digest, err := download(ctx, pin.NoticeURL, notice, maxNoticeBytes)
	if err != nil {
		return fmt.Errorf("download colibri's NOTICE: %w", err)
	}
	if digest != pin.NoticeSHA256 {
		return fmt.Errorf("colibri's NOTICE SHA256 %s does not match the pinned %s; the download was changed or tampered with", digest, pin.NoticeSHA256)
	}
	return os.Rename(notice, filepath.Join(tree, "NOTICE"))
}

// buildFromSource fetches the fork at the pinned commit once the developer
// has agreed to install the build packages; `coli setup` then builds the
// engine with the backend its hardware detection picks. A refusal, or a
// system without a known package command, is reported through declined.
func (m *managedInstall) buildFromSource(ctx context.Context, options Options, pin ColibriRelease, dir, unsuitable string) (engineRecord, string, error) {
	if !hexSHA1.MatchString(pin.SourceCommit) || pin.SourceURL == "" {
		return engineRecord{}, "", fmt.Errorf("%s, and the colibri source is not pinned to a commit", unsuitable)
	}
	command, known := packageCommand(options.OSRelease)
	if !known {
		return engineRecord{}, fmt.Sprintf("not installed: %s, and Perch knows no package command for this distribution "+
			"to build it from source (install gcc, make, glslc and the Vulkan headers, then rerun perch init); Tier cloud-only.", unsuitable), nil
	}
	shown := strings.Join(command, " ")
	agreed, err := consent(ctx, options.Terminal, fmt.Sprintf("colibri: %s. Perch can build it from %s@%s after installing the build packages with:\n  %s\nRun this command?",
		unsuitable, colibriRepository, pin.SourceCommit[:7], shown))
	if err != nil {
		return engineRecord{}, "", err
	}
	if !agreed {
		return engineRecord{}, fmt.Sprintf("not installed: %s, and building it from source needs `%s`, which you declined; Tier cloud-only.", unsuitable, shown), nil
	}
	if err := options.Machine.InstallPackages(ctx, command); err != nil {
		return engineRecord{}, "", fmt.Errorf("%s: %w", shown, err)
	}
	staging, err := os.MkdirTemp(dir, ".partial-")
	if err != nil {
		return engineRecord{}, "", err
	}
	defer os.RemoveAll(staging)
	tree := filepath.Join(staging, "source")
	if err := os.Mkdir(tree, 0700); err != nil {
		return engineRecord{}, "", err
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"fetch", "-q", "--depth", "1", pin.SourceURL, pin.SourceCommit},
		{"-c", "advice.detachedHead=false", "checkout", "-q", "FETCH_HEAD"},
	} {
		if _, err := gitCommand(ctx, tree, args...); err != nil {
			return engineRecord{}, "", fmt.Errorf("fetch the colibri source: %w", err)
		}
	}
	head, err := gitCommand(ctx, tree, "rev-parse", "HEAD")
	if err != nil {
		return engineRecord{}, "", err
	}
	if head != pin.SourceCommit {
		return engineRecord{}, "", fmt.Errorf("colibri source is at %s, not the pinned %s", head, pin.SourceCommit)
	}
	for _, name := range []string{"c/coli", "LICENSE", "NOTICE"} {
		if info, err := os.Lstat(filepath.Join(tree, name)); err != nil || !info.Mode().IsRegular() {
			return engineRecord{}, "", fmt.Errorf("colibri source has no %s file", name)
		}
	}
	name := "source-" + pin.SourceCommit
	if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
		return engineRecord{}, "", err
	}
	if err := os.Rename(tree, filepath.Join(dir, name)); err != nil {
		return engineRecord{}, "", err
	}
	return engineRecord{Commit: pin.SourceCommit, Coli: name + "/c/coli"}, "", nil
}

// distroPackages are colibri's own package hints (setup_flow.PACKAGES) for
// building an engine with its Vulkan backend: without glslc colibri silently
// builds a CPU-only engine.
var distroPackages = []struct {
	needles []string
	command []string
}{
	{[]string{"debian", "ubuntu", "mint", "pop"}, []string{"sudo", "apt", "install", "build-essential", "libvulkan-dev", "glslc", "mesa-vulkan-drivers"}},
	{[]string{"fedora", "rhel", "centos", "rocky", "alma"}, []string{"sudo", "dnf", "install", "gcc", "make", "libgomp", "vulkan-loader-devel", "glslc", "mesa-vulkan-drivers"}},
	{[]string{"arch", "manjaro", "endeavouros"}, []string{"sudo", "pacman", "-S", "--needed", "base-devel", "vulkan-icd-loader", "vulkan-headers", "shaderc"}},
	{[]string{"suse", "opensuse"}, []string{"sudo", "zypper", "install", "gcc", "make", "vulkan-devel", "shaderc"}},
}

func packageCommand(osRelease string) ([]string, bool) {
	if osRelease == "" {
		osRelease = "/etc/os-release"
	}
	data, err := os.ReadFile(osRelease)
	if err != nil {
		return nil, false
	}
	var ids []string
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && (key == "ID" || key == "ID_LIKE") {
			ids = append(ids, strings.ToLower(strings.Trim(value, `"'`)))
		}
	}
	joined := strings.Join(ids, " ")
	for _, distro := range distroPackages {
		for _, needle := range distro.needles {
			if strings.Contains(joined, needle) {
				return slices.Clone(distro.command), true
			}
		}
	}
	return nil, false
}

// installModel downloads the configured allowlisted Local model, after the
// developer agrees to its size, verifying every file against its pin.
func (m *managedInstall) installModel(ctx context.Context, options Options, config *localConfig) (string, error) {
	id := config.Model
	if id == "" {
		id = defaultLocalModel
	}
	models := allowlistedModels
	if options.LocalModels != nil {
		models = options.LocalModels
	}
	var ids []string
	var model *LocalModel
	for i := range models {
		ids = append(ids, models[i].ID)
		if models[i].ID == id {
			model = &models[i]
		}
	}
	if model == nil {
		return "", fmt.Errorf("local.model %q is not an allowlisted Local model; Perch accepts only %s", id, strings.Join(ids, " and "))
	}
	if err := model.checkPinned(); err != nil {
		return "", err
	}
	if m.coli == "" {
		return "not downloaded: colibri is not installed; Tier cloud-only.", nil
	}
	root, err := colibriDirectory()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "models", model.ID)
	where := fmt.Sprintf("%s (%s at %s, %s)", model.Name, model.Repo, model.Revision[:7], gigabytes(model.size()))
	if model.installed(dir) {
		m.model = model
		return fmt.Sprintf("%s already verified in %s.", where, dir), nil
	}
	needed := model.missing(dir)
	freeSpace := options.FreeSpace
	if freeSpace == nil {
		freeSpace = diskFree
	}
	free, err := freeSpace(root)
	if err != nil {
		return "", fmt.Errorf("free space in %s: %w", root, err)
	}
	if free < needed {
		return fmt.Sprintf("not downloaded: %s needs %s but only %s is free in %s; free some space and rerun perch init; Tier cloud-only.",
			model.Name, gigabytes(needed), gigabytes(free), root), nil
	}
	agreed, err := consent(ctx, options.Terminal, fmt.Sprintf("Local model: Download %s from Hugging Face into %s (%s needed, %s free)?",
		where, dir, gigabytes(needed), gigabytes(free)))
	if err != nil {
		return "", err
	}
	if !agreed {
		return "not downloaded: you declined the download; Tier cloud-only.", nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	unlock, err := lockInstall(ctx, filepath.Join(root, ".install.lock"), "colibri", downloadTimeout(options))
	if err != nil {
		return "", err
	}
	defer unlock()
	base := options.ModelURL
	if base == "" {
		base = huggingFaceURL
	}
	recorded := recordedFiles(dir)
	// Without the markers, an interrupted run cannot leave them naming files
	// it has since replaced.
	for _, marker := range []string{modelMarker, colibriManifest} {
		if err := os.Remove(filepath.Join(dir, marker)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	for _, file := range model.Files {
		dest := filepath.Join(dir, filepath.FromSlash(file.Path))
		if inPlace(dest, file, recorded[file.Path]) {
			continue
		}
		fileURL := strings.TrimSuffix(base, "/") + "/" + model.Repo + "/resolve/" + model.Revision + "/" + escapePath(file.Path)
		if err := downloadModelFile(ctx, fileURL, dest, file, downloadTimeout(options)); err != nil {
			return "", fmt.Errorf("%s: %w", model.Name, err)
		}
	}
	files := make([]map[string]any, len(model.Files))
	for i, file := range model.Files {
		files[i] = map[string]any{"path": file.Path, "size": file.Size}
	}
	if err := writeJSON(filepath.Join(dir, colibriManifest), map[string]any{
		"repo": model.Repo, "revision": model.Revision, "complete": true, "files": files,
	}); err != nil {
		return "", err
	}
	if err := writeJSON(filepath.Join(dir, modelMarker), model); err != nil {
		return "", err
	}
	m.model = model
	return fmt.Sprintf("%s downloaded and verified in %s.", where, dir), nil
}

func (model LocalModel) checkPinned() error {
	if !hexSHA1.MatchString(model.Revision) || len(model.Files) == 0 {
		return fmt.Errorf("Local model %s is not pinned to a commit and its files", model.ID)
	}
	for _, file := range model.Files {
		if !filepath.IsLocal(filepath.FromSlash(file.Path)) || path.Clean(file.Path) != file.Path || file.Path == modelMarker || file.Size < 0 ||
			!(hexSHA256.MatchString(file.SHA256) || hexSHA1.MatchString(file.GitOID)) {
			return fmt.Errorf("Local model %s file %q is not hash-pinned", model.ID, file.Path)
		}
	}
	return nil
}

func (model LocalModel) size() int64 {
	var total int64
	for _, file := range model.Files {
		total += file.Size
	}
	return total
}

// missing is how many bytes of the model are not yet in dir at their pinned
// size.
func (model LocalModel) missing(dir string) int64 {
	var total int64
	for _, file := range model.Files {
		info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(file.Path)))
		if err != nil || !info.Mode().IsRegular() || info.Size() != file.Size {
			total += file.Size
		}
	}
	return total
}

func diskFree(dir string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, err
	}
	return int64(stat.Bavail) * int64(stat.Bsize), nil
}

func gigabytes(bytes int64) string {
	return fmt.Sprintf("%.1f GB", float64(bytes)/1e9)
}

func (model LocalModel) installed(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, modelMarker))
	if err != nil {
		return false
	}
	var recorded LocalModel
	if json.Unmarshal(data, &recorded) != nil || !reflect.DeepEqual(recorded, model) {
		return false
	}
	for _, file := range model.Files {
		info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(file.Path)))
		if err != nil || !info.Mode().IsRegular() || info.Size() != file.Size {
			return false
		}
	}
	return true
}

// recordedFiles are the files the last completed install verified, by path.
func recordedFiles(dir string) map[string]ModelFile {
	var recorded LocalModel
	data, err := os.ReadFile(filepath.Join(dir, modelMarker))
	if err != nil || json.Unmarshal(data, &recorded) != nil {
		return nil
	}
	files := make(map[string]ModelFile, len(recorded.Files))
	for _, file := range recorded.Files {
		files[file.Path] = file
	}
	return files
}

// inPlace reports whether dest already holds file: verified against the same
// pin by the last completed install, or else hashed now, since a file the
// previous pin verified, or an interrupted init left, can have the size of a
// different pinned file.
func inPlace(dest string, file, recorded ModelFile) bool {
	info, err := os.Lstat(dest)
	if err != nil || !info.Mode().IsRegular() || info.Size() != file.Size {
		return false
	}
	if recorded == file {
		return true
	}
	in, err := os.Open(dest)
	if err != nil {
		return false
	}
	defer in.Close()
	sum, want := pinHash(file)
	if _, err := io.Copy(sum, in); err != nil {
		return false
	}
	return hex.EncodeToString(sum.Sum(nil)) == want
}

// pinHash is the hash file is pinned by, ready for its content, and the
// digest it must reach.
func pinHash(file ModelFile) (hash.Hash, string) {
	if file.SHA256 != "" {
		return sha256.New(), file.SHA256
	}
	sum := sha1.New()
	fmt.Fprintf(sum, "blob %d\x00", file.Size)
	return sum, file.GitOID
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

var errStalled = errors.New("stalled")

// downloadModelFile downloads one pinned file to dest through dest.part,
// giving up when no data arrives for idle.
func downloadModelFile(ctx context.Context, fileURL, dest string, file ModelFile, idle time.Duration) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(idle, func() { cancel(errStalled) })
	defer timer.Stop()
	stalled := func(err error) error {
		if errors.Is(context.Cause(ctx), errStalled) {
			return fmt.Errorf("download %s: no data for %s", file.Path, idle)
		}
		return fmt.Errorf("download %s: %w", file.Path, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return stalled(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: GET %s: %s", file.Path, fileURL, resp.Status)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return err
	}
	part := dest + ".part"
	out, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(part)
	sum, want := pinHash(file)
	body := &idleReader{reader: io.LimitReader(resp.Body, file.Size+1), timer: timer, idle: idle}
	n, err := io.Copy(io.MultiWriter(out, sum), body)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return stalled(err)
	}
	if n != file.Size {
		return fmt.Errorf("download %s: got %d bytes, the pin says %d", file.Path, n, file.Size)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != want {
		return fmt.Errorf("%s hash %s does not match the pinned %s; the download was changed or tampered with", file.Path, got, want)
	}
	return os.Rename(part, dest)
}

type idleReader struct {
	reader io.Reader
	timer  *time.Timer
	idle   time.Duration
}

func (r *idleReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 {
		r.timer.Reset(r.idle)
	}
	return n, err
}

// setupColibri runs `coli setup` for the installed engine and model once.
func (m *managedInstall) setupColibri(ctx context.Context, options Options) error {
	root, err := colibriDirectory()
	if err != nil {
		return err
	}
	want := map[string]string{"coli": m.coli, "model": m.model.ID, "revision": m.model.Revision}
	var done map[string]string
	if data, err := os.ReadFile(filepath.Join(root, setupMarker)); err == nil && json.Unmarshal(data, &done) == nil && reflect.DeepEqual(done, want) {
		return nil
	}
	if err := options.Colibri.Setup(ctx, ColibriSetup{Model: m.model.ID, ModelsDir: filepath.Join(root, "models")}); err != nil {
		return fmt.Errorf("coli setup: %w", err)
	}
	return writeJSON(filepath.Join(root, setupMarker), want)
}
