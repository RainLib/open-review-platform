#!/usr/bin/env bash
# Only local test binaries, a private Unix socket and disposable fixtures.
set -euo pipefail
umask 077
cd "$(git rev-parse --show-toplevel)"
tmp="$(mktemp -d /tmp/orca-console.XXXXXXXX)"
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
unset ORCA_COLLAB_UI ORCA_WATCH_UI
export ORCA_TEST_RETURN=0
export ORCA_BROWSER_BUILD="$tmp/web" ORCA_TEST_CLI="$tmp/openreview-orca"
(cd apps/web && node -p "require.resolve('playwright')")
mkdir "$tmp/web"
rsync -a --exclude=node_modules --exclude='.next*' --exclude='.env*' --exclude='*.tsbuildinfo' apps/web/ "$tmp/web/"
ln -s "$PWD/apps/web/node_modules" "$tmp/web/node_modules"
# Build without the user's service endpoints or dotenv files.
(cd "$tmp/web" && env -i HOME="$HOME" PATH="$PATH" NEXT_TELEMETRY_DISABLED=1 npm_config_offline=true node_modules/.bin/next build --webpack)
go build -trimpath -o "$ORCA_TEST_CLI" ./cmd/openreview-orca
initdb -A trust --locale=C -E UTF8 -D "$tmp/db" >"$tmp/init.log"
pg_ctl -D "$tmp/db" -l "$tmp/db.log" -o "-h '' -k $tmp -p 54955" start
export OPEN_REVIEW_TEST_DATABASE_URL="postgresql:///postgres?host=$tmp&port=54955"
export CONTROL_DATABASE_URL="$OPEN_REVIEW_TEST_DATABASE_URL" OPEN_REVIEW_TEST_ISOLATED_DATABASE=true
go run ./cmd/migrate
go test -count=1 -v -run '^TestLocalOrcaBrowser$' ./internal/api | tee "$tmp/tests"
grep -q '^--- PASS: TestLocalOrcaBrowser' "$tmp/tests"

if test -n "${ORCA_SHOTS:-}"; then
 export ORCA_SHOTS="$ORCA_SHOTS/return"
 mkdir -p "$ORCA_SHOTS"
fi
export ORCA_TEST_RETURN=1
go test -count=1 -v -run '^TestLocalOrcaBrowser$' ./internal/api | tee "$tmp/return"
grep -q 'signed snapshot transfer and clean isolated worker checkout' "$tmp/return"
grep -q 'independent approval -> Orca routed attempt' "$tmp/return"

if test -n "${ORCA_SHOTS:-}"; then
 export ORCA_SHOTS="$(dirname "$ORCA_SHOTS")/watch"
 mkdir -p "$ORCA_SHOTS"
fi
export ORCA_TEST_RETURN=0 ORCA_WATCH_UI=1
go test -count=1 -v -run '^TestLocalOrcaWatch$' ./internal/api | tee "$tmp/watch"
grep -q 'Live conflict and heartbeat metadata passed' "$tmp/watch"

if test -n "${ORCA_SHOTS:-}"; then
 export ORCA_SHOTS="$(dirname "$ORCA_SHOTS")/collaboration"
 mkdir -p "$ORCA_SHOTS"
fi
export ORCA_COLLAB_UI=1
go test -count=1 -v -run '^TestLocalOrcaCollaboration$' ./internal/api | tee "$tmp/collaboration"
grep -q 'Live conflict and heartbeat metadata passed' "$tmp/collaboration"
grep -q 'export freeze and exact verified patch passed' "$tmp/collaboration"
