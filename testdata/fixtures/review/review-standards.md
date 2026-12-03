## Standards

1. `limiter.go`: possible Primitive Obsession. The window is passed around as a
   bare `int64` of nanoseconds; a small `window` type would name the concept.
   (Judgement call: smell baseline.)
2. `limiter.go`: possible Mysterious Name. `m` holds the per-client counters;
   `counters` would say what it holds. (Judgement call: smell baseline.)

2 findings; worst: possible Primitive Obsession in `limiter.go`.
