# GitHub Copilot as a Perch Cloud Stage backend

Research note, primary sources read **2026-12-15**. It asks how Perch could drive GitHub Copilot for Cloud Stages the way `ClaudeRunner` drives headless Claude Code (ADR-0003) and the Cursor SDK bridge drives Cursor Cloud slots (ADR-0006). Parent issue: [#125](https://github.com/LouisParkin/Perch/issues/125).

**Method.** Official GitHub Docs (`docs.github.com/en/copilot/*`), GitHub REST API reference pages, and the locally installed `copilot` binary (`copilot --help`, `copilot help …`, version **1.0.125**). No Copilot run was executed against a live model in this pass (no token spend). Claims below cite `[S#]` sources at the end.

> **No product decision** is recorded here. This note is input for grilling before build.

## Summary

GitHub exposes **three distinct** programmatic surfaces:

1. **Copilot CLI** — local agent on the developer's worktree; non-interactive `copilot -p`, JSONL `--output-format json`, session resume flags, rich `--allow-tool` / `--deny-tool` rules, optional ACP (`--acp`) and headless server (`--headless`) modes. [S1][S2][S3][S4]
2. **Copilot SDK** — JSON-RPC to the same CLI runtime (`createSession`, `resumeSession`, `send`, custom tools, `onPreToolUse`, usage events). Node/Python bundle the CLI; **Go** can attach to stdio or a headless TCP server. [S5][S6][S7][S8]
3. **Copilot cloud agent (agent tasks REST API)** — agent runs against **GitHub-hosted repository state** (branch/PR workflow), not an arbitrary local worktree. User-to-server tokens only; public preview. [S9][S10][S11]

For Perch's model (local Ticket worktree, Checkpoints, `StageRunner.Start` / `Continue`, Ledger charges, fail-closed tool policy, no default shell), **cloud agent API is a poor structural fit**. The open grill is **CLI subprocess per Stage/turn** vs **pinned headless CLI + Go SDK client** — both local, both documented.

---

## 1. Headless / programmatic agent surfaces

| # | Surface | What it is | Primary docs |
|---|---------|------------|--------------|
| A | **`copilot -p` / piped stdin** | Single-shot or scripted runs; exits when the turn completes. Piped stdin is ignored if `-p` is also set. [S1] | [Running Copilot CLI programmatically](https://docs.github.com/en/copilot/how-tos/copilot-cli/automate-copilot-cli/run-cli-programmatically) [S1], [Programmatic reference](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-programmatic-reference) [S2] |
| B | **`copilot --headless`** | Persistent JSON-RPC server (default loopback; `--host` for containers). SDK clients connect via TCP. [S6] | [Backend services setup](https://docs.github.com/en/copilot/how-tos/copilot-sdk/setup/backend-services) [S6] |
| C | **Copilot SDK (Go et al.)** | Spawns or connects to the CLI; session lifecycle, streaming, tools, hooks. Protocol v2–v3 negotiated at startup. [S5][S8] | [SDK quickstart](https://docs.github.com/en/copilot/get-started/sdk-quickstart) [S5], [SDK ↔ CLI compatibility](https://docs.github.com/en/copilot/how-tos/copilot-sdk/troubleshooting/compatibility) [S8] |
| D | **ACP `copilot --acp`** | Agent Client Protocol over stdio for editor integrations; automation clients should not set `interactive: true` in capabilities. [S4] | CLI `copilot help acp` [S4], `--acp` in [CLI command reference](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-command-reference) [S3] |
| E | **`copilot workflow run`** | Extension workflows only; no `-p` / resume / agent flags; JSONL result record on stdout. [S2] | [Programmatic reference — workflows](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-programmatic-reference) [S2] |
| F | **Agent tasks API** `POST /agents/repos/{owner}/{repo}/tasks` | Remote cloud agent task (optional PR); poll `state`. [S9][S10] | [Use cloud agent via the API](https://docs.github.com/en/copilot/how-tos/use-copilot-agents/cloud-agent/use-cloud-agent-via-the-api) [S9], [REST agent tasks](https://docs.github.com/en/rest/agent-tasks/agent-tasks) [S10] |
| G | **Issue assignment APIs** | Assign `copilot-swe-agent[bot]` with `agent_assignment` metadata — same remote agent, not local CLI. [S9] | [S9] |
| H | **BYOK / custom provider** | `COPILOT_PROVIDER_*` env vars or SDK `provider` config; bypasses Copilot subscription (separate provider billing). [S7][S12] | [SDK authentication](https://docs.github.com/en/copilot/how-tos/copilot-sdk/auth/authenticate) [S7], CLI `copilot help providers` [S12] |

**Ranking for Perch Cloud Stages (local worktree), by documentation fit only:**

1. **A + resume** — closest to ADR-0003's one-process-per-invocation story if JSONL + session IDs are sufficient for `Continue`.
2. **B + C (headless + Go SDK)** — closest to ADR-0006's long-lived child + structured RPC; better documented path for multi-turn `Continue`, custom tools, and `onPreToolUse` without TUI.
3. **D (ACP)** — alternative transport if JSON-RPC session protocol is awkward; usage/events less documented for ACP consumers.
4. **F/G** — wrong execution locality (GitHub remote repo, not Perch worktree).
5. **E** — not a general Stage runner.
6. **H** — a different Provider/billing lane, not "Copilot plan" Cloud.

---

## 2. Process contract (local paths)

| Item | `copilot -p` (A) | Headless + SDK (B+C) | Cloud agent API (F) |
|------|------------------|----------------------|---------------------|
| **Install / pin** | `npm install -g @github/copilot@VERSION`, GitHub release tarball, install script `VERSION=…` [S13]; pin with `--no-auto-update` or `COPILOT_AUTO_UPDATE=false` [S2] | Same CLI binary; SDK manages compatible CLI version when bundled [S14]; headless docs show `ARG COPILOT_VERSION` in Docker [S6] | N/A (HTTPS API) |
| **Working directory** | `-C` / session cwd [S3] | `workingDirectory` in session config [S8] | Repo on GitHub |
| **Prompt delivery** | `-p "…"`; `@path` includes files [S2]; pipe prompt when `-p` omitted [S1] | RPC message body [S5] | JSON `prompt` field [S9] |
| **Non-interactive permissions** | Without allow rules, tool requests that would prompt are **denied** [S2][S15]; `--assisted-approval` optional middle ground [S2] | SDK default **deny-by-default** unless `onPermissionRequest` handler approves [S8] | N/A (hosted agent) |
| **Output** | `--output-format json` → JSONL on stdout [S2][S3]; `-s` suppresses stats (text-focused) [S2] | Event stream (`getEvents`, typed handlers) [S8] | Task status / PR on GitHub [S9] |
| **Exit codes** | Nonzero on interrupt or empty model response; `130`/`143` on signals [S2] | RPC / client errors | HTTP status codes [S10] |
| **Resume / Continue** | `--resume=SESSION-ID`, `--session-id`, `--continue` (most recent for repo) [S3]; non-TTY resume requires explicit ID [S3] | `resumeSession()`, `createSession({ sessionId })` [S8] | New task per API call; not Perch `Continue` semantics |
| **Steering** | Prompt text only in `-p` mode; `--no-custom-instructions` disables AGENTS.md et al. [S3] | `systemMessage` config (append/replace) [S8] | `custom_instructions` on issue assignment [S9] |
| **Skills** | `--plugin-dir`, project `.github/skills/`, `COPILOT_SKILLS_DIRS` [S3][S16] | `skillDirectories` config [S8] | Custom agent filename in API [S10] |
| **Config isolation** | `COPILOT_HOME` for state; trust via `--trust-folder` (one shot, not saved) [S2][S3] | `configDir` session option [S8] | Repo agent settings API [S11] |
| **Sandbox** | `--sandbox` per run; enterprise managed floor may override `--no-sandbox` [S3] | Not surfaced as CLI flags in SDK table; permission handler instead [S8] | Hosted environment |
| **Subagents** | `--fleet`, subagents share session credit limit [S3][S17] | `session.rpc.fleet.start()` [S8] | Opaque in API |

### JSONL and usage (CLI)

Published docs describe JSONL for `--output-format json` but **do not** document a full event schema for `-p` runs in the pages fetched [S2][S3]. For usage:

- Interactive `/usage` and non-silent exit summaries describe per-model tokens and AI credits [S17][S3].
- SDK documents `assistant.usage` events with `inputTokens` / `outputTokens` [S8].
- OpenTelemetry export documents GenAI token attributes on spans [S18].
- Local CLI **1.0.125** advertises `--usage-output-file <file>` ("Write final usage statistics as JSON… also for `-p` and `--silent`") in `copilot --help` [S19] — **not** found in the online [CLI command reference](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-command-reference) snapshot fetched [S3]. Treat as **needs live probe** before Ledger wiring.

---

## 3. Authentication and billing

### Authentication (CLI / SDK, local)

| Mechanism | Details | Perch relevance |
|-----------|---------|-----------------|
| **OAuth device / web** | `copilot login`; token in OS keychain or `~/.copilot/` [S3] | `perch init` / developer machine only |
| **Env tokens (precedence)** | `COPILOT_GITHUB_TOKEN` → `GH_TOKEN` → `GITHUB_TOKEN` [S2][S3][S7] | Natural fit for headless Stages if token is injected per Run |
| **PAT types** | Fine-grained PAT with **Copilot Requests** (account permission); classic `ghp_` **not** supported [S3][S13] | Fail-closed init if wrong token type |
| **OAuth user / GitHub App user tokens** | `gho_`, `ghu_`, `github_pat_` supported for SDK [S7] | Multi-user SaaS pattern |
| **Server-to-server (org)** | GitHub App installation token with `organization_copilot_requests: read`; expires **1 hour**; billed to org [S20] | Org automation; token refresh is Perch's problem |
| **GitHub Actions** | `permissions: copilot-requests: write` + `GITHUB_TOKEN`; org policy "Allow use of Copilot CLI billed to the organization" [S20] | CI pattern, not desktop Runs |
| **BYOK** | SDK `provider` or `COPILOT_PROVIDER_*`; no Copilot subscription [S7][S12] | Not Copilot-plan Cloud |
| **SDK priority** | Explicit `gitHubToken` → env vars → stored login → `gh auth` [S7] | Perch should set explicit token + disable ambient login (see ADR-0003 isolation) |

**Cloud agent API auth:** user-to-server only (PAT, OAuth app user token, GitHub App **user** access token). Installation access tokens **not** supported for agent tasks [S9][S10].

### Billing model

- Usage is metered in **GitHub AI Credits** (1 credit = **$0.01 USD**), from per-model per-token rates (input, output, cache read, cache write where applicable). [S21][S22]
- Individual paid plans include monthly credit pools (e.g. Pro **1,500**, Pro+ **7,000**, Max **20,000** total credits/month). [S22]
- Copilot CLI, cloud agent, and other agentic features consume credits; code completions do not. [S22]
- `auto` model selection can carry discounts documented separately (e.g. 10% on auto in chat/agent contexts through 2026-12-31 for Fusion-related promos). [S22]
- Enterprise/org: pooled allowances; budgets can **stop usage** at limit [S21].
- CLI exposes `--max-ai-credits` soft cap per session (post-response overshoot possible). [S3][S17]

**Ledger implication (aligned with ADR-0003 / ADR-0006):** Perch should still **price from its own rate table** using token counts returned per turn, not trust a single "USD" field from the agent unless documented and verified. Published per-million-token tables exist for Ledger input [S21]. Plan-included usage may show credits without marginal dollar line items until allowance is exhausted [S22].

---

## 4. Tools, resume, usage, and policy

### Tool allow/deny (CLI)

- **Non-interactive:** unprompted tool use is denied unless `--allow-tool`, `--available-tools`, `--allow-all-tools`, or `--assisted-approval` resolves it [S2][S15].
- **Deny wins** over all allows, including `--yolo` [S15].
- Rule kinds: `shell(cmd)`, `write(path)`, `read(path)`, `url(…)`, MCP `Server(tool)`, `memory` [S2][S15].
- `shell(git:*)` matches subcommands; only first subcommand is part of the name (e.g. `gh pr` vs `gh pr create`) [S15].
- **Read-only shell** commands may run without ask in interactive mode [S15] — for `-p`, explicit allows still required.
- Organization managed `permissions.deny` / `ask` / `allow` still apply in yolo mode [S15].
- `--excluded-tools` / `--available-tools` shrink what the model can call at all [S2].

### Tool policy (SDK)

- CLI flags like `--allow-tool` are **CLI-only**; SDK uses `onPreToolUse` / `onPermissionRequest` instead [S8].
- Custom tools: `registerTools()` + JSON Schema [S8].

### Hooks (CLI, file-based)

- `preToolUse` can return `permissionDecision: deny` on stdout; failed hooks **deny** tool calls [S16].
- Repository hooks under `.github/hooks/` require folder trust [S16].
- Compatible with Claude Code hook file names (`PreToolUse`, etc.) [S16].

### Resume / session storage

- Sessions persisted under `COPILOT_HOME` (default `~/.copilot`) [S3].
- `--resume` with multiple matches without TTY fails closed (exit error) rather than picking silently [S3] — good for automation if Perch always passes explicit session IDs.

### Usage / cost reporting

| Channel | What you get |
|---------|----------------|
| CLI exit summary (non-`-s`) | Session tokens / AI credits summary [S17] |
| `--usage-output-file` | JSON file at end of session (local help [S19]; docs gap) |
| `--output-format json` | JSONL stream (schema underdocumented for agents) [S2] |
| SDK `assistant.usage` event | Input/output token fields [S8] |
| OTel `gen_ai.usage.*` | Traces/metrics for CLI, Copilot app, VS Code Agent Host [S18] |
| `listModels()` | Capabilities, billing hints, policy [S8] |
| Cloud agent task API | Task `state`; no Per-call token object in the start-task doc [S9] |

---

## 5. Gaps vs ADR-0003 and ADR-0006

| Need | ADR-0003 (Claude Code) / ADR-0006 (Cursor bridge) | Copilot documentation / CLI |
|------|---------------------------------------------------|-----------------------------|
| **Local worktree Stage** | Child cwd = Ticket worktree | CLI/SDK `workingDirectory` / `-C` — OK [S3][S8]. Cloud agent API — **not** OK [S9]. |
| **`StageRunner.Start` / `Continue`** | Distinct turns; Claude `--resume`; Cursor new bridge + `ResumeAgent` | `--resume` / SDK `resumeSession` + `send` — plausible [S3][S8]. Must map Perch `Turn` IDs to Copilot `sessionId`. |
| **Env isolation** | Scratch `HOME`, deny inherited provider env | `COPILOT_HOME` per Run; must also block login-shell env capture (`COPILOT_DISABLE_LOGIN_SHELL_ENV`) and compat dirs (`~/.agents/skills`, MCP configs) [S3][S12]. |
| **No built-in shell in Stages** | Cursor: no `shell`; Claude: tight allow/deny | Copilot exposes **shell** by default; must `--deny-tool=shell` and/or exclude shell + provide Perch-executed commands (SDK custom tools) [S2][S8][ADR-0006]. |
| **Fail-closed permissions** | `dontAsk` + denies; Cursor hooks + custom tools | `-p` denies by default; deny rules + hooks; SDK deny-by-default handlers [S2][S8][S15][S16]. |
| **Tool rules parity** | Claude `Bash(git:*)` patterns; Cursor whole-tool + `cursor-guard` | Rich `shell`/`write` globs; git `--output` risk similar to Claude — needs deny hooks for `git diff --output` etc. [S15][ADR-0003]. |
| **Skills / steering** | Pinned fork `--plugin-dir`; appended prompt / preamble | `--plugin-dir`, `.github/skills`, `systemMessage` (SDK) [S3][S8][S16]; Claude marketplace plugin namespaces **unverified** for Copilot. |
| **Ledger `Charge` per turn** | Token usage from stream / bridge | SDK `assistant.usage`; CLI `--usage-output-file` or OTel [S8][S18][S19] — **probe required**. |
| **`MaxBudgetUSD` backstop** | Perch `CancelRun` / kill child | `--max-ai-credits` soft cap only [S3][S17]; Perch must still enforce USD cap externally (same as ADR-0006). |
| **`auto` / unpinned models** | Cursor rejects `auto` for pricing | Copilot `auto` is first-class; Perch may reject or map to list rates with explicit policy [S3][S21]. |
| **Verified binary pin** | SHA256 bridge archives | Copilot CLI release tarballs + semver pin; npm global install differs from Perch's SHA pin story [S6][S13]. |
| **Init fail-closed probe** | `GetVersion` / `Me` / `ListModels` | Analog: `copilot version`, auth probe, `listModels()` or model policy check [S5][S8]. |
| **Interactive Stage terminal loop** | Perch reads `stream-json` | Parse JSONL or SDK events; schema documentation gap for CLI [S2][S3]. |

---

## 6. Recommendation and open decisions

### Grill first: **Copilot CLI runtime + Go SDK over headless loopback**

**Why this surface (documentation-only):**

- Same **local agent** semantics as Claude Code and the Cursor bridge (worktree-bound, Checkpoints stay in Perch). [S6][S8]
- **`Start` / `Continue`** map cleanly to `createSession` / `resumeSession` and `send` / `sendAndWait`, matching `StageRunner` without reimplementing JSON-RPC in Perch if the Go module is acceptable. [S5][S8]
- **Tool policy** for Cloud Stages is expressible in one place (`onPreToolUse` + custom tools) similar to Cursor's callback + hooks split. [S8][ADR-0006]
- **Token usage** for Ledger is first-class in SDK event docs; CLI path is fallback. [S8]
- **Alternative to grill in parallel:** pure **`copilot -p` subprocess** per turn (no SDK), mirroring ADR-0003 exactly — trade better process isolation for weaker documented multi-turn/event APIs. [S1][S2]

**Defer / deprioritize:**

- **Cloud agent REST API** for Stage execution — wrong locality; consider only for optional "remote deliver" experiments. [S9][S10]
- **ACP** unless Perch already wants an ACP client library — stdio JSON-RPC is redundant if SDK is already required. [S4]
- **BYOK path** — separate Provider; does not satisfy "use my Copilot plan" from #125. [S7]

### Open decisions (for maintainer grill)

1. **Runner shape:** subprocess `-p` only vs pinned `copilot --headless` child + `github.com/github/copilot-sdk/go` (vs bundling CLI like Cursor bridge archives).
2. **Cloud auth config key:** e.g. fine-grained PAT vs OAuth device login cached under Perch-owned `COPILOT_HOME` vs org installation token (1h refresh) [S3][S20].
3. **Shell strategy:** global `--deny-tool=shell` + custom `run_project_command` equivalent (mirror Cursor ADR-0006) vs narrowly allowed `shell(git status)` patterns [S15][ADR-0006].
4. **Model policy:** reject `auto` for Ledger parity; how to handle org model allowlists and `listModels()` at init [S8][S21].
5. **Skills:** map Perch pinned Skills fork to `--plugin-dir` / `skillDirectories` and ADR-0004 steering (preamble vs `systemMessage`) [S8][S16].
6. **Usage source of truth:** SDK `assistant.usage` vs `--usage-output-file` vs OTel sidecar — needs live probes on pinned CLI version [S8][S19][S18].
7. **JSONL contract:** whether `--output-format json` is sufficient for Perch interactive UI without SDK (event types, tool cards, partial output).
8. **Coexistence with Cursor:** personal Projects only vs all Cloud slots — product question from #125, not answered here.
9. **Enterprise policy:** managed permissions, sandbox floor, `permissions.disableBypassPermissionsMode`, Copilot CLI org toggle [S3][S13].
10. **Cloud agent API:** any role in Perch (e.g. optional remote Stage) despite locality mismatch [S9].

---

## Sources

| ID | Source | Retrieved |
|----|--------|-----------|
| S1 | [Running GitHub Copilot CLI programmatically](https://docs.github.com/en/copilot/how-tos/copilot-cli/automate-copilot-cli/run-cli-programmatically) | 2026-12-15 |
| S2 | [GitHub Copilot CLI programmatic reference](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-programmatic-reference) | 2026-12-15 |
| S3 | [GitHub Copilot CLI command reference](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-command-reference) | 2026-12-15 |
| S4 | Local `copilot help acp` and `copilot --help` (CLI **1.0.125**) | 2026-12-15 |
| S5 | [Build your first Copilot-powered app (SDK quickstart)](https://docs.github.com/en/copilot/get-started/sdk-quickstart) | 2026-12-15 |
| S6 | [Backend services setup (headless CLI)](https://docs.github.com/en/copilot/how-tos/copilot-sdk/setup/backend-services) | 2026-12-15 |
| S7 | [Copilot SDK authentication](https://docs.github.com/en/copilot/how-tos/copilot-sdk/auth/authenticate) | 2026-12-15 |
| S8 | [SDK and CLI compatibility](https://docs.github.com/en/copilot/how-tos/copilot-sdk/troubleshooting/compatibility) | 2026-12-15 |
| S9 | [Using Copilot cloud agent via the API](https://docs.github.com/en/copilot/how-tos/use-copilot-agents/cloud-agent/use-cloud-agent-via-the-api) | 2026-12-15 |
| S10 | [REST API endpoints for agent tasks](https://docs.github.com/en/rest/agent-tasks/agent-tasks) | 2026-12-15 |
| S11 | [REST: Copilot cloud agent repository management](https://docs.github.com/en/rest/copilot/copilot-cloud-agent-management) | 2026-12-15 |
| S12 | Local `copilot help environment`, `copilot help providers` | 2026-12-15 |
| S13 | [Installing GitHub Copilot CLI](https://docs.github.com/en/copilot/how-tos/copilot-cli/install-copilot-cli) | 2026-12-15 |
| S14 | [Default setup (bundled CLI)](https://docs.github.com/en/copilot/how-tos/copilot-sdk/setup/bundled-cli) | 2026-12-15 |
| S15 | Local `copilot help permissions` | 2026-12-15 |
| S16 | Local `copilot help hooks`, `copilot help skills` | 2026-12-15 |
| S17 | Local `copilot help billing`, `copilot help limits` | 2026-12-15 |
| S18 | [OpenTelemetry reference](https://docs.github.com/en/copilot/reference/enterprise-administrators/opentelemetry-reference) | 2026-12-15 |
| S19 | Local `copilot --help` (`--usage-output-file`) | 2026-12-15 |
| S20 | [Server-to-server authentication (SDK)](https://docs.github.com/en/copilot/how-tos/copilot-sdk/auth/server-to-server-tokens) | 2026-12-15 |
| S21 | [Models and pricing for GitHub Copilot](https://docs.github.com/en/copilot/reference/copilot-billing/models-and-pricing) | 2026-12-15 |
| S22 | [Usage-based billing for individuals](https://docs.github.com/en/copilot/concepts/billing-and-usage/individuals/billing) | 2026-12-15 |

**Local CLI version note:** `copilot version` reported **1.0.125** with update **1.0.126** available; research text above reflects 1.0.125 help output where it diverges from docs (S19).