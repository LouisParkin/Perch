package perch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

const defaultCap = 10.0

// Anthropic prices cache writes (5-minute) at 1.25× and cache reads at 0.1×
// the input price.
const (
	cacheWriteFactor = 1.25
	cacheReadFactor  = 0.1
)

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
	var project struct {
		Budget struct {
			Cap *float64 `toml:"cap"`
		} `toml:"budget"`
	}
	data, err := os.ReadFile(filepath.Join(worktree, ".perch.toml"))
	if err == nil {
		if err := toml.NewDecoder(bytes.NewReader(data)).Decode(&project); err != nil {
			return 0, fmt.Errorf("parse the committed .perch.toml: %w", err)
		}
		if project.Budget.Cap != nil {
			cap = *project.Budget.Cap
		}
	} else if !os.IsNotExist(err) {
		return 0, err
	}
	if cap <= 0 {
		return 0, fmt.Errorf("the spending cap must be positive")
	}
	return cap, nil
}

// budgetRunner is the one path every Stage run takes: for a Cloud run it
// checks the cap before the run, passes the remainder as Claude's backstop,
// and charges the usage to the Run's ledger; a Local run counts as Local usage.
type budgetRunner struct {
	inner     StageRunner
	config    machineConfig
	cap       float64
	state     *runState
	clock     Clock
	terminal  Terminal
	stateFile string
	redact    func(string) string
}

func (b *budgetRunner) Start(ctx context.Context, request StageRequest) (Turn, error) {
	return b.run(ctx, request, func(r StageRequest) (Turn, error) { return b.inner.Start(ctx, r) })
}

func (b *budgetRunner) Continue(ctx context.Context, request StageRequest, session, answer string) (Turn, error) {
	return b.run(ctx, request, func(r StageRequest) (Turn, error) { return b.inner.Continue(ctx, r, session, answer) })
}

func (b *budgetRunner) limit() float64 {
	if b.state.Cap > 0 {
		return b.state.Cap
	}
	return b.cap
}

func (b *budgetRunner) run(ctx context.Context, request StageRequest, call func(StageRequest) (Turn, error)) (Turn, error) {
	// Local runs cost nothing and never stop at the cap.
	if request.Slot == routeLocal {
		turn, err := call(request)
		b.state.LocalCalls++
		b.state.LocalUsage.add(turn.Usage)
		if saveErr := saveState(b.stateFile, *b.state, b.redact); saveErr != nil {
			return turn, errors.Join(err, saveErr)
		}
		return turn, err
	}
	if err := b.check(ctx, request.Stage); err != nil {
		return Turn{}, err
	}
	request.MaxBudgetUSD = b.limit() - b.state.Cost
	start := b.clock.Now()
	turn, err := call(request)
	b.charge(request.Stage, request.Slot, turn.Usage, b.clock.Now().Sub(start))
	if errors.Is(err, ErrBudgetStop) {
		b.state.BudgetPause = &budgetPause{Spent: b.state.Cost, Cap: b.limit(), Backstop: true}
		if err := b.check(ctx, request.Stage); err != nil {
			return turn, err
		}
		return turn, fmt.Errorf("%w: the cap is now $%.2f; perch resume reruns the %s Stage", errBudgetRaised, b.limit(), request.Stage)
	}
	if saveErr := saveState(b.stateFile, *b.state, b.redact); saveErr != nil {
		return turn, errors.Join(err, saveErr)
	}
	return turn, err
}

