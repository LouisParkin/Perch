package perch

// Workflow is an ordered Stage definition one perch command runs. Execute and
// resume both read it so new Workflows (plan, start, design) do not duplicate
// the Stage list.
type Workflow struct {
	// Stages are Checkpoint names in order. implement is listed explicitly
	// between plan and review; Ticket Checkpoints stay inside implementStage.
	Stages []string
	// StopAfter, when set, ends the Workflow after that Stage is done
	// (e.g. "plan" for perch plan). Empty means run through the last Stage.
	StopAfter string
}

// Feature is today's perch feature Workflow.
func Feature() Workflow {
	return Workflow{Stages: []string{"grill", "spec", "plan", "implement", "review", "fix", "deliver"}}
}

// Next is the Stage a resumed Run continues with, matching the pre-definition
// resume rules: implement until review is checkpointed; otherwise the first
// unfinished Stage. When every Stage before the last is done, Next is the last
// Stage (even if that Checkpoint already exists), as resume's reconcile expects.
// When StopAfter is set and that Stage is done, Next is empty.
func (w Workflow) Next(progress history) string {
	for _, stage := range w.Stages {
		if stage == "implement" {
			if !progress.done("review") {
				return "implement"
			}
			continue
		}
		if !progress.done(stage) {
			return stage
		}
		if w.StopAfter != "" && w.StopAfter == stage {
			return ""
		}
	}
	if n := len(w.Stages); n > 0 {
		return w.Stages[n-1]
	}
	return ""
}
