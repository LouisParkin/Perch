# Fork upstream tools and fetch a pinned ref at setup

Perch depends on mattpocock/skills (MIT) and JustVugg/colibri (Apache-2.0) but does not vendor, package, or maintain their code. We forked both (LouisParkin/skills, LouisParkin/colibri), and Perch fetches what it needs from the forks at a pinned tag or commit during setup. The forks guarantee availability if upstream is deleted, archived, or relicensed (already-released versions stay under their original licences); pinning means upstream changes reach users only after we sync the fork, review the diff, and bump the pin.

## Consequences

- Skills are prompts executed with agent tool permissions, so an unreviewed upstream change is a prompt-injection path to every Perch user; never fetch a moving branch head.
- Fetched content must keep its LICENSE (and colibri's NOTICE) alongside it.
- Model weights colibri downloads carry their own licences, independent of colibri's.
- colibri's own setup downloads prebuilt engines from upstream JustVugg/colibri releases (the URL is hard-coded). Perch instead mirrors the pinned upstream release archives, unchanged, as releases on LouisParkin/colibri and verifies their SHA256 before use; it builds from the fork's source only when no prebuilt archive suits the machine.
- `perch init` fetches the Skills as GitHub's archive of the pinned commit and accepts it only if both the archive's SHA256 and the commit id in its pax header match the pin. GitHub does not guarantee archive bytes stay identical forever; if they change, init fails closed and the pin's SHA256 must be re-verified and bumped, rather than the check being relaxed.
- Exception: Claude Code is proprietary and cannot be forked or mirrored. `perch init` installs it with Anthropic's official installer when missing, Perch declares the Claude Code versions it has verified and accepts later patch releases on the same major.minor line in good faith, and every run validates the `stream-json` startup output, failing with a clear error on an incompatible version rather than pinning it (Claude Code self-updates, so an exact-version list would stop Perch until its next release).

Amendment (#98, 2026-12-09): the Cursor SDK bridge (`cursor/sdk-bridge`, MIT) is meant to follow the same mirror pattern as colibri: exact release archives on LouisParkin/sdk-bridge, SHA256-verified, never a floating tag. Unlike Claude Code, the bridge does not self-update, so a semver range buys nothing.

Amendment (#98, 2026-12-09): LouisParkin/sdk-bridge is not published yet, so Perch currently downloads the pinned tag from upstream `cursor/sdk-bridge` and verifies the same SHA256 digests. The install record names that upstream source. Move the pin URL to the LouisParkin mirror when it serves unchanged archives.
