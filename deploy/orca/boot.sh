#!/bin/sh
set -eu
if [ "${1:-}" = serve ]; then
  orca-preflight startup >&2
fi
exec /opt/orca/bin/orca-ide "$@"
