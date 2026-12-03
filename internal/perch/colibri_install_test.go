package perch_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LouisParkin/Perch/internal/perch"
)

// hostPlatform is the colibri release platform of the machine running the
// tests, named as colibri's release_asset_suffix names it.
func hostPlatform(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("colibri release archives are Linux-only in Perch")
	}
	switch runtime.GOARCH {
	case "amd64":
		return "linux-x86_64"
	case "arm64":
		return "linux-aarch64"
	}
	t.Skipf("no colibri release archive for %s", runtime.GOARCH)
	return ""
}

// releaseServer stands in for the LouisParkin/colibri release mirror. Its
// archive is laid out like an upstream release: the files at the top level,
// with coli beside the engines.
type releaseServer struct {
	pin      perch.ColibriRelease
	archive  []byte
	notice   string
	mu       sync.Mutex
	requests int
}

func newReleaseServer(t *testing.T) *releaseServer {
	t.Helper()
	platform := hostPlatform(t)
	r := &releaseServer{archive: tarGz(t, map[string]string{
		"coli":                "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/coli-calls\"\nenv > \"$HOME/coli-env\"\n",
		"qwen36":              "fixture engine",
		"LICENSE":             "Apache fixture licence\n",
		"shaders/qmatmul.spv": "fixture shader",
	}), notice: "colibri fixture NOTICE\n"}
	asset := "colibri-v9.9.9-" + platform + ".tar.gz"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.requests++
		archive, notice := r.archive, r.notice
		r.mu.Unlock()
		if req.URL.Path == "/raw/NOTICE" {
			w.Write([]byte(notice))
			return
		}
		if req.URL.Path != "/download/v9.9.9/"+asset {
			http.NotFound(w, req)
			return
		}
		w.Write(archive)
	}))
	t.Cleanup(server.Close)
	sum := sha256.Sum256(r.archive)
	noticeSum := sha256.Sum256([]byte(r.notice))
	source := newColibriSource(t)
	r.pin = perch.ColibriRelease{
		URL: server.URL + "/download", Tag: "v9.9.9",
		Assets:    map[string]string{platform: hex.EncodeToString(sum[:])},
		SourceURL: source, SourceCommit: git(t, source, "rev-parse", "HEAD"),
		NoticeURL: server.URL + "/raw/NOTICE", NoticeSHA256: hex.EncodeToString(noticeSum[:]),
	}
	return r
}

// newColibriSource is a fork checkout laid out like colibri's: coli in c/.
func newColibriSource(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	write(t, filepath.Join(repo, "LICENSE"), "Apache fixture licence\n")
	write(t, filepath.Join(repo, "NOTICE"), "colibri fixture NOTICE\n")
	write(t, filepath.Join(repo, "c/coli"), "#!/bin/sh\necho fixture source coli\n")
	git(t, repo, "add", "-A")
	git(t, repo, "-c", "user.name=fixture", "-c", "user.email=fixture@example.com", "commit", "-qm", "fixture fork")
	return repo
}

func (r *releaseServer) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests
}

