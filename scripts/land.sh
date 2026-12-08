#!/usr/bin/env bash
# Land a pull request the maintainer has cleared.
# Usage: scripts/land.sh <pr-number> <worktree-path>
# The worktree must have the PR's branch checked out.
set -u
if [ $# -ne 2 ]; then
	echo "usage: $0 <pr-number> <worktree-path>" >&2
	exit 64
fi
n=$1
w=$(cd "$2" && pwd) || exit 1
cd "$w" || exit 1
export GOCACHE=$(go env GOCACHE) GOMODCACHE=$(go env GOMODCACHE) GOPATH=$(go env GOPATH)
empty=$(mktemp -d)
log=$(mktemp -d)

gh pr edit "$n" --base main >/dev/null 2>&1 || { echo "#$n retarget failed"; exit 1; }
git pull -q --ff-only && git fetch -q || exit 1
if ! git merge -q --no-edit origin/main >"$log/merge" 2>&1; then
	echo "#$n CONFLICT: $(git diff --name-only --diff-filter=U | tr '\n' ' ')"
	exit 2
fi
# The same checks as the Test workflow, with an empty HOME so tests can't read the developer's config.
if ! out=$(HOME=$empty XDG_CONFIG_HOME=$empty GOTOOLCHAIN=local go test -race -count=1 ./... 2>&1); then
	echo "#$n TESTS FAILED"
	echo "$out" | grep -E -- '--- FAIL|_test.go:[0-9]+|^FAIL' | head -10
	exit 3
fi
GOTOOLCHAIN=local go vet ./... || exit 3
test -z "$(gofmt -l .)" || { echo "#$n gofmt"; exit 3; }
GOTOOLCHAIN=local go mod tidy -diff >/dev/null || { echo "#$n go mod tidy"; exit 3; }
if git grep -n -E '^(<<<<<<<|>>>>>>>|\|\|\|\|\|\|\|) ' -- . >"$log/markers"; then
	echo "#$n CONFLICT MARKERS LEFT:"
	cat "$log/markers"
	exit 4
fi
git push -q || exit 1
# The push starts a new CI run, and the required "test" check must pass on it before GitHub allows the merge.
sleep 10
gh pr checks "$n" --watch --required --fail-fast >"$log/checks" 2>&1 || { echo "#$n CI FAILED"; tail -5 "$log/checks"; exit 5; }
gh pr merge "$n" --merge >"$log/merge-pr" 2>&1
echo "#$n $(gh pr view "$n" --json state -q .state 2>/dev/null) $(grep -i 'conflict\|error' "$log/merge-pr" | head -1)"
