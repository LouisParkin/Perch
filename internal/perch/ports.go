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
	Slot            string
	Cloud           CloudSlotConfig
	Prompt          string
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
