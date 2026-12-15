#!/bin/sh
# Builds and validates two disposable Linux instances using only synthetic logins.
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)
project="openreview-orca-smoke-$$"
second="$project-bob"
fixtures=$(mktemp -d)
overlay=$fixtures/isolated.yml
printf '%s\n' 'services:' '  runtime:' '    network_mode: none' '    volumes:' \
  "      - '$fixtures/proto-api:/home/orca/orca/workspaces/api/proto:ro'" \
  "      - '$fixtures/proto-web:/home/orca/orca/workspaces/web/proto:ro'" > "$overlay"
export ORCA_GITHUB_TOKEN_FILE="$fixtures/github-fixture.txt" ORCA_GITLAB_TOKEN_FILE="$fixtures/gitlab-fixture.txt"
printf '%s\n' 'synthetic-github-mount-for-smoke' > "$ORCA_GITHUB_TOKEN_FILE"
printf '%s\n' 'synthetic-gitlab-mount-for-smoke' > "$ORCA_GITLAB_TOKEN_FILE"
chmod 0444 "$ORCA_GITHUB_TOKEN_FILE" "$ORCA_GITLAB_TOKEN_FILE"
compose() {
  docker compose -p "$project" -f "$root/compose.yml" -f "$overlay" \
    -f "$root/compose.github-token.yml" -f "$root/compose.gitlab-token.yml" "$@"
}
cleanup() {
  docker rm -f "$second" >/dev/null 2>&1 || true
  compose down --volumes >/dev/null 2>&1 || true
  for dep in "$fixtures/proto-api" "$fixtures/proto-web"; do
    if [ -d "$dep" ]; then chmod -R u+w "$dep"; fi
  done
  rm -rf "$fixtures"
}
trap cleanup EXIT
git -C "$fixtures" init -qb main proto-source
for repo in api web; do
  printf '%s\n' 'syntax = "proto3";' "package fixture_$repo;" > "$fixtures/proto-source/contract.proto"
  git -C "$fixtures/proto-source" add contract.proto
  git -C "$fixtures/proto-source" -c user.name=Fixture -c user.email=fixture@example.test commit -qm "Fixture $repo contract"
  pin=$(git -C "$fixtures/proto-source" rev-parse HEAD)
  printf '%s\n' "$pin" > "$fixtures/$repo-pin"
  (cd "$root/../.." && go run ./cmd/openreview-orca snapshot-dependency \
    --source "$fixtures/proto-source" --commit "$pin" --out "$fixtures/proto-$repo")
done
compose build
compose up -d --wait --wait-timeout 30
first=$(compose ps -q runtime)
image=$(docker inspect -f '{{.Image}}' "$first")
docker exec --user 0:0 "$first" install -d -o orca -g orca \
  /home/orca/orca /home/orca/orca/workspaces /home/orca/orca/workspaces/api /home/orca/orca/workspaces/web
docker cp "$root/smoke" "$first:/tmp/orca-smoke"
docker cp "$root/../../.agents/skills/openreview-work-planner/SKILL.md" "$first:/tmp/orca-smoke/openreview-planner-skill.md"
docker exec "$first" sh /tmp/orca-smoke/runtime.sh
arch=$(docker image inspect "$image" --format '{{.Architecture}}')
(cd "$root/../.." && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$fixtures/orca-work-plan.test" ./internal/orcaexec)
docker cp "$fixtures/orca-work-plan.test" "$first:/tmp/orca-work-plan.test"
docker exec -e OPENREVIEW_DISPOSABLE_ORCA_FIXTURE=true \
  -e OPENREVIEW_FIXTURE_PROTO_API_SHA="$(cat "$fixtures/api-pin")" \
  -e OPENREVIEW_FIXTURE_PROTO_WEB_SHA="$(cat "$fixtures/web-pin")" \
  "$first" /tmp/orca-work-plan.test -test.run '^TestNativeGovernedWorkPlanFollow$' -test.v
docker run -d --init --network none --name "$second" "$image" >/dev/null
docker exec "$second" timeout 20 sh -ec '
  until orca-ide status --environment local --json | jq -e ".result.runtime.state == \"ready\"" >/dev/null; do sleep 1; done
'

inbox() {
  box=$1
  user=$2
  docker exec "$box" mkdir -p /tmp/openreview-task-inbox
  docker cp "$root/task-inbox/src" "$box:/tmp/openreview-task-inbox/src"
  docker cp "$root/smoke/providers.sh" "$box:/tmp/orca-providers.sh"
  docker cp "$root/smoke/inbox.mjs" "$box:/tmp/orca-inbox.mjs"
  docker exec -e GH_TOKEN=must-not-forward -e GLAB_TOKEN=must-not-forward "$box" sh -ec '
    mkdir -p "$HOME/.local/bin"
    printf "%s\n" "$1" > "$HOME/pilot-principal"
    for tool in gh glab; do install -m 0755 /tmp/orca-providers.sh "$HOME/.local/bin/$tool"; done
    node_path=$(find /opt/orca/runtimes -path "*/bin/node" -type f | head -1)
    "$node_path" /tmp/orca-inbox.mjs "$1"
  ' _ "$user"
}
inbox "$first" alice
inbox "$second" bob

# A normal restart reopens the same registry and Run. No second coordinator database is used.
compose restart runtime
compose up -d --wait --wait-timeout 30
docker exec "$first" sh -ec '
  run=$(cat "$HOME/pilot-evidence/run-id")
  orca-ide project setups --environment local --host local --json | jq -e ".result.setups | length == 2" >/dev/null
  orca-ide orchestration task-list --environment local --run "$run" --json |
    jq -e ".result.tasks | length == 4 and all(.[]; .status==\"completed\")" >/dev/null
  printf "%s\n" "Native Run, four completed Tasks and two project bindings survived restart."
'
