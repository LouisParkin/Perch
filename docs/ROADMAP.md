# Roadmap

Where Perch stands and what comes next, in order. Update this file in the same pull request that changes the picture: a merge that finishes an item, a new decision, or a reordering the maintainer agreed to. How the work is done is in [CONTRIBUTING.md](../CONTRIBUTING.md).

## Where things stand (2026-12-14, v0.2.0)

- **Goal:** Hackweek ended on 2026-12-07. The goal is now a daily driver, with the Local model on a remote GPU box (see [The GPU box](#the-gpu-box)).
- **v0.2.0** is released and adds Cursor as a Cloud backend (`cloud.auth = "cursor-api-key"`, ADR-0006): pinned `cursor-sdk-bridge`, purpose pools, and every Stage through deliver. Claude Code (`api-key`/`bedrock`) and Local are unchanged. #98 is closed.
- **Live check:** `TestLiveFeatureEndToEnd` with `PERCH_LIVE_LOCAL=1` passed on `cb51ec8` (1047 s, $2.20 list; one expected Escalation: rate Ticket 02 Local deadline → fast). Cursor Stages were also proven with `PERCH_LIVE_CURSOR=1` probes during #98.
- **Open work:** next is more Workflows (grilling, then build), then the GPU-box daily driver. Copilot CLI stays the reviewer.
- **Cloud backends:** Perch routes Cloud slots through `Runner()`: `api-key`/`bedrock` → Claude Code (ADR-0003), `cursor-api-key` → the unexported Cursor SDK bridge backend (ADR-0006). The Local path is unchanged.

## Next, in order

### 1. Cursor as a Cloud backend — done (v0.2.0)

Shipped in [v0.2.0](https://github.com/LouisParkin/Perch/releases/tag/v0.2.0). Ticket: #98 (closed).

- **Background:** SpaceX acquired Cursor in August 2026 and renamed it Grok Build on 2026-11-30. cursor.com/docs now redirects to docs.grok.com/build, and the old headless `cursor-agent -p` CLI is legacy.
- **Decision (2026-12-08):** the maintainer chose the official **Cursor SDK bridge** (`cursor/sdk-bridge`, authenticated with `CURSOR_API_KEY`). It gives Cursor's own models, such as Composer, billed from the maintainer's Cursor plan. The Grok Build CLI (`grok -p` with an xAI API key) was considered and rejected.
- **Research:** [docs/research/cursor-backend.md](research/cursor-backend.md).
- **Grilling (2026-12-08):** all thirteen decisions settled on #98 (mirror + exact pins; no shell; preamble; `[USER]` HOME; Skills copy; list-price Ledger + `CancelRun`; reject `auto`; `ListModels` validation; new ADR + amend 0001/0003/0004).
- **Spike (2026-12-08):** fixtures in `testdata/fixtures/cursor-spike/` — see `FINDINGS.md`. Usage + dual int64 JSON forms, cancel/busy/resume, USER skills + hooks, no `write` tool, shell exposes `CURSOR_API_KEY`, sandbox needs `cursorsandbox`. Custom-tool callbacks still open.
- **Design (2026-12-09):** `perch.Runner()` dispatcher; Cursor backend unexported (ADR-0006).
- **Rate slice (2026-12-09):** tool-less `rate` Stage: `Runner()` dispatcher, Connect stream parser, httptest fake bridge, `cursor-api-key` auth, absolute-cache prices, pin/`BridgeRelease` shape, ready-line + GetVersion/Me/ListModels fail-closed probe, `bridgeEnv` allowlist wired into spawn helper, cumulative usage → `CancelRun` → `ErrBudgetStop`.
- **Live auth (2026-12-09):** Connect-framed Send, separate bridge Bearer vs `CURSOR_API_KEY`, ListModels `{value}` form (#105).
- **Bridge spawn (2026-12-09):** pinned SHA256 digests, colibri-shaped install under `XDG_DATA_HOME`, per-Stage child process, ready-line URL + `authTokenFile` Bearer. Downloads use upstream `cursor/sdk-bridge` until the LouisParkin mirror serves the same bytes (#106).
- **Skills HOME (2026-12-10):** on Cursor attach, flatten-copy Skills listed in `.claude-plugin/plugin.json` into `<ConfigDirectory>/.cursor/skills/<name>/` and presence-check `requiredSkills`.
- **Init credentials (2026-12-10):** `perch init` for `cursor-api-key` installs the pinned bridge if needed, then `Me` + `ListModels` (slot models fail-closed), same probe as Stage start.
- **Purpose pools (2026-12-11):** for `cursor-api-key`, each Cloud slot may list ordered `models`; sticky-until-fail advances only on hard provider/limit signals and persists the index in `runState`. Exhausted pools fail closed. Suggested pools are docs/init hints only.
- **Spec Stage (2026-12-11):** Cursor unlocks `spec` with built-in tools, fail-closed USER hooks (`perch hook cursor-guard`), JSONL store, and `ResumeAgent` on `Continue`. Bare Skill names in Cursor steering.
- **Grill + plan (2026-12-11):** same design-Stage seam as `spec`; Cursor unlocks `grill` and `plan`. Guard skips Edit content fields and denies `~` paths.
- **Custom-tool host (2026-12-11):** loopback CallCustomTool host + Bearer; closed builtins `perch_echo` (tests/probe), `run_project_command`, `git_status`. Bridge gets `--tool-callback-url` / auth when a catalog is selected.
- **Implement (2026-12-12):** Cursor unlocks `implement` with design built-ins + `run_project_command` / `git_status`, same USER hooks, no sandbox.
- **Live probes + fix (2026-12-14):** paid live checks passed — CallCustomTool round-trip (needs `mcp` in the tools allowlist when custom tools are selected), deny-probe, and `edit` creating a new file without `write`. Cursor unlocks `fix` on the same catalog as implement.
- **Review (2026-12-14):** Cursor unlocks `review-standards` and `review-spec` with `[read, grep, glob, ls]` + `write_findings` (fixed scratch path, no built-in edit/write).
- **Deliver (2026-12-14):** Cursor unlocks `deliver` with the same read-only built-ins + `write_pr_text` → `pr.md`.
- **Pre-release hardenings (2026-12-14):** constant-time tool-callback Bearer; 1 MiB command-output truncate; SetToolCallback fail-closed tests; oversized `write_pr_text` test; deliver steering dedupe.
- **Live carries (2026-12-14):** `write_findings`, `write_pr_text` (title check), and SetToolCallback-alone round-trip passed. Dropped `--tool-callback-*` from bridge argv (Bearer only via SetToolCallback). MCP isolation: worktree `.cursor/mcp.json` marker absent; USER HOME positive-control marker present (2026-12-14).
- **Release (2026-12-14):** tagged **v0.2.0** after the Bedrock live check on `cb51ec8`.
- **Local path:** no change. Claude Code pointed at colibri makes no calls to Anthropic.

### 2. More Workflows: a grilling round, then the build

The maintainer's idea:
- `perch start` (or `create`) for new projects;
- a design ("deepen") Stage on by default;
- a short prototype variant, for example `perch feature --prototype`;
- `perch plan`, which stops after plan, after which `perch resume` builds the work.

**Decisions to grill first:**
1. **Design-it-twice inside a Stage.** Either let Claude Code's sub-agents do it, which is opaque to the Ledger and the Router, or have Perch run the parallel designer calls as its own Stage calls. Perch running them is the recommendation: cost stays visible, the designers can be routed, and it fits ADR-0004.
2. **Where the design Stage goes.** grill → design → spec is the recommendation, so `to-spec` records the chosen interfaces directly. The alternative is after spec, as #32 proposes.
3. **Command names.**

**Proposed build order:**
1. Make the Workflow a definition: an ordered list of Stages that `Execute` and resume both read. Today `app.go`'s `Execute` and `resume.go`'s Stage list hard-code it. Behaviour stays unchanged. Design it twice first.
2. The design Stage (#32).
3. `perch plan`.
4. `--prototype`, using a scratch worktree that never merges.
5. `bootstrap` (#2), which adds a scaffold Stage and has to satisfy preflight's preconditions on a new repository.

After the grilling, record the outcome on #2 and #32 and file the Workflow-definition ticket.

### 3. Daily driver on the GPU box

1. **Local slots in machine config** (#57, first slice): named `local.endpoints.<name>`, `local.slots.general` / `coder`, and `allow_plain_http`; legacy `[local]` still means one endpoint for both slots. Wizard, recommended setup, model swap, and per-endpoint Tier routing are later slices.
2. **SSH tunnel** to a colibri the maintainer installs by hand on the box. This is the connect half of #57, whose comments hold the agreed decisions. No plain HTTP between hosts.
3. **Win back a lost Local endpoint.** Re-check it at each Stage start and return to Local when it answers again. Today the rest of the Run stays cloud-only.
4. **Provision the box over SSH** (#58), later.

## Follow-ups waiting for triage

- **#123: Cursor variant of `TestLiveFeatureEndToEnd`.** The full live Run still writes `auth = "bedrock"` only; Cursor Stages in v0.2.0 were proven with separate `PERCH_LIVE_CURSOR=1` probes. A Cursor end-to-end gate (and/or making the Bedrock check take Cloud auth from the environment) is still owed before the next pin bump or Cursor-advertising release relies on one check.

- #94: the model can change the `[budget]` spending cap in `.perch.toml`, and the change takes effect after a resume. Its comments hold the test plan; #95 was closed as its duplicate.
- #96: gh's own git calls, and git config includes that point at tracked files, bypass the git overrides from #84.
- #82: Ledger counting quirks.
- #83: normalise Stage failure handling.
- **Workflow candidates:** #31, #33, #34, #50, and #32, which is `ready-for-human`.
- **Workflow backlog:** #1–#7.

## Release notes owed since v0.2.0

Add a line under the section it belongs in whenever a merged pull request changes behaviour a user would notice.

### Safety

- Plain `http://` Local endpoint URLs to a non-loopback host require `allow_plain_http = true` (named endpoints and legacy `[local]`). Existing v0.2.0 configs that used e.g. `url = "http://gpu-box:8000"` without the opt-in stop loading until updated (#57 Q13).

### Behaviour changes

- Machine config may declare `[local.endpoints.*]` and `[local.slots.general]` / `[local.slots.coder]`. A legacy single `[local]` still fills both Local slots. At most one managed endpoint is allowed.

### Known issues

### Internals

## The GPU box

The first remote Local endpoint, recorded on #57. The maintainer's SSH config holds its address; use its wired Ethernet address rather than its Wi-Fi one.

- **Hardware:** Dell XPS 15 9520 on Ubuntu 26.04, 32 GB RAM, RTX 3050 Ti Laptop GPU with 4 GB of VRAM. It is always on.
- **CUDA:** NVIDIA driver 595.99.02 is installed, but nvcc is not. The maintainer must install the CUDA toolkit before colibri can be built with CUDA support.
- **Model:** `qwen3-coder-30b`, already on the allowlist. Expected decode speed is about 25–31 tok/s, which is borderline for the full Tier.
- **Decisions:**
  - Tier thresholds stay at their defaults.
  - grill, spec and review-spec stay frontier-only.
  - After the tunnel lands, run `perch init --remeasure` against the box and record the measured Tier on #57.

## Waiting on the maintainer

- Decide whether to close the Hackweek demo pull requests, perch-demo-api#4 and perch-hello#1, and delete their `perch/…` branches.
