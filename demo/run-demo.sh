#!/usr/bin/env bash
# Drives a real Perch Run for a demo: a title card before each part, and the
# prepared answer "typed" at each of Perch's decision points.
#
#   demo/run-demo.sh <project-dir>          press any key to advance
#   DEMO_AUTO=1 demo/run-demo.sh <dir>      advance on its own (for recording)
#
# Environment: PERCH (binary, default perch), DEMO_FEATURE, DEMO_PAUSE
# (seconds per card in auto mode), DEMO_TYPE_DELAY (seconds per character).
set -euo pipefail

project=${1:?usage: run-demo.sh <project-dir>}
perch=${PERCH:-perch}
feature=${DEMO_FEATURE:-add per-client rate limiting}
auto=${DEMO_AUTO:-0}
pause=${DEMO_PAUSE:-4}
delay=${DEMO_TYPE_DELAY:-0.012}

design="Use the direct client IP, with no trust in forwarded headers. Use an in-memory fixed window of 60 requests per minute per client for the existing Visit route GET /{code} only. Keep POST /links, GET /links/{code} and /health unrestricted. Return a JSON 429 error with Retry-After on excess requests; a rejected request must not count as a Visit. Start each client's window at its first request. Expire idle entries and cap tracked clients at 10000; evict expired entries first, otherwise reject a new client with 429 rather than losing a live counter. No distributed storage, authentication or new dependencies. Record Rate limit in GLOSSARY.md and an ADR explaining per-client versus global limiting and the fixed-window tradeoff. These answers settle the scope; summarize our shared understanding after writing those design records."
revision="Make the HTTP test seams explicitly cover independent client limits, Retry-After, and rejected requests not incrementing Visits. Retain the agreed scope."

bold=$'\033[1m' dim=$'\033[2m' cyan=$'\033[36m' reset=$'\033[0m'

advance() {
	if [[ $auto == 1 ]]; then sleep "$pause"; else read -rsn1 </dev/tty; fi
}

# card shows a part's title. Only the opening card clears the screen, so the
# plan table and the final report stay visible behind later cards.
card() {
	[[ ${cleared:-0} == 1 ]] || printf '\033[2J\033[H'
	cleared=1
	printf '\n  %s──────────────────────────────────────────────────────────────%s\n' "$dim" "$reset"
	printf '  %s%s%s\n' "$bold$cyan" "$1" "$reset"
	shift
	for line in "$@"; do [[ -n $line ]] && printf '  %s\n' "$line"; done
	[[ $auto == 1 ]] || printf '  %spress any key%s\n' "$dim" "$reset"
	printf '  %s──────────────────────────────────────────────────────────────%s\n\n' "$dim" "$reset"
	advance
}

typed() {
	printf '%s' "$bold"
	for ((i = 0; i < ${#1}; i++)); do printf '%s' "${1:i:1}"; sleep "$delay"; done
	printf '%s\n' "$reset"
}

work=$(mktemp -d)
trap 'rm -rf "$work"; kill "${pid:-}" 2>/dev/null || true' EXIT
mkfifo "$work/in"
log="$work/out"
: >"$log"

card "Perch" "One sentence in, a reviewed draft pull request out." \
	"Perch runs the whole Workflow — design, Spec, plan, test-first code, review, fix, PR —" \
	"sending short jobs, like Ticket ratings, to a Local model on this laptop and the rest" \
	"to Cloud models, and shows what each step cost."

card "1 · perch init" "Checks the machine: Claude Code, the pinned Skills, Cloud credentials," \
	"the managed colibri with its Local model, and measures the Tier."
(cd "$project" && "$perch" init </dev/null)
advance

card "2 · perch feature \"$feature\"" "grill: the AI reads the codebase and asks design questions." \
	"spec: it writes the Spec, takes a change request, and waits for approval."

cd "$project"
exec 3<>"$work/in"
"$perch" feature "$feature" <"$work/in" > >(tee -a "$log") 2>&1 &
pid=$!

# Each decision point, by the text of its prompt, and the answers to give.
declare -A seen=()
answer() { # kind marker
	local n
	n=$(grep -cF -- "$2" "$log" || true)
	[[ $n -gt ${seen[$1]:-0} ]] || return 1
	seen[$1]=$n
}
say() { sleep 1.5; typed "$1"; printf '%s\n' "$1" >&3; }

grills=0 specs=0 raises=0
while kill -0 "$pid" 2>/dev/null; do
	if answer grill "/approve to confirm our shared understanding"; then
		if ((grills++ == 0)); then say "$design"; else say "/approve"; fi
	elif answer spec "/approve to approve the Spec including its test seams"; then
		if ((specs++ == 0)); then say "$revision"; else say "/approve"; fi
	elif answer plan "Override a rating with"; then
		sleep 2
		card "3 · plan" "Tickets, each rated easy / medium / hard — on the Local model where it fits." \
			"Next, unattended: implement (test-first, Perch runs the tests), then review on two axes, then fix."
		say "/approve"
	elif answer budget "Answer raise <USD>"; then
		# raise sets the cap rather than adding to it, so raise once, then stop.
		if ((raises++ == 0)); then say "raise 10"; else say "stop"; fi
	elif answer unchanged "changed nothing and the tests pass"; then say "mark done"
	elif answer exhausted "Choose another attempt or stop."; then say "another attempt"
	elif answer deliver "and open a draft pull request into"; then
		sleep 2
		card "4 · deliver" "Perch shows the diff and the PR description, and waits for approval."
		say "/approve"
	elif answer retry "/approve to retry the push"; then say "/quit"
	fi
	sleep 0.5
done
status=0
wait "$pid" || status=$?

if [[ $status != 0 ]]; then
	card "Stopped" "perch exited with status $status; its message is above." \
		"Its work is kept: perch resume continues from the last Checkpoint."
	exit "$status"
fi
url=$(grep -oE 'https://github\.com/[^ ]+/pull/[0-9]+' "$log" | tail -n1 || true)
card "Done" "${url:+Draft PR: $url}" "The report above: each Stage's slot, tokens, cache share, Escalations and Cloud cost," \
	"the Local calls, and the Cloud spend they avoided."
