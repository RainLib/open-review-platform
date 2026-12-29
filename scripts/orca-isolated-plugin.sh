#!/usr/bin/env bash
# Offline SDK checks only. Never load, approve, install or update a plugin.
set -euo pipefail
umask 077
cd "$(git rev-parse --show-toplevel)"
cli=${ORCA_CLI_COMMAND:?Set ORCA_CLI_COMMAND to the absolute Orca CLI path}
[[ "$cli" == /* && -x "$cli" ]]
tmp=$(mktemp -d /tmp/orca-sdk.XXXXXXXX)
trap 'rm -rf -- "$tmp"' EXIT
mkdir "$tmp/bin" "$tmp/plugin"
cp -R deploy/orca/task-inbox/{src,orca-plugin.json,tsconfig.json} "$tmp/plugin/"
for name in gh glab openreview-orca orca orca-ide; do
  printf '#!/bin/sh\nexit 1\n' > "$tmp/bin/$name"
  chmod +x "$tmp/bin/$name"
done
for action in types validate inspect check test; do
  env -i HOME="$tmp" PATH="$tmp/bin:$PATH" "$cli" plugin "$action" "$tmp/plugin" --json
done
ln -s "$PWD/apps/web/node_modules" "$tmp/node_modules"
cat > "$tmp/check.json" <<'JSON'
{"extends":"./plugin/tsconfig.json","compilerOptions":{"typeRoots":["./plugin/.orca/types","./node_modules/@types"],"types":["orca","orca-host","orca-frame","orca-worker","orca-testing","orca-services","node"],"skipLibCheck":true}}
JSON
apps/web/node_modules/.bin/tsc -p "$tmp/check.json"
echo "Isolated plugin SDK checks and strict TypeScript passed"
