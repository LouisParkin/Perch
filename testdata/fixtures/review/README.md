# Recorded review and fix turns

Recorded on 2026-12-03 from a live cloud-only Run of the demo feature ("add per-client rate
limiting" on perch-demo-api) with Claude Code 2.1.333 on Bedrock. Each
`<stage>.jsonl` holds the redacted `system/init` and `result` events of that
Stage's call; `review-standards.md` and `review-spec.md` are the findings the model
wrote, which the replay adapter writes to `.scratch/<slug>/`.

Redaction follows the live recorder: account IDs are `000000000000` and the worktree,
config and Skills paths are `/fixture/...`. The account's inference-profile IDs are
replaced with `fixture-<model>`, and the recorded slug in results with `__slug__`,
the Run's slug.

`fix.patch` is still written by hand: the recorded fix edited the demo project's
`internal/shortlinks` files, which the synthetic test Project does not have.
