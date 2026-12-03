# Synthetic review and fix turns

Recorded-style fixtures for the review and fix Stages, written by hand rather
than captured from paid Cloud runs. Each `<stage>.jsonl` holds a redacted
`system/init` and `result` event; `review-standards.md` and `review-spec.md` are
the findings the replay adapter writes to `.scratch/<slug>/`, and `fix.patch` is
the worktree change the fix pass applies. `__slug__` in results is the Run's slug.
