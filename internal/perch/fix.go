package perch

import (
	"context"
	"errors"
	"fmt"
)

// fixStage makes one Perch-owned pass over the review findings on
// workhorse. It never retries or escalates (#8): a failed pass stops the Run
// at the review Checkpoint.
func fixStage(ctx context.Context, s *stages) error {
	worktree := s.worktree()
	project, err := readProjectConfig(worktree)
	if err != nil {
		return fmt.Errorf("fix: %w", err)
	}
	test, allowed := project.Commands.test(), project.Commands.allowed()
	if test == "" {
		return fmt.Errorf("fix: configure commands.test in the committed .perch.toml")
	}
	record := worktreeCheckpoints(worktree)
	standards, spec := record.scratch("review-standards.md"), record.scratch("review-spec.md")
	deadline := testDeadline(s.options)
	_, err = s.Run(ctx, Skill{Stage: "fix", Allowed: allowed,
		Prompt: fmt.Sprintf("Make one pass over the review findings in %s and %s.\n"+
			"Address each finding that warrants a code change; leave both findings files unchanged.\n"+
			"The approved Spec is %s.\n"+
			"Perch runs the Project's tests with `%s` after you finish and makes the Checkpoint.",
			standards, spec, record.scratch("spec.md"), test),
		Check: func(ctx context.Context, _ Turn) error {
			if changed, err := gitStdout(ctx, worktree, "status", "--porcelain", "--", standards, spec); err != nil {
				return fatal(err)
			} else if changed != "" {
				return errors.New("the findings files were changed")
			}
			if passed, expired := runProjectTests(ctx, worktree, test, deadline); expired {
				return fmt.Errorf("tests exceeded the deadline of %s when Perch ran them", deadline)
			} else if !passed {
				return errors.New("tests failed when Perch ran them")
			}
			return nil
		},
	})
	if err != nil {
		return err
	}
	return s.Mark(ctx, "fix")
}
