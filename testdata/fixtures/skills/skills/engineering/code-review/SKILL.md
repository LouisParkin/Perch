---
name: code-review
description: "Fixture of the pinned code-review Skill: only the sections Perch reads."
---

Two-axis review of the diff between `HEAD` and a fixed point.

## Process

### 3. Identify the standards sources

Search the repo for every file that documents how code should be written.

On top of whatever the repo documents, the Standards axis always carries the **smell baseline** below. Two rules bind it:

- **The repo overrides.** A documented repo standard always wins.
- **Always a judgement call.** Each smell is a labelled heuristic ("possible Feature Envy"), never a hard violation.

- **Mysterious Name**: a name that hides what the fixture holds. → rename it.
- **Duplicated Code**: the same fixture shape in two hunks. → extract it.

### 4. Spawn both sub-agents in parallel

**Standards sub-agent prompt** should include:

- The diff command and commit list.
- The brief: "Report fixture Standards findings: cite the standard (file + the rule) for each violation and name each baseline smell. Under 400 words."

**Spec sub-agent prompt** should include:

- The brief: "Report fixture Spec findings."
