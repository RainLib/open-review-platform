#!/usr/bin/env bash
# Build into a fresh directory. Never copy local env files, profiles or exchange data.
set -euo pipefail
umask 077
cd "$(git rev-parse --show-toplevel)"
out=${1:?new output directory required}
case "$out" in /*) ;; *) echo 'absolute directory required' >&2; exit 1;; esac
mkdir "$out"
tmp=$(mktemp -d /tmp/orca-bundle.XXXXXXXX)
trap 'rm -rf -- "$tmp"' EXIT
export GOPROXY=off GOTOOLCHAIN=local NEXT_TELEMETRY_DISABLED=1 npm_config_offline=true
mkdir "$out/bin" "$tmp/web" "$out/inbox"
GOOS="${TARGET_OS:-$(go env GOOS)}" GOARCH="${TARGET_ARCH:-$(go env GOARCH)}" CGO_ENABLED=0 go build -p 4 -buildvcs=false -trimpath -ldflags='-s -w' -o "$out/bin/" ./cmd/...
cp -R migrations "$out/"
cp -R docs/runbooks "$out/"
cp -R deploy/orca/task-inbox/{src,orca-plugin.json,tsconfig.json} "$out/inbox/"
cp deploy/orca/{fleet.example.json,routes.example.json} "$out/"
cp scripts/orca-node-sample.py "$out/bin/"
# Package only the fixed Go verifier. Tasks, oracles and catalogs belong to operators.
mkdir "$out/go-verifier"
cp deploy/orca/go-verifier/{Dockerfile,driver.go,oracle.go,verify.py} internal/goverify/task.go "$out/go-verifier/"
cp scripts/orca-{activate,bundle-smoke}.py "$out/"
# Standalone dependencies must match the host where Next is built.
test "${TARGET_OS:-$(go env GOOS)}" = "$(go env GOOS)"
test "${TARGET_ARCH:-$(go env GOARCH)}" = "$(go env GOARCH)"
git ls-files -z --cached apps/web | python3 -c '
import os,sys,shutil,pathlib
for entry in sys.stdin.buffer.read().split(b"\0"):
 if not entry: continue
 p=pathlib.Path(os.fsdecode(entry))
 if any(part.startswith(".") or part=="node_modules" for part in p.parts) or not p.is_file() or p.is_symlink(): continue
 dest=pathlib.Path(sys.argv[1])/p.relative_to("apps/web")
 dest.parent.mkdir(parents=True,exist_ok=True)
 shutil.copyfile(p,dest)
' "$tmp/web"
mkdir -p "$tmp/web/app/api/tenants/[org]/orca-devices"
cp 'apps/web/app/api/tenants/[org]/orca-devices/route.ts' "$tmp/web/app/api/tenants/[org]/orca-devices/"
cp apps/web/components/console/orca/{devices,delivery,manifest}.tsx "$tmp/web/components/console/orca/"
rsync -a --exclude=.cache apps/web/node_modules/ "$tmp/web/node_modules/"
(cd "$tmp/web" && env -i HOME="$tmp" PATH="$PATH" NEXT_TELEMETRY_DISABLED=1 npm_config_offline=true node_modules/.bin/next build --webpack)
cp -R "$tmp/web/.next/standalone" "$out/web"
cp -R "$tmp/web/.next/static" "$out/web/.next/"
(cd "$out/web"; test -f server.js; node -e 'require.resolve("next")')
python3 - "$out" <<'PY'
from pathlib import Path
import sys
root=Path(sys.argv[1]).resolve()
for p in root.rglob('*'):
 if p.is_symlink():
  if not p.resolve(strict=True).is_relative_to(root): raise SystemExit('external link '+str(p))
PY
printf '%s %s %s\n' "$(git rev-parse HEAD)" "$(go env GOOS)" "$(go env GOARCH)" > "$out/BASE"
(cd "$out"; find . -type f ! -name SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 shasum -a 256 > SHA256SUMS; shasum -a 256 -c SHA256SUMS > /dev/null)
echo "Verified $(wc -l < "$out/SHA256SUMS") files in $out"
