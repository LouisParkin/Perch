# Workflow candidates

Building Perch is dogfooding. A **workflow candidate** is a multi-step development workflow an agent or developer carried out by hand while building Perch, which a Perch Workflow or Stage could run for its users. Capturing it while the evidence is fresh is how these observations reach the engineering plan.

## Capture

1. **Search for it.** Look in the Workflow backlog (`gh issue list --search '"Workflow: perch" in:title' --state all`) and the existing candidates (`gh issue list --label workflow-candidate --state all`).
2. **Extend or file.**
   - If an issue already covers it, add a comment with the new trigger and evidence.
   - Otherwise, file an issue titled `Workflow candidate: <name>` with the labels `enhancement`, `needs-triage` and `workflow-candidate`, and these sections:
     - **Trigger**: what you were doing when it came up.
     - **Manual steps**: the steps you actually took, in order.
     - **Skills and tools**: the upstream Skills, CLIs and APIs involved.
     - **Evidence**: links to the PRs, review threads, commits or Tickets where it happened.
     - **Fits**: the backlog Workflow it extends, the Stage it belongs in, or why it is a new Workflow.
3. **Link it from your PR.** Add a `Workflow candidates` line to the PR description naming the issues you filed or extended.

The step is complete when the candidate's issue exists or has been extended, and the PR that surfaced it links to it.

## Triage

Triage is the maintainer's step; an agent's part ends at capture. Candidates enter as `needs-triage`, and at Ticket boundaries the maintainer moves them through the triage state machine with the `triage` Skill from mattpocock/skills (Perch pins its fork, LouisParkin/skills; see ADR-0001). An accepted candidate joins the Workflow backlog or is folded into an existing Workflow or Stage. A rejected one is closed, with its reasoning recorded in `.out-of-scope/` at the repository root, created with the first rejection, so it is not proposed again.
