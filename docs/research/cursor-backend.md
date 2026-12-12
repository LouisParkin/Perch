# Cursor as a Perch backend

Research note, all sources read **2026-12-08**. It asks how Perch could drive Cursor's models the way `ClaudeRunner` drives headless Claude Code (ADR 0003), steered by appended prompts (ADR 0004) with pinned Skills (ADR 0001).

> **Decision (maintainer, 2026-12-08):** the Cursor backend is the **Cursor SDK bridge** (`cursor/sdk-bridge`).
> - Auth: `CURSOR_API_KEY`.
> - Models: Composer 2.5 and the Grok Build catalog.
> - Billing: the developer's Cursor plan pool.
> - There is **no** Grok Build CLI (`grok -p`) path and **no** xAI API key path.
>
> The new fit is in "Fit for Perch". In short:
> - A `CursorRunner` spawns a pinned, SHA256-checked `cursor-sdk-bridge` per Stage and speaks `sdk.v1` Connect JSON to it over loopback, through a hand-rolled Go client.
> - It runs **local** agents on the worktree.
> - Turns end on `RunStreamResult`, with `RunResult.usage` (`TokenUsage`), which Perch prices from its own per-model rate table.
> - The spending-cap backstop is Perch cancelling the run (`CancelRun`) on cumulative per-turn usage, because the bridge has no dollar or step limit.
> - Steering moves from `--append-system-prompt` to a prompt preamble, which needs an ADR 0004 amendment.
> - Shell access is replaced by a Perch-executed custom tool.
> - Local stays on Claude Code pointed at colibri.

## Background: Cursor is now Grok Build

These facts change the question:

- SpaceX acquired Cursor (Anysphere) on 2026-08-14 [S1]. On 2026-11-30 "SpaceXSI's and Cursor's coding products come together under the Grok Build brand. … The Grok Build TUI becomes its companion terminal product, now with Cursor's agent harness and third-party models built in." [S2]. The cursor.com home page now reads "Cursor is now Grok Build." [S3].
- Every `cursor.com/docs/*` URL returns 308 to `docs.grok.com/build/*`: `/docs/cli/headless` → `/build/cli/headless-scripting`, `/docs/models` → `/build/agents-window/models-and-pricing`, and `docs.cursor.com` → `cursor.com/docs` → `docs.grok.com/build`. `cursor.com/pricing` goes to `grok.com/pricing` [S4]. The Cursor CLI's own print-mode docs (`-p`, `--output-format stream-json`, `cli-config.json`, `CURSOR_API_KEY`) are **no longer published**. Current docs call it "the legacy Cursor CLI (`cursor-agent`)" [S27][S38].
- The cursor.com CLI page now tells users to install with `curl -fsSL https://x.ai/cli/unified/install.sh | bash` [S5]. That script installs the Grok Build CLI `grok`, and also links `agent` and, when the name is free, `cursor-agent` [S20][S21]. The old `https://cursor.com/install` still serves the legacy Cursor CLI `2026.12.04-3564be9`, which installs `~/.local/bin/agent` and `cursor-agent` [S6].
- Migration, per Grok Build: "If you already use one of the two CLIs, update it instead … The legacy Cursor CLI (`agent`): `cursor-agent update --channel grok`" [S8]. The docs also say "For headless agent runs in CI, use the Grok Build TUI's headless mode with an `XAI_API_KEY`" [S38].

So "a Cursor backend" now means one of two officially supported paths:

1. **`grok -p`**: the Grok Build CLI 2.0.x, which runs Cursor's agent harness underneath.
2. **The Grok Build SDK**: `@cursor/sdk`, the `cursor-sdk` Python package, or the standalone `cursor-sdk-bridge`. It still authenticates with `CURSOR_API_KEY`.

**Method.** The WebFetch tool was unavailable in this session, so pages were fetched with curl. docs.grok.com serves each page as Markdown at `<url>.md` and as one dump at `/llms-full.txt` [S0]. grok.com, x.ai and docs.grok.com are owned by SpaceXSI, Cursor's parent. They are included only because cursor.com links or 308-redirects to them, so they are the successor of Cursor's own docs. No binary was installed or run. **Everything marked "unverified" needs a live probe.**

## 1. Ways to drive Cursor's models programmatically

| # | Option | What it is | Fit for Perch |
|---|---|---|---|
| A | **`grok -p` (Grok Build CLI 2.0.x)** | A one-shot headless agent. `-p`, `-m`, `-r/--resume`, `-s/--session-id`, `--cwd`, and `--output-format plain\|json\|streaming-json` [S9]; `stream-json` NDJSON is named in the changelog [S20]. Permission modes include `dontAsk` [S19]. Rules use `--allow`/`--deny` [S10]. Takes `--rules` and the alias `--append-system-prompt` [S10], `--plugin-dir` [S20] and `GROK_HOME` [S18]. Authenticates with an `XAI_API_KEY` [S19]. | **Best structural match** to ADR 0003: one process per Stage, permissions with path and command rules, appended steering, Claude-plugin Skills. Gaps: the event schema, usage reporting and exit codes are undocumented. |
| B | **SDK Bridge (`cursor-sdk-bridge`)** | A self-contained local server (Bun runtime embedded, `"runtime": "bun-1.3.9"` in the manifest) that embeds `@cursor/sdk`. It serves the `sdk.v1` Connect/protobuf protocol over loopback HTTP/1.1. Releases are MIT-licensed with `SHA256SUMS.txt`, latest `v1.5.5` (2026-12-05) [S23][S24]. "Use it to script Grok Build agents from languages without a first-party SDK … Go, Rust, Java" [S23]. | **The only documented path to Cursor's own Composer 2.5 and the full Grok Build catalog** with an API key. Token usage per run is documented and typed [S22][S24]. Gaps: Perch writes and maintains a Go adapter, gets only tool-level allow/deny, and the bridge protocol has no system-prompt field. |
| C | TypeScript / Python SDK | The same runtime as B. The TypeScript SDK needs Node ≥ 22.13 [S22]. | Rejected for the same reason ADR 0003 rejected the Claude Agent SDK: it needs Node or Python on every machine. B gives the same surface from Go. |
| D | Cloud Agents API (`https://api.cursor.com/v1/agents`, public beta) | Agents run in Cursor-hosted VMs against a cloned GitHub repo and push branches or open PRs [S27]. It includes `GET /v1/agents/{id}/usage` (tokens per run) and `GET /v1/models` [S27]. | Poor fit: it needs a GitHub-connected repo and works off a cloned VM rather than Perch's local worktree, Checkpoints and test runs. Self-hosted workers (`cursor-agent worker`) exist but invert control [S38]. |
| E | Legacy Cursor CLI (`cursor-agent -p`) | Still installable [S6] and authenticated by a personal key with "Sign in to the Cursor CLI and SDK" [S28]. | **Not recommended.** Its headless contract is no longer documented anywhere official, it is labelled legacy, and it is being migrated to `grok` [S8][S20]. |
| F | Direct model-inference API | None for Cursor's models. "The Cloud Agents API and SDKs … are not a standalone model-inference or chat-completions API" [S26]. "Grok Build does not currently document a raw Router endpoint" [S22]. Composer is not on the Grok API. The Grok API at `api.x.ai` serves SpaceXSI's Grok models only (grok-4.7, 4.6, 4.5, …), OpenAI-style Chat Completions and Responses [S33][S39]. | Grok models could serve Perch's short tool-less calls directly over `api.x.ai`, but that is a SpaceXSI Provider, not "Cursor". |
| G | MCP | Grok Build (CLI, Agents Window, SDK) is an **MCP client** [S16][S22]. The official MCP servers are a docs-search server (`docs.grok.com/api/mcp`) [S0], Origin MCP for repositories, and the built-in Grok Build Cloud MCP for run diagnostics, used from inside cloud agents [S0]. A bot built with `@grok/agent-sdk` can be exposed to MCP clients (`agent-sdk mcp serve`), but that is your own deployed bot, not Cursor's coding agent [S41]. **No official MCP server or API lets an outside program drive Cursor's local agent or call its models.** | Not a driving path. |
| H | ACP (`grok agent stdio`) | Grok exposed as an Agent Client Protocol agent over JSON-RPC on stdio: `initialize`, `authenticate`, `session/new {cwd, mcpServers}`, `session/prompt`, `session/update` chunks [S9]. | A credible alternative transport to `-p` if `stream-json` proves unstable. The docs don't cover ACP's usage reporting. |

