package perch

import "testing"

func TestFeatureWorkflowStages(t *testing.T) {
	want := []string{"grill", "spec", "plan", "implement", "review", "fix", "deliver"}
	got := Feature().Stages
	if len(got) != len(want) {
		t.Fatalf("Feature stages: got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Feature stages[%d]=%q, want %q (full %v)", i, got[i], want[i], got)
		}
	}
	if Feature().StopAfter != "" {
		t.Fatal("Feature must run to the end (empty StopAfter)")
	}
}

func TestWorkflowNextMatchesResumeRules(t *testing.T) {
	w := Feature()
	cases := []struct {
		done []string
		want string
	}{
		{nil, "grill"},
		{[]string{"grill"}, "spec"},
		{[]string{"grill", "spec"}, "plan"},
		{[]string{"grill", "spec", "plan"}, "implement"},
		{[]string{"grill", "spec", "plan", "implement/01"}, "implement"},
		{[]string{"grill", "spec", "plan", "review"}, "fix"},
		{[]string{"grill", "spec", "plan", "review", "fix"}, "deliver"},
		{[]string{"grill", "spec", "plan", "review", "fix", "deliver"}, "deliver"},
	}
	for _, c := range cases {
		h := history{stages: map[string]string{}}
		for _, s := range c.done {
			h.stages[s] = "commit"
		}
		if got := w.Next(h); got != c.want {
			t.Errorf("done %v: Next=%q, want %q", c.done, got, c.want)
		}
		if got := nextStage(h); got != c.want {
			t.Errorf("done %v: nextStage=%q, want %q (must match Workflow.Next)", c.done, got, c.want)
		}
	}
}

func TestWorkflowStopAfterPlan(t *testing.T) {
	w := Workflow{Stages: Feature().Stages, StopAfter: "plan"}
	h := history{stages: map[string]string{"grill": "c", "spec": "c", "plan": "c"}}
	if got := w.Next(h); got != "" {
		t.Fatalf("StopAfter plan when plan done: Next=%q, want empty", got)
	}
	h = history{stages: map[string]string{"grill": "c", "spec": "c"}}
	if got := w.Next(h); got != "plan" {
		t.Fatalf("StopAfter plan before plan: Next=%q, want plan", got)
	}
}
