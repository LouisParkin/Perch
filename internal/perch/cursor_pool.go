package perch

import (
	"errors"
	"fmt"
	"strings"
)

// errCursorPoolAdvance means this candidate cannot take the call; try the
// next model in the slot's sticky pool.
var errCursorPoolAdvance = errors.New("cursor pool advance")

// errCursorPoolExhausted means every candidate in the slot's pool failed a
// hard provider/limit signal.
var errCursorPoolExhausted = errors.New("cursor pool exhausted")

func cursorPoolIndex(state *runState, slot string) int {
	if state == nil || state.CursorPools == nil {
		return 0
	}
	return state.CursorPools[slot]
}

// resolveCursorSlot returns the Cloud config for the sticky head of slot.
func resolveCursorSlot(config machineConfig, state *runState, slot string) CloudSlotConfig {
	return config.slotAt(slot, cursorPoolIndex(state, slot))
}

// advanceCursorPool moves sticky to the next candidate. It returns
// errCursorPoolExhausted when none remain.
func advanceCursorPool(config machineConfig, state *runState, slot string) error {
	pool := config.slotPool(slot)
	if len(pool) == 0 {
		return errCursorPoolExhausted
	}
	next := cursorPoolIndex(state, slot) + 1
	if next >= len(pool) {
		return fmt.Errorf("%w: slots.%s", errCursorPoolExhausted, slot)
	}
	if state.CursorPools == nil {
		state.CursorPools = map[string]int{}
	}
	state.CursorPools[slot] = next
	return nil
}

// cursorConfiguredSlots returns every configured CloudSlotConfig head for
// init ListModels validation (all pool members, slot Fast applied).
func cursorConfiguredSlots(config machineConfig) []CloudSlotConfig {
	var slots []CloudSlotConfig
	seen := map[string]bool{}
	for _, name := range []string{"frontier", "workhorse", "fast"} {
		for i, model := range config.slotPool(name) {
			key := model
			fast := config.Slots[name].Fast
			if fast {
				key += "/fast"
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			cloud := config.slotAt(name, i)
			slots = append(slots, cloud)
		}
	}
	return slots
}

func cursorPoolAdvanceSignal(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"usage_limit", "usage limit", "resource_exhausted", "resource exhausted",
		"rate limit", "rate_limit", "429",
		"model_not_found", "model not found", "unknown model",
		"does not include slot model", "not available", "unavailable model",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func wrapCursorPoolError(err error) error {
	if err == nil || errors.Is(err, errCursorPoolAdvance) {
		return err
	}
	if cursorPoolAdvanceSignal(err) {
		return fmt.Errorf("%w: %v", errCursorPoolAdvance, err)
	}
	return err
}
