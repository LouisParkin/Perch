# Review: Standards axis

Fixed point: `e67efce8c114873c5f0afe784582fe5aade5e627` (plan Checkpoint). Diff: `git diff e67efce8c114873c5f0afe784582fe5aade5e627...HEAD`, reviewed from the diff in the prompt.

Standards sources read: `AGENTS.md` (Coding standards), `GLOSSARY.md`, `docs/adr/0001-in-memory-store.md`, `docs/adr/0002-per-client-fixed-window-rate-limit.md`. Smell baseline applied as judgement calls. No sub-agents were used.

## Standards

### Hard violations

None found by reading the diff.

- Standard library only: the new imports (`net`, `strconv`, `time`, `sync/atomic`, `fmt`) are all stdlib.
- Glossary terms: `Client`, `Rate Limit`, `Visit`, `Code` are used in identifiers and test names. No banned synonyms (`throttle`, `quota`, `user`, `caller`, `visitor`) appear.
- Errors: the refusal goes through the existing `writeError`, giving `{"error": "too many requests"}` with status 429.
- Shared state: `allow` is only called under `s.mu` (`handler.go`, `visit`), and its doc comment states the requirement. No pointers into the store leave the lock.
- Tests: they go through `shortlinks.NewHandler` with `httptest`. No unexported functions are tested directly.
- `go vet ./...` and `go test -race ./...` were **not run**. The Bash tool was denied in this session, so this is unverified. `go.mod` declares `go 1.23`, which covers the `max` builtin and `range` over int used in the diff.

### Judgement calls (baseline smells and term drift)

1. **Duplicated Code (tests).** `TestARefusedRequestIsAJSONError` and `TestANewClientIsRefusedWhenTheTableIsFull` both repeat the same block: the `Content-Type` check, the empty `Location` check, and the `error == "too many requests"` check. `retryAfter` already exists as a helper for the 429 check. Consider one helper that asserts the whole refusal shape.
2. **Duplicated Code (tests).** The `send` closure in `TestForwardingHeadersDoNotChangeTheClient` repeats `doFrom` and differs only in the two forwarding headers. Extending `doFrom` with a headers argument, or adding a small variant, would remove the copy.
3. **Mysterious Name.** In `allow`, `earliest` holds a window *end* time, not a start, and the sentinel `now.Add(rateLimitWindow)` makes that harder to read. `earliestEnd` says what it holds. In `TestRetryAfterDependsOnTheClientsOwnWindow`, the locals `a` and `b` could be `retryAfterA` and `retryAfterB`.
4. **Primitive Obsession.** `Client` is a glossary term, but it travels as a bare `string` through `clientOf`, `allow(client string, ...)`, and the `clients` map key. A small named type would tie the code to the glossary term. This is optional, since the code is small.
5. **Divergent Change (module).** `handler.go` now holds routing, the link store, and rate-limit policy (`clientWindow`, `allow`, `secondsUntil`, `clientOf`, `maxClients`). Moving the policy into a sibling file in the same package would separate the reasons for change. Optional.
6. **Term drift against ADR 0002 and the Rate Limit definition (cross-axis).** `GLOSSARY.md` defines the Rate Limit as a limit on requests "to follow Codes", and ADR 0002 says "Following a Code (`GET /{code}`)". The code counts every request that reaches the route, including `HEAD` requests and `GET`s for unknown Codes. `TestHeadAndUnknownCodesUseUpTheRateLimit` asserts this. The wording and the behaviour disagree. This is a question of whether the behaviour is right, so the Spec run should decide it. Once decided, either the glossary and ADR wording or the code should change.

### Not flagged

- `Option` and `WithClock` are an exported API. They exist for the time-based window tests, so they are not speculative generality.
- `clientOf` and `secondsUntil` are small, single-purpose functions with accurate comments.

## Summary

Hard standards violations: 0. Judgement findings: 6 (two of them test duplication, one naming, one optional type, one optional file split, one term drift to resolve with the Spec run). Verification gap: `go vet` and `go test -race` were not run.
