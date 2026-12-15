# Contributing to Perch

This is how Perch is developed. It is written for the maintainer and for the AI coding agent working on the maintainer's behalf, and it doesn't depend on which agent that is. What to work on next is in [docs/ROADMAP.md](docs/ROADMAP.md). Product behaviour is in the [README](README.md), the terms in [GLOSSARY.md](GLOSSARY.md), and the decisions in [docs/adr/](docs/adr/).

## Roles

- **Maintainer** (LouisParkin) chooses every new interface and any behaviour change, runs the code reviews, clears merges, and approves anything that spends money or publishes.
- **Implementing agent** implements tickets, opens pull requests, fixes review findings, and lands a pull request once the maintainer has cleared it.
- **Reviewer:** Copilot CLI, run by the maintainer. Its reviews appear on the pull request under the maintainer's own account, usually headed "Independent review (Copilot CLI)", and are pinned to a head commit. Never request a reviewer on a pull request. That includes GitHub's Copilot reviewer bot (`copilot-pull-request-reviewer[bot]`). If a bot review arrives anyway, check its findings and answer them.

## Hard rules

- **Never push to `main`.** Every change goes branch → pull request → review → merge. Branch protection on `main` requires a pull request and the passing `test` check (the Test workflow), resolved conversations, and applies to admins. Force pushes and deletion are off. It requires 0 approvals, because every pull request is authored by the maintainer's account.
- **Merge only when the maintainer has cleared the pull request.** A pasted Copilot verdict of "ready", pinned to the current head, counts. Merge with `scripts/land.sh`, never with a hand-run `gh pr merge` or a push to `main`.
- **Don't close issues by hand** when a pull request fixes them. Put `Closes #N` in the pull request body and let the merge close them.
- **Ask before spending or publishing.** Paid Cloud calls, including the live check; release tags; pushes to the demo repositories; closing issues as duplicates or out of scope. Each of these needs the maintainer's explicit go-ahead for that specific action. Approval in one context doesn't carry over to the next.
- **Behaviour-changing decisions go to the maintainer** as numbered questions, each with a recommendation. "yes to all" accepts every recommendation.
- **Never put secrets in prompts, files, logs or pull requests.** Refer to credentials by their environment variable or profile name. This repository is public: keep out private network addresses and cloud account IDs, and record model ARNs only as redacted placeholders.
- **Commits:** a short one-line subject, optionally a one-line body, and no `Co-Authored-By` or other agent trailers. The full explanation belongs in the pull request body.
- **Comments in code:** only for non-obvious business logic, constraints, workarounds and security or performance considerations. No narration.

## The loop

1. **Pick the work.** Take the next item in [docs/ROADMAP.md](docs/ROADMAP.md). A ticket is startable when it is labelled `ready-for-agent` and has no open blockers ([docs/agents/issue-tracker.md](docs/agents/issue-tracker.md)). Labels are explained in [docs/agents/triage-labels.md](docs/agents/triage-labels.md).
2. **Design it twice before any new module or interface.** Produce three designs under different constraints: the smallest interface (1–3 entry points), the simplest common caller, and ports and adapters for dependencies that cross the seam. Compare them on depth, locality and where the seam sits, using the vocabulary of the `codebase-design` Skill. Recommend one, then let the maintainer choose it in a grilling round. Bug fixes and small changes inside an existing interface skip this step.
3. **Work in its own worktree**, branched from `origin/main`, beside the main clone:

   ```sh
   git fetch origin
   git worktree add -b <fix|feat|docs>/<topic> ../perch-<topic> origin/main
   ```

   Independent tickets that touch different files can run in parallel, each in its own worktree.
