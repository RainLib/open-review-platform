#!/usr/bin/env bash
# Only local test binaries, a private Unix socket and disposable fixtures.
set -euo pipefail
umask 077
cd "$(git rev-parse --show-toplevel)"
tmp="$(mktemp -d /tmp/orca-live.XXXXXXXX)"
cleanup() {
  if test -f "$tmp/db/postmaster.pid"; then
    pg_ctl -D "$tmp/db" -m fast stop || return
  fi
  rm -rf -- "$tmp"
}
trap cleanup EXIT
unset PGHOSTADDR PGSERVICE PGSERVICEFILE PGPASSWORD PGPASSFILE PGDATABASE PGUSER
export GOPROXY=off GOTOOLCHAIN=local
export NEXT_TELEMETRY_DISABLED=1 npm_config_offline=true
unset ORCA_COLLAB_UI ORCA_BROWSER_BUILD ORCA_WATCH_UI ORCA_TEST_RETURN
export ORCA_TEST_CLI="$tmp/openreview-orca"
go build -trimpath -o "$ORCA_TEST_CLI" ./cmd/openreview-orca
initdb -A trust --locale=C -E UTF8 -D "$tmp/db" >"$tmp/init.log"
pg_ctl -D "$tmp/db" -l "$tmp/db.log" -o "-h '' -k $tmp -p 54955" start
export OPEN_REVIEW_TEST_DATABASE_URL="postgresql:///postgres?host=$tmp&port=54955"
export CONTROL_DATABASE_URL="$OPEN_REVIEW_TEST_DATABASE_URL" OPEN_REVIEW_TEST_ISOLATED_DATABASE=true
go run ./cmd/migrate
go test -count=1 -race -v -run '^TestLocalOrca(Watch|Repository|Collaboration|Desktop)$' ./internal/api | tee "$tmp/watch"
grep -q '^--- PASS: TestLocalOrcaWatch' "$tmp/watch"
grep -q '^--- PASS: TestLocalOrcaRepository' "$tmp/watch"
grep -q '^--- PASS: TestLocalOrcaCollaboration' "$tmp/watch"
grep -q '^--- PASS: TestLocalOrcaDesktop' "$tmp/watch"
