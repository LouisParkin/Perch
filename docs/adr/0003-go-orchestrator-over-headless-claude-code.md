# Go orchestrator driving headless Claude Code per Stage

Perch is a single Go binary. Each agentic Stage runs as one `claude -p --bare --plugin-dir <skills fork> --output-format stream-json` process whose environment selects the backend: Cloud credentials (Anthropic API key or Bedrock) for a Cloud slot, or `ANTHROPIC_BASE_URL` pointing at the Local endpoint. Short Local calls bypass Claude Code and go straight to the Local endpoint's `/v1/messages`. We chose this over the TypeScript Agent SDK (needs Node on every machine and still spawns Claude Code) and over writing our own agent loop (rebuilding tools, edits and permissions).

## Consequences

- One backend per process: a Stage that needs both a Local model and a Cloud model must be split into separate runs.
- `--bare` accepts only API-key, `apiKeyHelper`, or cloud-provider credentials, so claude.ai subscription login is unsupported; Anthropic's policy also forbids offering it from third-party tools.
- Headless runs start in manual permission mode, so every Stage declares its tool allowlist explicitly.
- Interactive Stages are a Perch-owned terminal loop over `stream-json` and `--resume`; the developer never sees Claude Code's UI.
- Anthropic does not support pointing Claude Code at non-Claude models; it works in practice but is our risk to carry.
- The Stage runner is an interface so an OpenAI Provider can add a `codex exec` runner later.