func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		mode := int64(0644)
		if !strings.Contains(name, ".") && name != "LICENSE" {
			mode = 0755
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// modelServer stands in for Hugging Face's resolve endpoint, serving one
// allowlisted model pinned like Perch's real allowlist: LFS files by SHA256
// and the small files by their git blob id.
type modelServer struct {
	url      string
	models   []perch.LocalModel
	files    map[string]string
	mu       sync.Mutex
	requests []string
}

func newModelServer(t *testing.T) *modelServer {
	t.Helper()
	m := &modelServer{files: map[string]string{
		"config.json":             `{"model_type":"qwen3_moe"}`,
		"model-00000.safetensors": strings.Repeat("weights ", 1000),
		"model-00001.safetensors": strings.Repeat("experts ", 2000),
	}}
	model := perch.LocalModel{ID: "qwen36-35b", Name: "Qwen3.6-35B-A3B", Repo: "fixture/qwen36", Revision: "0123456789abcdef0123456789abcdef01234567"}
	for _, path := range []string{"config.json", "model-00000.safetensors", "model-00001.safetensors"} {
		body := m.files[path]
		file := perch.ModelFile{Path: path, Size: int64(len(body))}
		if strings.HasSuffix(path, ".safetensors") {
			sum := sha256.Sum256([]byte(body))
			file.SHA256 = hex.EncodeToString(sum[:])
		} else {
			file.GitOID = gitBlobID(t, body)
		}
		model.Files = append(model.Files, file)
	}
	m.models = []perch.LocalModel{model}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		m.mu.Lock()
		m.requests = append(m.requests, req.URL.Path)
		revision, file, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, "/fixture/qwen36/resolve/"), "/")
		body, ok := m.files[file]
		m.mu.Unlock()
		if revision != m.models[0].Revision {
			ok = false
		}
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	m.url = server.URL
	return m
}

// bump re-pins the model at a new revision in which path holds body.
func (m *modelServer) bump(t *testing.T, path, body string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[path] = body
	model := &m.models[0]
	model.Revision = "89abcdef0123456789abcdef0123456789abcdef"
	for i := range model.Files {
		if model.Files[i].Path == path {
			sum := sha256.Sum256([]byte(body))
			model.Files[i].Size, model.Files[i].SHA256 = int64(len(body)), hex.EncodeToString(sum[:])
		}
	}
}

func (m *modelServer) fetched(path string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, request := range m.requests {
		if strings.HasSuffix(request, "/"+path) {
			n++
		}
	}
	return n
}

func (m *modelServer) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.requests)
}

