package perch

import (
	"context"
	"errors"
	"time"
)

// ErrBudgetStop is wrapped by a StageRunner's error when the Cloud run stopped
// at StageRequest.MaxBudgetUSD.
var ErrBudgetStop = errors.New("stopped at the spending cap backstop")

type StageRunner interface {
	Start(context.Context, StageRequest) (Turn, error)
	Continue(context.Context, StageRequest, string, string) (Turn, error)
}

type Terminal interface {
	Show(string) error
	Answer(context.Context) (string, error)
}

// Machine performs changes to the developer's machine that Perch cannot make
// through ordinary file and network access.
type Machine interface {
	InstallClaudeCode(ctx context.Context, version string) error
}

// Colibri is the `coli` CLI: colibri's configured server, started in the
// background, its status, and stopping it.
type Colibri interface {
	// Start starts the server with token as its API key, or reports the one
	// already running.
	Start(ctx context.Context, token string) (ColibriServer, error)
	Status(ctx context.Context) (ColibriServer, error)
	// Stop stops server, unless its pid is no longer that colibri server.
	Stop(ctx context.Context, server ColibriServer) error
}

// ColibriServer is a colibri server as `coli` reports it.
type ColibriServer struct {
	// State is ready, loading or stopped.
	State string
	PID   int
	// URL is the Anthropic base URL; colibri moves to the next free port
	// when its configured one is taken.
	URL string
}

// Forge hosts the Project's pull requests.
type Forge interface {
	// EnsureDraftPR returns the URL of the open pull request for a pushed
	// branch, opening a draft one only when none exists.
	EnsureDraftPR(context.Context, DraftPR) (string, error)
}

type DraftPR struct {
	// Directory is a checkout of the Project; Remote names the git remote
	// Branch was pushed to. Base is the branch the pull request merges into.
	Directory string
	Remote    string
	Branch    string
	Base      string
	Title     string
	Body      string
}

type Clock interface {
	Now() time.Time
}

type WallClock struct{}

func (WallClock) Now() time.Time { return time.Now() }

type StageRequest struct {
	Stage           string
	Directory       string
	ConfigDirectory string
	SkillsDirectory string
	// Slot is a Cloud slot, or "local" for the Local model in Local.
	Slot   string
	Cloud  CloudSlotConfig
	Local  *LocalLease
	Prompt string
	// AllowedCommands are the Project's test, build and lint commands the
	// Stage may run.
	AllowedCommands []string
	// MaxBudgetUSD is the spending cap left for this Cloud run; zero means no
	// backstop.
	MaxBudgetUSD float64
}

type CloudSlotConfig struct {
	Auth      string
	Model     string
	APIKeyEnv string
	Profile   string
	Region    string
}

// LocalLease is the Local endpoint a Local run uses, held for the run.
type LocalLease struct {
	URL string
	// Model is the served model id.
	Model string
	Token string
}

type Usage struct {
	Input         int64 `json:"input_tokens"`
	Output        int64 `json:"output_tokens"`
	CacheCreation int64 `json:"cache_creation_input_tokens"`
	CacheRead     int64 `json:"cache_read_input_tokens"`
}

func (u *Usage) add(other Usage) {
	u.Input += other.Input
	u.Output += other.Output
	u.CacheCreation += other.CacheCreation
	u.CacheRead += other.CacheRead
}

type Turn struct {
	Text       string
	Done       bool
	SessionID  string
	Usage      Usage
	Transcript []byte
}

type Options struct {
	Directory  string
	ConfigFile string
	Runner     StageRunner
	Machine    Machine
	Terminal   Terminal
	Colibri    Colibri
	Forge      Forge
	Clock      Clock
	// SkillsArchive overrides the pinned Skills download; nil means the pin.
	SkillsArchive *SkillsArchive
	// AnthropicURL overrides https://api.anthropic.com for credential checks.
	AnthropicURL string
	// DownloadTimeout bounds the Skills download and the wait for another
	// perch init's Skills lock; zero means the default.
	DownloadTimeout time.Duration
	// TestTimeout bounds each run of the Project's tests; zero means the default.
	TestTimeout time.Duration
}
