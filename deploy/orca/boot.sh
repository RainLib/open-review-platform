#!/bin/sh
set -eu
if [ "${1:-}" = serve ]; then
  orca-preflight startup >&2
  case "${ORCA_REQUIRE_CODEX_SANDBOX:-false}" in
    true)
      if ! orca-preflight status --require-codex-sandbox >&2; then
        printf '%s\n' 'Codex sandbox preflight failed on this execution host. Orca was not started.' >&2
        exit 1
      fi
      ;;
    false) ;;
    *) printf '%s\n' 'ORCA_REQUIRE_CODEX_SANDBOX must be true or false.' >&2; exit 2 ;;
  esac
fi
exec /opt/orca/bin/orca-ide "$@"
