# Route work by the measured speed of the Local endpoint

How much work Perch gives to Local models is decided by benchmarking the Local endpoint, not by assuming local inference is cheap. On laptop-class hardware (e.g. a Radeon 780M iGPU) colibri decodes ~10 tok/s but prefills only ~35 tok/s, so an agent-sized prompt waits minutes for its first token; there, Local models only take short, Perch-built prompts and every agentic Stage goes to a Cloud model. Endpoints fast enough (typically a discrete GPU) also take agentic work such as easy Tickets.

## Consequences

- colibri's own hardware detection chooses the backend (CUDA, Vulkan, CPU, VRAM+RAM tiering) and model; Perch measures the resulting endpoint and picks the tier from that measurement.
- The Local endpoint is configurable and defaults to `http://127.0.0.1:8000`. Pointing it at a faster `coli serve` elsewhere on the LAN re-measures it and can unlock the faster tier.
- The brief's goal of a large Local share of planning and coding work holds only on capable endpoints; on laptops most agentic work is Cloud.
- Orchestrating several colibri nodes as a cluster is out of scope for now.
