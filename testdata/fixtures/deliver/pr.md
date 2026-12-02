# Rate-limit Visits per client

## Summary

```diff
 GET /{code}
+  limiter.Allow(client)
+    429 with Retry-After when the window is full
   recordVisit
```

## Evidence

- **Before:** `TestIdleEntriesExpire` does not exist.
  **After:** `go test ./...` passes, including `TestIdleEntriesExpire`.

## Merge Danger

**Door:** two-way

**Blast Radius:** Visits
