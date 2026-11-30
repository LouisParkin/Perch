# Git Checkpoints are the record of a Run's progress

Every completed Stage or Ticket is a Checkpoint: a commit on the Run's `perch/<slug>` branch carrying a `Perch-Checkpoint: <stage>[/<ticket>]` trailer (an empty commit when the Stage changed no files); creating the worktree is the first Checkpoint. Resume finds the latest Checkpoint in the branch history and resets the worktree to it. We rejected recording progress in `state.json` alongside the commits, because a crash between the commit and the state write leaves two records that disagree; with git as the only record there is nothing to reconcile.

## Consequences

- `state.json` holds only the ledger (tokens, cost, Escalations) and in-progress information: the Escalation position, written before each Attempt; a budget pause; the interactive Q&A log; the pins and Tier for the Run. Losing it loses report detail, never progress.
- The `start` Checkpoint stores the redacted original description in a JSON-string `Perch-Description:` trailer; its parent is the base commit. Run identity is recoverable from Git without `state.json`.
- Interactive recovery restarts the interrupted Stage with the saved questions **and** answers, rather than relying on Claude Code's native session files. Perch records each question before waiting for an answer, and the answer before continuing or checkpointing.
- Preflight requires the base commit to ignore `.perch/` before creating private Run state. Project setup owns adding that entry; until setup is available, it is an explicit manual prerequisite. This avoids creating a credential-bearing directory that an ordinary `git add` might publish, without silently editing the developer's checkout.
- Each Attempt starts from its Ticket's base Checkpoint (reset and clean), so failed Attempts leave nothing behind.
- Resume never resets over developer work: uncommitted changes, or commits after the last Checkpoint that Perch didn't make, make Perch ask whether to keep or discard them.
- Review findings are committed under the Run's `.scratch/<slug>/` so the review Stage has a Checkpoint like every other Stage.
