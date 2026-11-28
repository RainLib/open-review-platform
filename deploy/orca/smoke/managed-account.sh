#!/bin/sh
# Does not touch Orca state. Used only to test managed account selection and sanitization.
set -eu
[ "$#" -eq 5 ] && [ "$1 $2 $3 $4 $5" = "account list --agent codex --json" ] || exit 20
case "${ORCA_FIXTURE_MANAGED:-}" in
  selected)
    item='{"id":"fixture-managed-id","email":"never-show-fixture@example.test"}'
    ;;
  expired)
    item='{"id":"fixture-managed-id","email":"never-show-fixture@example.test","needsSignIn":true}'
    ;;
  fallback)
    item='{"id":"fixture-managed-id","runsOnSystemDefault":true}'
    ;;
  *)
    exit 21
    ;;
esac
jq -nc --argjson item "$item" '{ok:true,result:{activeAccountId:"fixture-other-runtime",
  activeAccountIdsByRuntime:{host:"fixture-managed-id"},accounts:[$item]}}'
