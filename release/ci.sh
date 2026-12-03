#!/usr/bin/env bash
# Every check, one entry point for a developer machine, the verification host and any CI.
#
#   release/ci.sh <lane>...
#
# Lanes: server (go build, go vet and every Go test in server/), all (the same, for now).
# A test that was not executed is not a passing test: the server lane fails when any Go test did not run (go test -json reports it
# with the action "skip"). No FM6 test needs a database, so none is started.
# ENCORE_RESULTS_DIR (an absolute folder) collects server.gotest.jsonl (the go test -json stream) and summary.tsv (one line per step:
# step, pass|FAIL, seconds, reason). The exit status is the same with or without it.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

lanes=()
for a in "$@"; do
    case "$a" in
        server) lanes+=("$a") ;;
        all) lanes+=(server) ;;
        -h|--help) sed -n "2,10p" "$root/release/ci.sh"; exit 0 ;;
        *) echo "unknown lane or option: $a" >&2; exit 2 ;;
    esac
done
[ ${#lanes[@]} -gt 0 ] || { sed -n "2,10p" "$root/release/ci.sh" >&2; exit 2; }

if [ -n "${ENCORE_RESULTS_DIR:-}" ]; then
    case "$ENCORE_RESULTS_DIR" in
        /*|[A-Za-z]:*) ;;   # a path or a drive letter (Git Bash on Windows)
        *) echo "ENCORE_RESULTS_DIR must be an absolute path: $ENCORE_RESULTS_DIR" >&2; exit 2 ;;
    esac
    mkdir -p "$ENCORE_RESULTS_DIR"
fi

started=$(date +%s)
notes=$(mktemp)
trap 'rm -f "$notes"' EXIT

note() {   # note <step> <pass|FAIL> <seconds> [reason]
    local reason=${4:-}
    reason=${reason//[$'\t\r\n']/ }
    printf '%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$reason" >> "$notes"
    [ -z "${ENCORE_RESULTS_DIR:-}" ] || printf '%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$reason" >> "$ENCORE_RESULTS_DIR/summary.tsv"
}

run() {   # run <name> <command...>: time it and remember the result
    local name=$1 t0 rc
    shift
    t0=$(date +%s)
    [ -z "${GITHUB_ACTIONS:-}" ] || echo "::group::$name"
    set +e
    "$@"
    rc=$?
    set -e
    [ -z "${GITHUB_ACTIONS:-}" ] || echo "::endgroup::"
    if [ $rc = 0 ]; then note "$name" pass $(( $(date +%s) - t0 )); else note "$name" FAIL $(( $(date +%s) - t0 )) "exit $rc"; fi
}

server_build_vet() { ( cd server && go build ./... && go vet ./... ); }

server_test() {   # go test -json over server/: the stream is kept as a result and shown as the text go test prints; a test that did not run fails the step
    local out jsonl unrun rc l
    out=$(mktemp)
    jsonl=${ENCORE_RESULTS_DIR:+$ENCORE_RESULTS_DIR/server.gotest.jsonl}
    # -count=1: a result from the test cache is not a test that ran
    set +e
    ( cd server && go test -json -count=1 ./... ) > "$out" 2>&1
    rc=$?
    [ -z "$jsonl" ] || cp "$out" "$jsonl"
    # the text go test prints (build errors are not JSON and come through as they are)
    grep -v '^{"Time"' "$out" | head -50 >&2
    grep '"Action":"output"' "$out" | sed -e 's/^.*"Output":"//' -e 's/"}$//' -e 's/","OutputType":.*$//' -e 's/\\"/"/g' \
        | while IFS= read -r l; do printf '%b' "$l"; done
    unrun=$(grep -c '"Action":"skip".*"Test":' "$out")
    set -e
    rm -f "$out"
    [ $rc = 0 ] || return $rc
    if [ "${unrun:-0}" -gt 0 ]; then
        echo "server lane: $unrun Go tests did not run, and a test that did not run is not a pass" >&2
        return 3
    fi
}

lane_server() {
    command -v go >/dev/null 2>&1 || { note "server" FAIL 0 "go is not installed"; return; }
    run "go build, go vet" server_build_vet
    run "go test" server_test
}

for lane in "${lanes[@]}"; do "lane_$lane"; done

echo
awk -F'\t' '{ printf "%-28s %-11s %4ss%s\n", $1, $2, $3, ($4 == "" ? "" : "  " $4) }' "$notes"
echo "total $(( $(date +%s) - started ))s"
if grep -q "$(printf '\t')FAIL$(printf '\t')" "$notes"; then exit 1; fi
