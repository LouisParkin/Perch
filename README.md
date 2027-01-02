<p align="center">
  <img src="docs/assets/logo.jpg" alt="Perch" width="600">
</p>

Perch is a CLI that runs end-to-end software development Workflows on your Project: architecture-aware planning, Spec, test-first implementation, review and a draft PR. It spreads the model work between Local models on your own hardware and Cloud models, so you never have to install or drive the underlying tools yourself.

> **Status:** `perch init` sets up the machine (Claude Code, Skills, Cloud credentials,
> colibri and the allowlisted Local model, and the Tier of the Local endpoint, managed or
> external) and the Project, and `perch feature` runs the whole Workflow: **grill, spec,
> plan, implement, review, fix and deliver**, ending in a draft PR, within a spending cap.
> Ticket ratings, the Standards review and the PR text are Local short calls, and on the
> full Tier the Ticket split, easy Tickets (when it serves Qwen3-Coder-30B-A3B or Qwen4-35B-A3B) and the
> Standards review are Local agent runs;
> `perch resume` continues an interrupted Run.

## Install

Perch runs on Linux, amd64 or arm64.

### Release archive

Download an archive and `checksums.txt` from the same
[release](https://github.com/LouisParkin/Perch/releases), verify the archive, and
put `perch` on your `PATH`:

```sh
version=0.1.2 # release tag without the leading "v"
arch=amd64    # or arm64
base=https://github.com/LouisParkin/Perch/releases/download/v$version
curl -fsSLO "$base/perch_${version}_linux_${arch}.tar.gz"
curl -fsSLO "$base/checksums.txt"
sha256sum -c --ignore-missing checksums.txt
tar -xzf "perch_${version}_linux_${arch}.tar.gz" perch
install -m 0755 perch ~/.local/bin/perch
```

`sha256sum -c` must print `OK` for the archive. The checksums come from the same
release, so they detect a corrupt or incomplete download, not a tampered release.

### go install

Requires Go 1.23+:

```sh
go install github.com/LouisParkin/Perch/cmd/perch@latest
```

This installs `perch` into `$(go env GOBIN)`, or `$(go env GOPATH)/bin` when `GOBIN` is unset.

### Build from source

From a checkout, with Go 1.23+:

```sh
go build -o perch ./cmd/perch
```

## Usage

### Commands

- `perch init [--remeasure]`: set up the machine and the Project.
- `perch feature "<description>"`: run the grill → spec → plan → implement → review → fix → deliver Workflow.
- `perch resume [<run>]`: continue an interrupted Run.

### Requirements

Requires Linux, a `perch` binary (see [Install](#install)), Git, and either an Anthropic
API key or an authenticated AWS profile with Bedrock access. The deliver Stage also needs
`gh` authenticated on the machine and an `origin` remote on GitHub. Claude Code must be
**2.1.332 or a later 2.1 patch release**; `perch init` installs 2.1.333 when `claude` is
not on `PATH`. 2.1.332 and 2.1.333 are verified; later 2.1 patch releases are accepted in
good faith, so Claude Code's auto-updates don't stop Perch. Older patches and other minor
or major versions fail startup validation until their compatibility has been checked.

### Machine config

Create `~/.config/perch/config.toml` (or `$XDG_CONFIG_HOME/perch/config.toml`):

```toml
[cloud]
auth = "api-key"
api_key_env = "ANTHROPIC_API_KEY"

[slots.frontier]
model = "claude-opus-5-5"
```

Export the API key separately; never put secrets in either configuration file.
For Bedrock, replace `[cloud]` with:

```toml
[cloud]
auth = "bedrock"
profile = "your-aws-profile"
region = "eu-west-1"
```

Set `slots.frontier.model` to the exact model ID or inference-profile ARN available
to that profile. Some organisations grant a role only its own application inference
profiles (`arn:aws:bedrock:<region>:<account>:application-inference-profile/<id>`), not
the shared `eu.anthropic.*` profiles; `aws bedrock list-inference-profiles --type-equals
APPLICATION` lists them, and a 403 on `InvokeModelWithResponseStream` means you need one. grill and spec run on `frontier`; plan splits the Spec on `workhorse`
(Local on the full Tier) and rates each Ticket on `fast` (or on the Local model; see below), with the Spec in view so its
risks count. With an API key, `workhorse` defaults to `claude-sonnet-5-5` and `fast` to
`claude-haiku-5-5`; Bedrock must set `[slots.workhorse]` and `[slots.fast]` models too, because
Bedrock IDs depend on the region's inference profiles. Ambient AWS credentials, endpoint overrides, and parent Claude settings
are deliberately not inherited: Claude Code gets only `PATH`, `HOME`, `LANG` and `TERM`
from Perch's environment, plus the backend's variables. Proxy settings such as
`HTTPS_PROXY` are therefore not passed to it; only the Claude Code installer gets them.
With a named profile, `region` may be omitted to use its configured region.
With only `region`, Perch explicitly selects the AWS `default` profile, never the
parent shell's profile. API keys and AWS credential values remain outside Perch config.

For Cursor (`cloud.auth = "cursor-api-key"`), set `api_key_env` to the env var that
holds `CURSOR_API_KEY`, and name each Cloud slot's model (or an ordered `models`
pool). Bare `model` is a one-element pool. On hard provider/limit failures Perch
advances within that slot and remembers the sticky index for the Run; an exhausted
pool fails closed. Slot-level `fast` applies to every candidate in that slot.
Suggested starting pools (hints only — set them in machine config):

```toml
[cloud]
auth = "cursor-api-key"
api_key_env = "CURSOR_API_KEY"

[slots.workhorse]
models = ["composer-2.5"]

[slots.fast]
models = ["composer-2.5"]
fast = true

[slots.frontier]
models = ["grok-4.7", "claude-opus-5-5"]
```

`auto` / `auto-smart` are rejected. Models without a built-in list price need
`[prices.<id>]` in machine config. Anthropic and Bedrock slots stay single-model.

Then set up the machine:

```sh
/path/to/perch init
```

`perch init` reports one line per step and exits non-zero if any step fails:

- **Claude Code**: if `claude` is not on `PATH`, Perch installs 2.1.333 with
  Anthropic's official installer (into `~/.local/bin`). A later 2.1 patch release is
  accepted and reported as not verified. Any other version is reported, never changed;
  run `claude install 2.1.333` to switch.
- **Skills**: Perch downloads [LouisParkin/skills](https://github.com/LouisParkin/skills)
  at commit `255351f0a1d3a3a1b6fcf87200c1110f5e8c5777` into
  `~/.local/share/perch/skills/<commit>/` (or under `$XDG_DATA_HOME`), with its licence.
  The archive's SHA256 and commit must match the pin; anything else is rejected.
  `perch feature` uses this copy unless `[skills] directory` points elsewhere.
- **Cloud credentials**: an API key is checked against Anthropic's free models endpoint;
  a Bedrock profile is authenticated with AWS STS `GetCallerIdentity` in a child process
  with the same isolated environment as a Run, so only the configured profile and region
  (and that profile's own SSO or `credential_process` helpers) are used; a
  `cursor-api-key` installs the pinned `cursor-sdk-bridge` if needed, spawns a short-lived
  session, and checks `Me` plus `ListModels` for the configured Cloud slots (the same
  startup probe a Cursor Stage runs). No model is called, so this costs nothing.
  STS proves the profile authenticates, not that it may invoke the configured model.
- **colibri** and **Local model** (managed Local endpoint only; see below).
- **Local endpoint**: measures the configured Local endpoint's **Tier** (below), or
  reports `not configured; Tier cloud-only.`
- **Project**: run from inside your Project's git repository (elsewhere this step is
  skipped). Perch writes `docs/agents/issue-tracker.md` (local markdown under `.scratch/`),
  `docs/agents/triage-labels.md` and `docs/agents/domain.md` from the pinned Skills'
  setup templates, keeping any that already exist, and puts an `## Agent skills` block
  in `CLAUDE.md`, else `AGENTS.md` (creating `AGENTS.md` if neither exists), replacing an
  existing block in place. It detects test, build and lint commands (`go.mod`,
  `package.json` scripts, `Makefile` targets) and asks you to confirm each: Enter accepts
  the offered value, any other text replaces it, and `-` clears it. A test command is
  required. They are saved to `.perch.toml`; Perch keeps each saved command and asks
  only for those not yet recorded. It adds `.perch/` to `.gitignore` unless Git already
  ignores it, then lists the files it changed and asks before committing exactly those
  files, so anything else you staged stays out. Like every Perch git command, that commit
  skips the Project's hooks (see [Perch's git commands](#perchs-git-commands)). If you
  decline, it prints the `git add` and `git commit` commands to run; `perch feature`
  needs these files committed.

### Local endpoint and Tier

Without a `[local]` table Perch uses the cloud-only Tier. With `[local]` and no
`mode` (or `mode = "managed"`), the Local endpoint is **managed**: Perch runs the
colibri that `perch init` installs, with no URL in the config:

- **colibri**: Perch downloads upstream colibri v2.5.0's release archive for this
  machine (`linux-x86_64`, which needs AVX2, or `linux-aarch64`) from the
  [LouisParkin/colibri](https://github.com/LouisParkin/colibri/releases) mirror and
  accepts it only if its SHA256 matches upstream's, then unpacks it into
  `~/.local/share/perch/colibri/` (or under `$XDG_DATA_HOME`). When no archive suits
  the machine, Perch shows the exact `sudo` command for your distribution's build
  packages (openSUSE: `sudo zypper install gcc make vulkan-devel shaderc`) and asks
  before running it; it then fetches the fork at commit
  `250de8cee0a18a2fb5c4fb6ce5cf5a0d8532b5ca` and `coli setup` builds the engine.
  Declining leaves the machine on the cloud-only Tier.
- **Local model**: Perch downloads `local.model` (default `qwen4-35b`, Qwen4-35B-A3B,
  37.5 GB; or `qwen36-35b`, Qwen3.6-35B-A3B, 23.0 GB; or `qwen3-coder-30b`,
  Qwen3-Coder-30B-A3B, 19.4 GB) from Hugging Face after
  asking, showing its size; when the disk lacks the space, it reports that and does not
  ask. Only these allowlisted models are accepted, each pinned to
  a repository commit and the hash of every file; a file that does not match is
  refused. Declining leaves the machine on the cloud-only Tier. Qwen4-35B-A3B is
  unsloth's GGUF of the Apache-2.0 official weights. colibri's catalog lists
  `qwen4-35b` as not its own default pick until its speed off the card is
  measured; Perch passes `--model` explicitly. Qwen3.6-35B-A3B is the
  community conversion colibri's catalog uses, pinned but not reviewed by Perch.
- Perch then runs `coli setup` once, in its own colibri setup home: colibri's hardware
  detection picks the backend (CUDA, Vulkan or CPU) and finds the model already in
  place. A rerun skips everything already installed and verified; an interrupted model
  download keeps its finished files.

- It starts colibri (`coli start --json --no-browser --no-ui`) only when it needs the Local
  endpoint: at init, at the first Run with nothing measured yet, and otherwise at a
  Run's first Local call. It waits for the model to load and reads the URL from
  colibri's status, because colibri moves to the next free port when 8000 is taken.
- colibri's API key is a random per-machine token kept in machine state (mode
  `0600`) and passed to colibri in its environment. Perch sends it on every request
  and redacts it from its output, transcripts and Run state.
- The URL and pid are recorded in machine state. Perch stops colibri (`coli stop`)
  after 10 idle minutes and whenever it exits, including on errors and Ctrl+C. After
  a crash, the next `perch` invocation stops the recorded colibri, once it has
  checked that the pid still runs a colibri server on the recorded port.
- Perch never adopts or stops a colibri it did not start: if one is already running,
  the managed endpoint is unavailable for that invocation.

Set `mode = "external"` to point Perch at a `coli serve` (or a colibri you set up
yourself with `coli setup`) you run yourself (on this
machine or your LAN). Perch never starts or stops it. `local.model` applies only to the
managed colibri; an external endpoint rejects it.

```toml
[local]
mode = "external"              # omit for the managed colibri, with no url or api_key_env
url = "http://127.0.0.1:8000"  # loopback (e.g. SSH tunnel); https also needs no opt-in
api_key_env = "COLI_API_KEY"   # optional: the variable holding colibri's --api-key
time_budget = "60s"            # expected prefill time a short call may use

[local.thresholds]             # optional; these are the defaults
light_min_decode = 5           # tok/s
full_min_prefill = 1000        # tok/s
full_min_decode = 30           # tok/s
full_min_context = 65536       # tokens

[slots.workhorse]
model = "claude-sonnet-5-5"
input_price = 2                # USD per million tokens
output_price = 10
```

Plain `http://` to a non-loopback host (for example a LAN GPU box) is refused unless you
set `allow_plain_http = true` on that endpoint. That breaks v0.2.0 configs that used
`url = "http://gpu-box:8000"` without the opt-in; prefer `https` or an SSH tunnel to
loopback.

**Local slots** (optional): name endpoints under `[local.endpoints.<name>]` and bind
`general` / `coder` under `[local.slots.*]`. At most one endpoint may be
`mode = "managed"`. A legacy single `[local]` block still means one endpoint that fills
both slots.

```toml
[local.endpoints.home]
mode = "managed"
model = "qwen36-35b"

[local.endpoints.gpu]
mode = "external"
url = "https://gpu-box:8000"

[local.slots.general]
model = "qwen36-35b"
endpoint = "home"

[local.slots.coder]
model = "qwen3-coder-30b"
endpoint = "gpu"
```

`perch init` checks the endpoint's identity (`/health` answers and `/v1/models` serves
`qwen4-35b`/`qwen4-35b-a3b-colibri`, `qwen36-35b`/`qwen3.6-colibri` or `qwen3-coder-30b`/`qwen3-coder-30b-a3b-colibri`, matched
exactly), then times an ~8k-token prompt and a 128-token reply to measure prefill and
decode speed and assign the Tier: **cloud-only** (unavailable, or decode below
`light_min_decode`), **full** (all three `full_min_*` met), otherwise **light**. The
measurement is saved in `~/.local/state/perch/local-endpoint.json` (or under
`$XDG_STATE_HOME`), never in the config, and is repeated when the external URL, the
served model or its context length changes (for the managed colibri, checked at
`perch init`), or on `perch init --remeasure`. Each Run keeps its Tier measurement in its
`state.json`. A Perch-built prompt goes to the Local model as a short call only when it
fits the time budget × measured prefill speed (estimated at 3 characters per token plus
25%) and, with the reply's token limit, the endpoint's reported context; it is never
split. Otherwise it goes to `fast`. The short calls are:

- **Ticket ratings**, on the light and full Tiers.
- **The Standards review axis**, on the light Tier: one prompt with the Project's
  `AGENTS.md`, `CLAUDE.md`, `CODING_STANDARDS.md` and `CONTRIBUTING.md`, the smell
  baseline and the whole diff since the plan Checkpoint. Perch writes the reply under
  the `## Standards` heading.
- **The PR text**, on the light and full Tiers: one prompt with the diff stat, the
  Ticket titles, the Spec's Problem Statement and Solution, and the `pr` Skill's template.
  Perch writes the reply to `pr.md`.

A Local reply that fails its check (malformed or late) is retried once on `fast`, with the
Skill run for review and deliver, and the report shows the Escalation. Before every Local
short call and agent run, Perch checks that the endpoint still serves the model and
context length the Run measured: an external endpoint is asked again each time, and the
managed colibri when Perch starts it. A resumed Run checks an external endpoint at once.
An endpoint that fails this check, or stops answering mid-Run, is unavailable for the rest
of the Run: nothing more is sent to it and its calls take the cloud-only column, which is
routing, not Escalation. When the managed colibri serves a different model or context
length, Perch also
forgets the saved measurement, so the next Run or `perch init` measures it again. Local
calls bypass the spending cap. The report shows Local calls and tokens, and the Cloud spend
they avoided at `workhorse` prices.

On the **full** Tier the Local model also takes three agent runs, each a headless Claude
Code process like a Cloud run but pointed at the Local endpoint:

- **plan's Ticket split** (`to-tickets`); a Local run that fails its check is retried once
  on `workhorse` from a clean worktree.
- **easy Tickets**, when the endpoint serves Qwen3-Coder-30B-A3B or Qwen4-35B-A3B: they start on Local and
  climb Local → `workhorse` → `frontier`, two Attempts per level; a Refusal on Local
  escalates at once. When the endpoint serves Qwen3.6-35B-A3B instead, easy Tickets start
  on `workhorse` and Perch says so; that is routing, not Escalation.
- **the Standards review axis** with the `code-review` Skill; a failure is retried once with
  the Skill on `fast`.

The child environment is built from scratch as for Cloud runs (`PATH`, `HOME`, `LANG`,
`TERM`), plus `CLAUDE_CONFIG_DIR` (an empty per-call directory), `ANTHROPIC_BASE_URL` (the
endpoint's URL), `ANTHROPIC_API_KEY` (the managed token, the external endpoint's
`api_key_env` value, or the placeholder `perch-local` when it has none), every model alias
and `CLAUDE_CODE_SUBAGENT_MODEL` set to the served model id, and
`CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1`, `CLAUDE_CODE_DISABLE_STRUCTURED_OUTPUTS=1` and
`CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`. No Cloud credential is passed. Local agent runs
bypass the spending cap and count as Local usage.

Rerunning `perch init` skips finished work and resumes after an interruption;
credentials are checked on every run because they expire. A Project that is already
set up is reported as such, with no questions and no commit. `perch init` does not yet
write the machine config.

The committed Project config looks like this:

```toml
[commands]
test = "go test ./..."
build = "go build ./..."
lint = "go vet ./..."
```

Test commands belong to the committed Project config, not machine config.
implement and fix read `[commands]` from `.perch.toml` as committed at the Run's start
Checkpoint, not from the worktree: a model can edit the worktree's copy, and a
Checkpoint would commit that edit, so a Stage never picks the command that checks it.
Only the configuration fields shown here, plus an optional `[skills] directory`
for a different Skills checkout, `[local]` and slot prices, are supported; machine config rejects unknown fields.

From the Project, run the built binary:

```sh
/path/to/perch feature "add rate limiting"
```

Preflight runs your configured test command against a temporary checkout of
`HEAD`, not uncommitted files. Treat that command as trusted Project code.
Grill then runs on `perch/add-rate-limiting` in
`.perch/worktrees/add-rate-limiting`; your checkout and uncommitted work stay unchanged.

Answer inline, enter `/edit` to use `$EDITOR` (including its arguments), or `/quit`
to stop without checkpointing the current Stage. Enter `/approve` only when you agree with
the shared understanding. Perch commits the resulting design files with
`Perch-Checkpoint: grill` and prints a token report.

The spec Stage then synthesizes that approved conversation into
`.scratch/<slug>/spec.md`. Perch shows the file, not just the model's summary.
Request changes inline or with `/edit` as often as needed, then `/approve` the
Spec including its proposed test seams. Approval commits `Perch-Checkpoint: spec`
and prints a separate token report. The approved Spec is included even if the
Project ignores `.scratch/`; other ignored files are not force-added.

A missing Spec, a symlinked path, or a missing/empty `## Test seams` section fails
the Stage without a Spec Checkpoint, and Perch shows the model's reply. The Spec is
read as CommonMark and may be at most 256 KiB. The heading must be a top-level Markdown heading (any level or
capitalization) whose text is "Test seams", not prose, a fenced example or an
HTML comment. The section needs visible text or code before the next heading of
the same or higher level; markup alone, such as comments, empty HTML, link
reference definitions or thematic breaks, doesn't count. Changes to the file while approval
is pending, or any other changed or new file in the Run worktree, also prevent
checkpointing unseen content. Earlier Checkpoints are retained.

The plan Stage then runs `to-tickets` on the approved Spec, with no separate approval
loop, writing one Ticket per file to `.scratch/<slug>/issues/NN-<slug>.md` in
dependency order. Perch rates each Ticket `easy`, `medium` or `hard` with a one-line
reason and writes it into the Ticket as `**Rating:**`; a rating it can't read counts as
`medium`. Perch lists the Tickets with their ratings and blockers. Override a rating
with `NN easy|medium|hard`, then `/approve` to commit `Perch-Checkpoint: plan`. No
Tickets, an unrated Ticket, or changes outside the Tickets fail the Stage without a
plan Checkpoint.

The implement Stage then works through the Tickets one at a time, in dependency order,
with `tdd` and the approved test seams. A Ticket rated `easy` or `medium` starts on
`workhorse` (`easy` starts on Local on the full Tier when the endpoint serves
Qwen3-Coder-30B-A3B or Qwen4-35B-A3B), `hard` on `frontier`. After each Attempt Perch runs the Project's test
command itself; green commits `Perch-Checkpoint: implement/NN`. A red run, a runner
failure, an exceeded deadline (see [Deadlines](#deadlines)) or a final reply line
`PERCH-REFUSAL: <reason>` fails the Attempt, and the next Attempt starts again from the
Ticket's base Checkpoint. Each level gets two Attempts; a Refusal below `frontier`
escalates at once. When `frontier` fails twice the Run pauses with the worktree back at
the Ticket's base Checkpoint, shows the Escalation history and asks `another attempt` or
`stop`; `stop` ends the Run, and `perch resume` asks again. Besides
`git status`, the model may run only the Project's exact test,
build and lint commands, with trailing arguments; `git commit`, `git push`, `git reset`,
`gh`, `curl` and `wget` are denied as direct commands. No Stage may run `git diff`,
`git log`, `git show` or `git format-patch`, which can write a file with `--output` or
similar options; other forms rely on Claude Code's own `dontAsk` handling (ADR-0003).
That is not a sandbox: the
Project's tests run code the model wrote. Perch runs the tests itself, within a
10-minute deadline and without the developer's environment (only `PATH`, `HOME`,
`LANG`, `TERM`, `TMPDIR`, `USER` and Go's documented settings, by exact name), and makes the Checkpoint. The
report lists each Ticket's outcome and the Escalation history.
An Attempt that changes nothing while the tests pass pauses the Run and asks whether to
`mark done` (an empty Checkpoint), `another attempt` or `escalate`.

The review Stage then runs `code-review` twice against the diff since the plan
Checkpoint, once per axis: Standards on `fast` (or on Local; see above) and
Spec on `frontier`. Each run may
only read the worktree and write its findings to `.scratch/<slug>/review-standards.md`
or `review-spec.md`; it has no Bash tool. The diff is in its prompt or, when that would
exceed 96 KiB, in `.perch/review.diff` in the worktree, which Perch removes after each
run, so it is never part of a Checkpoint. Both files must be
non-empty regular files (at most 64 KiB) with their findings under a Markdown heading named
`Standards` or `Spec`; a missing file, or any other change, fails the
Stage without a review Checkpoint. Otherwise Perch commits them with
`Perch-Checkpoint: review`.

The fix Stage then makes one pass over both findings files on `workhorse`, with the
same command limits as implement. Perch runs the tests itself: green commits
`Perch-Checkpoint: fix`, even when nothing changed. Red tests, a runner failure, an
exceeded deadline or edited findings stop the Run with the worktree back at the review
Checkpoint; fix is never retried or escalated.

The deliver Stage then has `pr` write the pull request description on `fast` (or a Local
short call writes it; see above) to `.scratch/<slug>/pr.md`: a `# <title>` line, then the body. Like review, the call may
only read the worktree and write that one file, and gets the diff since the Run's base
commit in its prompt or in `.perch/deliver.diff`. Before showing the description, Perch
redacts it and wraps each GitHub mention (`@login` or `@org/team`, including `\@` and
HTML-entity forms) in backticks, outside code spans and fenced blocks, to keep GitHub from
notifying the users and teams the model happened to name; `pr.md`, the title and the body
all carry that text. Perch shows
`git diff --stat` since the Run's base commit and the description, then waits:
`/approve` pushes, `/quit` stops with nothing pushed, and anything else is not
understood. On approval Perch pushes `perch/<slug>` to the Project's `origin` remote
(never forced), and the Forge ensures a draft PR exists for it: in production
`gh pr list`/`gh pr create --draft` against origin's GitHub repository, using the `gh`
already authenticated on the machine, so a second delivery reuses the open PR. Only
then does Perch commit `pr.md` with `Perch-Checkpoint: deliver` and a `Perch-PR: <url>`
trailer, and push that Checkpoint. A failed push or `gh` call is shown and can be
retried with `/approve`. A Forge PR already open for the branch counts only when it comes
from origin's repository, not a fork. The PR targets the branch the Run started from,
recorded as a `Perch-Base:` trailer on the start Checkpoint. Because the pushed branch
carries that branch's whole history, a Run starts only on a branch whose base commit
`origin/<branch>` already contains (as last fetched); an unpushed or ahead-of-origin
branch is refused with the `git push` to run first, and a detached `HEAD` is refused
outright. So the pushed commits and the PR's diff are only the Run's Checkpoints. A
Project without an `origin` remote is refused before the Run starts.

### Perch's git commands

Every git command Perch runs, including Checkpoint commits, the `perch init` setup commit
and the deliver push, runs with `-c core.hooksPath=/dev/null -c core.fsmonitor=false
-c diff.external= -c core.pager=cat --no-pager` and without the parent's `GIT_*`
variables. The Project's hooks, such as `pre-commit` or `pre-push`, therefore never run on
Perch's commits or push: a Ticket can edit a tracked hooks directory, and Perch's git runs
outside Claude Code's deny rules with the developer's credentials. The push also sets
`GIT_TERMINAL_PROMPT=0`.

### Deadlines

- Each Skill run: every grill or spec turn, the plan Ticket split, each implement Attempt,
  each review axis, fix and the deliver PR text: 30 minutes.
- A Perch-built short call on a Cloud slot: 5 minutes.
- A Local short call: `time_budget` plus the time to decode its reply's token limit at the
  measured decode speed (128 tokens for a Ticket rating, 1024 for the Standards review or
  the PR text).
- Each run of the Project's tests by Perch in implement and fix: 10 minutes. The preflight
  test run has no deadline.

A reply that arrives after its deadline is discarded. Machine steps have their own limits:
the credential check 30 seconds, each Skills or colibri download 5 minutes (a model file
fails after 5 minutes without data), the Local endpoint's identity check 10 seconds, each
benchmark call 10 minutes, and loading the managed colibri 15 minutes.

**Cloud calls cost money.** Perch pauses at the spending cap (see below).
Feature descriptions, grill answers and Spec change requests are sent **verbatim** to the configured
Cloud model, including any secrets you enter. Do not include credentials you do
not want to disclose to that Provider. Redaction protects Perch's saved Run
records; it does not filter model input.

Run metadata and redacted transcripts are private files under `.perch/runs/<slug>/`.
Claude's own unredacted session files are private, temporary, and removed when
Perch exits normally, including handled errors and Ctrl-C; an uncatchable crash can
leave them in that Run's `claude/` directory, and the next `perch` on that Run removes them.

### Resume

`perch resume [<run>]`, or `perch feature` with the same description, continues an
interrupted Run from the latest Checkpoint on `perch/<slug>`. Without `<run>`,
`perch resume` needs exactly one Run under `.perch/runs/`. A grill or spec that was
interrupted reruns with the answers so far; implement skips checkpointed Tickets and
continues at the saved Attempt, so strikes are not forgotten, and a pending pause is
asked again. Losing `state.json` loses report detail, never progress.

- A description that only matches after credentials are redacted, or a different
  description with the same slug, asks whether to resume that Run or start a `-2` Run.
- A `perch/<slug>` branch that Perch didn't start is refused, never adopted.
- A second `perch` on the same Run is refused while the first holds its lock.
- Uncommitted changes, or commits after the last Checkpoint, are kept (committed with a
  `Perch-Kept` trailer) or discarded only when the developer says so.

### Spending cap and cost report

Perch prices every Cloud call itself, as token usage × the slot's configured price, and
keeps the ledger in the Run. Prices are USD per million tokens. With `auth = "api-key"`,
the default models have built-in Anthropic list prices:

| Model | Input | Output |
| --- | --- | --- |
| `claude-opus-5-5` | 4.00 | 20.00 |
| `claude-sonnet-5-5` | 2.00 | 10.00 |
| `claude-haiku-5-5` | 0.10 | 0.50 |

Any other model, including every Bedrock model ID or inference-profile ARN, needs
`input_price` and `output_price` from your Provider's price list; `perch feature` refuses
to start while a slot is unpriced. Configured prices win over the built-in ones. Cache
writes are priced at 1.25× and cache reads at 0.1× the input price.

```toml
[budget]
cap = 10.0 # USD per Run; the default is 10

[slots.workhorse]
model = "eu.anthropic.claude-sonnet-5-5"
input_price = 2.0  # from your price list
output_price = 10.0
```

The Project's `.perch.toml` may set its own `[budget] cap`, which wins over the machine
config. Perch reads it from the Run's worktree on every invocation, not from the start
Checkpoint as it does `[commands]`, so a model edit to `.perch.toml` that a Checkpoint
commits changes the cap of a resumed Run. This is a known issue
([#94](https://github.com/LouisParkin/Perch/issues/94)). Perch checks the cap before
every Cloud run and passes what is left as Claude
Code's `--max-budget-usd` backstop. At the cap, whether Perch's ledger or Claude Code's
backstop reaches it, the Run pauses and asks you to `raise <USD>` the cap for this Run
or `stop`; `perch resume` asks again. An Attempt stopped by the cap is not an Escalation
strike; it reruns from the Ticket's Checkpoint. A Stage other than implement that the
backstop stops reruns on `perch resume`. The end-of-Run report lists, per Stage
and slot: calls, tokens in (including cache) and out, the cache share, Escalations
(counted on the slot that failed, or for a Local short call on the slot it escalated to),
Cloud cost and duration, then the total Cloud cost and the avoided-spend estimate.

Grill and spec have only file and Skill tools: shell execution, sub-agents, MCP and web tools
are disabled. Claude's file-confinement settings restrict access to the worktree
and the read-only Skills checkout. These are Claude tool permissions, not an OS
sandbox for the configured preflight command.

## Development

```sh
go test ./...
go vet ./...
gofmt -l .
go mod tidy -diff
```

CI (`.github/workflows/test.yml`) runs the same checks, with `go test -race -count=1` and
`HOME` and `XDG_CONFIG_HOME` set to an empty directory, so tests must not depend on the
developer's home or config.

Entry-point tests use real temporary Git repositories and scripted Terminal,
Clock and Stage runner adapters. `TestFeatureReplaysRecordedLiveGrillAndSpec`
replays the recorded Bedrock grill and spec turns (including a Spec change
request) and their incremental worktree patches from `testdata/fixtures/spec-live/`,
checking each turn's recorded Stage. `testdata/fixtures/grill/` holds the grill turns
other entry-point tests replay, `testdata/fixtures/spike-01/` the spike's recorded
`stream-json` runs, and `testdata/fixtures/spec/` explicitly synthetic edge-case Spec
fixtures. `TestFeatureStateMatchesTheGolden` compares each process's final `state.json`
and terminal output byte for byte with `testdata/golden/`; `PERCH_UPDATE_GOLDEN=1`
rewrites those files. `testdata/fixtures/review/` holds hand-written, recorded-style
review and fix turns (redacted `system/init` and `result` events, findings and a fix patch), and
`testdata/fixtures/deliver/` the PR-text turn and its `pr.md`. Each test Project has a bare
repository as `origin`, and a recording fake Forge stands in for GitHub; the `gh` adapter's
contract test runs a fake `gh` on `PATH`. Entry-point checks cover repeated revisions,
invalid artifacts, approval, privacy and interruption. Smaller synthetic fixtures cover edge cases.
Real-runner contract tests launch a local process replaying the recorded Bedrock
turns. Managed-colibri tests use a fake Colibri port that starts a real HTTP test server
on whatever port it gets; the `coli` adapter's contract test runs a fake `coli` printing
`testdata/fixtures/coli/`, which is derived from colibri's source, not captured live.
Ordinary tests make no Cloud calls and never start a real colibri.
colibri and model installs download tiny fixture archives and files, pinned by their
computed hashes, from local HTTP test servers; a fixture git repository stands in for the fork.

### Maintainer: the colibri mirror

`perch init` downloads colibri from releases on LouisParkin/colibri that mirror the
pinned upstream release unchanged. Create the mirror once per pin bump, and check
that the checksums match upstream's:

```sh
mkdir colibri-v2.5.0 && cd colibri-v2.5.0
gh release download v2.5.0 --repo JustVugg/colibri
sha256sum --check SHA256SUMS.txt
gh release create v2.5.0 --repo LouisParkin/colibri --verify-tag \
  --title 'colibri v2.5.0 (upstream mirror)' \
  --notes 'Unchanged upstream JustVugg/colibri v2.5.0 release assets (Apache-2.0).' \
  ./*
gh release view v2.5.0 --repo LouisParkin/colibri --json assets \
  --jq '.assets[] | "\(.digest) \(.name)"'
```

The digests must be the SHA256s pinned in `internal/perch/colibri_install.go`.

### Live end-to-end check

The live end-to-end check runs a real Run on a disposable clone of
`LouisParkin/perch-demo-api`, reset to the pinned commit `01eba20` from before the demo's
own Perch setup commit, with the real Stage runner, Console and scripted
developer input, including an editor answer and a Spec change request. It first runs a
real `perch init` on the clone, which installs Claude Code if `claude` is not on `PATH`,
checks the credentials and makes the Project setup commit. It interrupts
the Run as the first implement Attempt starts, resumes it with `perch resume`, and
finishes implement, review, fix and deliver. It checks every Stage's Checkpoint and
the run report.

By default nothing is pushed: `origin` is a local bare repository and the check answers
`/quit` at deliver. Opt in with `PERCH_LIVE_DELIVER=1` to push a throwaway
`perch-live-<time>` base branch, holding the setup commit, to the demo repository over
SSH, and the Run opens a real draft PR into that branch. `main` is never touched. Close
the PR and delete both branches afterwards. With `PERCH_LIVE_LOCAL=1` the Run also uses
the managed colibri that `perch init` installed and measured on this machine. It then
checks that at least one Stage ran on the Local model, and, when delivering, that avoided
spend is non-zero. colibri holds about 28 GB of RAM while it serves the default `qwen4-35b`.
On the light Tier this proves Local short calls, such as the Ticket ratings, not Local agent
runs; those need an endpoint measured at the full Tier. The live check sets
`local.time_budget = "8m"` so those ratings still fit when prefill is tens of tok/s; the
product default remains 60s.

```sh
PERCH_LIVE=1 \
PERCH_LIVE_SKILLS=/absolute/path/to/pinned/skills \
PERCH_LIVE_MODEL=<frontier model ID or inference-profile ARN> \
PERCH_LIVE_WORKHORSE_MODEL=<workhorse model> \
PERCH_LIVE_FAST_MODEL=<fast model> \
PERCH_LIVE_CAP=5 \
PERCH_LIVE_CAPTURE=/absolute/path/to/a-new-recording-directory \
go test ./internal/perch -run '^TestLiveFeatureEndToEnd$' -count=1 -timeout 80m -v
```

Prerequisites:
- The check uses Bedrock only. Its machine config takes the profile from `AWS_PROFILE`
  (`default` when unset) and the three models above, with Anthropic's list prices.
- `PERCH_LIVE_SKILLS` must be a git checkout of LouisParkin/skills at the pinned commit
  `255351f`: the check runs `git rev-parse HEAD` there, so the archive copy that
  `perch init` installs does not qualify.
- `PERCH_LIVE_CAP` defaults to 5 (USD).
- `PERCH_LIVE_DELIVER=1` needs SSH push access to the demo repository and an
  authenticated `gh`.

This makes paid Cloud calls, about $1.80 at list prices for the demo feature, and takes
about eight minutes. With `PERCH_LIVE_LOCAL=1` on a light-Tier laptop, the v0.1.2 run took
about 14 minutes and $2.29. The capture directory must not exist. It receives:
- redacted `system/init` and `result` events per call, with account IDs zeroed;
- incremental worktree patches and Stage labels;
- under `base/`, the base commit's version of each changed file that existed there;
- `recording.json`;
- the Run's own redacted transcripts and `state.json` under `run/`, for diagnosis. These
  keep model ARNs, so don't commit them as fixtures.

**Pin-bump gate:** bumping the pinned Skills requires a passing live check first
(ADR-0004), because steering is advisory and only a real Run shows whether upstream
changes still meet Perch's Stage checks. Bumping the colibri pin requires a passing live
check with `PERCH_LIVE_LOCAL=1`.

### Cursor live end-to-end check

`TestLiveCursorFeatureEndToEnd` is the same acceptance shape against
`cloud.auth = "cursor-api-key"` (#123). Stage probes alone do not replace it.

```sh
PERCH_LIVE_CURSOR=1 \
PERCH_LIVE_CURSOR_SKILLS=/absolute/path/to/pinned/skills \
PERCH_LIVE_CAPTURE=/absolute/path/to/a-new-recording-directory \
PERCH_LIVE_CAP=5 \
go test ./internal/perch -run '^TestLiveCursorFeatureEndToEnd$' -count=1 -timeout 80m -v
```

Prerequisites:
- `CURSOR_API_KEY` in the environment (`cloud.api_key_env` defaults to that name).
- Skills at the same pinned commit as the Bedrock live check.
- Optional `PERCH_LIVE_CURSOR_MODEL`, `PERCH_LIVE_CURSOR_WORKHORSE_MODEL`, and
  `PERCH_LIVE_CURSOR_FAST_MODEL` (each defaults to `composer-2.5`; the fast slot sets
  `fast = true`). Built-in Cursor list prices apply when slot prices are omitted.
- `PERCH_LIVE_CAPTURE` must be absolute and must not already exist. Without it the
  test skips, so Stage probes with only `PERCH_LIVE_CURSOR=1` stay cheap.
- `PERCH_LIVE_LOCAL=1` and `PERCH_LIVE_DELIVER=1` behave as in the Bedrock check.

A Cursor-advertising release or Skills/bridge pin bump that relies on one end-to-end
gate should pass this check (or the Bedrock check plus the Cursor Stage probes) with
the maintainer's spend go-ahead.

## Design

- [Spec: Perch MVP](https://github.com/LouisParkin/Perch/issues/8)
- [Glossary](GLOSSARY.md)
- [Architecture decisions](docs/adr/)

## Licence

[Apache-2.0](LICENSE)
