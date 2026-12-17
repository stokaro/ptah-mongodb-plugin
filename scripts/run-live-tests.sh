#!/bin/sh
# Runs the integration tests against the server PTAH_MONGODB_TEST_URI names,
# prints their output, and fails when a test fails or skips. go test reports a
# skipped test as a pass, and a live test that skips has checked nothing, so a
# skip fails the run here.
set -eu

report=$(mktemp)
trap 'rm -f "$report"' EXIT

status=0
go test -tags integration ./integration -race -count=1 -timeout 30m -json "$@" >"$report" || status=$?
jq -j 'select(.Action == "output") | .Output' "$report"
if [ "$status" -ne 0 ]; then
	exit "$status"
fi
skipped=$(jq -r 'select(.Action == "skip" and .Test != null) | .Test' "$report")
if [ -n "$skipped" ]; then
	printf 'live tests skipped, which checks nothing:\n%s\n' "$skipped" >&2
	exit 1
fi
