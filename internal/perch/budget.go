package perch

import (
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"
)

const defaultCap = 10.0

var errSpendingCap = errors.New("spending cap reached")

// errBudgetRaised reports that Claude Code stopped at the backstop and the
// developer raised the cap, so the stopped call should run again.
var errBudgetRaised = errors.New("spending cap raised after Claude Code stopped at it")

type budgetPause struct {
	Spent float64 `json:"spent"`
	Cap   float64 `json:"cap"`
	// Backstop is set when Claude Code stopped at --max-budget-usd before
	// Perch's own ledger reached the cap.
	Backstop bool `json:"backstop,omitempty"`
}

type ledgerEntry struct {
	Stage   string        `json:"stage"`
	Slot    string        `json:"slot"`
	Calls   int           `json:"calls"`
	Usage   Usage         `json:"usage"`
	Cost    float64       `json:"cost"`
	Elapsed time.Duration `json:"elapsed"`
}

// spendingCap is the Project's committed cap when it sets one, else the
// machine's, else the default.
func spendingCap(config machineConfig, worktree string) (float64, error) {
	cap := defaultCap
	if config.Budget.Cap != nil {
		cap = *config.Budget.Cap
	}
	project, err := readProjectConfig(worktree)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	if project.Budget.Cap != nil {
		cap = *project.Budget.Cap
	}
	if cap <= 0 {
		return 0, fmt.Errorf("the spending cap must be positive")
	}
	return cap, nil
}

// parseRaise reads "raise <USD>" above floor as the new cap, and "stop" as 0.
func parseRaise(answer string, floor float64) (float64, error) {
	if answer == "stop" {
		return 0, nil
	}
	if amount, ok := strings.CutPrefix(answer, "raise "); ok {
		if cap, err := strconv.ParseFloat(strings.TrimPrefix(strings.TrimSpace(amount), "$"), 64); err == nil && cap > floor {
			return cap, nil
		}
	}
	return 0, fmt.Errorf("A raised cap must exceed $%.2f.", floor)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
