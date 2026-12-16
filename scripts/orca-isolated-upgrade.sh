#!/usr/bin/env bash
# Create a private Unix-socket-only PostgreSQL cluster. No caller database is used.
set -euo pipefail
umask 077
cd "$(git rev-parse --show-toplevel)"
tmp=$(mktemp -d /tmp/orca-upgrade.XXXXXXXX)
cleanup() {
 if test -f "$tmp/db/postmaster.pid"; then pg_ctl -D "$tmp/db" -m fast stop || return; fi
 rm -rf -- "$tmp"
}
trap cleanup EXIT
unset PGHOSTADDR PGSERVICE PGSERVICEFILE PGPASSWORD PGPASSFILE PGDATABASE PGUSER
export PGHOST="$tmp" PGPORT=55484 GOPROXY=off GOTOOLCHAIN=local
initdb -A trust --locale=C -E UTF8 -D "$tmp/db" >"$tmp/init.log"
pg_ctl -D "$tmp/db" -l "$tmp/log" -o "-h '' -k $tmp -p $PGPORT" start
go build -o "$tmp/migrate" ./cmd/migrate
for rev in e06b468 af6f641 eb308d3 c4ddd6c; do
 db="history_$rev"
 createdb "$db"
 export CONTROL_DATABASE_URL="postgresql:///$db?host=$tmp&port=$PGPORT"
 mkdir "$tmp/$rev"
 git archive "$rev" migrations | tar -xf - -C "$tmp/$rev"
 (cd "$tmp/$rev" && "$tmp/migrate")
 if test "$rev" = c4ddd6c; then
  psql -X -v ON_ERROR_STOP=1 -d "$db" <<'SQL'
INSERT INTO tenants(id,slug,name) VALUES ('00000000-0000-4000-8000-000000000002','history','history');
INSERT INTO memberships(tenant_id,subject,role,active) SELECT id,'operator','owner',true FROM tenants WHERE slug='history';
INSERT INTO provider_installations(id,tenant_id,provider,external_id,repository_scope,api_base_url,credential_ref,verification_state)
 SELECT '00000000-0000-4000-8000-000000000001',id,'github','fixture','example/cloud-pilot','https://api.github.com','fixture','verified' FROM tenants WHERE slug='history';
INSERT INTO agent_task_policies(tenant_id,provider,api_base_url,repository,updated_by) SELECT tenant_id,provider,api_base_url,repository_scope,'operator' FROM provider_installations WHERE external_id='fixture';
INSERT INTO agent_tasks(tenant_id,installation_id,provider,api_base_url,repository,origin_kind,origin_number,origin_revision,intent,requested_by,execution_branch)
 SELECT tenant_id,id,provider,api_base_url,repository_scope,'issue',42,'issue-sha256:'||repeat('a',64),'implement','operator','agent/'||gen_random_uuid()::text FROM provider_installations WHERE external_id='fixture';
INSERT INTO outbox_messages(aggregate_type,aggregate_id,topic,dedupe_key,payload) SELECT 'agent_task',id,'agent.task.source.resolve.requested','fixture-42',jsonb_build_object('task_id',id) FROM agent_tasks WHERE origin_number=42;
SQL
  pg_dump -Fc -f "$tmp/before" "$db"
 fi
 "$tmp/migrate"
 "$tmp/migrate"
 psql -X -d "$db" -Atc "SELECT count(*),max(version) FROM schema_migrations"
done
pg_dump -Fc -f "$tmp/backup" "$db"
createdb restored
pg_restore -e -d restored "$tmp/backup"
export CONTROL_DATABASE_URL="postgresql:///restored?host=$tmp&port=$PGPORT"
"$tmp/migrate"
test "$(psql -X -d restored -Atc "SELECT count(*) FROM outbox_messages m JOIN agent_tasks t ON m.aggregate_id=t.id WHERE m.dedupe_key='fixture-42' AND t.origin_number=42 AND m.published_at IS NULL")" = 1
# Compile the pre-upgrade reader from the historical tree against the restored DB.
git archive c4ddd6c go.mod go.sum internal | tar -xf - -C "$tmp/c4ddd6c"
cat >"$tmp/c4ddd6c/read.go" <<'GO'
package main
import("context";"os";"github.com/RainLib/open-review-platform/internal/store")
func main(){
 ctx:=context.Background()
 db,e:=store.Open(ctx,os.Getenv("CONTROL_DATABASE_URL"));if e!=nil{panic(e)};defer db.Close()
 p,e:=db.ListAgentTasks(ctx,"operator","history",10,[16]byte{});if e!=nil{panic(e)}
 if len(p.Tasks)!=1||p.Tasks[0].OriginNumber!=42{panic("historical task missing")}
 if _,e=db.GetAgentTask(ctx,"operator","history",p.Tasks[0].ID);e!=nil{panic(e)}
}
GO
(cd "$tmp/c4ddd6c" && go run ./read.go)
# Restore to a completely separate database. Do not roll back the live ledger.
createdb rollback_fixture
pg_restore -e -d rollback_fixture "$tmp/before"
git archive c4ddd6c cmd | tar -xf - -C "$tmp/c4ddd6c"
(
 cd "$tmp/c4ddd6c"
 export CONTROL_DATABASE_URL="postgresql:///rollback_fixture?host=$tmp&port=$PGPORT"
 go build -p 4 ./cmd/...
 go run ./read.go
 OPEN_REVIEW_TEST_DATABASE_URL="$CONTROL_DATABASE_URL" go test -count=1 -run '^TestInstallationAssignedToAnotherTenantReturnsConflict$' -v ./internal/store
 test "$(psql -X -d rollback_fixture -Atc "SELECT count(*) FROM outbox_messages WHERE dedupe_key='fixture-42' AND published_at IS NULL")" = 1
)
echo "Historical services compiled. Restored historical database passed read and write probes"
echo "Upgrade, replay, queued outbox restore and old reader passed"
