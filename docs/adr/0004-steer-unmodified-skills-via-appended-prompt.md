# Steer unmodified Skills with an appended prompt

Upstream Skills are written for a human at the keyboard: `tdd` stops to confirm test seams, `to-tickets` loops until the breakdown is approved, `implement` calls `code-review` itself. Perch runs them unchanged and pre-answers or suppresses those checkpoints per Stage with `--append-system-prompt` (e.g. "the developer approved the Spec, including the seams in section X; do not stop for confirmation; do not call code-review"). We rejected editing the Skills in the fork (breaks ADR 0001: the fork stays identical to upstream so syncing is trivial) and writing Perch's own prompts derived from Skill text (maintaining someone else's prompts by another name).

## Consequences

- Steering is advisory, not enforced; a Skill that ignores it (more likely on Local models) is caught by Stage checks such as tests and expected output files, then escalated.
- An upstream wording change can silently weaken a steering prompt, so fork syncs re-run Perch's Stage tests before the pin is bumped.
