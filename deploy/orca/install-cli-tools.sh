#!/bin/sh
# Only used by the build stage. The final image never installs an agent on demand.
set -eu
arch=$1
lock=$2
target=$3
case "$arch" in amd64|arm64) ;; *) printf 'Unsupported toolchain architecture: %s\n' "$arch" >&2; exit 1 ;; esac

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
mkdir -p "$target"
install_tool() (
  tool=$1
  asset="$stage/$tool.download"
  url=$(jq -er --arg tool "$tool" --arg arch "$arch" '.[$tool][$arch].url | select(startswith("https://"))' "$lock")
  hash=$(jq -er --arg tool "$tool" --arg arch "$arch" '.[$tool][$arch].sha256 | select(test("^[0-9a-f]{64}$"))' "$lock")
  matcher=$(jq -r --arg tool "$tool" --arg arch "$arch" '.[$tool][$arch].member // ""' "$lock")
  curl --proto '=https' --proto-redir '=https' --fail --silent --show-error --location \
    --connect-timeout 20 --max-time 360 --retry 2 --output "$asset" "$url"
  printf '%s  %s\n' "$hash" "$asset" | sha256sum --check

  if [ -n "$matcher" ]; then
    tar -tzf "$asset" > "$stage/$tool.members"
    member=$(grep -E -- "$matcher" "$stage/$tool.members")
    [ "$(printf '%s\n' "$member" | wc -l)" -eq 1 ]
    tar -xOzf "$asset" -- "$member" > "$stage/$tool"
  else
    mv "$asset" "$stage/$tool"
  fi
  install -m 0755 "$stage/$tool" "$target/$tool"
  printf 'Installed %s for Linux/%s\n' "$tool" "$arch"
)

# Each asset uses a distinct file. Wait for every download, even after one failure.
pids=''
for tool in codex claude gh glab; do
  install_tool "$tool" &
  pids="$pids $!"
done
failed=0
for pid in $pids; do
  wait "$pid" || failed=1
done
exit "$failed"