// check asks the developer to raise the cap or pause the Run once the Run's
// Cloud spend reaches it. The question is a Pause of stage, so its answer never
// joins the Stage's dialogue.
func (b *budgetRunner) check(ctx context.Context, stage string) error {
	if b.state.BudgetPause == nil && b.state.Cost < b.limit() {
		return nil
	}
	if b.state.BudgetPause == nil {
		b.state.BudgetPause = &budgetPause{Spent: b.state.Cost, Cap: b.limit()}
	}
	reached := fmt.Sprintf("Spending cap of $%.2f reached: $%.2f spent.\n", b.limit(), b.state.Cost)
	if b.state.BudgetPause.Backstop {
		reached = fmt.Sprintf("Claude Code stopped at the $%.2f spending cap; Perch counts $%.2f spent.\n", b.limit(), b.state.Cost)
	}
	floor := max(b.state.Cost, b.limit())
	cap, err := Ask(ctx, newQuestionLog(b.terminal, b.state, b.stateFile, b.redact),
		Question{Stage: stage, Ask: reached, Hint: "Answer raise <USD> to set a higher cap for this Run, or stop to pause it.\n", Pause: true},
		func(answer string) (float64, error) { return parseRaise(answer, floor) })
	var input *inputError
	if errors.As(err, &input) {
		return fmt.Errorf("%w: the Run is paused (%v); perch resume asks again", errSpendingCap, input.err)
	}
	if err != nil {
		return err
	}
	if cap == 0 {
		return fmt.Errorf("%w: the Run is paused; perch resume asks again", errSpendingCap)
	}
	b.state.Cap, b.state.BudgetPause = cap, nil
	return saveState(b.stateFile, *b.state, b.redact)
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

func (b *budgetRunner) charge(stage, slot string, usage Usage, elapsed time.Duration) {
	price, _ := b.config.price(slot)
	cost := (float64(usage.Input)*price.input +
		float64(usage.CacheCreation)*price.input*cacheWriteFactor +
		float64(usage.CacheRead)*price.input*cacheReadFactor +
		float64(usage.Output)*price.output) / 1e6
	b.state.Cost += cost
	for i := range b.state.Ledger {
		if e := &b.state.Ledger[i]; e.Stage == stage && e.Slot == slot {
			e.Calls++
			e.Usage.add(usage)
			e.Cost += cost
			e.Elapsed += elapsed
			return
		}
	}
	b.state.Ledger = append(b.state.Ledger, ledgerEntry{Stage: stage, Slot: slot, Calls: 1, Usage: usage, Cost: cost, Elapsed: elapsed})
}

// runReport is the end-of-Run summary of the ledger. Input tokens include
// cache writes and reads; the cache share is reads over all input.
func runReport(config machineConfig, state runState) string {
	var b strings.Builder
	b.WriteString("Run report:\n")
	// Each Escalation counts once, on the row of the Stage and slot it left.
	// A Local short call has no row, so its Escalation counts on the slot it
	// escalated to. Implement Attempts carry no Stage.
	escalations := map[[2]string]int{}
	for _, f := range state.Escalations {
		stage := f.Stage
		if stage == "" {
			stage = "implement"
		}
		if f.Next != "" {
			slot := f.Slot
			if slot == routeLocal {
				slot = f.Next
			}
			escalations[[2]string{stage, slot}]++
		}
	}
	for _, e := range state.Ledger {
		input := e.Usage.Input + e.Usage.CacheCreation + e.Usage.CacheRead
		var share int64
		if input > 0 {
			share = e.Usage.CacheRead * 100 / input
		}
		n := escalations[[2]string{e.Stage, e.Slot}]
		fmt.Fprintf(&b, "%s  %s  %d %s  %d in  %d out  cache %d%%  %d %s  $%.2f  %s\n",
			e.Stage, e.Slot, e.Calls, plural(e.Calls, "call", "calls"), input, e.Usage.Output, share,
			n, plural(n, "Escalation", "Escalations"), e.Cost, e.Elapsed)
	}
	fmt.Fprintf(&b, "Cloud cost: $%.2f\n", state.Cost)
	prices, _ := config.price("workhorse")
	avoided := (float64(state.LocalUsage.Input)*prices.input + float64(state.LocalUsage.Output)*prices.output) / 1e6
	// Four decimals: a few short Local calls avoid well under a cent.
	fmt.Fprintf(&b, "Avoided spend: $%.4f (Local tokens at workhorse rates)\n", avoided)
	return b.String()
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