4. **Build it test-first.**
   - Write a failing test for each fix or behaviour first, and see it fail for the expected reason before making it pass.
   - Change no behaviour beyond what the ticket names.
   - Replace tests that cover the same thing; don't layer new tests on top of them.
   - Entry-point tests use real temporary git repositories and scripted adapters. See [Development](README.md#development).
5. **Run the done checks**. They are the same as CI:

   ```sh
   empty=$(mktemp -d)
   HOME=$empty XDG_CONFIG_HOME=$empty GOTOOLCHAIN=local go test -race -count=1 ./...
   go vet ./...
   test -z "$(gofmt -l .)"
   go mod tidy -diff
   ```

   Run them in the foreground. The race suite takes about 3 minutes. If you wait for tests from another process, don't use `pgrep -f "go test"`: the waiting shell's own command line matches it, so the wait never ends.
6. **Open the pull request** with `gh pr create`, using the body template in [.github/pull_request_template.md](.github/pull_request_template.md):
   - **Summary:** the smallest view that makes the key point, such as pseudocode, a call tree, a file tree, a Mermaid diagram or a diff sketch, in glossary terms.
   - **Evidence:** the failing and then passing test.
   - **Merge Danger:** a one-way or two-way door, and the blast radius.

   Include `Closes #N` and request no reviewers. If you filed or extended workflow candidates, add a `Workflow candidates` line (see [docs/agents/workflow-candidates.md](docs/agents/workflow-candidates.md)). Write any example `@login` inside backticks, so the pull request notifies no one.
7. **Review.** The maintainer runs Copilot CLI and pastes its verdict. Fix blocking findings on the same pull request and push. Carry non-blocking notes into the next ticket's brief, or into a small follow-up pull request or issue. When the maintainer asks you to review something, post your findings on the pull request with `gh pr review <n> --comment --body-file <file>` as part of that review.
8. **Land it** once the maintainer has cleared it:

   ```sh
   scripts/land.sh <pr-number> ../perch-<topic>
   ```

   The script:
   - retargets the pull request to `main`;
   - merges `origin/main` into the branch;
   - runs the done checks and guards against leftover conflict markers;
   - pushes, waits for the required `test` check on the new head, and merges with a merge commit.

   It exits non-zero and names the problem on a conflict (exit 2), failing checks (3), leftover conflict markers (4), failed CI (5), a worktree that is not the PR's branch at the PR's head (6), or a failed merge (7). Resolve the problem and run it again.
9. **Clean up.** Run `git worktree remove ../perch-<topic>` and `git branch -D <branch>`.

## Skills the loop uses

The loop names these Skills from mattpocock/skills: `codebase-design` (its `DESIGN-IT-TWICE.md`), `grilling`, `domain-modeling`, `tdd`, `code-review`, `triage`, `to-spec`, `to-tickets`, `research` and `prototype`. Perch pins the LouisParkin/skills fork of them (ADR-0001). Each Skill is a plain Markdown `SKILL.md`, so it works even in an agent environment that doesn't load Skills: read the file and follow it.

- **Environments that support Agent Skills:** install a clone of LouisParkin/skills where the environment looks for Skills. For example, the Grok Build CLI (formerly Cursor's CLI) documents discovering Skills in `~/.agents/skills/` ([docs](https://docs.grok.com/build/features/skills-plugins-marketplaces)).
- **The `pr` Skill:** its template is already in `.github/pull_request_template.md`, so it isn't needed.

## Dogfooding

Building Perch is dogfooding. When you carry out by hand a multi-step development workflow that a Perch Workflow or Stage could run, capture it as a workflow candidate. See [docs/agents/workflow-candidates.md](docs/agents/workflow-candidates.md).

## The paid live check

`TestLiveFeatureEndToEnd` runs a real Run against real Cloud models. The [README](README.md#live-end-to-end-check) has the command and what it checks. Practical notes:

- Run it only with the maintainer's go-ahead for that run. It costs about $2–3 and takes about 15 minutes with `PERCH_LIVE_LOCAL=1` on a light-Tier laptop.
- `PERCH_LIVE_SKILLS` must be a **git clone** of LouisParkin/skills checked out at the pinned commit `255351f0a1d3a3a1b6fcf87200c1110f5e8c5777`. The copy `perch init` installs under `~/.local/share/perch/skills/` isn't a git checkout, and the test rejects it.
- The slots need exact model ids. On Bedrock that means application inference-profile ARNs, set through `PERCH_LIVE_MODEL`, `PERCH_LIVE_WORKHORSE_MODEL` and `PERCH_LIVE_FAST_MODEL`, with `AWS_PROFILE` naming a profile whose configured region serves them. The test writes its own config with `auth = "bedrock"` and no region, and the child process doesn't inherit `AWS_REGION`. Running it against another Provider means changing the test first.
- The last pass was on v0.2.0 (main `cb51ec8`, 2026-12-14), with `PERCH_LIVE_LOCAL=1` on a light-Tier laptop: 1047 s, $2.20 at list prices, and one expected Escalation (a Ticket rating on the Local model hit its deadline and went to the fast slot).
- A Skills or colibri pin bump needs a passing live check first (ADR-0004). The Cursor counterpart is `TestLiveCursorFeatureEndToEnd` (`PERCH_LIVE_CURSOR=1` plus capture/models; see the README).

## Releases

1. Releases are cut from `main` after a passing live check, and only with the maintainer's go-ahead.
2. Tag and push:

   ```sh
   git fetch origin
   git tag -a vX.Y.Z -m vX.Y.Z origin/main
   git push origin vX.Y.Z
   ```

3. The Release workflow runs the tests and goreleaser. Goreleaser publishes linux amd64 and arm64 archives and a commit changelog.
4. Put the hand-written notes above goreleaser's changelog:

   ```sh
   gh release view vX.Y.Z --json body --jq .body > changelog.md
   cat notes.md changelog.md > body.md
   gh release edit vX.Y.Z --notes-file body.md
   ```

   The notes have these sections: **Safety**, **Behaviour changes**, **Known issues** and **Internals**. Keep a running list of notes owed under "Release notes owed" in [docs/ROADMAP.md](docs/ROADMAP.md) as pull requests land.

## Maintainer-only state outside the repository

- **Branch protection on `main`** (see Hard rules).
- **The machine config**, `~/.config/perch/config.toml`, with its Cloud credentials (an API-key environment variable or an AWS profile). Never commit it.
- **The forks Perch pins** (ADR-0001):
  - LouisParkin/skills, pinned at `255351f`;
  - LouisParkin/colibri, with release mirrors created as described in the README.
- **The live check's demo repository**, LouisParkin/perch-demo-api, pinned in the test at `01eba20`.
