#!/usr/bin/env bash
# Every check, one entry point for a developer machine, the verification host and any CI.
#
#   release/ci.sh <lane>...
#
# Lanes: server (go build, go vet and every Go test in server/), all (the same, for now).
# A test that was not executed is not a passing test: the server lane fails when any Go test did not run (go test -json reports it
# with the action "skip"). TestCloudSignIn needs PostgreSQL: the lane starts a disposable cluster (initdb and pg_ctl on PATH) and
# hands it over as ENCORE_TEST_PG_DSN. TestSchemaTable needs FM6_SCHEMA_TABLE, the online-services schema table exported from the game
# (never in Git); without it, or without PostgreSQL, the lane fails and says which.
# ENCORE_RESULTS_DIR (an absolute folder) collects server.gotest.jsonl (the go test -json stream) and summary.tsv (one line per step:
# step, pass|FAIL, seconds, reason). The exit status is the same with or without it.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

lanes=()
for a in "$@"; do
    case "$a" in
        # server and all are the same lane: it runs once however often it is named
        server|all) [[ " ${lanes[*]-} " == *" server "* ]] || lanes+=(server) ;;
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
pg_root=
pg_reason=
# The cluster is thrown away after the run, so it never waits for the disk.
pg_fast="-c fsync=off -c synchronous_commit=off -c full_page_writes=off -c wal_level=minimal -c max_wal_senders=0 -c autovacuum=off"
pg_stop() {   # stop the cluster if one is running, then remove its folder
    [ -n "$pg_root" ] || return 0
    if [ -f "$pg_root/data/postmaster.pid" ] && ! pg_ctl -D "$pg_root/data" -m immediate stop >/dev/null 2>&1; then
        echo "pg_ctl could not stop the disposable cluster (its folder is removed anyway)" >&2
    fi
    rm -rf "$pg_root"
    pg_root=
}
trap 'pg_stop; rm -f "$notes"' EXIT
pg_start() {   # a disposable cluster on a loopback port, exported as ENCORE_TEST_PG_DSN (the same as FH2MP's release/ci.sh)
    local bin port= try sockdir
    pg_stop   # never two clusters: a cluster from an earlier start is stopped and removed first
    bin=$(ls /usr/lib/postgresql/*/bin/initdb 2>/dev/null | sort -V | tail -1)
    if ! command -v initdb >/dev/null; then
        if [ -n "$bin" ]; then PATH=$(dirname "$bin"):$PATH; else pg_reason="initdb is not installed"; return 1; fi
    fi
    pg_root=$(mktemp -d)
    if ! initdb -D "$pg_root/data" -A trust -N --no-locale --encoding=UTF8 >"$pg_root/initdb.log" 2>&1; then
        cat "$pg_root/initdb.log" >&2
        pg_reason="initdb failed"
        return 2
    fi
    # a native Windows postgres cannot use an MSYS path as its socket directory: give it the mixed (C:/...) form there
    sockdir=$pg_root
    if command -v cygpath >/dev/null 2>&1; then sockdir=$(cygpath -m "$pg_root"); fi
    for try in 1 2 3 4 5; do
        port=$(( 20000 + RANDOM % 40000 ))
        pg_ctl -D "$pg_root/data" -l "$pg_root/postgres.log" -o "-h 127.0.0.1 -p $port -k $sockdir $pg_fast" -w start >/dev/null 2>&1 && break
        port=
    done
    if [ -z "$port" ]; then
        cat "$pg_root/postgres.log" >&2 || echo "postgres.log is missing" >&2
        pg_reason="the disposable PostgreSQL did not start on 5 random ports"
        return 2
    fi
    export ENCORE_TEST_PG_DSN="postgresql://$(id -un)@127.0.0.1:$port/postgres"
}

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
    # -count=1: a result from the test cache is not a test that ran. errexit is off here: run() turns it off around every step and turns it back
    # on itself, so a failed or skipped test is recorded before the script goes on.
    ( cd server && go test -json -count=1 ./... ) > "$out" 2>&1
    rc=$?
    [ -z "$jsonl" ] || cp "$out" "$jsonl"
    # the text go test prints (build errors are not JSON and come through as they are)
    grep -v '^{"Time"' "$out" | head -50 >&2
    grep '"Action":"output"' "$out" | sed -e 's/^.*"Output":"//' -e 's/"}$//' -e 's/","OutputType":.*$//' -e 's/\\"/"/g' \
        | while IFS= read -r l; do printf '%b' "$l"; done
    unrun=$(grep -c '"Action":"skip".*"Test":' "$out")
    rm -f "$out"
    [ $rc = 0 ] || return $rc
    if [ "${unrun:-0}" -gt 0 ]; then
        echo "server lane: $unrun Go tests did not run, and a test that did not run is not a pass" >&2
        return 3
    fi
}

lane_server() {
    command -v go >/dev/null 2>&1 || { note "server" FAIL 0 "go is not installed"; return; }
    if [ -z "${FM6_SCHEMA_TABLE:-}" ] || [ ! -f "$FM6_SCHEMA_TABLE" ]; then
        note "schema table" FAIL 0 "FM6_SCHEMA_TABLE is not a file: point it at online-services-xls-schemas.tsv"
    fi
    if ! pg_start; then note "postgresql" FAIL 0 "$pg_reason"; fi
    run "go build, go vet" server_build_vet
    run "go test" server_test
}

for lane in "${lanes[@]}"; do "lane_$lane"; done

echo
awk -F'\t' '{ printf "%-28s %-11s %4ss%s\n", $1, $2, $3, ($4 == "" ? "" : "  " $4) }' "$notes"
echo "total $(( $(date +%s) - started ))s"
if grep -q "$(printf '\t')FAIL$(printf '\t')" "$notes"; then exit 1; fi
