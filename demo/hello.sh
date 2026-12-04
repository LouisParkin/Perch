# shellcheck shell=bash disable=SC2034
# From scratch: build a hello-world HTTP service in LouisParkin/perch-hello,
# which starts with only a go.mod, an empty main.go and a one-line README.
feature="build a hello-world HTTP service that greets people by name"
intro_title="perch-hello"
intro=(
	"An empty Go project: a go.mod, a main.go with an empty main(), a one-line README."
	"No code, no tests, no design docs yet."
	""
	"The feature: a hello-world HTTP service that greets people by name."
	"Perch designs it with you, writes the Spec and Tickets, builds it test-first,"
	"reviews and fixes it, and opens a draft pull request."
)
design="Use the Go standard library only. GET /hello?name=<name> returns 200 with JSON {\"greeting\": \"Hello, <name>!\"}; with no name or an empty one it greets the world: {\"greeting\": \"Hello, world!\"}. Trim spaces from the name; a name longer than 100 characters is 400 with {\"error\": \"name too long\"}. Any other method on /hello is 405. GET /health returns {\"status\": \"ok\"}. main serves on the address in ADDR, defaulting to :8080. Test through the handler with net/http/httptest; no tests of unexported functions. Record Greeting and Name in GLOSSARY.md and an ADR choosing JSON responses over plain text. These answers settle the scope; summarize our shared understanding after writing those design records."
revision="Make the test seams explicitly cover the default greeting, the 100-character limit, and the 405 for other methods. Retain the agreed scope."
