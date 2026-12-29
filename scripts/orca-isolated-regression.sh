#!/usr/bin/env bash
# Only local test binaries, a private Unix socket and disposable fixtures.
set -euo pipefail
umask 077
cd "$(git rev-parse --show-toplevel)"
tmp="$(mktemp -d /tmp/orca-drills.XXXXXXXX)"
cleanup() {
  if test -f "$tmp/db/postmaster.pid"; then
    pg_ctl -D "$tmp/db" -m fast stop || return
  fi
  rm -rf -- "$tmp"
}
trap cleanup EXIT
unset PGHOSTADDR PGSERVICE PGSERVICEFILE PGPASSWORD PGPASSFILE PGDATABASE PGUSER
export GOPROXY=off GOTOOLCHAIN=local
initdb -A trust --locale=C -E UTF8 -D "$tmp/db" >"$tmp/init.log"
pg_ctl -D "$tmp/db" -l "$tmp/db.log" -o "-h '' -k $tmp -p 54955" start
export OPEN_REVIEW_TEST_DATABASE_URL="postgresql:///postgres?host=$tmp&port=54955"
export CONTROL_DATABASE_URL="$OPEN_REVIEW_TEST_DATABASE_URL" OPEN_REVIEW_TEST_ISOLATED_DATABASE=true
go run ./cmd/migrate
# Preserve fixture permissions for the negative permission tests.
unset OPEN_REVIEW_TEST_AMQP_URL OPENREVIEW_TEST_CODEX_BINARY OPENREVIEW_LOAD_MATRIX ORCA_BROWSER_BUILD ORCA_TEST_CLI OPENREVIEW_FIXTURE_COMMIT OPEN_REVIEW_BOT_CATALOG OPEN_REVIEW_BOT_IDENTITIES OPEN_REVIEW_BOT_MERGE_IDENTITIES
umask 022
go test -p 4 -count=1 -skip '^TestLive' -json ./internal/{api,store,worktreesync,notification,messaging,agentcredentials,credentials,interaction,agentmerge,agenttasksource,webhook,agentworkflow,runner,domain,providerhealth,agentadapter,botlink,botconnector,publisher,orcafleet,agentnode,orcaplanner,orcaexec,rules,skillset} ./cmd/{openreview-orca,bot-connector,agent-task-runner,interaction-responder,agent-merge-worker,orca-mirror,orca-threads}
