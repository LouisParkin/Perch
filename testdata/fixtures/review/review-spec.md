# Review: Spec axis

Fixed point: `e67efce8c114873c5f0afe784582fe5aade5e627` (plan Checkpoint). Diff: `git diff e67efce...HEAD`, commits implement/01–03.
Spec: `.scratch/add-per-client-rate-limiting/spec.md`.

The Standards axis is out of scope for this run; a separate run covers it.

## Spec

The diff implements the Spec faithfully. I found no missing behaviour, no wrong behaviour and no scope creep in the production code. The only gap is one assertion missing from the tests.

### (a) Missing or partial requirements

1. **Refused requests are not checked for a missing `Location` in the Visit-count test (test gap, minor).**
   Spec, Core seam 3: "One Client makes 60 GET requests to a Link, then 10 more. The 10 extra requests all get `429` and include no `Location` header."
   `TestRefusedRequestsAreNotVisits` sends the 10 extra requests: request 61 inside `useUpBudget`, then 9 more. It checks only the status. It never asserts that `Location` is empty. `TestARefusedRequestIsAJSONError` and `TestANewClientIsRefusedWhenTheTableIsFull` each check one refused request for no `Location`, so the behaviour is partly covered. The scenario the Spec describes is not fully asserted, though. Fix: in that loop, also assert `rec.Header().Get("Location") == ""`.

### (b) Behaviour not asked for (scope creep)

None. The exported `Option` type and `WithClock` together are the single clock option the Spec asks for in "Clock seam". The limit (60), window (1 minute) and cap (10,000) are unexported constants and cannot be configured, as the Spec requires. The diff adds no background goroutine, no forwarding-header handling and no `X-RateLimit-*` headers.

### (c) Implemented but looks wrong

None found. I checked these points against the Spec:

- **Client identity**: `clientOf` uses the `SplitHostPort` host and falls back to the whole `RemoteAddr`. It never reads headers. This matches "Client identity".
- **Scope**: the check is the first step inside `visit`, under the lock and before the Link lookup. Unknown Codes and `HEAD` therefore count, and no other route calls `allow`. This matches "Scope".
- **Fixed window**: a new window starts when the Client is untracked or `now >= start+1m`. The count goes up only when it is below 60. Refusals do not increase it. This matches "Fixed window per Client".
- **Refusal response**: it goes through `writeError` with `429` and "too many requests". `Retry-After` is the seconds left, rounded up, with a minimum of 1, set before the body is written. The handler returns before the Link is touched. This matches "Refusal response".
- **Capacity**: the sweep runs only for an untracked Client when the table is full. It removes expired entries. If the table is still full, it refuses with the earliest window end. A tracked Client, including one whose window has expired, skips the sweep and is never refused for capacity. This matches "Capacity" and user story 19.
- **Concurrency**: the check and the Visit update share one critical section under `s.mu`, and a refused request returns before the update. This matches "Concurrency".
- **Clock seam**: `NewHandler(opts ...Option)` defaults to `time.Now`, so existing `NewHandler()` calls are unchanged, and `run`/`main` are not touched.
- **Tests**: there is a test for every Core and Supporting seam, including the Retry-After values 60, 31 and 1, the 20 s offset between Clients (40 vs 60), rollover anchored at the first request, the 10,000-Client cap, Retry-After at capacity (40), a tracked Client served while the table is full, eviction, unrestricted routes (404/405), and the concurrent exactly-60 test. They use only `RemoteAddr` and external HTTP behaviour, and the names follow the Client and Rate Limit terms.

Summary: Spec axis has 1 finding, a minor test gap (no `Location` assertion on the 10 extra refused requests in the Visit-count test).
