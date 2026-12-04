# Add per-Client Rate Limit to the Visit route

## Summary

Following a **Code** (`GET /{code}`, and `HEAD`) is now limited per **Client**: at most 60 requests in a fixed one-minute window that starts at the Client's first request. The Client is the host of the direct remote address. Forwarding headers are ignored. Refused requests get `429` with a JSON error and `Retry-After`, and they are not redirected and not counted as **Visits**.

```text
GET /{code}  (visit)
  allow(clientOf(r), now)        // mutex held
    refused -> 429, Retry-After, JSON error   (no Link lookup, no Visit)
  lookup Link
    found   -> Visit++, 302 to Target
    missing -> 404
```

Everything else is unchanged: `POST /links`, `GET /links/{code}`, `GET /health` and unmatched routes never call the limiter.

Other changes:

- `internal/shortlinks/handler.go`: `clientWindow` and `clients` map on `server`, `allow` and `secondsUntil`, a 10,000-Client cap that evicts expired windows before refusing a new Client, and a variadic `NewHandler(opts ...Option)` with `WithClock` as the only option. `NewHandler()` callers, including `run` and `main`, are unaffected.
- `internal/shortlinks/handler_test.go`: black-box tests through `httptest` that set the Client via `RemoteAddr` and use an injected clock for rollover, `Retry-After` and the cap.
- `GLOSSARY.md`: new **Client** and **Rate Limit** terms, and **Visit** now excludes refused requests.
- `docs/adr/0002-per-client-fixed-window-rate-limit.md`: records the fixed-window and per-Client decision and its accepted tradeoffs.

## Evidence

- **Before:** no per-Client limit. Any Client can follow a Code indefinitely, and every redirect counts as a Visit.
  **After:** the new tests in `handler_test.go` cover the behaviour. Each Client gets exactly 60 `302`s and then `429`, with `Retry-After`, a JSON body and no Visit added. Ports and forwarding headers do not change the Client. IPv6 is separate from IPv4. `HEAD` and unknown Codes count. Other routes are unaffected. The cap refuses only new Clients when the table is full. A concurrent test checks that exactly 60 of many simultaneous requests are redirected under `-race`.

- I did not capture a `go test -race ./...` or `go vet ./...` run in this description. AGENTS.md makes both the gate, so the output should be attached before merge.

## Merge Danger

**Door:** two-way. The change is additive and sits in front of one route. Reverting the commit removes the limit and restores the previous behaviour. Limiter state lives only in memory, so nothing persists and nothing needs migrating.

**Blast Radius:** Visit route only.

- Any Client that goes over 60 requests a minute in a window now gets `429` where it used to get `302`. Legitimate high-volume clients behind a shared NAT or proxy will share one budget and may hit this sooner.
- Visit counts for Links will drop for abusive traffic. This is intended, but dashboards that compare Visits before and after the merge will show a step change.
- Memory is bounded at 10,000 tracked Clients. Counters reset on process restart, so a restart briefly lifts the limit.
- Link creation and Link reads are unaffected. Health checks are unaffected.
