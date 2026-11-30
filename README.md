<p align="center">
  <img src="docs/assets/logo.jpg" alt="Perch" width="600">
</p>

Perch is a CLI that runs end-to-end software development Workflows on your Project: architecture-aware planning, Spec, test-first implementation, review and a draft PR. It spreads the model work between Local models on your own hardware and Cloud models, so you never have to install or drive the underlying tools yourself.

> **Status:** in design for SUSE Hackweek 2026. Nothing is runnable yet.

## Planned commands

- `perch init`: set up the machine and the Project.
- `perch feature "<description>"`: run the grill → spec → plan → implement → review → fix → deliver Workflow.
- `perch resume`: continue an interrupted Run.

## Design

- [Spec: Perch MVP](https://github.com/LouisParkin/Perch/issues/8)
- [Glossary](GLOSSARY.md)
- [Architecture decisions](docs/adr/)

## Licence

[Apache-2.0](LICENSE)
