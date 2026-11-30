# Git Checkpoints are the record of a Run's progress

Every completed Stage or Ticket is a Checkpoint: a commit on the Run's `perch/<slug>` branch carrying a `Perch-Checkpoint: <stage>[/<ticket>]` trailer (an empty commit when the Stage changed no files); creating the worktree is the first Checkpoint. Resume finds the latest Checkpoint in the branch history and resets the worktree to it. We rejected recording progress in `state.json` alongside the commits, because a crash between the commit and the state write leaves two records that disagree; with git as the only record there is nothing to reconcile.

## Consequences

- `state.json` holds only the ledger (tokens, cost, Escalations) and in-progress information: the Escalation position, written before each Attempt; a budget pause; the interactive Q&A log; the pins and Tier for the Run. Losing it loses report detail, never progress.
- Each Attempt starts from its Ticket's base Checkpoint (reset and clean), so failed Attempts leave nothing behind.
- Resume never resets over developer work: uncommitted changes, or commits after the last Checkpoint that Perch didn't make, make Perch ask whether to keep or discard them.
- Review findings are committed under the Run's `.scratch/<slug>/` so the review Stage has a Checkpoint like every other Stage.
