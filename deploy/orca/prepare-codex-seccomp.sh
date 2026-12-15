#!/bin/sh
# Generate the opt-in pilot profile on the Docker client, never in an Agent.
set -eu
if [ "$#" -ne 0 ]; then
  printf '%s\n' 'Usage: prepare-codex-seccomp.sh > /absolute/path/codex-seccomp.json' >&2
  exit 2
fi

# Docker Engine 29.9.2 uses moby/profiles/seccomp v0.2.4.
baseline=$(mktemp "${TMPDIR:-/tmp}/openreview-moby-seccomp.XXXXXX")
trap 'rm -f "$baseline"' EXIT
trap 'exit 1' HUP INT TERM
curl --proto '=https' --fail --silent --show-error --retry 2 --max-time 20 \
  'https://raw.githubusercontent.com/moby/profiles/seccomp/v0.2.4/seccomp/default.json' \
  --output "$baseline"
expected=785b2429264afba4d594320337cb17f144f3c7d51585f9805eef72e28f4f9334
if command -v sha256sum >/dev/null 2>&1; then
  checksum=$(sha256sum "$baseline")
else
  checksum=$(shasum -a 256 "$baseline")
fi
if [ "${checksum%% *}" != "$expected" ]; then
  printf '%s\n' 'Moby seccomp profile digest mismatch.' >&2
  exit 1
fi

# Preserve every upstream rule. Append the exact Bubblewrap clone namespace
# mask on amd64/arm64, the nested user namespace used to disable further
# nesting, and the mount operations used to build and detach its private root.
# Kernel capability checks still apply to the mount syscalls, and the overlay
# drops all capabilities in the outer container.
# 0x7e020000 is the upstream clone namespace mask.
# 0x78020000 is NEWUSER|NEWNS|NEWIPC|NEWPID|NEWNET.
jq '.syscalls += [
  {"names":["clone"],"action":"SCMP_ACT_ALLOW",
   "args":[{"index":0,"value":2114060288,"valueTwo":2013396992,"op":"SCMP_CMP_MASKED_EQ"}],
   "includes":{"arches":["amd64","arm64"]}},
  {"names":["unshare"],"action":"SCMP_ACT_ALLOW",
   "args":[{"index":0,"value":268435456,"op":"SCMP_CMP_EQ"}]},
  {"names":["mount","pivot_root"],"action":"SCMP_ACT_ALLOW"},
  {"names":["umount2"],"action":"SCMP_ACT_ALLOW",
   "args":[{"index":1,"value":2,"op":"SCMP_CMP_EQ"}]}
]' "$baseline"
