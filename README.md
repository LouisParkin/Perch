<p align="center">
  <img src="docs/assets/logo.jpg" alt="Perch" width="600">
</p>

Perch is a CLI that runs end-to-end software development Workflows on your Project: architecture-aware planning, Spec, test-first implementation, review and a draft PR. It spreads the model work between Local models on your own hardware and Cloud models, so you never have to install or drive the underlying tools yourself.

> **Status:** `perch init` sets up the machine (Claude Code, Skills, Cloud credentials,
> and the Tier of the Local endpoint) and `perch feature` runs **grill, spec, plan
> and implement**, with Ticket ratings on the Local model on the light and full Tiers.
> Project setup, installing colibri, Local implement, later Stages, resume and spending
> caps are not implemented yet.

## Run the walking skeleton

Requires Linux, Go 1.23+, Git, Claude Code **2.1.332 or 2.1.333**, and either an Anthropic API key
or an authenticated AWS profile with Bedrock access. Other Claude versions fail
startup validation until their compatibility has been checked.

```sh
go build -o perch ./cmd/perch
```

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
to that profile. grill and spec run on `frontier`; plan splits the Spec on `workhorse`
and rates each Ticket on `fast` (or on the Local model; see below), with the Spec in view so its
risks count. With an API key, `workhorse` defaults to `claude-sonnet-5-5` and `fast` to
`claude-haiku-5-5`; Bedrock must set `[slots.workhorse]` and `[slots.fast]` models too, because
Bedrock IDs depend on the region's inference profiles. Ambient AWS credentials, endpoint overrides, and parent Claude settings
are deliberately not inherited.
With a named profile, `region` may be omitted to use its configured region.
With only `region`, Perch explicitly selects the AWS `default` profile, never the
parent shell's profile. API keys and AWS credential values remain outside Perch config.

Then set up the machine:

```sh
/path/to/perch init
```

`perch init` reports one line per step and exits non-zero if any step fails:

- **Claude Code**: if `claude` is not on `PATH`, Perch installs 2.1.333 with
  Anthropic's official installer (into `~/.local/bin`). An installed version other than
  2.1.332 or 2.1.333 is reported, never changed; run `claude install 2.1.333` to switch.