**Ranking for Perch (as first researched):**

1. A `grok -p`, if usage reporting were confirmed.
2. B SDK Bridge, if Composer or the subscription catalog is required, or if A's output lacks token counts.
3. H ACP as a transport variant of A.
4. D, then E. F and G are not viable for "Cursor's models".

**Superseded by the maintainer's decision: B is the backend**, because it is the path that reaches Composer 2.5 and the plan's catalog. A and H are kept only as the record of the alternative considered.

## 2. Process contract

**Bold** = documented. *unverified* = not documented; needs a probe. Column B is the chosen backend. The full bridge contract, with the bridge repo's own docs, is in "Fit for Perch" below.

| Item | A: `grok -p` (Grok Build CLI 2.0.x) | B: `cursor-sdk-bridge` (alternative) |
|---|---|---|
| Install | **Run `curl -fsSL https://x.ai/cli/unified/install.sh \| bash`.** It installs `$GROK_HOME/bin/{grok,agent,agent-host}` and links `~/.local/bin/{grok,agent,cursor-agent}`. **It verifies the download's `.sha256`** [S21]. It needs glibc ≥ 2.28 and does not support musl [S7]. A GCS fallback URL is documented [S19]. | Download `cursor-sdk-bridge-standalone-<os>-<arch>.tar.gz` from a pinned GitHub release and check it against `SHA256SUMS.txt` [S24]. |
| Version pin / check | **Pin with `… \| bash -s <X.Y.Z>`** [S21], `grok update --version <V>` [S10] or `grok install <version>` [S20]. **Check with `grok --version`; the unified CLI is `2.x`** [S8]. Also `grok version` [S10] and `grok about` (text or JSON) [S20]. **Suppress self-update with `--no-auto-update`, `GROK_DISABLE_AUTOUPDATER`, or `[cli] auto_update = false`** [S9][S18]. Latest is **2.0.13 (2026-12-05)**, with patches every 1–3 days [S20]. Whether the init event carries the version: *unverified*. | `manifest.json` carries `bridgeVersion` and `sdkVersion` [S24]. **`SdkBridgeControlService.GetVersion` returns `bridge_version`, `protocol_version` and `capabilities`** [S23]. `sdk.v1` changes additively [S23]. |
| Headless auth | **`XAI_API_KEY` env var** (or `--api-key` [S20]). Keys come from the SpaceXSI console [S39]. Credential order: `model.api_key` > `model.env_key` > session token > `XAI_API_KEY` [S19]. **A Cursor/Grok Build API key "does not authenticate the Grok Build Terminal UI (`grok`)"** [S28]. Other options are device-code login and `auth_provider_command` [S19]. Plan eligibility for API-key auth: billed by the Grok API, *unverified* beyond that. | **`CURSOR_API_KEY`**, set in the bridge environment **and** passed per call as `options.api_key` [S23]. Key types: **user API key or service-account key**. Team Admin keys are not supported [S22]. Keys are created in the dashboard under Grok Dashboard → API Keys (`grok.com/dashboard/api-keys`). There is no API to create them [S28]. "Plus … No … your own API keys" [S29] (probably BYOK provider keys; *unverified* whether it blocks SDK keys). |
| Print mode / output | **`grok -p "<prompt>" --output-format json`** emits one JSON object at the end. **`streaming-json`** emits NDJSON events [S9]. The changelog names it `stream-json` (2.0.6) and says it "writes file reads as `readToolCall` and shell commands as `shellToolCall`" (2.0.9) [S20]. **The JSON output has `.sessionId`** [S13]. Event schema (init, assistant, tool, result): **undocumented**. | **Typed:** `RunStreamMessage` is one of `sdk_message`, `result`, `done`, `interaction_update` or `step` [S24]. `SDKMessage` types are `system` (subtype `init`, `model`, `tools`), `user`, `assistant` (text and `tool_use` blocks), `thinking`, `tool_call` (`call_id`, `name`, `status` running/completed/error, `args`, `result`), `status`, `task`, `request` and `usage` [S22]. Tool `args`/`result` "is not stable" [S22]. |
| Token usage / cost in output | *Unverified.* The TUI has `/usage` (credit usage) [S7]. The changelog says "Turn token count now includes tokens from tool calls" (1.0.94) [S20]. No documented usage or cost field in the `-p` output. | **Yes, tokens.** `RunResult.usage` holds `TokenUsage {input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, total_tokens, reasoning_tokens?}`, and a per-turn `usage` event is "emitted once at the end of each turn that reported usage" [S22][S24]. "Token counts … say nothing about cost." Cost (`raw_cost_cents`, `charged_cents`) comes from `GetUsage`, which is **cloud-only in the bridge** [S24]. In the TypeScript SDK, local `getUsage()` is "rolling out gradually … enabled per account" [S22]. |
| Model selection | **`-m/--model <id>`, `GROK_DEFAULT_MODEL`, `[models] default`** [S9][S18]. **`grok models` lists models** [S10]. `[models] allowed_models` restricts selection [S18]. Third-party models "depending on your plan" with Auto "Optimize For" tiers [S20]. Which models an `XAI_API_KEY` reaches: *unverified*; presumably the Grok API catalog [S33]. | `ModelSelection {id, params}`. **`ListModels`** returns the catalog for your account [S22][S24]. Router is `auto-smart` + `optimize_for` (`cost`/`balanced`/`intelligence`), Teams and Enterprise only. **`{id:"auto"}` = server-selected Auto** [S22]. |
| Multi-turn resume | **`-r/--resume <ID>`**, `-c` (most recent), **`-s/--session-id <UUID>` to name a new session**, `--fork-session` [S10][S13]. Sessions are saved under `GROK_HOME` [S13][S18]. | Same agent, another `Send`. State goes to `--state-root` (default `~/.cursor/sdk-agent-store/…`), in SQLite or JSONL [S24]. `ResumeAgent` [S24]. |
| Working directory | **`--cwd <PATH>`** [S9]. | **`--workspace <path>`** / `local.cwd`; `dirs` for multi-root [S24][S22]. |
| Permissions | **Modes:** `ask`, `auto` (classifier), always-approve (`--always-approve`/`--yolo`), and headless **`--permission-mode dontAsk` ("Silently deny anything without an explicit allow rule")** and `acceptEdits` [S11][S19]. **Rules:** `--allow`/`--deny` per invocation, or `[permission] allow/deny/ask = ["Bash(git *)", "Read(src/**)", "Edit(**/*.rs)", "MCPTool(server__*)"]` in config. **Evaluation order is deny > ask > allow** [S18]. Filters: `Bash, Edit, Read, Grep, MCPTool, WebFetch, WebSearch` [S11]. **`--tools`/`--disallowed-tools`**, with Claude aliases `--allowedTools`/`--disallowedTools` [S10]. `--max-turns <N>` [S10]. Project `.grok/config.toml` may contribute `[permission]` [S18]. How untrusted-folder rules merge: *unverified*. Pattern syntax is space-glob (`git *`), not Claude's `git:*`. Absolute-path patterns: *unverified*. | **Tool-level only:** `tools` (allowlist; `[]` = none) and `disallowed_tools` ("deny wins"). Names include `read, edit, shell, mcp, task, webSearch` [S22][S24]. **"The default local agent runs tool calls … without asking for approval."** There is no per-command allow rule. Gating is through file-based hooks (`.cursor/hooks.json`, `~/.cursor/hooks.json`), `auto_review`, or the sandbox [S22]. |
| Sandbox | **`--sandbox off\|workspace\|devbox\|read-only\|strict\|<custom>`** or `GROK_SANDBOX`. Landlock on Linux. **`strict`: reads CWD + system paths; writes CWD, `~/.grok/`, temp; child network blocked.** Custom `sandbox.toml` adds a kernel-enforced `deny` list (read-deny needs `bubblewrap`). Built-in profiles do "not permanently protect paths such as `~/.ssh`". In-process model and web traffic are not blocked [S12][S18]. | `sandboxOptions.enabled` uses bubblewrap: writes to cwd and temp only, **reads unrestricted**, outbound network denied by default [S22]. |
| Hooks | **`PreToolUse` and others; exit 2 denies; `"failClosed": true` makes failures deny.** Personal hooks live in `$GROK_HOME/hooks/*.json`. **Project hooks (including `.claude/settings.json` and `.cursor/hooks.json`) "require trust"**, stored in `~/.grok/trusted_folders.toml` [S17][S0]. | File-based only, with no programmatic callback [S22]. |
| System prompt | **`--rules <TEXT>` ("Extra rules appended to the system prompt") and the alias `--append-system-prompt`**. `--system-prompt-override`/`--system-prompt` replace it, and also take a file [S10][S14][S20]. | **No system-prompt field in `sdk.v1` `AgentOptions`** (v1.5.5 proto) [S24]. The TypeScript SDK's `systemPrompt` *replaces* the prompt, is local-only and "Access is enabled per account" [S22]. In practice: user prompt only, or rules files. |
| AGENTS.md / CLAUDE.md / rules | **Loads `AGENTS.md, Agents.md, AGENT.md, CLAUDE.md, Claude.md, CLAUDE.local.md`** from repo root to cwd, plus `~/.grok/`, `.grok/rules/*.md`, `.claude/rules/*.md` and `.cursor/rules/*.md` [S14]. `.cursor/rules/*.mdc` "load by their frontmatter" since 2.0.13 [S20]; the rules page still says `.mdc` are not loaded [S14]. Toggle with `GROK_CLAUDE_AGENTS_ENABLED`, `GROK_CURSOR_RULES_ENABLED`, etc. [S18]. **`grok inspect` lists them** [S14]. | The workspace scan covers "rules, skills, `AGENTS.md`, ignore files" [S22]. Parent-directory `AGENTS.md` is loaded for extra `dirs` (`load_parent_rules`) [S25]. CLAUDE.md for the SDK: *unverified*. |
| Skills (SKILL.md) | **Discovery:** `./.grok/skills/` (walked up), `~/.grok/skills/`, `~/.agents/skills/`, enabled plugins' `skills/`, `[skills] paths`, and Claude skills. "**Grok automatically reads Claude Code marketplaces, plugins, skills, MCPs, agents, hooks, and instruction files**" [S15]. Load a plugin with **`--plugin-dir <PATH>`** [S15][S20]. Invoked by the model, or as **`/<skill-name>`** [S15]. Namespacing of plugin skills (`mattpocock-skills:grilling`?): *unverified*. | The Agents Window reads `.agents/skills/`, `.cursor/skills/`, `~/.agents/skills/` and `~/.cursor/skills/`, plus `.claude/skills/` and `.codex/skills/` [S37]. The SDK's `"plugins"` setting source [S22]. Cursor plugins use `.cursor-plugin/plugin.json` [S42], while the Skills fork is a Claude plugin. SDK loading: *unverified*. |
| MCP | **`[mcp_servers.*]` in config.toml, `grok mcp add/list/doctor --json`.** It also loads `~/.claude.json`, `.cursor/mcp.json` and `.mcp.json`; disable these with `[compat.claude] mcps = false`, `[compat.cursor] mcps = false`, or `GROK_*_MCPS_ENABLED=0`. Project MCP is covered by folder trust [S16][S17][S18]. | Inline `mcp_servers` per create or send. File-based MCP only if the `project`/`user` setting sources are enabled [S22]. |
| Config-dir isolation | **`GROK_HOME`** = "Home for config, auth, sessions, skills, plugins, and logs" (default `~/.grok`) [S18]. It does **not** cover the compat scanners, which read `~/.claude*`, `~/.cursor/*` and `~/.agents/skills` under `HOME` [S15][S18]. Isolation therefore also needs a per-Run `HOME` or all compat toggles off. `~/.agents/skills` has no documented toggle. | **`--state-root <path>`** [S24]. `setting_sources` decide which of `.cursor/` (project), `~/.cursor/` (user), team, mdm and plugins load [S22]. Credentials come only from `CURSOR_API_KEY` or the per-call key, and the SDK "doesn't auto-discover credentials from a local Grok Build app installation" [S22]. |
| Telemetry / nonessential traffic | *Unverified.* There is no documented switch. Required hosts are `cli-chat-proxy.grok.com` and `auth.x.ai`. The API-key path uses `api.x.ai`. `code.grok.com` handles "Remote session sync, sharing"; if it is blocked, "Sessions stay local-only" [S19]. Pinning a "disabling telemetry" policy is mentioned with no key given [S19]. Other switches: `GROK_MEMORY=0`/`--no-memory`, `GROK_SUBAGENTS=0`/`--no-subagents`, `GROK_WEB_FETCH=0` (the default), `--disable-web-search` [S10][S18]. | No telemetry switch documented. `CURSOR_SDK_CLIENT_LANGUAGE` is used for attribution [S24]. |
| Exit codes | *Unverified* (undocumented). "Headless JSON errors now preserve any reply text already printed before failure" [S20]. | Not applicable. Errors are Connect codes plus `sdk_errors.proto` details [S23]. |
| Prompt on stdin | **"bare `-p` reads from stdin"** (1.0.91), and `--prompt-file` exists [S20]. This avoids the 128 KiB argv limit (ADR 0003, #62). | The prompt travels in the RPC body. `--max-message-bytes` is advertised [S24]. |

## 3. Billing and usage

- **`grok` with `XAI_API_KEY`** bills at Grok API rates per million tokens:
  - `grok-4.7`, `grok-4.6`: $2.00 input / $0.50 cached / $6.00 output.
  - `grok-4.5`: $2.00 / $0.30 / $6.00.
  - The ≥200k-prompt tier ($4 / $1 / $12) "billed at the higher rate for **all tokens in the request**".
  - There is no cache-write price [S33].
  - The US regional endpoint adds +10% [S39].
  - Programmatic usage: the Management API "usage endpoint … Token counts … `units`, cost … `usd` … API key … `api_key_id`". Its granularity is daily (Usage Explorer) [S34]. That is good for reconciliation, but it is not per call.
- **Grok Build plans** (The X Subscription):
  - Tiers are Free / Plus / Premium / Super / Ultra / Teams / Enterprise.
  - A **weekly** included pool covers Grok 4.7/4.6/4.5 and Composer 2.5.
  - Third-party models are billed "at API list price, from prepaid credit" on Premium and above.
  - Teams and Enterprise add a "Grok Build Token Rate" of $0.25/M on eligible third-party models, including BYOK.
  - There is a "monthly additional usage limit" cap [S29].
  - Example rates: Composer 2.5 $0.5 in / $0.2 cache read / $2.5 out; Claude Opus 5.5 $4 / $5 cache write / $0.2 / $20 [S29].
  - Legacy Pro / Pro+ / Ultra / Teams plans keep two monthly pools [S29][S31].
- **SDK / bridge with `CURSOR_API_KEY`:**
  - "SDK runs follow the same pricing, request pools, and Privacy Mode rules as … the IDE … Spend shows up … under the SDK tag. Service account API keys bill to the team … User API keys bill to that user's plan" [S22].
  - Per-run tokens are in `RunResult.usage` and the per-turn `usage` events [S22].
  - Dollar cost per run comes from `GetUsage` (`charged_cents` "discounts and the Cursor Token Fee included"; it "can take a moment to settle"; it is `0` for plan-included, BYOK and credit-grant usage). It is cloud-only in the bridge [S22][S24].
  - Team-level per-event `chargedCents` and `tokenUsage` come from `POST /teams/filtered-usage-events` (Admin API, **Enterprise only**) [S26][S32].
  - Cloud agents also have `GET /v1/agents/{id}/usage` (tokens per run) [S27].
- **Spending cap.**
  - Neither path has a documented `--max-budget-usd` equivalent.
  - `grok` has `--max-turns` [S10].
  - The SDK has `send(…, {limits: {maxSteps, maxOutputTokens}})`, but it is TypeScript-only and "must be turned on for your account" [S25].
- **Consequence for the Ledger.**
  - Plan-pool usage has no per-call dollar price (it draws down a weekly allowance). Only metered usage (API key, prepaid credit) can be priced.
  - Perch should keep pricing from its own rate table, as ADR 0003 already does for Claude.
  - That needs token counts per call. Bridge: documented. `grok -p`: unverified.
  - The xAI long-context tier is per request, so aggregated turn totals can't price it exactly. Price at the higher tier when the per-request prompt size is unknown.

## 4. Terms

**What the terms say.** Cursor's Terms of Service, last updated 2026-09-03 [S35]:

- 1.1 grants "a limited right to access and use the Service". The Service is defined to include "software, platform, APIs, Documentation, and related tools".
- 1.5's restrictions are reverse engineering, derivative works, renting or reselling, competitive-model training, probing, benchmark disclosure and scraping. **There is no clause about third-party clients or automation.**
- 1.7 (Auto-Code Execution): "you are assuming all risks associated with the execution of automatically generated code."
- "You are solely responsible for maintaining the confidentiality of your account and password, and you accept responsibility for all activities that occur under your account."

The Acceptable Use Policy, last updated 2026-08-11 [S36], says:

- "If you allow others to use the Service under your account, you are responsible for ensuring they know and follow this AUP."
- It prohibits "Modifying, copying, translating, leasing, selling, reselling, distributing, distilling, manipulating, using bots to access, reverse engineer, decompile, disassemble or otherwise seek to obtain the source code of our Service". That list is about obtaining source code. Whether "using bots to access" stands alone is grammatically ambiguous.
- It also prohibits "Manipulating, circumventing, or interfering with Anysphere's subscription, billing, or usage-metering systems, including through direct or automated means".

**What the docs say.** They endorse scripted use with your own key:

- "Headless mode is ideal for scripts, automations, or integration into other apps" [S7].
- A personal key is for "Your own scripts, the legacy Cursor CLI (`cursor-agent`), and the SDK" [S28].
- SDK local runtime: "Dev scripts and CI checks against a working tree" [S22].
- "Command-line and API automations calling agent will keep working as written" [S2].

**Not established.**

- No Cursor text expressly permits or forbids a *third-party product* driving the agent with the end user's own key. There is also no equivalent of Anthropic's ban on offering subscription login in third-party tools.
- The `grok` CLI with an `XAI_API_KEY` is presumably governed by SpaceXSI's terms, which were not reviewed here (outside the allowed sources).
- The safe reading: the developer's own API key, used through the documented headless or SDK surfaces, for the developer's own work. Perch should never proxy or share credentials, and never handle subscription OAuth tokens itself.

## 5. Local models

- **`grok`** documents custom models: `[model.<id>] model, base_url, env_key, api_backend = chat_completions | responses | messages, context_window, stream_tool_calls …` ("Custom / BYOK models (OpenAI-compatible or Anthropic Messages)"). There is also `GROK_MODELS_BASE_URL` (model list from `{base}/models`) [S18]. "Third-party (BYOK) endpoints keep working, since their `base_url` is not on `x.ai`" [S19].
  - So `grok` *can* in principle target colibri's Anthropic `/v1/messages` endpoint.
  - *Unverified:* whether it then runs with no xAI sign-in at all, and whether it still contacts `cli-chat-proxy.grok.com` "settings" or `code.grok.com`.
- **SDK / bridge:** no. "All inference goes through Grok Build's hosted models in both modes" [S22]. BYOK provider keys are routed "through Grok Build's servers for final prompt building" [S30], so a localhost colibri is unreachable.
- **Recommendation:** Perch's Local path stays on Claude Code pointed at colibri (ADR 0003). That costs no Anthropic credits, because Claude Code then talks only to the local server. `grok` custom-model Local runs are a later option, not part of the first slice.

## Fit for Perch

**Decision (maintainer, 2026-12-08):**
- The Cursor backend is the **Cursor SDK bridge** (`cursor/sdk-bridge`), with `CURSOR_API_KEY`, Composer 2.5 and the Grok Build catalog, billed from the developer's Cursor plan pool.
- The Grok Build CLI (`grok -p`) and xAI API key paths are rejected.
- The fit below is for the bridge. The earlier `grok -p` fit is kept, condensed, under "Alternative considered".

### Recommended runner shape: `CursorRunner`

- **Seam.** `CursorRunner` implements `StageRunner` (`Start` and `Continue`, `internal/perch/ports.go`).
- **Process.** For each Stage, Perch spawns the pinned `bin/cursor-sdk-bridge` as a child process. The bridge is "a local Connect server that wraps Cursor's TypeScript SDK … runs as a child process of your adapter, binds a loopback TCP port" [S43]. Perch reads the ready line, then speaks `sdk.v1` over HTTP/1.1 to `127.0.0.1`.
- **Calls.**
  - `Start` does `CreateAgent` (local) and then `Send`.
  - `Continue` does `Send` on the same `agent_id`, which becomes `Turn.SessionID`.
  - The bridge shuts down when the Stage returns: `Shutdown`, then SIGTERM, then kill after about 5 s [S43].
- **Go client: hand-roll it.** Write a small Connect-JSON client on `net/http` and `encoding/json` for about ten RPCs:
  - `Ping`, `GetVersion`, `Shutdown` (control);
  - `Me`, `ListModels` (catalog);
  - `CreateAgent`, `ResumeAgent`, `Send` (stream), `CancelRun`, `CloseAgent` (agent).
  - Plus one callback handler, `CallCustomTool`.

  Why hand-roll rather than generate:
  - Every RPC is "`POST http://<host>:<port>/sdk.v1.<Service>/<Method>` with a protobuf or JSON body" [S43].
  - `sdk.v1` compatibility is checked with "`buf breaking` semantics (`WIRE_JSON`)", so the JSON wire form is covered by the compatibility promise [S47].
  - The interesting payloads (`SdkMessage.message`, tool args) are `google.protobuf.Struct`, i.e. free JSON, anyway [S44][S49].
  - The streaming frame is 1 flag byte + 4-byte big-endian length + payload, with end-of-stream flag `0x02` [S48]. The bridge repo's Python adapter does this "in ~100 lines" [S24].
  - Codegen would add buf, `google.golang.org/protobuf` and `connectrpc.com/connect`. `go.mod` has five direct dependencies today. The published protos also carry an internal `go_package` (`github.com/anysphere/everysphere/…`) that must be overridden in buf managed mode [S24][S49].

  Two things the client must handle:
  - **Unknown fields, envelopes, enum values and `type` strings must be ignored.** The `sdk.v1` versioning doc requires it [S47]. Go's `encoding/json` ignores unknown keys by default.
  - **int64 fields as JSON strings.** By the protobuf JSON mapping (general proto3 behaviour, not a Cursor doc), int64 fields such as `TokenUsage.input_tokens` may arrive as JSON strings. Decode both forms. *Spike-verify.*

### Process contract (bridge v1.5.5, the latest release, 2026-12-05)

| Item | Finding |
|---|---|
| **Install and pin** | Download `cursor-sdk-bridge-standalone-<os>-<arch>.tar.gz` (linux, darwin, win32 × x64, arm64; win32 is x64 only) from a tag's release, "to pin one, download from that tag's release page". "Each release also attaches a `SHA256SUMS.txt`" [S43]. The archive holds `bin/cursor-sdk-bridge` ("self-contained executable"), `proto/sdk/v1/` and `manifest.json` (`bridgeVersion`, `sdkVersion`, `protocol: "sdk.v1"`, `entrypoint`, `runtime: "bun-…"`) [S43]. Tags match `@cursor/sdk` versions one-to-one [S47]. The license is MIT [S24], so mirroring to a LouisParkin fork as ADR 0001 does for colibri is permitted. There is no self-update: the binary is whatever Perch pinned. Server-side behaviour still changes independently; for example, "`composer-2` … rerouted to Composer 2.5 at auth time" [S22]. |
| **Startup / version check** | Fail closed on each of these: (1) the archive SHA256 equals the pinned value, and `manifest.json` has `protocol == "sdk.v1"` and the pinned `sdkVersion`. (2) The stderr ready line `cursor-sdk-bridge ready {json}` has `schemaVersion == 1`, `transport == "tcp"` and `protocol == "connect"`, with a 30 s startup timeout; if the process exits first, surface the captured stderr [S43]. (3) `Ping`, then `GetVersion` (`bridge_version`, `protocol_version == "sdk.v1"`, `capabilities`, e.g. `agent.create`, `run.observe`) [S43][S45]. (4) `Me` validates the key [S48]. (5) `ListModels` contains each configured slot model and its params [S45]. Keep draining stderr forever ("a full pipe blocks the bridge") and never log the ready line verbatim [S24]. |
| **Auth** | Two domains [S43]. **Bridge auth** is a per-process bearer token read from `authTokenFile` (mode 0600, fresh temp dir) and sent on every RPC as `Authorization: Bearer`. **Cursor auth** is `CURSOR_API_KEY` in the bridge env **and** set explicitly on `AgentOptions.api_key` and `CursorRequestOptions.api_key`; catalog calls fail with `UNAUTHENTICATED` without it, and "runs on an agent created without an explicit `api_key` fail with `Invalid User API Key`" on some builds [S43][S45]. Key types: user API key or service-account key; Team Admin keys are not supported [S22]. Keys are created in the dashboard under Grok Dashboard → API Keys (`grok.com/dashboard/api-keys`); the personal-key permission is "Sign in to the Cursor CLI and SDK" [S28]. Plan eligibility is the same as the IDE: "User API keys bill to that user's plan" [S22]. Whether Plus allows SDK keys is *unverified* [S29]. |
| **Local vs cloud: local required** | "Local agents (`AgentOptions.local`) run on the machine hosting the bridge, against one or more working directories (`local.cwd`). They require an explicit `AgentOptions.model`." Cloud agents "run in Cursor's cloud (or a self-hosted worker pool / machine) against git repositories" [S45]. Perch must use **local**, for three reasons: (1) Stages work on Perch's worktree, uncommitted state and Checkpoints, and Perch runs the tests itself (ADR 0005); (2) cloud agents need a GitHub-connected repo and push branches or PRs; (3) the controls Perch needs (`tools`, `disallowed_tools`, custom tools, sandbox, store) are "local agents only" [S22]. "Local means local agent loop, not local model"; inference is still Cursor-hosted [S22]. |
| **Multi-turn and resume (grill, spec)** | "The agent retains conversation context across runs; the run is the unit of work for one prompt" [S22]. Each answer is a new `Send` on the same `agent_id`. State lives in the bridge's local store: SQLite by default, or `{"type":"jsonl","rootDir":…}`, under `--state-root` (default `~/.cursor/sdk-agent-store/<hash>`) [S43][S49]. After a bridge restart, `ResumeAgent(agent_id, options)` re-attaches. `tools`, `disallowed_tools` and inline MCP "are not persisted … Pass them again on `Agent.resume()`" [S22]. Recommendation: one bridge per Stage; a JSONL store with `rootDir` under the per-Run config directory, so cleanup is a directory removal (ADR 0003, 0005); `ResumeAgent` only within the active Perch process. A later `perch resume` restarts from the redacted Question log (ADR 0005), never from native state. `AGENT_BUSY` is returned if a run is still active [S46]. |
| **Streamed events, finished turn and usage** | `Send` returns a stream of `RunStreamMessage`: `sdk_message* (interaction_update \| step \| sdk_message)* result done` [S44]. `sdk_message.type` is one of `system` (subtype `init`, with `model`, `tools`, `agent_id`, `run_id`), `user`, `assistant` (`text` / `tool_use` blocks), `thinking`, `tool_call` (`call_id`, `name`, `status`, `args`, `result`; args and result are "not stable"), `status`, `task`, `request` or `usage` (per-turn `TokenUsage`) [S22][S44]. **A finished turn is a `result` envelope** with `RunLifecycleStatus` `FINISHED`, `ERROR`, `CANCELLED` or `EXPIRED`, optional `error_code`, and the `RunResult` (`result` text, `model`, `duration_ms`, `optional TokenUsage usage`, `error_message`, `request_id`), **followed by `done`** [S44][S49]. "A run that fails … still ends with a successful stream", and the failure text "arrives in the *status* payload's `message` field"; `error_code` can be empty [S44][S46]. Keepalives (no envelope, no offset) arrive after about 15 s idle and must be ignored [S44]. Dropping the stream "does *not* cancel the run" [S44]. `TokenUsage` = `input_tokens`, `output_tokens`, `cache_read_tokens`, `cache_write_tokens`, `total_tokens`, optional `reasoning_tokens` ("a visibility-only subset of output tokens") [S49]. `RunResult.usage` is optional: "`undefined` when no turn did" report usage [S22]. Perch treats a FINISHED Cloud run without usage as a hard error, as `ClaudeRunner` does. Mapping to `Turn.Usage`: Input ← `input_tokens`, Output ← `output_tokens`, CacheRead ← `cache_read_tokens`, CacheCreation ← `cache_write_tokens`; `reasoning_tokens` and `total_tokens` are ignored. Errors outside runs are Connect errors with an `SdkErrorDetails` detail (`sdk_error_code`: `UNAUTHORIZED`, `INVALID_MODEL`, `USAGE_LIMIT_EXCEEDED`, `AGENT_BUSY`, `RATE_LIMIT_EXCEEDED` with `retry_after`, …) [S46]. |
| **Model selection** | `ModelSelection {id, params[]}`, e.g. `{id:"composer-2.5", params:[{id:"fast", value:"true"}]}`. Discover ids with `SdkCursorService.ListModels`, which takes a per-call key ("Discover, don't hard-code") [S22][S45]. `auto` / `auto-smart` exist [S22]. Perch should forbid them in slots: "The underlying model can change between requests", so the Ledger can't price them [S22]. The model is set on `CreateAgent` and can be overridden per `Send`; overrides "are sticky" [S22]. |
| **Per-run limits** | **None in the bridge.** `send(…, {limits: {maxSteps, maxOutputTokens}})` is "TypeScript only for now" and "must be turned on for your account" [S25]. `sdk.v1` v1.5.5 `SendOptions` / `LocalSendOptions` have no limit fields [S49]. There is no dollar cap. `CancelRun` stops a run and "The stream still delivers a terminal `result` (status `CANCELLED`)" [S44]. |
| **Tool allow / deny** | `AgentOptions.tools` (a `ToolList`; "an empty list means no built-in tools") and `disallowed_tools` ("deny wins"), "local agents only" [S49]. Names use the SDK vocabulary: `read`, `edit`, `write`, `glob`, `grep`, `ls`, `semSearch`, `task`, `webSearch`, the groups `shell` and `mcp`, and raw proto names; "Unknown names throw" [S22]. **Disallowing `mcp` "also removes custom tools"; disallowing `task` prevents subagents** [S22]. Local runs have **no approval step**: "runs tool calls … without asking for approval" [S22]. **There are no path-scoped or command-scoped rules** like Claude Code's `Read(/dir/**)` or `Bash(cmd:*)`. Gaps against Perch's per-Stage allowlists: (1) no `Bash(<project command>)` allowlist; (2) no `Edit(<one scratch file>)` restriction for review and deliver; (3) no read confinement ("Reads are not restricted to the workspace", even with the sandbox) [S22]. Amendment #47's git `--output` problem exists only if the agent has a shell. The two mechanisms below close these gaps. |
| **Hooks and sandbox** | Hooks are "file-based only (`.cursor/hooks.json`)", with no programmatic callback [S22]. User hooks live in `~/.cursor/hooks.json`, project hooks in `<project>/.cursor/hooks.json`; enterprise hooks in `/etc/cursor/hooks.json` [S50]. Events include `preToolUse` (`tool_name`, `tool_input`, `cwd`; returns `permission: allow\|deny`), `beforeShellExecution` (`command`, `cwd`), `beforeReadFile` (`file_path`) and `subagentStart`. Exit 2 denies; "`failClosed: true`" blocks on crash, timeout or no output; permission hooks block on invalid JSON even without it; "any `deny` wins … regardless of source" [S50]. The sandbox, `local.sandbox_options.enabled`, uses bubblewrap on Linux. "Writes are limited to the working directory (`local.cwd`), temp directories" for "every shell tool call and shell-spawned process"; "Outbound network is denied by default" [S22]. Since 1.5.4, sandboxed MCP servers don't inherit `CURSOR_API_KEY` [S25]. Whether the sandbox also confines the built-in edit and write tools is *unverified*. Whether hooks fire in bridge local runs, and from which `HOME` and setting source, is *unverified*. |
| **Custom tools** | Declared in `LocalAgentOptions.custom_tools` (name → `{description, input_schema}`). On each call the bridge calls Perch's loopback `SdkCustomToolCallbackService.CallCustomTool` (`tool_name`, `args` Struct, `tool_call_id`, `agent_id`). The result must be a JSON **object**. Registered with `--tool-callback-url` and `--tool-callback-auth-token`, or `SetToolCallback`; "local agent feature" [S45][S49]. "Custom tools skip interactive approval … Deny rules and sandbox limits still apply". They appear as the MCP server `custom-user-tools` [S22]. Callback POSTs "may arrive with `Transfer-Encoding: chunked`" [S45]. **This lets Perch provide restricted tools that Perch itself executes** (see Permissions below). |
| **Skills, AGENTS.md, CLAUDE.md** | The SDK's workspace scan covers "rules, skills, `AGENTS.md`, ignore files"; `dirs` extends it "so rules, skills, and workspace context load from every path" [S22]. Setting sources are `project` (`.cursor/`), `user` (`~/.cursor/`), `team`, `mdm`, `plugins` and `all` [S22][S49]. Skill directories (Agents Window): project `.agents/skills/` and `.cursor/skills/`, user `~/.agents/skills/` and `~/.cursor/skills/`, plus `.claude/skills/` and `.codex/skills/` [S37]. A skill's identity is its folder name; the frontmatter `name` "Must match the parent folder name" [S37]. There is **no plugin namespace**, so steering says `grilling`, not `mattpocock-skills:grilling`. AGENTS.md is supported, including nested files [S51]. Parent `AGENTS.md` for extra `dirs` loads with `"project"` (1.5.4) [S25]. CLAUDE.md is not documented for the SDK or Agents Window (*unverified*); Perch's steering already says "Read the Project's AGENTS.md or CLAUDE.md first" (ADR 0004). The `system/init` message reports `model` and `tools` but **no skill list** [S22]. Perch therefore cannot reuse `validateInit`'s Skill check. |
| **MCP** | Inline `mcp_servers` on create or send. File-based MCP comes only through the `project` and `user` setting sources [S22]. Perch passes none, and keeps the `mcp` group allowed only because custom tools ride on it [S22]. |
| **Env and config isolation; native state** | The bridge environment is built from scratch, as ADR 0003 does: `PATH`, `LANG`, `TERM`, **`HOME=<per-Run dir>`**, `TMPDIR=<per-Run dir>/tmp`, `CURSOR_API_KEY`, `CURSOR_SDK_CLIENT_LANGUAGE=go`. Never inherit `CURSOR_*` or `ANTHROPIC_*`/`CLAUDE*`. The per-Run `HOME` makes `~/.cursor/` Perch-owned: skills, hooks, no `mcp.json`, no `permissions.json`. Pass `--workspace <worktree>`, `--state-root <per-Run dir>/state`, and `setting_sources = [USER]`. The SDK "doesn't auto-discover credentials from a local Grok Build app installation" [S22]. **The agent's shell inherits the bridge environment**: "the agent process inherits your own environment" [S22]. With a built-in shell, `CURSOR_API_KEY` would be visible to commands the model runs; that is a further reason to remove the shell. `authTokenFile` lives in a fresh temp directory [S43], so point `TMPDIR` at the per-Run directory. Native state lives in `stateRoot` and the store; remove both per ADR 0003. The default when `setting_sources` is unset, and whether an empty repeated field can mean "none", are *unverified*. Enterprise MDM files (`/etc/cursor/hooks.json`) still apply by design [S50]. |
| **Telemetry** | No switch is documented. `CURSOR_SDK_CLIENT_LANGUAGE` is for attribution [S43]. All inference goes through Cursor's backend [S22]. SDK runs "follow the same … Privacy Mode rules as … the IDE" [S22], so recommend the developer enables Privacy Mode. Plugin fetches from GitHub happen only with the `plugins` source [S25]; Perch omits it. |

### Permissions: getting close to ADR 0003's per-Stage rules

Perch combines four mechanisms, strongest first:

1. **Tool selection per Stage.**
   - Design Stages (grill, spec, plan): `tools = [read, grep, glob, ls, edit, write]`.
   - `rate`: `tools = []`.
   - Review and deliver: `[read, grep, glob, ls]` + custom tools.
   - Implement and fix: `[read, grep, glob, ls, edit, write]` + custom tools.
   - Always `disallowed_tools = [shell, task, webSearch]`. Web-fetch tool names are *unverified*.
2. **Perch-executed custom tools replace the shell and the narrow writes.**
   - `run_project_command {command: enum(AllowedCommands)}`: Perch runs exactly one configured test, build or lint command in the worktree, with a scrubbed env (no `CURSOR_API_KEY`) and a timeout, and returns stdout, stderr and exit code.
   - `git_status`: Perch runs `git status` itself.
   - `write_findings {markdown}` (review) and `write_pr_text {markdown}` (deliver): Perch writes the one allowed scratch path.

   With no shell, amendment #47's `git diff/log/show/format-patch --output` class cannot occur, and `deniedImplement`'s `git commit/push/reset`, `gh`, `curl` and `wget` rules become moot.
3. **A Perch-owned fail-closed hook** in `<per-Run HOME>/.cursor/hooks.json`: `preToolUse` (matcher `Read|Write|Edit|Delete|Grep|Glob`) and `beforeReadFile`, each with `"failClosed": true`, running a `perch hook` subcommand. It denies paths outside the worktree, and also `.env*`, `**/.ssh/**`, `**/.aws/**`, `.git/**`, `.perch/**`, `.claude/**`, `.cursor/**` and the Skills copy. This reproduces `blockReads/WritesOutsideWorkingDirectories` and the deny list in `ClaudeRunner.run` [S50]. *Spike-verify that it fires.*
4. **Sandbox on** (`sandbox_options.enabled = true`) as defence in depth for any shell-spawned process and network [S22].

If the spike shows hooks don't fire in bridge local runs, design and implement Stages lose read confinement and write confinement (unless the sandbox covers edit and write). That is open decision 3.

### Steering without a system-prompt field

`sdk.v1` `AgentOptions` has no system-prompt field [S49]. The TypeScript SDK's `systemPrompt` *replaces* the built-in prompt, "Local agents only … Access is enabled per account", and is not in the bridge [S22]. ADR 0004's `--append-system-prompt` therefore becomes a **fixed preamble in the first `Send` of each Stage**:

```text
<perch-steering>…the Stage's steering text…</perch-steering>

…the Stage prompt…
```

Later `Continue` turns send only the developer's answer, because the conversation keeps the preamble [S22]. Changes to the steering text:

- Skills are named by bare folder name (`grill-with-docs`, `grilling`, `domain-modeling`, `to-spec`, `tdd`, …).
- "Use Read, Glob and Grep instead of Bash" becomes moot, since there is no shell.
- "Run only the Project's own test… commands" becomes "use `run_project_command`".
- Review and deliver say "write with `write_findings` / `write_pr_text`".

**ADR 0004 amendment needed:**
- For the Cursor runner, steering is delivered as a user-message preamble, not a system prompt.
- It is therefore lower-authority, and Project instruction files (AGENTS.md) may compete with it.
- Steering stays advisory, and outcome checks stay the enforcement, as ADR 0004 already says.
- Skill names in steering are per runner.

An alternative to evaluate in the spike is an always-applied rule or AGENTS.md in a Perch-owned extra `dirs` root, which loads only with `"project"` [S25].

### Cost: Ledger pricing and the cap

- **Pricing basis.** Perch prices every Cloud call from `RunResult.usage` × the slot's per-model rate.
  - **This is a list-price equivalent, not the actual charge.** Included models (Grok 4.7/4.6/4.5, Composer 2.5) draw from the plan's **weekly pool** first, then from prepaid credit at the listed rates. Third-party models (Claude, Gemini, GPT) bill "at API list price from prepaid credit" from the first request on Premium and above. Teams and Enterprise add the Grok Build Token Rate of $0.25/M on eligible third-party models [S29][S31].
  - Real charged cents come only from `GetUsage`, which is "Cloud agents only" [S45]. For local runs they appear only on the dashboard under the SDK tag, or through the Enterprise-only `POST /teams/filtered-usage-events` (`chargedCents`) [S22][S32].
  - Recommendation: the Ledger reports and caps the list-price equivalent, labelled as such. It is an upper bound on what the developer is charged.
- **Rates** (per M tokens: input / cache write / cache read / output) [S29]:

  | Model | Input | Cache write | Cache read | Output |
  |---|---|---|---|---|
  | Composer 2.5 | $0.5 | – | $0.2 | $2.5 |
  | Composer 2.5 Fast | $3 | – | $0.5 | $15 |
  | Grok 4.7 | $2 | – | $0.5 | $6 |
  | Claude Opus 5.5 | $4 | $5 | $0.2 | $20 |
  | Claude Sonnet 5.5 | $2 | $2.5 | $0.1 | $10 |

- **Ledger change.** `Ledger.price` uses fixed Anthropic cache factors (`cacheWriteFactor = 1.25`, `cacheReadFactor = 0.1`, `internal/perch/ledger.go`). Cursor's rates don't fit them: Composer's cache read is 0.4 × input with no cache write, and Opus 5.5 via Cursor is 0.05 × input for cache reads. Changes needed:
  - Per-slot `cache_read_price` and `cache_write_price` (USD/M) in the machine config.
  - A built-in `listPrices` table for `auth = "cursor-api-key"` keyed by model id and params, so `fast=true` is priced separately.
  - `requirePrices` extended to the cache prices.
- **Cap enforcement without a dollar limit.**
  1. Keep the pre-call `Ledger.check`.
  2. Add an in-run backstop inside `CursorRunner`: price each streamed `usage` message cumulatively against `StageRequest.MaxBudgetUSD`. When it is crossed, call `CancelRun`, drain to the `CANCELLED` result, and return `ErrBudgetStop`. This reuses the existing `BudgetPause{Backstop: true}` path. `Ledger.check`'s "Claude Code stopped at…" text needs a runner-neutral wording.
  3. Overshoot is bounded by one turn. With `enable_deltas`, local runs also emit `model-call-completed` per model call [S25], which would tighten the bound to one model call if those carry usage (*unverified*).
  4. Recommend the developer also set the dashboard's "monthly additional usage limit" [S29] as an outer stop.

### Local

The bridge has no local-model path: "All inference goes through Grok Build's hosted models in both modes" [S22]. BYOK keys are routed through Cursor's servers [S30]. Nothing in the bridge changes ADR 0003's Local path:
- `request.Slot == "local"` stays on `ClaudeRunner` pointed at colibri, which costs no Anthropic credits.
- Short Local calls keep going straight to colibri's `/v1/messages`.

Perch's runner wiring becomes a selector by `Slot`: Local goes to `ClaudeRunner`, Cloud to `CursorRunner` when `cloud.auth = "cursor-api-key"`. `perch init` must still install Claude Code whenever a Local endpoint is configured.

### Settled decisions (maintainer grilling, 2026-12-08)

Recorded on #98. All thirteen recommendations below were accepted.

1. **Bridge distribution.** Fork `cursor/sdk-bridge` to LouisParkin and mirror the pinned release archives unchanged, verifying each against upstream `SHA256SUMS.txt` (ADR 0001 pattern, MIT [S24]). Perch embeds the pinned version and SHA256 per platform.
2. **Version policy.** Exact pinned versions only, bumped deliberately after the `PERCH_LIVE_CURSOR=1` test. Still run the startup checks each time, because the server side changes on its own.
3. **Confinement if hooks don't fire.** If the spike shows the user-level `preToolUse` and `beforeReadFile` hooks don't run under the bridge, replace built-in `edit` and `write` with Perch-executed `write_file` and `edit_file` custom tools that enforce the worktree and deny lists. Accept that built-in `read`/`grep` can't be confined; mitigate with a per-Run `HOME` and an explicit warning. Do not ship implement or fix on Cursor until that path is in.
4. **Shell.** No built-in `shell` in any Stage; use `run_project_command` and `git_status` custom tools. This removes the amendment #47 risk and keeps `CURSOR_API_KEY` out of model-run commands. Cost: `tdd` loses ad-hoc commands; the Project's commands cover red/green.
5. **Steering delivery.** A user-message preamble (ADR 0004 amendment above). Spike the extra-`dirs` AGENTS.md or rule option only if preamble steering proves weak in the live test.
6. **Setting sources.** `[USER]` only, with a Perch-owned per-Run `HOME`. No `PROJECT`, so the Project's `.cursor/` hooks, MCP and agents can't widen policy. No `TEAM`, `MDM` or `PLUGINS`. Revisit `PROJECT` if the Project's AGENTS.md doesn't load without it.
7. **Skills loading.** Copy the pinned fork's `skills/<name>/` folders into `<per-Run HOME>/.cursor/skills/` (unchanged files, ADR 0001), and name them bare in steering. If they don't load, fall back to passing the copy as an extra `dirs` root. Never inline Skill text into prompts (ADR 0004).
8. **Skill-presence check.** Verify that the Skill files are present before `CreateAgent`, and verify behaviour through Perch's outcome checks (ADR 0004). No skill list in `system/init`. Optionally add a one-time spike probe asking the agent to name its available skills.
9. **Pricing basis.** The list-price equivalent above, capped and reported as such. Optionally reconcile with the dashboard; the Admin API applies only on Enterprise.
10. **Backstop.** The Perch-side `CancelRun` on cumulative per-turn usage, documented as overshooting by up to one turn. Neutralise Claude-specific "stopped at…" copy.
11. **Auto models.** Reject `auto` and `auto-smart` in slot config, since they can't be priced.
12. **Slot defaults.** Don't guess at runtime. `perch init` lists `ListModels` and validates. Spike-confirmed suggestions only: workhorse = `composer-2.5`, fast = `composer-2.5` with `fast=true`, frontier = the catalog's Claude Opus 5.5 id — not baked-in fallbacks that hide missing config.
13. **Records.** A new ADR "Cursor SDK bridge runner for Cloud slots". Amend ADR 0003 ("Stage runner is an interface", per-Run `HOME`), ADR 0004 (preamble steering) and ADR 0001 (bridge mirror). Draft with the runner PR (or its follow-on), not as a docs-only change before the spike.

### Design-it-twice (2026-12-09)

Three designs under CONTRIBUTING step 2: smallest `StageRunner`-only blob; caller-optimised `perch.Runner()` dispatcher; ports-and-adapters with exported bridge ports.

**Choice (maintainer):** `perch.Runner()` as the only production wiring, with Claude and Cursor backends unexported and selected per call from `StageRequest.Slot` + `cloud.auth`. Bridge HTTP, process spawn, Skills copy and (later) custom tools stay internal with an `httptest` fake; no exported ports until a second consumer needs them. Recorded as ADR-0006.

### Spike results (2026-12-08)

Fixtures and conclusions: [`testdata/fixtures/cursor-spike/FINDINGS.md`](../../testdata/fixtures/cursor-spike/FINDINGS.md). Custom-tool host is implemented (loopback CallCustomTool + Bearer); live round-trip still needs spend go-ahead. Sandbox needs a `cursorsandbox` helper on this host.

### Thin first slice

**Step 0: spike.** Use a real `CURSOR_API_KEY`, bridge `v1.5.5` linux-x64, a throwaway Project, and per-Run `HOME`, `TMPDIR` and state-root. Save the JSON-mode fixtures under `testdata/fixtures/cursor-spike/`, with keys and emails redacted:

- the ready line and the `GetVersion`, `Me` and `ListModels` output (record the exact model ids and params);
- `CreateAgent` (local, `tools=[]`) → `Send` → the full stream: `system/init`, `assistant`, `usage`, `result` with `usage`, `done`, plus keepalives; note whether int64 values are strings;
- a second `Send` on the same agent;
- a bridge restart + `ResumeAgent` with a JSONL store;
- a mid-run `CancelRun`;
- error fixtures for a bad key, a bad model and `AGENT_BUSY`.

Then probe:

- `tools=[read]` with a request to run a shell command: it must be refused;
- what loads with `setting_sources` unset versus `[USER]` (marker skill in `~/.cursor/skills`, marker AGENTS.md and CLAUDE.md in the worktree, marker `.cursor/mcp.json` in the worktree);
- a `failClosed` `preToolUse` and `beforeReadFile` hook in `~/.cursor/hooks.json`: does it fire and deny?
- whether the sandbox stops built-in `edit` outside the cwd;
- a custom-tool round trip;
- `enable_deltas` `model-call-completed` payloads;
- whether `CURSOR_API_KEY` is visible to a shell command (with a shell allowed for this probe only);
- the network hosts contacted;
- that dashboard SDK-tag usage matches the fixture tokens.

**Step 1: the `rate` Stage on `CursorRunner`.** It is a tool-less, single-turn short call with a preamble, the rubric and one-line reply checking.

Acceptance:
- **A fake-bridge unit test.** A Go `httptest` server serves the Connect framing and replays the Step 0 fixtures. It covers success; FINISHED without usage → error; ERROR with the `status` message → error text; keepalive and unknown envelope ignored; int64 as string and as number; a cancel → `ErrBudgetStop` path.
- **A startup-check test.** It fails closed on a wrong SHA256, `schemaVersion != 1`, `protocol != sdk.v1`, a missing capability, `Me` unauthorized, or the slot model missing from `ListModels`.
- **An env test.** The bridge child env is exactly the allowed set, and `api_key` is set on every request.
- **Ledger tests** for the new per-slot cache prices.
- **A live test behind `PERCH_LIVE_CURSOR=1`**, mirroring `TestLiveFeatureEndToEnd`. Needs `CURSOR_API_KEY`. It rates a fixture Ticket and gets a valid `easy|medium|hard: <reason>` line. The Ledger shows a non-zero cost equal to tokens × configured rates. The worktree is unchanged, and the per-Run state, `HOME` and tmp are removed afterwards.

**Step 2: the `spec` Stage.**
- Skills from `<HOME>/.cursor/skills/to-spec`.
- `edit`/`write` under the fail-closed hook.
- Preamble steering.
- A change-request turn as a second `Send` on the same agent.
- Acceptance: Perch's existing Spec checks pass (the file exists with a nonempty `## Test seams` section). Hook denials of a write outside the worktree are observed in the transcript. The live test passes.

Then `grill` (interactive, multi-`Send`), then `implement` with `run_project_command`.

### Alternative considered: `grok -p` (rejected 2026-12-08)

- **What it was.** A `GrokRunner` driving the Grok Build CLI 2.0.x with `XAI_API_KEY`.
  - It matched ADR 0003 most closely: `--permission-mode dontAsk`, `--allow`/`--deny` path and command rules, `--append-system-prompt` (alias of `--rules`), `--plugin-dir` with Claude-plugin compatibility, and `GROK_HOME`.
  - Also a prompt on stdin (bare `-p`), `-s`/`-r` sessions, `--max-turns`, `grok inspect --json`, and install pinning with sha256 [S9][S10][S11][S18][S19][S20][S21].
- **Why it lost.**
  - Its `stream-json` schema, token usage and exit codes are undocumented.
  - An `XAI_API_KEY` reaches the Grok API catalog, not Composer or the plan pool [S28][S33].
  - Isolation needed a per-Run `HOME`, because the compat scanners read `~/.claude*`, `~/.cursor` and `~/.agents/skills` [S15][S18].
  - The maintainer chose the bridge.
- **Kept for the record.** Its Local option: custom `[model.<id>] base_url` with `api_backend = messages` could target colibri [S18], unverified.

## What was verified and what wasn't

**Verified from docs or files read today:**
- The acquisition and rebrand, and the redirects.
- The installers' contents.
- The bridge lifecycle and handshake, auth domains, CLI flags and environment variables, stream envelope and terminal-result semantics, keepalives, error taxonomy, versioning promise, and custom-tool callback contract.
- The `sdk.v1` v1.5.5 fields: `TokenUsage`, no system-prompt field, no per-run limits, `GetUsage` cloud-only, and `tools`/`disallowed_tools`/custom tools/sandbox/store local-only.
- The SDK hook file format and events.
- Plan and per-model pricing, API key types, and the ToS and AUP text.

**Needs the live spike** (none of these is documented for the bridge):
- The exact JSON of each `sdk_message` type, and whether int64 values are strings.
- Whether `RunResult.usage` is always present for local runs.
- Whether `model-call-completed` deltas carry usage.
- The default when `setting_sources` is unset.
- Whether user-level `~/.cursor/skills` and `~/.cursor/hooks.json` load under a per-Run `HOME` with `[USER]`.
- Whether hooks fire at all in bridge local runs.
- Whether the sandbox confines built-in `edit` and `write`.
- Whether AGENTS.md and CLAUDE.md load without `PROJECT`.
- The web-fetch and ask-question tool names, so they can be disallowed.
- Whether a model asking a question ends the run as FINISHED text, or emits a `request` event that blocks.
- `CURSOR_API_KEY` visibility to agent commands.
- The network hosts contacted, and any telemetry.
- The exact model ids for the slots.
- Whether Plus plans can use SDK keys.
- That dashboard usage matches the stream's `TokenUsage`.

## Sources (all read 2026-12-08)

| Id | URL |
|---|---|
| S0 | https://docs.grok.com/llms.txt and https://docs.grok.com/llms-full.txt (docs index and dump; pages also as `<url>.md`) |
| S1 | https://cursor.com/blog/joining-spacex |
| S2 | https://grok.com/news/cursor-is-now-grok-build (linked from cursor.com "View announcement") |
| S3 | https://cursor.com |
| S4 | HTTP 308 `Location` headers of https://cursor.com/docs, /docs/cli/overview, /docs/cli/headless, /docs/models, /docs/background-agent/api/overview, /pricing, https://docs.cursor.com |
| S5 | https://cursor.com/cli |
| S6 | https://cursor.com/install (script text) |
| S7 | https://docs.grok.com/build/overview |
| S8 | https://docs.grok.com/build/whats-new |
| S9 | https://docs.grok.com/build/cli/headless-scripting (target of cursor.com/docs/cli/headless) |
| S10 | https://docs.grok.com/build/cli/reference |
| S11 | https://docs.grok.com/build/features/permissions |
| S12 | https://docs.grok.com/build/features/sandbox |
| S13 | https://docs.grok.com/build/features/sessions |
| S14 | https://docs.grok.com/build/features/project-rules |
| S15 | https://docs.grok.com/build/features/skills-plugins-marketplaces |
| S16 | https://docs.grok.com/build/features/mcp-servers |
| S17 | https://docs.grok.com/build/features/hooks |
| S18 | https://docs.grok.com/build/settings and https://docs.grok.com/build/settings/reference |
| S19 | https://docs.grok.com/build/enterprise |
| S20 | https://grok.com/product/build/changelog (2.0.5–2.0.13, 1.0.90–1.0.96) |
| S21 | https://x.ai/cli/unified/install.sh (script text) |
| S22 | https://docs.grok.com/build/agents-window/sdk/typescript |
| S23 | https://docs.grok.com/build/agents-window/sdk/bridge |
| S24 | https://github.com/cursor/sdk-bridge (README, docs/protocol.md, proto/sdk/v1/sdk_messages.proto and sdk_agent_service.proto on main; releases v1.5.3–v1.5.5) |
| S25 | https://docs.grok.com/build/agents-window/sdk/changelog (1.5.4) |
| S26 | https://docs.grok.com/build/agents-window/api |
| S27 | https://docs.grok.com/build/agents-window/cloud-agent/api/endpoints |
| S28 | https://docs.grok.com/build/agents-window/security/api-keys |
| S29 | https://docs.grok.com/build/agents-window/models-and-pricing |
| S30 | https://docs.grok.com/build/agents-window/help/models-and-usage/api-keys |
| S31 | https://docs.grok.com/build/agents-window/help/models-and-usage/usage-limits |
| S32 | https://docs.grok.com/build/agents-window/account/teams/admin-api |
| S33 | https://docs.grok.com/developers/models and https://docs.grok.com/developers/pricing |
| S34 | https://docs.grok.com/console/usage |
| S35 | https://cursor.com/terms-of-service |
| S36 | https://cursor.com/acceptable-use-policy |
| S37 | https://docs.grok.com/build/agents-window/skills |
| S38 | https://docs.grok.com/build/agents-window/account/enterprise/service-accounts, .../agent/security/run-modes, .../cloud-agent/self-hosted |
| S39 | https://docs.grok.com/developers/grok-4-7 |
| S41 | https://docs.grok.com/build/agents-window/agent-sdk/reference/cli |
| S42 | https://github.com/cursor/plugins (README) |
| S43 | https://github.com/cursor/sdk-bridge/blob/v1.5.5/docs/protocol.md |
| S44 | https://github.com/cursor/sdk-bridge/blob/v1.5.5/docs/streaming.md |
| S45 | https://github.com/cursor/sdk-bridge/blob/v1.5.5/docs/services.md |
| S46 | https://github.com/cursor/sdk-bridge/blob/v1.5.5/docs/errors.md |
| S47 | https://github.com/cursor/sdk-bridge/blob/v1.5.5/docs/versioning.md |
| S48 | https://github.com/cursor/sdk-bridge/blob/v1.5.5/docs/smoke-test.md |
| S49 | https://github.com/cursor/sdk-bridge/tree/v1.5.5/proto (sdk_agent_service, sdk_messages, sdk_bridge_control_service, sdk_custom_tool_callback_service, sdk_errors protos; manifest.json `sdkVersion` 1.5.5) |
| S50 | https://docs.grok.com/build/agents-window/hooks |
| S51 | https://docs.grok.com/build/agents-window/rules |
