#!/usr/bin/env bash
set -euo pipefail
umask 077
cd "$(git rev-parse --show-toplevel)"
stage=$(mktemp -d /tmp/orca-switch.XXXXXXXX)
trap 'rm -rf -- "$stage"' EXIT
bundle=${1:-"$stage/candidate"}
if [ "$#" = 0 ]; then bash scripts/orca-release.sh "$bundle"; fi
python3 scripts/orca-activate.py "$stage/service" --bundle "$bundle"
python3 scripts/orca-bundle-smoke.py "$stage/service/current"
python3 "$stage/service/current/go-verifier/verify.py" --help >/dev/null
for f in Dockerfile task.go driver.go oracle.go; do test -s "$stage/service/current/go-verifier/$f"; done
python3 scripts/orca-activate.py "$stage/person" --personal --bundle "$bundle"
test -x "$stage/person/current/bin/openreview-orca"
test ! -e "$stage/person/current/bin/control-api"
test ! -e "$stage/person/current/go-verifier"
first=$(readlink "$stage/person/current")
cp -R "$stage/person/$first" "$stage/slim"
python3 scripts/orca-activate.py "$stage/client" --personal --bundle "$stage/slim"
slim=$(readlink "$stage/client/current")
HOME="$stage" "$stage/client/current/bin/openreview-orca" desktop profiles | grep -q '"profiles":\[\]'
if python3 scripts/orca-activate.py "$stage/server" --bundle "$stage/slim" 2>"$stage/rejected"; then exit 1; fi
grep -q 'Missing web app' "$stage/rejected"
printf 'fixture\n' > "$stage/slim/inbox/notes"
if python3 scripts/orca-activate.py "$stage/client" --personal --bundle "$stage/slim" 2>"$stage/rejected"; then exit 1; fi
test "$slim" = "$(readlink "$stage/client/current")"
(cd "$stage/slim" && shasum -a 256 ./inbox/notes >>SHA256SUMS)
python3 scripts/orca-activate.py "$stage/client" --personal --bundle "$stage/slim"
test "$slim" != "$(readlink "$stage/client/current")"
python3 scripts/orca-activate.py "$stage/client" --personal --rollback
test "$slim" = "$(readlink "$stage/client/current")"
(cd "$stage/slim" && rm inbox/src/worker.ts && grep -v 'inbox/src/worker.ts' SHA256SUMS > new && mv new SHA256SUMS)
if python3 scripts/orca-activate.py "$stage/client" --personal --bundle "$stage/slim" 2>"$stage/rejected"; then exit 1; fi
grep -q 'Missing plugin module' "$stage/rejected"
echo 'Standalone desktop install, update, rollback, damage, missing module and wrong mode checks passed.'
cp -R "$bundle" "$stage/next"
# Change only the synthetic release notes. Refuse the damaged version.
printf 'fixture\n' > "$stage/next/notes"
if python3 scripts/orca-activate.py "$stage/person" --personal --bundle "$stage/next" 2>"$stage/rejected"; then exit 1; fi
grep -q 'Unexpected or changed file notes' "$stage/rejected"
test "$first" = "$(readlink "$stage/person/current")"
(cd "$stage/next" && shasum -a 256 ./notes >>SHA256SUMS)
python3 scripts/orca-activate.py "$stage/person" --personal --bundle "$stage/next"
test "$first" = "$(readlink "$stage/person/current")"
test ! -L "$stage/person/previous"
printf 'client update\n' > "$stage/next/inbox/revision"
(cd "$stage/next" && shasum -a 256 ./inbox/revision >>SHA256SUMS)
python3 scripts/orca-activate.py "$stage/person" --personal --bundle "$stage/next"
second=$(readlink "$stage/person/current")
test "$first" != "$second"
cp -R "$stage/person/$second" "$stage/second-slim"
python3 scripts/orca-activate.py "$stage/person" --personal --bundle "$stage/second-slim"
test "$second" = "$(readlink "$stage/person/current")"
test "$first" = "$(readlink "$stage/person/previous")"
python3 scripts/orca-activate.py "$stage/person" --personal --rollback
test "$first" = "$(readlink "$stage/person/current")"
echo 'Isolated installation, damage rejection, update and rollback passed.'
