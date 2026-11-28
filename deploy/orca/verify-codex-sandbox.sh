#!/bin/sh
# Prove the real Codex tool sandbox without any model or provider credentials.
set -eu
if [ "$#" -ne 1 ]; then
  printf '%s\n' 'Usage: verify-codex-sandbox.sh <local-orca-runtime-image>' >&2
  exit 2
fi
root=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
scratch=$(mktemp -d "${TMPDIR:-/tmp}/openreview-codex-seccomp.XXXXXX")
cleanup() {
  rm -f "$scratch/profile.json" "$scratch/proto/.openreview-dependency" "$scratch/proto/fixture.proto"
  rmdir "$scratch/proto" "$scratch" 2>/dev/null || :
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
sh "$root/prepare-codex-seccomp.sh" > "$scratch/profile.json"
pin=0123456789abcdef0123456789abcdef01234567
mkdir -m 755 "$scratch/proto"
printf '%s\n' "$pin" > "$scratch/proto/.openreview-dependency"
printf '%s\n' 'syntax = "proto3";' > "$scratch/proto/fixture.proto"
chmod 644 "$scratch/proto/.openreview-dependency" "$scratch/proto/fixture.proto"

docker run --rm --pull never --network none --cap-drop ALL \
  --security-opt "seccomp=$scratch/profile.json" --security-opt no-new-privileges=true \
  --read-only --tmpfs /tmp:rw,nosuid,nodev,mode=1777 \
  --tmpfs /home/orca:rw,nosuid,nodev,uid=10001,gid=10001,mode=700 \
  --mount "type=bind,source=$scratch/proto,target=/home/orca/proto,readonly" \
  --env "OPENREVIEW_SANDBOX_FIXTURE_SHA=$pin" \
  --pids-limit 256 --entrypoint /bin/sh "$1" -ec '
    test "$(id -u)" = 10001
    grep -Eq "^NoNewPrivs:[[:space:]]+1$" /proc/self/status
    grep -Eq "^Seccomp:[[:space:]]+2$" /proc/self/status
    grep -Eq "^CapEff:[[:space:]]+0+$" /proc/self/status
    mkdir /home/orca/checkout /home/orca/outside
    touch /home/orca/outside/positive-control
    cd /home/orca/checkout
    orca-preflight status --require-codex-sandbox
    orca-check-workspace-dependencies proto "$OPENREVIEW_SANDBOX_FIXTURE_SHA"
    if orca-check-workspace-dependencies proto ffffffffffffffffffffffffffffffffffffffff; then
      printf "%s\n" "Mismatched sibling pin was unexpectedly allowed" >&2
      exit 56
    fi
    timeout 12s codex sandbox -c "sandbox_mode=\"workspace-write\"" -- /bin/sh -ec "
      printf passed > allowed.txt
      test -f /home/orca/outside/positive-control
      if touch /home/orca/outside/blocked.txt 2>/dev/null; then exit 57; fi
      test -s ../proto/fixture.proto
      if touch ../proto/blocked.txt 2>/dev/null; then exit 59; fi
    "
    test "$(cat allowed.txt)" = passed
    test ! -e /home/orca/outside/blocked.txt
    if unshare --net true 2>/dev/null; then
      printf "%s\n" "Standalone network namespace was unexpectedly allowed" >&2
      exit 58
    fi
    printf "%s\n" "Codex sandbox allows worktree writes and reads the pinned sibling without writing to it."
  '