- **Skills**: Perch downloads [LouisParkin/skills](https://github.com/LouisParkin/skills)
  at commit `255351f0a1d3a3a1b6fcf87200c1110f5e8c5777` into
  `~/.local/share/perch/skills/<commit>/` (or under `$XDG_DATA_HOME`), with its licence.
  The archive's SHA256 and commit must match the pin; anything else is rejected.
  `perch feature` uses this copy unless `[skills] directory` points elsewhere.
- **Cloud credentials**: an API key is checked against Anthropic's free models endpoint;
  a Bedrock profile is authenticated with AWS STS `GetCallerIdentity` in a child process
  with the same isolated environment as a Run, so only the configured profile and region
  (and that profile's own SSO or `credential_process` helpers) are used. No model is
  called, so this costs nothing.
  STS proves the profile authenticates, not that it may invoke the configured model.
- **Local endpoint**: measures the configured Local endpoint's **Tier** (below), or
  reports `not configured; Tier cloud-only.`

### Local endpoint and Tier

Without a `[local]` table Perch uses the cloud-only Tier. With `[local]` and no
`mode` (or `mode = "managed"`), the Local endpoint is **managed**: Perch runs the
colibri you set up with `coli setup` (installing it from `perch init` is not
implemented yet), with no URL in the config:

- It starts colibri (`coli start --json --no-ui`) only when it needs the Local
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

Set `mode = "external"` to point Perch at a `coli serve` you run yourself (on this
machine or your LAN). Perch never starts or stops it.

```toml
[local]
mode = "external"              # omit for the managed colibri, with no url or api_key_env
url = "http://gpu-box:8000"
api_key_env = "COLI_API_KEY"   # optional: the variable holding colibri's --api-key
time_budget = "60s"            # expected prefill time a short call may use

[local.thresholds]             # optional; these are the defaults
light_min_decode = 5           # tok/s
full_min_prefill = 1000        # tok/s
full_min_decode = 30           # tok/s
full_min_context = 65536       # tokens

[slots.workhorse]
model = "claude-sonnet-5-5"
input_price = 3                # USD per million tokens
output_price = 15
```

`perch init` checks the endpoint's identity (`/health` answers and `/v1/models` serves
`qwen36-35b`/`qwen3.6-colibri` or `qwen3-coder-30b`/`qwen3-coder-30b-a3b-colibri`, matched
exactly), then times an ~8k-token prompt and a 128-token reply to measure prefill and
decode speed and assign the Tier: **cloud-only** (unavailable, or decode below
`light_min_decode`), **full** (all three `full_min_*` met), otherwise **light**. The
measurement is saved in `~/.local/state/perch/local-endpoint.json` (or under
`$XDG_STATE_HOME`), never in the config, and is repeated when the external URL or the
served model changes (for the managed colibri, checked at `perch init`), or on
`perch init --remeasure`. Each Run snapshots the Tier into its
`state.json`. On the light and full Tiers each Ticket rating is a Local short call when
its prompt fits the time budget × measured prefill speed (estimated at 3 characters per
token plus 25%), otherwise it goes to `fast`; an unparseable or late Local rating is
retried once on `fast`. An endpoint that fails the identity check, or stops answering
mid-Run, is unavailable: nothing more is sent to it and the Run uses `fast`. The report
shows Local calls and tokens, and the Cloud spend they avoided at `workhorse` prices.

Rerunning `perch init` skips finished work and resumes after an interruption;
credentials are checked on every run because they expire. `perch init` does not yet
write the machine config or set up the Project.

In your **Project**, commit `.perch/` to `.gitignore` and a `.perch.toml`:

```toml
[commands]
test = "go test ./..."
```

Test commands belong to the committed Project config, not machine config.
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
the Stage without a Spec Checkpoint; if no Spec was written, Perch shows the
model's reply instead. The Spec is read as CommonMark and may be at most
256 KiB. The heading must be a top-level Markdown heading (any level or
capitalization) whose text is "Test seams", not prose, a fenced example or an
HTML comment. The section needs visible text or code before the next heading of
the same or higher level; markup alone, such as comments, empty HTML, link
reference definitions or thematic breaks, doesn't count. Changes to the file while approval
is pending, or any other changed or new file in the Run worktree, also prevent
checkpointing unseen content. Earlier Checkpoints are retained;
resume is not implemented yet.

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
`workhorse`, `hard` on `frontier`. After each Attempt Perch runs the Project's test
command itself; green commits `Perch-Checkpoint: implement/NN`. A red run, a runner
failure, an exceeded deadline (30 minutes) or a final reply line
`PERCH-REFUSAL: <reason>` fails the Attempt, and the next Attempt starts again from the
Ticket's base Checkpoint. Each level gets two Attempts; a Refusal below `frontier`
escalates at once. When `frontier` fails twice the Run stops, with the worktree back
at the Ticket's base Checkpoint, and the error shows the Escalation history. Besides
reading `git diff` and `git status`, the model may run only the Project's exact test,
build and lint commands, with trailing arguments; `git commit`, `git push`, `git reset`,
`gh`, `curl` and `wget` are denied as direct commands. That is not a sandbox: the
Project's tests run code the model wrote. Perch runs the tests itself, within a
10-minute deadline and without the developer's environment (only `PATH`, `HOME`,
`LANG`, `TERM`, `TMPDIR`, `USER` and Go's documented settings, by exact name), and makes the Checkpoint. The
report lists each Ticket's outcome and the Escalation history.
An Attempt that changes nothing while the tests pass pauses the Run and asks whether to
`mark done` (an empty Checkpoint), `another attempt` or `escalate`.

**Cloud calls cost money; this skeleton does not yet enforce a spending cap.**
Feature descriptions, grill answers and Spec change requests are sent **verbatim** to the configured
Cloud model, including any secrets you enter. Do not include credentials you do
not want to disclose to that Provider. Redaction protects Perch's saved Run
records; it does not filter model input.

Run metadata and redacted transcripts are private files under `.perch/runs/<slug>/`.
Claude's own unredacted session files are private, temporary, and removed when
Perch exits normally, including handled errors and Ctrl-C; an uncatchable crash can
leave them in that Run's `claude/` directory. Existing branches/Runs are refused,
not overwritten. Resume support comes in a later Ticket.

Grill and spec have only file and Skill tools: shell execution, sub-agents, MCP and web tools
are disabled. Claude's file-confinement settings restrict access to the worktree
and the read-only Skills checkout. These are Claude tool permissions, not an OS
sandbox for the configured preflight command.

## Development

```sh
go test ./...
go vet ./...
gofmt -l cmd internal
```

Entry-point tests use real temporary Git repositories and scripted Terminal,
Clock and Stage runner adapters. `TestFeatureReplaysRecordedLiveGrillAndSpec`
replays the recorded Bedrock grill and spec turns (including a Spec change
request) and their incremental worktree patches from `testdata/fixtures/spec-live/`,
checking each turn's recorded Stage. `testdata/fixtures/spec/` contains explicitly
synthetic edge-case Spec fixtures. Entry-point checks cover repeated revisions,
invalid artifacts, approval, privacy and interruption. Smaller synthetic fixtures cover edge cases.
Real-runner contract tests launch a local process replaying the recorded Bedrock
turns. Managed-colibri tests use a fake Colibri port that starts a real HTTP test server
on whatever port it gets; the `coli` adapter's contract test runs a fake `coli` printing
`testdata/fixtures/coli/`, which is derived from colibri's source, not captured live.
Ordinary tests make no Cloud calls and never start a real colibri.

The grill-and-spec live acceptance check uses a disposable clone of
`LouisParkin/perch-demo-api`, the real Stage runner and Console (including an editor
answer), and scripted developer input. It verifies committed glossary/ADR edits
and an approved Spec after a change request.
It does not push to the demo repository. Run it explicitly with a valid AWS profile:

```sh
PERCH_LIVE=1 \
PERCH_LIVE_SKILLS=/absolute/path/to/pinned/skills \
PERCH_LIVE_MODEL=eu.anthropic.claude-opus-5-5 \
PERCH_LIVE_CAPTURE=/absolute/path/to/a-new-recording-directory \
go test ./internal/perch -run '^TestLiveFeatureGrillAndSpec$' -count=1 -v
```

This makes paid Cloud calls and has a six-minute timeout. The capture directory
must not exist. Captures retain redacted `system/init` and `result` events plus
incremental design patches and Stage labels; upstream Skill text and tool bodies are omitted.

## Planned full Workflow

- `perch init`: set up the machine and the Project.
- `perch feature "<description>"`: run the grill → spec → plan → implement → review → fix → deliver Workflow.
- `perch resume`: continue an interrupted Run.

## Design

- [Spec: Perch MVP](https://github.com/LouisParkin/Perch/issues/8)
- [Glossary](GLOSSARY.md)
- [Architecture decisions](docs/adr/)

## Licence

[Apache-2.0](LICENSE)
