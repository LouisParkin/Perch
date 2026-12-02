# Synthetic deliver turn

A recorded-style fixture for the deliver Stage's PR-text call, written by hand
rather than captured from a paid Cloud run. `deliver.jsonl` holds a redacted
`system/init` and `result` event; `pr.md` is the description the replay adapter
writes to `.scratch/<slug>/pr.md`. `__slug__` in the result is the Run's slug.
