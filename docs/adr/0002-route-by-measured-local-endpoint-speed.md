# Route work by the measured speed of the Local endpoint

How much work Perch gives to Local models is decided by benchmarking the Local endpoint, not by assuming local inference is cheap. On laptop-class hardware (e.g. a Radeon 780M iGPU) colibri decodes ~10 tok/s but prefills only ~35 tok/s, so an agent-sized prompt waits minutes for its first token; there, Local models only take short, Perch-built prompts and every agentic Stage goes to a Cloud model. Endpoints fast enough (typically a discrete GPU) also take agentic work such as easy Tickets.

## Consequences

- colibri's own hardware detection chooses the backend (CUDA, Vulkan, CPU, VRAM+RAM tiering); for the managed colibri Perch chooses the model, the allowlisted `local.model` it passes to `coli setup --model`, and an external endpoint serves whatever its operator configured. Perch measures the resulting endpoint and picks the tier from that measurement.
- The Local endpoint is either **managed** (default: Perch starts colibri, discovers its URL from colibri's status because colibri moves to the next free port, and records URL and pid; no URL in config) or **external** (a configured URL, e.g. a faster `coli serve` on the LAN, which Perch never starts or stops). There is deliberately no default URL: probing a fixed port would adopt whatever unrelated process answers there and send it Project code.
- Before anything is routed to it, an endpoint must pass an identity check: `/health` responds and `/v1/models` lists an allowlisted model. Otherwise it is unavailable and routing uses the cloud-only column.
- The full tier also requires the endpoint's reported context length to be at least 64k tokens; colibri sizes its context from available memory (16k–256k) and Claude Code assumes far more.
- A managed colibri stops after 10 idle minutes while Perch is running and always when Perch exits; after a crash, the next Perch invocation stops the orphan by its recorded pid. No daemon or system service.
- The brief's goal of a large Local share of planning and coding work holds only on capable endpoints; on laptops most agentic work is Cloud.
- Orchestrating several colibri nodes as a cluster is out of scope for now.

Amendment (#79, 2026-12-08): the identity check is repeated before every Lease and every Local short call, not only when a Run starts. An external endpoint is asked again each time, and must still serve the model and context length recorded in the Run's Tier measurement; a resumed Run asks it at once. The managed colibri is checked the same way when Perch starts it, and a mismatch also clears the saved measurement, so the next Run or `perch init` measures again. A failed check makes the endpoint unavailable for the rest of the Run, which then uses the cloud-only column: routing, not Escalation.