func gitBlobID(t *testing.T, body string) string {
	t.Helper()
	cmd := exec.Command("git", "hash-object", "--stdin")
	cmd.Stdin = strings.NewReader(body)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// useManaged configures the managed Local endpoint and a fake Colibri port.
func (m *machineFixture) useManaged(local string) *fakeColibri {
	m.t.Helper()
	m.installClaude("2.1.332")
	clock := &steppedClock{now: time.Unix(100, 0)}
	fake := newFakeColibri(m.t, clock)
	m.clock, m.colibri = clock, fake
	write(m.t, m.config, read(m.t, m.config)+"[local]\n"+local)
	return fake
}

func (m *machineFixture) colibriData() string {
	return filepath.Join(m.home, ".local/share/perch/colibri")
}

func TestInitInstallsColibriAndTheLocalModelThenPrintsTheTier(t *testing.T) {
	m := newMachine(t)
	fake := m.useManaged("")
	m.terminal.answers = []string{"yes"}

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	out := m.terminal.output.String()
	setups := fake.setupCalls()
	if len(setups) != 1 || setups[0].Model != "qwen36-35b" {
		t.Fatalf("want one coli setup of qwen36-35b, got %+v", setups)
	}
	modelDir := filepath.Join(setups[0].ModelsDir, "qwen36-35b")
	if got := read(t, filepath.Join(modelDir, "model-00001.safetensors")); got != m.models.files["model-00001.safetensors"] {
		t.Fatal("model shard not downloaded")
	}
	if !strings.Contains(read(t, filepath.Join(modelDir, ".colibri-download.json")), `"complete": true`) {
		t.Fatal("coli setup would download the model again: no complete colibri manifest")
	}
	engine := filepath.Join(m.colibriData(), "v9.9.9-"+hostPlatform(t))
	if info, err := os.Stat(filepath.Join(engine, "coli")); err != nil || info.Mode()&0100 == 0 {
		t.Fatalf("engine not placed as an executable coli: %v", err)
	}
	if got := read(t, filepath.Join(engine, "NOTICE")); got != m.release.notice {
		t.Fatalf("colibri's NOTICE not placed beside its LICENSE: %q", got)
	}
	want := "Local endpoint: managed colibri at " + fake.started[0].url + " serves qwen36-35b with a 65536-token context; prefill 160 tok/s, decode 8.0 tok/s: Tier light."
	if !strings.Contains(out, want) {
		t.Fatalf("missing %q in:\n%s", want, out)
	}
}

func TestInitAbortsTheEngineInstallOnAChecksumMismatch(t *testing.T) {
	m := newMachine(t)
	fake := m.useManaged("")
	m.release.archive = tarGz(t, map[string]string{"coli": "#!/bin/sh\necho tampered\n", "LICENSE": "x"})

	err := m.init()

	if err == nil || !strings.Contains(err.Error(), "SHA256") || !strings.Contains(err.Error(), "tampered") {
		t.Fatalf("want a tampered-download error, got %v", err)
	}
	if entries, _ := os.ReadDir(m.colibriData()); len(entries) > 1 {
		t.Fatalf("a tampered engine left files behind: %v", entries)
	}
	if len(fake.setupCalls()) != 0 || len(fake.started) != 0 || m.models.count() != 0 {
		t.Fatal("init went on to the model or colibri after a tampered engine")
	}
	if !strings.Contains(m.terminal.output.String(), "Local endpoint: managed colibri is not installed; Tier cloud-only.") {
		t.Fatalf("missing the cloud-only Tier:\n%s", m.terminal.output.String())
	}
}

func TestInitAbortsTheEngineInstallWhenColibrisNoticeDoesNotMatchItsPin(t *testing.T) {
	m := newMachine(t)
	fake := m.useManaged("")
	m.release.notice = "a different NOTICE\n"

	err := m.init()

	if err == nil || !strings.Contains(err.Error(), "NOTICE") || !strings.Contains(err.Error(), "tampered") {
		t.Fatalf("want a tampered-NOTICE error, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(m.colibriData(), "v9.9.9-"+hostPlatform(t))); statErr == nil {
		t.Fatal("placed the engine without its pinned NOTICE")
	}
	if len(fake.setupCalls()) != 0 || m.models.count() != 0 {
		t.Fatal("init went on to the model or colibri without the pinned NOTICE")
	}
}

func TestInitReinstallsTheEngineWhenColibrisNoticePinChanges(t *testing.T) {
	m := newMachine(t)
	m.useManaged("")
	m.terminal.answers = []string{"yes"}
	if err := m.init(); err != nil {
		t.Fatal(err)
	}
	m.release.notice = "colibri fixture NOTICE, revised\n"
	sum := sha256.Sum256([]byte(m.release.notice))
	m.release.pin.NoticeSHA256 = hex.EncodeToString(sum[:])

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	if got := read(t, filepath.Join(m.colibriData(), "v9.9.9-"+hostPlatform(t), "NOTICE")); got != m.release.notice {
		t.Fatalf("kept an engine whose NOTICE is not the pinned one: %q", got)
	}
}

func TestInitAsksBeforeTheSudoCommandOfASourceBuildAndStaysCloudOnlyWhenDeclined(t *testing.T) {
	m := newMachine(t)
	fake := m.useManaged("")
	m.release.pin.Assets = map[string]string{}
	m.terminal.answers = []string{"no"}

	if err := m.init(); err != nil {
		t.Fatalf("declining the source build must not fail init: %v", err)
	}

	out := m.terminal.output.String()
	if !strings.Contains(out, "\n  sudo zypper install gcc make vulkan-devel shaderc\nRun this command? [y/N]") {
		t.Fatalf("the exact sudo command was not shown before asking:\n%s", out)
	}
	if len(m.machine.packages) != 0 {
		t.Fatalf("ran a package install the developer declined: %v", m.machine.packages)
	}
	if len(fake.setupCalls()) != 0 || len(fake.started) != 0 || m.models.count() != 0 {
		t.Fatal("init went on to the model or colibri without an engine")
	}
	if !strings.Contains(out, "Local endpoint: managed colibri is not installed; Tier cloud-only.") {
		t.Fatalf("missing the cloud-only Tier:\n%s", out)
	}
}

func TestInitAsksBeforeDownloadingTheModelShowingItsSize(t *testing.T) {
	m := newMachine(t)
	fake := m.useManaged("")
	m.models.models[0].Files[1].Size = 23_031_250_325 - 2*1000
	m.models.models[0].Files[0].Size = 1000
	m.models.models[0].Files[2].Size = 1000
	m.freeSpace = func(string) (int64, error) { return 100_000_000_000, nil }
	m.terminal.answers = []string{"n"}

	if err := m.init(); err != nil {
		t.Fatalf("declining the model download must not fail init: %v", err)
	}

	out := m.terminal.output.String()
	if !strings.Contains(out, "Download Qwen3.6-35B-A3B (fixture/qwen36 at 0123456, 23.0 GB) from Hugging Face") ||
		!strings.Contains(out, "(23.0 GB needed, 100.0 GB free)? [y/N]") {
		t.Fatalf("the download was not offered with its size and the free space:\n%s", out)
	}
	if m.models.count() != 0 || len(fake.setupCalls()) != 0 || len(fake.started) != 0 {
		t.Fatal("downloaded or started the model the developer declined")
	}
	if !strings.Contains(out, "Local endpoint: managed colibri is not installed; Tier cloud-only.") {
		t.Fatalf("missing the cloud-only Tier:\n%s", out)
	}
}

func TestInitRefusesTheModelDownloadWithoutAskingWhenTheDiskIsTooFull(t *testing.T) {
	m := newMachine(t)
	fake := m.useManaged("")
	m.models.models[0].Files[1].Size = 23_000_000_000
	m.freeSpace = func(string) (int64, error) { return 5_000_000_000, nil }

	if err := m.init(); err != nil {
		t.Fatalf("a full disk must leave the Tier cloud-only, not fail init: %v", err)
	}

	out := m.terminal.output.String()
	if !strings.Contains(out, "Local model: not downloaded: Qwen3.6-35B-A3B needs 23.0 GB but only 5.0 GB is free in ") {
		t.Fatalf("missing the needed and free space:\n%s", out)
	}
	if strings.Contains(out, "Download Qwen3.6-35B-A3B") || m.models.count() != 0 || len(fake.setupCalls()) != 0 {
		t.Fatal("offered or started a download that cannot fit")
	}
	if !strings.Contains(out, "Local endpoint: managed colibri is not installed; Tier cloud-only.") {
		t.Fatalf("missing the cloud-only Tier:\n%s", out)
	}
}

func TestInitRefusesALocalModelOutsideTheAllowlist(t *testing.T) {
	m := newMachine(t)
	fake := m.useManaged("model = \"llama-community-70b\"\n")

	err := m.init()

	if err == nil || !strings.Contains(err.Error(), `"llama-community-70b" is not an allowlisted Local model`) {
		t.Fatalf("want the model refused, got %v", err)
	}
	if m.models.count() != 0 || len(fake.setupCalls()) != 0 {
		t.Fatal("downloaded or set up a model outside the allowlist")
	}
}

func TestInitRefusesAModelFileThatDoesNotMatchItsPin(t *testing.T) {
	m := newMachine(t)
	fake := m.useManaged("")
	m.models.files["config.json"] = `{"model_type":"qwen3_moX"}`
	m.terminal.answers = []string{"yes"}

	err := m.init()

	if err == nil || !strings.Contains(err.Error(), "config.json") || !strings.Contains(err.Error(), "tampered") {
		t.Fatalf("want the tampered file refused, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(m.colibriData(), "models/qwen36-35b/config.json")); statErr == nil {
		t.Fatal("kept a file that failed its pin")
	}
	if len(fake.setupCalls()) != 0 {
		t.Fatal("set up colibri with an unverified model")
	}
}

func TestInitRerunSkipsTheInstalledEngineModelAndSetup(t *testing.T) {
	m := newMachine(t)
	fake := m.useManaged("")
	m.terminal.answers = []string{"yes"}
	if err := m.init(); err != nil {
		t.Fatal(err)
	}
	engineRequests, modelRequests := m.release.count(), m.models.count()

	m.terminal.output.Reset()
	if err := m.init(); err != nil {
		t.Fatalf("rerun: %v\n%s", err, m.terminal.output.String())
	}

	if m.release.count() != engineRequests || m.models.count() != modelRequests || len(fake.setupCalls()) != 1 {
		t.Fatalf("rerun repeated work: engine downloads %d→%d, model downloads %d→%d, coli setups %d",
			engineRequests, m.release.count(), modelRequests, m.models.count(), len(fake.setupCalls()))
	}
	out := m.terminal.output.String()
	for _, want := range []string{"colibri: LouisParkin/colibri v9.9.9 " + hostPlatform(t) + " already verified",
		"Local model: Qwen3.6-35B-A3B (fixture/qwen36 at 0123456, 0.0 GB) already verified", "Tier light."} {
		if !strings.Contains(out, want) {
			t.Errorf("rerun output lacks %q:\n%s", want, out)
		}
	}
}

func TestInitRedownloadsAShardThatKeptItsSizeAcrossAPinBump(t *testing.T) {
	m := newMachine(t)
	m.useManaged("")
	m.terminal.answers = []string{"yes"}
	if err := m.init(); err != nil {
		t.Fatal(err)
	}
	shard := "model-00001.safetensors"
	requantised := strings.Repeat("EXPERTS ", 2000)
	m.models.bump(t, shard, requantised)

	m.terminal.answers = []string{"yes"}
	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	if got := read(t, filepath.Join(m.colibriData(), "models/qwen36-35b", shard)); got != requantised {
		t.Fatal("kept the old pin's shard because it has the new pin's size")
	}
	if n := m.models.fetched("model-00000.safetensors"); n != 1 {
		t.Fatalf("an unchanged, recorded shard was downloaded %d times", n)
	}
}

func TestInitResumesAnInterruptedModelDownloadKeepingTheFilesThatMatchThePin(t *testing.T) {
	m := newMachine(t)
	m.useManaged("")
	last := "model-00001.safetensors"
	body := m.models.files[last]
	delete(m.models.files, last)
	m.terminal.answers = []string{"yes"}
	if err := m.init(); err == nil {
		t.Fatal("init succeeded without the last shard")
	}
	m.models.files[last] = body
	m.freeSpace = func(string) (int64, error) { return int64(len(body)), nil }

	m.terminal.answers = []string{"yes"}
	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	if got := read(t, filepath.Join(m.colibriData(), "models/qwen36-35b", last)); got != body {
		t.Fatal("the resumed download did not finish the model")
	}
	for _, path := range []string{"config.json", "model-00000.safetensors"} {
		if n := m.models.fetched(path); n != 1 {
			t.Errorf("%s, verified before the interruption, was downloaded %d times", path, n)
		}
	}
}

func TestInitDoesNotTrustAnOldPinsRecordAfterAnInterruptedPinBump(t *testing.T) {
	m := newMachine(t)
	m.useManaged("")
	m.terminal.answers = []string{"yes"}
	if err := m.init(); err != nil {
		t.Fatal(err)
	}
	original := m.models.models[0]
	original.Files = append([]perch.ModelFile(nil), original.Files...)
	shard, last := "model-00000.safetensors", "model-00001.safetensors"
	weights, experts := m.models.files[shard], m.models.files[last]
	m.models.bump(t, shard, strings.Repeat("WEIGHTS ", 1000))
	m.models.bump(t, last, strings.Repeat("EXPERTS ", 2000))
	delete(m.models.files, last)
	m.terminal.answers = []string{"yes"}
	if err := m.init(); err == nil {
		t.Fatal("the bumped install succeeded without its last shard")
	}
	m.models.models[0] = original
	m.models.files[shard], m.models.files[last] = weights, experts

	m.terminal.answers = []string{"yes"}
	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	if got := read(t, filepath.Join(m.colibriData(), "models/qwen36-35b", shard)); got != weights {
		t.Fatal("reported the original pin verified over the interrupted bump's shard")
	}
}

func TestInitBuildsFromTheForksSourceAfterTheDeveloperAgreesToTheSudoCommand(t *testing.T) {
	m := newMachine(t)
	fake := m.useManaged("")
	m.release.pin.Assets = map[string]string{}
	m.terminal.answers = []string{"yes", "yes"}

	if err := m.init(); err != nil {
		t.Fatalf("%v\n%s", err, m.terminal.output.String())
	}

	want := []string{"sudo", "zypper", "install", "gcc", "make", "vulkan-devel", "shaderc"}
	if len(m.machine.packages) != 1 || strings.Join(m.machine.packages[0], " ") != strings.Join(want, " ") {
		t.Fatalf("want exactly the shown command run once, got %v", m.machine.packages)
	}
	source := filepath.Join(m.colibriData(), "source-"+m.release.pin.SourceCommit)
	if got := read(t, filepath.Join(source, "c/coli")); !strings.Contains(got, "fixture source coli") {
		t.Fatalf("fork source not checked out: %q", got)
	}
	if got := read(t, filepath.Join(source, "NOTICE")); got != "colibri fixture NOTICE\n" {
		t.Fatalf("fork source lacks colibri's NOTICE: %q", got)
	}
	if len(fake.setupCalls()) != 1 {
		t.Fatal("coli setup, which builds the engine, did not run")
	}
	if m.release.count() != 0 {
		t.Fatal("downloaded a release archive although none suits this machine")
	}
	if !strings.Contains(m.terminal.output.String(), "Tier light.") {
		t.Fatalf("missing the measured Tier:\n%s", m.terminal.output.String())
	}
}

func TestInitRefusesASourceBuildFromAForkCommitWithoutColibrisNotice(t *testing.T) {
	m := newMachine(t)
	fake := m.useManaged("")
	m.release.pin.Assets = map[string]string{}
	source := m.release.pin.SourceURL
	git(t, source, "rm", "-q", "NOTICE")
	git(t, source, "-c", "user.name=fixture", "-c", "user.email=fixture@example.com", "commit", "-qm", "drop NOTICE")
	m.release.pin.SourceCommit = git(t, source, "rev-parse", "HEAD")
	m.terminal.answers = []string{"yes", "yes"}

	err := m.init()

	if err == nil || !strings.Contains(err.Error(), "colibri source has no NOTICE file") {
		t.Fatalf("want the source without NOTICE refused, got %v", err)
	}
	if len(fake.setupCalls()) != 0 {
		t.Fatal("built colibri from a source without its NOTICE")
	}
}

func TestColiCLIRunsTheColiPerchInitInstalledWithItsOwnSetupHome(t *testing.T) {
	m := newMachine(t)
	m.useManaged("")
	m.terminal.answers = []string{"yes"}
	if err := m.init(); err != nil {
		t.Fatal(err)
	}
	models := filepath.Join(m.colibriData(), "models")

	if err := (&perch.ColiCLI{}).Setup(context.Background(), perch.ColibriSetup{Model: "qwen36-35b", ModelsDir: models}); err != nil {
		t.Fatal(err)
	}

	if got := read(t, filepath.Join(m.home, "coli-calls")); got != "setup --model qwen36-35b --dir "+models+" --yes --no-start --no-browser --json\n" {
		t.Fatalf("coli setup arguments = %q", got)
	}
	if env := read(t, filepath.Join(m.home, "coli-env")); !strings.Contains(env, "COLI_SETUP_HOME="+filepath.Join(m.colibriData(), "home")+"\n") {
		t.Fatalf("coli did not get Perch's own setup home:\n%s", env)
	}
}
