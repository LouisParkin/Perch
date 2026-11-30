# Steer unmodified Skills with an appended prompt

Upstream Skills are written for a human at the keyboard: `tdd` stops to confirm test seams, `to-tickets` loops until the breakdown is approved, `implement` calls `code-review` itself. Perch runs them unchanged and pre-answers or suppresses those checkpoints per Stage with `--append-system-prompt` (e.g. "the developer approved the Spec, including the seams in section X; do not stop for confirmation; do not call code-review"). We rejected editing the Skills in the fork (breaks ADR 0001: the fork stays identical to upstream so syncing is trivial) and writing Perch's own prompts derived from Skill text (maintaining someone else's prompts by another name).

## Consequences

- Every steering prompt names Skills by their full plugin-namespaced name (headless `--bare` runs don't advertise the Skill list), tells the model to read the Project's AGENTS.md or CLAUDE.md first (`--bare` doesn't load them), and forbids sub-agents.
- Steering is advisory, not enforced. Perch verifies each Stage's outcome itself and never trusts the model's report: grill ends on developer confirmation; spec must produce the Spec file with a test-seams section; plan must produce at least one Ticket, each rated; implement and fix must leave the Project's tests passing when Perch runs them, with a Checkpoint commit; review must produce findings covering both axes; deliver must yield a PR URL. A failed check counts against the Attempt and can escalate.
- An upstream wording change can silently weaken a steering prompt, so fork syncs re-run Perch's Stage tests before the pin is bumped.
