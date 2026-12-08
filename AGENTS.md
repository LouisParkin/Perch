# Perch

Perch is a Go CLI that runs end-to-end development Workflows through headless coding agents; see `README.md`.

## Working on Perch

- **Before you change anything, read `CONTRIBUTING.md`.** It has the hard rules: never push to `main`; merge only with `scripts/land.sh` after the maintainer clears the pull request; request no reviewers; ask before spending money or publishing. It also has the development loop and the done checks, which match CI.
- **What to work on next** is in `docs/ROADMAP.md`. Update it in the pull request that changes the picture.
- **Use the domain terms** from `GLOSSARY.md` in code, tests, commits and pull requests. Respect the decisions in `docs/adr/`.

## Agent skills

### Issue tracker

Issues live in GitHub Issues for LouisParkin/Perch (via `gh`). See `docs/agents/issue-tracker.md`.

### Triage labels

Default five-role vocabulary: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: root `GLOSSARY.md` + `docs/adr/`. See `docs/agents/domain.md`.

### Workflow candidates

Building Perch is dogfooding: when you carry out a multi-step development workflow by hand that a Perch Workflow or Stage could run, capture it as a workflow candidate. See `docs/agents/workflow-candidates.md`.
