#!/usr/bin/env bash
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
export GOPROXY=off GOTOOLCHAIN=local NEXT_TELEMETRY_DISABLED=1 npm_config_offline=true
go build -p 4 ./...
go vet ./internal/{api,store,worktreesync,orcafleet,agentadapter,agentnode,notification,messaging} ./cmd/{openreview-orca,orca-threads,control-api}
go test -count=1 ./deploy/orca/go-verifier
python3 -B deploy/orca/go-verifier/test_verify.py
python3 scripts/test_orca_node_sample.py
node --experimental-strip-types scripts/orca-isolated-inbox.mjs
node --experimental-strip-types scripts/orca-isolated-desktop.mjs
(cd apps/web && npm run test:workflow && npm run i18n:check && node_modules/.bin/eslint components/console/orca/{runtime,delivery,devices,manifest,detail}.tsx)
bash scripts/orca-isolated-regression.sh
bash scripts/orca-isolated-operations.sh
bash scripts/orca-isolated-upgrade.sh
bash scripts/orca-isolated-watch.sh
bash scripts/orca-isolated-console.sh
