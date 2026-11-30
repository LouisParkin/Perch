<p align="center">
  <img src="docs/assets/logo.jpg" alt="Perch" width="600">
</p>

Perch is a CLI that runs end-to-end software development Workflows on your Project: architecture-aware planning, Spec, test-first implementation, review and a draft PR. It spreads the model work between Local models on your own hardware and Cloud models, so you never have to install or drive the underlying tools yourself.

> **Status:** the walking skeleton runs `perch feature` through **grill only**.
> Setup, subsequent Stages, resume, Local routing and spending caps are not implemented yet.

## Run the walking skeleton

Requires Linux, Go 1.23+, Git, Claude Code **2.1.332**, and either an Anthropic API key
or an authenticated AWS profile with Bedrock access. Other Claude versions fail
startup validation until their compatibility has been checked.

```sh
go build -o perch ./cmd/perch
```

Until `perch init` is available, prepare an unmodified checkout of
[LouisParkin/skills](https://github.com/LouisParkin/skills) at commit
`255351f0a1d3a3a1b6fcf87200c1110f5e8c5777`, keeping its licence files.
This must be the whole plugin checkout, not this repository's `.claude/skills/`.

Create `~/.config/perch/config.toml` (or `$XDG_CONFIG_HOME/perch/config.toml`):

```toml
[skills]
directory = "/absolute/path/to/pinned/skills"

[cloud]
backend = "anthropic"
api_key_env = "ANTHROPIC_API_KEY"

[slots.frontier]
model = "claude-opus-5-5"
```

Export the API key separately; never put secrets in either configuration file.
For Bedrock, replace `[cloud]` with:

```toml
[cloud]
backend = "bedrock"
profile = "your-aws-profile"
region = "eu-west-1"
```

Set `slots.frontier.model` to the exact model ID or inference-profile ARN available
to that profile. `workhorse` and `fast` slots may also be configured but are not used
by grill. Ambient AWS credentials, endpoint overrides, and parent Claude settings
are deliberately not inherited.

In your **Project**, commit `.perch/` to `.gitignore` and a `.perch.toml`:

```toml
[commands]
test = "go test ./..."
```

Alternatively, put `[commands].test` in machine config. The committed Project
command overrides it. Only the configuration fields shown here are supported
in this skeleton; machine config rejects unknown fields.

From the Project, run the built binary:

```sh
/path/to/perch feature "add rate limiting"
```

Preflight runs your configured test command against a temporary checkout of
`HEAD`, not uncommitted files. Treat that command as trusted Project code.
Grill then runs on `perch/add-rate-limiting` in
`.perch/worktrees/add-rate-limiting`; your checkout and uncommitted work stay unchanged.

Answer inline, enter `/edit` to use `$EDITOR` (including its arguments), or `/quit`
to stop without a grill Checkpoint. Enter `/approve` only when you agree with
the shared understanding. Perch commits the resulting design files with
`Perch-Checkpoint: grill` and prints a token report. **Cloud calls cost money;
this skeleton does not yet enforce a spending cap.**

Run metadata and redacted transcripts are private files under `.perch/runs/<slug>/`.
Claude's own unredacted session files are private, temporary, and removed when
Perch exits normally, including handled errors and Ctrl-C; an uncatchable crash can
leave them in that Run's `claude/` directory. Existing branches/Runs are refused,
not overwritten. Resume support comes in a later Ticket.

Grill has only file and Skill tools: shell execution, sub-agents, MCP and web tools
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
Clock and Stage runner adapters. The replay runner applies a synthetic design
patch alongside turn transcripts. Real-runner contract tests launch a local
process replaying the recorded Bedrock spike; tests make no Cloud calls.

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
