# Recorded deliver turn

The deliver Stage's PR-text call, recorded on 2026-12-03 from a live cloud-only Run
of the demo feature ("add per-client rate limiting" on perch-demo-api) with Claude Code 2.1.333
on Bedrock. `deliver.jsonl` holds the redacted `system/init` and `result` events;
`pr.md` is the description the model wrote, which the replay adapter writes to
`.scratch/<slug>/pr.md`.

Redaction follows the live recorder: account IDs are `000000000000` and the worktree,
config and Skills paths are `/fixture/...`. The account's inference-profile ID is
replaced with `fixture-<model>`, and the recorded slug in the result with `__slug__`,
the Run's slug.
