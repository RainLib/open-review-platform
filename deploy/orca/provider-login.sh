#!/bin/sh
# Explicitly enroll a mounted provider token with the provider's native CLI.
set -eu
if [ "$#" -ne 2 ]; then
  printf 'Usage: orca-provider-login github|gitlab HOST\n' >&2
  exit 2
fi
provider=$1
host=$2
jq -en --arg h "$host" '$h | length <= 253 and
  test("\\A[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*\\z")' >/dev/null || {
  printf 'Expected an explicit provider hostname.\n' >&2
  exit 2
}
case "$provider" in
  github)
    secret=/run/secrets/orca_github_token
    cli=gh
    login_flag=--with-token
    unset GH_TOKEN GITHUB_TOKEN GH_ENTERPRISE_TOKEN GITHUB_ENTERPRISE_TOKEN
    ;;
  gitlab)
    secret=/run/secrets/orca_gitlab_token
    cli=glab
    login_flag=--stdin
    unset GITLAB_TOKEN GITLAB_ACCESS_TOKEN GLAB_TOKEN OAUTH_TOKEN CI_JOB_TOKEN
    ;;
  *)
    printf 'Expected github or gitlab.\n' >&2
    exit 2
    ;;
esac
if [ ! -f "$secret" ] || [ ! -r "$secret" ] || [ ! -s "$secret" ]; then
  printf 'Mount a readable, nonempty %s secret for this container first.\n' "$provider" >&2
  exit 1
fi
export GH_PROMPT_DISABLED=1 GLAB_NO_PROMPT=1 NO_PROMPT=1 GIT_TERMINAL_PROMPT=0
if ! timeout 30s "$cli" auth login --hostname "$host" --git-protocol https "$login_flag" <"$secret" >/dev/null 2>&1; then
  printf '%s CLI did not enroll the credential. Check the hostname, token and native login requirements.\n' "$provider" >&2
  exit 1
fi
exec orca-preflight status "--$provider-host" "$host"
