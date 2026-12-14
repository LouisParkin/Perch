# Cursor SDK bridge spike findings

Captured 2026-12-08 against `cursor-sdk-bridge` **v1.5.5** (linux-x64), `sdk.v1`, model `composer-2.5` (`fast=false`) unless noted. Harness: `scripts/cursor-spike.py`. Secrets and account fields redacted.

## Contract

| Topic | Result |
| --- | --- |
| Ready line | `schemaVersion=1`, `transport=tcp`, `protocol=connect` |
| `GetVersion` | `protocolVersion=sdk.v1`; capabilities include `agent.create`, `run.cancel`, `cursor.catalog`, … |
| `Me` / `ListModels` | Require per-call `options.apiKey`. Catalog returns `items[]` with `id`, `parameters`, `variants`. |
| `ToolList` | Must be `{"names":[…]}`, not a bare JSON array. |
| `settingSources` | Live under `local.settingSources`, enum strings like `SETTING_SOURCE_USER`. |
| Turn end | `sdkMessage*` → `result` → `done`. Finished Cloud turns carried `usage`. |
| int64 JSON | **Both forms:** `sdkMessage` usage fields are JSON **numbers**; `result.result.usage` fields are JSON **strings**. Decode both. |
| `CancelRun` | Mid-stream cancel → terminal `RUN_LIFECYCLE_STATUS_CANCELLED`. |
| `AGENT_BUSY` | Concurrent `Send` → Connect `failed_precondition` / `SDK_ERROR_CODE_AGENT_BUSY`. |
| Resume | `ResumeAgent` works with a JSONL store. **`Send` after resume needs an explicit `options.model`.** |

## Models (this account)

Suggested slots (also in `NOTES.json`):

- workhorse: `composer-2.5` + `fast=false`
- fast: `composer-2.5` + `fast=true` (catalog default variant is fast)
- frontier: `claude-opus-5-5`
- reject: `default` (Auto), and any other router id

## Tools / permissions

- There is **no `write` tool**. File mutation is `edit`. Unknown names in `disallowedTools` fail `CreateAgent`.
- Useful denies beyond the research note: `webFetch`, `askQuestion`, `execute`, `delete`, `mcpAuth`, `computerUse`, `generateImage`, `generateVideo`, …
- With `tools=["read"]` and shell denied, the model could not run `echo SPIKE_SHELL_RAN`.
- **`CURSOR_API_KEY` is visible to the agent shell** (`KEY_SET=yes`, length 102). Ban `shell` in every Stage.
- User-level **`preToolUse` hooks fire** under a Perch-owned `HOME` + `SETTING_SOURCE_USER` and blocked `Read` as configured.
- **Sandbox:** enabling `sandboxOptions.enabled` without a `cursorsandbox` helper fails closed (`cursorsandbox helper was not found`). This host had no helper. Treat sandbox as optional defence-in-depth, not required for the first slice.
- Edit outside the worktree: target file stayed unchanged in the probe (model reported the write did not go through). Still plan the custom-tool edit fallback for implement/fix.

## Skills / instructions

- Marker skill under `<HOME>/.cursor/skills/spike-marker` loaded with `SETTING_SOURCE_USER` (and also when `settingSources` was omitted).
- Worktree `AGENTS.md` / `CLAUDE.md` markers: model reported it did **not** see them with USER-only sources. Revisit enabling `PROJECT` only if Stage outcome checks need those files via the runner rather than Perch's prompt.

## Custom tools

- Agent sees MCP server `custom-user-tools` / `spike_echo`, but **no callback reached the harness** (0 POSTs), even after handling chunked request bodies. Follow up before implement Stages that need `run_project_command`. Likely causes: callback URL path, auth header check, or Connect response framing.

## Implications for #98

1. Hand-rolled Go client must accept int64 as number **or** string.
2. Disallow list must use the real vocabulary (`edit`, not `write`; add `webFetch` / `askQuestion` / …).
3. Hooks work → confinement path is viable; still keep custom-tool edit/write fallback if hooks regress.
4. Do not enable sandbox until `cursorsandbox` is packaged or discovered.
5. Custom-tool live round trip needs the `mcp` group in `tools.names` whenever `local.customTools` is set; without it the agent never CallCustomTools (0 POSTs). With `mcp` allowed, loopback + Bearer host receives CallCustomTool.
6. Slot ids above match the settled grilling defaults.
