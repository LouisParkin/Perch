package perch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// initMachine runs the machine setup steps. Each step checks the machine's
// actual state first, so a rerun skips finished work and resumes after an
// interruption. Steps are independent: every failure is reported together.
// config and configErr are the machine config as Execute loaded it, and redact
// is the redactor Execute applies to the returned error, so terminal lines and
// the error are scrubbed alike.
func initMachine(ctx context.Context, options Options, config machineConfig, configErr error, remeasure bool, redact func(string) string) error {
	if options.Machine == nil || options.Terminal == nil {
		return fmt.Errorf("Machine and Terminal are required")
	}
	type step struct {
		name string
		run  func(context.Context, Options) (string, error)
	}
	steps := []step{
		{"Claude Code", ensureClaudeCode},
		{"Skills", installSkills},
		{"Cloud credentials", func(ctx context.Context, options Options) (string, error) {
			if configErr != nil {
				return "", configErr
			}
			status, err := verifyCredentials(ctx, config, options)
			if err != nil {
				return "", err
			}
			return status + ".", nil
		}},
	}
	managed := configErr == nil && config.Local != nil && config.Local.Mode == "managed"
	install := &managedInstall{}
	if managed {
		steps = append(steps,
			step{"colibri", install.installEngine},
			step{"Local model", func(ctx context.Context, options Options) (string, error) {
				return install.installModel(ctx, options, config.Local)
			}})
	}
	steps = append(steps, step{"Local endpoint", func(ctx context.Context, options Options) (string, error) {
		if configErr != nil {
			return "", configErr
		}
		if managed {
			if !install.ready() {
				return "managed colibri is not installed; Tier cloud-only.", nil
			}
			if err := install.setupColibri(ctx, options); err != nil {
				return "", err
			}
		}
		return localStatus(ctx, config, options, remeasure)
	}}, step{"Project", func(ctx context.Context, options Options) (string, error) {
		skills := config.Skills.Directory
		if !filepath.IsAbs(skills) {
			// A machine config that failed to load has no Skills default
			// yet; the Project needs only the Skills, not credentials.
			var err error
			if skills, err = skillsDirectory(pinnedSkills); err != nil {
				return "", err
			}
		}
		return setUpProject(ctx, options, skills)
	}})
	var failures []error
	for _, step := range steps {
		status, err := step.run(ctx, options)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", step.name, err))
			status = "FAILED: " + err.Error()
		}
		if err := options.Terminal.Show(redact(fmt.Sprintf("%s: %s\n", step.name, status))); err != nil {
			return err
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("perch init did not finish: %w", errors.Join(failures...))
	}
	return nil
}

func ensureClaudeCode(ctx context.Context, options Options) (string, error) {
	version, err := claudeCodeVersion(ctx)
	if errors.Is(err, exec.ErrNotFound) {
		if err := options.Terminal.Show(fmt.Sprintf("Claude Code: not installed; installing %s with Anthropic's official installer.\n", installClaudeVersion)); err != nil {
			return "", err
		}
		if err := options.Machine.InstallClaudeCode(ctx, installClaudeVersion); err != nil {
			return "", fmt.Errorf("install Claude Code %s: %w", installClaudeVersion, err)
		}
		version, err = claudeCodeVersion(ctx)
		if errors.Is(err, exec.ErrNotFound) {
			// The official installer puts claude in ~/.local/bin, which many
			// shells only add to PATH for new logins.
			if home, homeErr := os.UserHomeDir(); homeErr == nil {
				dir := filepath.Join(home, ".local", "bin")
				if _, statErr := os.Stat(filepath.Join(dir, "claude")); statErr == nil {
					return "", fmt.Errorf("Claude Code was installed in %s, which is not on PATH; add it to PATH and rerun perch init", dir)
				}
			}
		}
	}
	if err != nil {
		return "", err
	}
	supported, verified := claudeVersionSupport(version)
	if !supported {
		return "", fmt.Errorf("Claude Code %s is installed, but this Perch release supports %s; "+
			"run `claude install %s` to switch versions (Perch does not change an existing installation)",
			version, supportedClaudeVersions(), installClaudeVersion)
	}
	if !verified {
		return fmt.Sprintf("%s, supported as a %s patch release; not verified with this Perch release.", version, claudeVersionLine()), nil
	}
	return fmt.Sprintf("%s, supported.", version), nil
}

func claudeCodeVersion(ctx context.Context) (string, error) {
	path, err := exec.LookPath("claude")
	if err != nil {
		return "", fmt.Errorf("find claude on PATH: %w", err)
	}
	config, err := os.MkdirTemp("", "perch-claude-version-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(config)
	cmd := processCommand(ctx, path, "--version")
	cmd.Env = append(scratchEnvironment(), "CLAUDE_CONFIG_DIR="+config)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("run %s --version: %w", path, err)
	}
	version, _, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
	return version, nil
}

func installSkills(ctx context.Context, options Options) (string, error) {
	pin := pinnedSkills
	if options.SkillsArchive != nil {
		pin = *options.SkillsArchive
	}
	timeout := options.DownloadTimeout
	if timeout <= 0 {
		timeout = defaultDownloadTimeout
	}
	dir, fetched, err := ensureSkills(ctx, pin, timeout)
	if err != nil {
		return "", err
	}
	status := "already verified"
	if fetched {
		status = "downloaded and verified"
	}
	return fmt.Sprintf("%s@%s %s in %s.", skillsRepository, pin.Commit[:7], status, dir), nil
}

// localStatus measures the configured Local endpoint's Tier. An unavailable
// endpoint is not a failure: Perch works on the cloud-only Tier.
func localStatus(ctx context.Context, config machineConfig, options Options, remeasure bool) (string, error) {
	if config.Local == nil {
		return "not configured; Tier cloud-only.", nil
	}
	var clock Clock = WallClock{}
	if options.Clock != nil {
		clock = options.Clock
	}
	acquired, err := acquireLocal(ctx, config.Local, clock, remeasure)
	if err != nil {
		return "", err
	}
	if acquired.Unavailable != nil {
		return acquired.unavailableStatus(config.Local) + "; Tier cloud-only.", nil
	}
	if !acquired.Fresh {
		return acquired.String() + " Measured earlier; run perch init --remeasure to measure again.", nil
	}
	return acquired.String(), nil
}
