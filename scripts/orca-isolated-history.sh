#!/usr/bin/env bash
# Rebuild six groups of the original 48 commits, with no upstream services.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
base=c2807ba
last=af6f641
test "$(git rev-list --count $base..$last)" = 48
tmp=$(mktemp -d /tmp/orca-history.XXXXXXXX)
trap 'rm -rf -- "$tmp"' EXIT
cache=$(go env GOCACHE)
modules=$(go env GOMODCACHE)
mkdir "$tmp/home"
for rev in $(git rev-list --reverse "$base..$last" | awk 'NR%8==0'); do
 mkdir "$tmp/$rev"
 git archive "$rev" go.mod go.sum internal cmd migrations | tar -xf - -C "$tmp/$rev"
 echo "Group through $rev"
 (
 cd "$tmp/$rev"
 export GOTOOLCHAIN=local GOPROXY=off
 env -i HOME="$tmp/home" PATH="$PATH" GOPROXY=off GOTOOLCHAIN=local GOCACHE="$cache" GOMODCACHE="$modules" go test -p 4 -count=1 -run '^Test(Orca|WorkPlan|IssueLabel|AgentPlan|NormalizeGit(Lab|Hub))' ./internal/domain ./internal/webhook ./internal/store ./internal/api
 )
done
