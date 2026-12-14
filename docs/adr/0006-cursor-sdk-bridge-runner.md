# Cursor SDK bridge runner for Cloud slots

When `cloud.auth = "cursor-api-key"`, Perch runs Cloud Stages through a pinned `cursor-sdk-bridge` child process and a hand-rolled Connect JSON client, behind the existing `StageRunner` seam. Production wiring is `perch.Runner()`, which dispatches by slot and auth: Local and Anthropic Cloud stay on Claude Code (ADR-0003); Cursor Cloud uses an unexported bridge backend. We chose the official bridge over the Grok Build CLI (`grok -p`) because only the bridge reaches Composer and the developer's Cursor plan catalogue with documented per-run `TokenUsage`.

## Consequences

- Bridge archives are SHA256-pinned per platform (ADR-0001). Exact tags only; bump after a passing `PERCH_LIVE_CURSOR=1` check. Startup fail-closes every Stage on a wrong archive digest, a ready line whose `schemaVersion` / transport / protocol are wrong, `GetVersion` protocol ≠ `sdk.v1` or a missing capability (e.g. `agent.create`), unauthorized `Me`, or a slot model (and `fast` when the slot sets it) missing from `ListModels`.
- The child environment is built from scratch: `PATH`, `LANG`, `TERM`, `HOME=<per-Run>`, `TMPDIR=<per-Run>/tmp`, `CURSOR_API_KEY`, `CURSOR_SDK_CLIENT_LANGUAGE=go`. Parent `CURSOR_*`, `ANTHROPIC_*` and `CLAUDE*` never inherit.
- Setting sources are `[USER]` only from that Perch-owned `HOME`. Skills are copied into `<HOME>/.cursor/skills/` from the pinned fork (ADR-0001); steering names bare Skill folder names.
- The bridge has no system-prompt field, so Stage steering is a user-message preamble (ADR-0004 amendment). Outcome checks stay the enforcement.
- No built-in `shell` in any Stage. Tool allow/deny is whole-tool only; later Stages that need Project commands use Perch-executed custom tools once the callback path is proven.
- The Ledger prices `TokenUsage` at Cursor list rates (absolute cache prices). The spending-cap backstop is Perch calling `CancelRun` when cumulative per-turn usage crosses `MaxBudgetUSD`, returning `ErrBudgetStop` (overshoot up to one turn). `auto` / `auto-smart` slot models are rejected because they cannot be priced.
- Local slots are unchanged: Claude Code pointed at colibri.

Amendment (#98, 2026-12-09): until LouisParkin/sdk-bridge publishes mirrored release archives, Perch downloads the pinned tag from upstream `cursor/sdk-bridge` releases and verifies each platform SHA256 against the pin. The install marker records that upstream repository and download URL prefix, not the unpublished mirror. Switch the pin URL (and marker) to the LouisParkin mirror once it serves the same bytes.

Amendment (#98, 2026-12-10): `perch init` for `cloud.auth = "cursor-api-key"` installs the pinned bridge when needed and runs the same fail-closed `GetVersion` / `Me` / `ListModels` probe as Stage start (configured Cloud slots only; no model call).

Amendment (#98, 2026-12-11): each Cursor Cloud slot may declare an ordered `models` pool (`model` alone is a one-element pool). Stages sticky-until-fail within the slot: hard provider/limit signals advance the sticky index (persisted in `runState`); soft Stage failures do not. An exhausted pool fails closed without silent Router Escalation. Slot-level `fast` applies to every candidate. Each pool attempt is its own Ledger Charge so failed advance attempts still record usage and reduce the remaining budget before the next model runs. Suggested pools are documentation and init hints only — no silent runtime defaults.

Amendment (#98, 2026-12-11, spec): Cursor unlocks `rate` and `spec`. Design Stages use built-in tools `[read, grep, glob, ls, edit]` (no `write`, no sandbox, no custom tools). `Continue` spawns a new bridge with a JSONL `--local-store`, calls `ResumeAgent` with the same agent options, then `Send` with an explicit model. Fail-closed USER hooks (`preToolUse`, `beforeReadFile`) run `perch hook cursor-guard` against the worktree marker under the per-Run `HOME`.

Amendment (#98, 2026-12-11, grill/plan): Cursor also unlocks `grill` and `plan` on the same design-Stage seam. `cursor-guard` ignores known content fields in `tool_input` (so Edit text is not treated as a path) and denies `~` / `~/…` literals that could reach the per-Run HOME.

Amendment (#98, 2026-12-11, custom tools): when a Stage selects custom tools, Perch listens on loopback for `SdkCustomToolCallbackService/CallCustomTool` (Bearer auth; fail closed if the callback base URL is not loopback) and passes `--tool-callback-url` / `--tool-callback-auth-token` to the bridge. Closed builtins: `perch_echo` (tests/live probe only), `run_project_command` (exact `AllowedCommands`, scrubbed `projectEnvironment`), and `git_status`.

Amendment (#98, 2026-12-12, implement): Cursor unlocks `implement` with built-ins `[read, grep, glob, ls, edit]`, custom `run_project_command` / `git_status`, and the same fail-closed USER hooks as design Stages. No sandbox.

Amendment (#98, 2026-12-14, custom tools + fix): when any custom tools are selected, CreateAgent also allows the `mcp` tool group (custom tools appear as MCP `custom-user-tools`; without it the bridge never CallCustomTools). After bridge ready, Perch also calls `SetToolCallback` with the loopback host URL. Cursor unlocks `fix` on the same catalog as implement. Live probes confirmed CallCustomTool round-trip, deny-probe, and `edit` creating new files without `write`.

Amendment (#98, 2026-12-14, review): Cursor unlocks `review-standards` and `review-spec` with built-ins `[read, grep, glob, ls]` (no `edit`/`write`) and custom `write_findings`, which writes only the Stage's scratch findings path under `.scratch/<slug>/`.

Amendment (#98, 2026-12-14, deliver): Cursor unlocks `deliver` with the same read-only built-ins and custom `write_pr_text`, which writes only `.scratch/<slug>/pr.md` via `writeWorktreeFile`. Push and draft PR stay Perch-side after developer approval.

Amendment (#98, 2026-12-14, hardenings): the CallCustomTool host compares the callback Bearer in constant time and truncates combined `run_project_command` / `git_status` stdout+stderr at 1 MiB. `SetToolCallback` after ready fails closed (non-empty token required; RPC errors abort connect).

Amendment (#98, 2026-12-14, live carries): custom tools register only through `SetToolCallback` after ready — Perch no longer passes `--tool-callback-url` / `--tool-callback-auth-token` on the bridge argv (the Bearer must not appear in `ps`). Live probes confirmed `write_findings`, `write_pr_text`, and CallCustomTool with SetToolCallback alone. Worktree `.cursor/mcp.json` isolation: a planted server whose start command creates a marker stays unstarted under `SETTING_SOURCE_USER` (marker absent), while the same server under the per-Run `HOME` `.cursor/mcp.json` does start (positive-control marker present).

Amendment (#98, 2026-12-14, MCP HOME guardrail): because USER `.cursor/mcp.json` under the per-Run `HOME` *is* started, Perch must never write that file into the per-Run `HOME` (production materializes skills and hooks only). The per-Run `HOME` (`ConfigDirectory`) must stay outside the worktree so the model cannot plant an MCP server there via worktree edits; `cursor-guard` also denies paths under that HOME.
