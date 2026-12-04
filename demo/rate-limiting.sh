# shellcheck shell=bash disable=SC2034
# The default scenario: add rate limiting to LouisParkin/perch-demo-api.
feature="add per-client rate limiting"
intro_title="perch-demo-api"
intro=(
	"A small Go link shortener called Shortlinks, with tests, a GLOSSARY.md and an ADR."
	""
	"  POST /links          create a short Code for a long URL"
	"  GET  /{code}         redirect to the URL and count a Visit"
	"  GET  /links/{code}   a Link's Target and Visit count"
	"  GET  /health         health check"
	""
	"The feature: per-client rate limiting, so one client can't flood the service."
	"Perch works on its own branch and ends with a draft pull request; main is never touched."
)
design="Use the direct client IP, with no trust in forwarded headers. Use an in-memory fixed window of 60 requests per minute per client for the existing Visit route GET /{code} only. Keep POST /links, GET /links/{code} and /health unrestricted. Return a JSON 429 error with Retry-After on excess requests; a rejected request must not count as a Visit. Start each client's window at its first request. Expire idle entries and cap tracked clients at 10000; evict expired entries first, otherwise reject a new client with 429 rather than losing a live counter. No distributed storage, authentication or new dependencies. Record Rate limit in GLOSSARY.md and an ADR explaining per-client versus global limiting and the fixed-window tradeoff. These answers settle the scope; summarize our shared understanding after writing those design records."
revision="Make the HTTP test seams explicitly cover independent client limits, Retry-After, and rejected requests not incrementing Visits. Retain the agreed scope."
