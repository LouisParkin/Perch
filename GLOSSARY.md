# Perch

Perch is a CLI that runs end-to-end software development Workflows on a developer's Project, spreading the model work between Local models and Cloud models so the developer never deals with the underlying tools.

## Language

**Perch**:
The tool itself. Never the developer's **Project**.

**Project**:
The developer's repository that **Perch** works on.
_Avoid_: target, workspace

**Workflow**:
What a single `perch` command runs, made of an ordered sequence of **Stages**. `perch feature` is the one Workflow today; `bootstrap` and `review` are planned.
_Avoid_: pipeline, recipe, job

**Stage**:
One step of a **Workflow**, such as grill, spec, implement or review.
_Avoid_: step, phase, task

**Skill**:
An upstream prompt package that a **Stage** uses. Never exposed to the developer.
_Avoid_: plugin, prompt

**Spec**:
The approved written description of one feature, produced in the spec **Stage**, from which **Tickets** are derived.
_Avoid_: PRD, plan, design doc

**Ticket**:
An atomic unit of work derived from a **Spec** and carried out during the implement **Stage**. When kept in an issue tracker, a Ticket is stored as an issue; "issue" only ever names that storage.
_Avoid_: issue, story, subtask

**Run**:
One execution of a **Workflow** for one feature on a **Project**, resumable until it completes.
_Avoid_: session, execution, job

**Checkpoint**:
A commit on a **Run**'s branch marking a **Stage** or **Ticket** complete. A **Run** resumes from its latest Checkpoint.
_Avoid_: savepoint, snapshot, milestone

**Attempt**:
One execution of a **Ticket** at one routing level. Failed Attempts count towards **Escalation**.
_Avoid_: try, retry

**Escalation**:
Moving a call or **Ticket** from a **Local model** to a **Cloud slot**, or to a higher **Cloud slot**, after its output fails a check. An **Attempt** stopped by the spending cap is not a failure and does not escalate. Choosing a **Cloud slot** up front because no **Local model** is available is routing, not Escalation.
_Avoid_: fallback, retry, upgrade

**Router**:
The decision that sends each call in a **Run** to the **Local model** or a **Cloud slot**, from the **Stage**, the **Tier**, the **Ticket**'s rated difficulty, which model the **Local endpoint** serves, whether the call fits the time budget and the endpoint's context, and whether the **Local endpoint** is available.
_Avoid_: dispatcher, scheduler

**Ledger**:
A **Run**'s record of its calls, their usage and Cloud cost, and its **Escalations**, from which the **Run**'s report is made.
_Avoid_: accounting, tally, usage log

**Lease**:
A **Run**'s use of the **Local endpoint**, valid only while the endpoint serves the model measured for the **Run**'s **Tier**.
_Avoid_: session, connection

**Question log**:
The questions a **Run** asks the developer and the answers it receives, each recorded before the **Run** waits or continues.
_Avoid_: Q&A log, dialogue, transcript

**Refusal**:
A model's statement, ending an **Attempt**, that the **Ticket** is beyond the **Local model** or **Cloud slot** it was routed to.
_Avoid_: decline, self-escalation

**Forge**:
The service hosting the **Project**'s shared repository and its pull requests, where a **Run** ends in a draft pull request.
_Avoid_: host, remote, code host

## Models

**Local model**:
A model answered on hardware the developer controls: their own machine or one on their local network.
_Avoid_: offline model, small model

**Local slot**:
A role a **Local model** fills (general or coder), so routing is stated in slots rather than model names.
_Avoid_: Local role

**Local endpoint**:
The address **Perch** sends **Local model** calls to: either managed, started and stopped by **Perch** on the developer's machine, or external, one the developer points **Perch** at and runs themselves.
_Avoid_: server, backend, colibri URL

**Tier**:
The measured capability of a **Local endpoint** (cloud-only, light or full), which decides what work **Local models** may take.
_Avoid_: hardware tier, routing tier, level

**Cloud model**:
A model answered by a hosted provider such as Anthropic or OpenAI. Today Perch supports only Anthropic's models, through an Anthropic API key or AWS Bedrock.
_Avoid_: online model, big model

**Provider**:
A company whose **Cloud models** fill the **Cloud slots**, such as Anthropic, OpenAI or xAI. How the developer reaches a Provider (API key, Bedrock, Vertex) is configuration, not a separate concept; `cloud.auth` accepts `api-key` and `bedrock` today.
_Avoid_: vendor, backend

**Cloud slot**:
A role a **Cloud model** fills (frontier, workhorse or fast), so routing is stated in slots rather than vendor model names.
_Avoid_: model size, model class
