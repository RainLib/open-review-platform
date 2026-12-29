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
cases='Test(RepositorySync|WorkerCollaboration|WorktreeWatch|PersonalWatch|WorktreeSync|OrcaSyncedStart|SnapshotScope|CloudReturnLifecycle|ThreadBatchAndCreate|FleetThreeWayHandoff|ElasticRegion|BridgeLeaseTakeover|WorkPlanHumanRoutingPersistsAndReplayCannotAdmit|ThreadWorkerEdits|PersonalLoginRefresh|PersonalDraft|ProposalControl|QueueFairReplay|PersonalLifecycle|ConcurrentNativeProposals|DurableConnectorReplay|PolicySkillMirror|NativeProposalLease|ManagedMergePrincipal|BotCatalogReload|BotReceiptRetainsConnection|IsolatedBotConnectors|MandatoryRoutingAndIncidents|SuspendedReclaimAndSkillUsage|SessionEmployeeTakeover|TerminalRunsCreateClaimResolveAndRetryInterventions|PersonalTerminal|TenantAdmissionRace|OperationsHTTPIsolation|OperationsQuotaTraceAndDrill|SkillTrialLifecycle|WorkPlanCoordinatesNativeIssuesAndExactHeadAcceptance|SessionFailover|AnalysisConcurrentAdmission|PublicationReadRecoveryPreservesFailureBudgetAndFences|FleetConcurrentReservationAndQuota|FleetWithdrawBeforeLaunchOnly|FleetPressureAndSoftAffinity|ConcurrentThreadOverflowIsolation)'
go test -count=1 -race -v -run "^$cases$" ./internal/{api,store,orcafleet,worktreesync,agentadapter,agentnode,publisher,credentials,botconnector} ./cmd/{openreview-orca,bot-connector,orca-threads} | tee "$tmp/tests"
test "$(grep -c '^--- PASS: Test' "$tmp/tests")" -eq 44
echo 'All 44 isolated Orca drills passed.'
