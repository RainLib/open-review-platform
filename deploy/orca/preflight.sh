#!/bin/sh
# Check the native login on this execution host. Never relay a CLI's raw auth output.
set -eu
orca_cmd=${ORCA_CLI_COMMAND:-orca-ide}

usage() {
  printf '%s\n' \
    'Usage: orca-preflight status [--agent codex|claude] [OPTIONS]' \
    '       orca-preflight worker-start --agent codex|claude [OPTIONS] -- ORCA_WORKER_FLAGS' \
    'Options: --github-host HOST, --gitlab-host HOST, --require-codex-sandbox' >&2
  exit 2
}

valid_host() {
  jq -en --arg h "$1" '$h | length <= 253 and
    test("\\A[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*\\z")' >/dev/null
}

toolchain() {
  codex_found=false claude_found=false gh_found=false glab_found=false
  command -v codex >/dev/null 2>&1 && codex_found=true
  command -v claude >/dev/null 2>&1 && claude_found=true
  command -v gh >/dev/null 2>&1 && gh_found=true
  command -v glab >/dev/null 2>&1 && glab_found=true
  jq -nc --argjson codex "$codex_found" --argjson claude "$claude_found" \
    --argjson gh "$gh_found" --argjson glab "$glab_found" '{$codex,$claude,$gh,$glab}'
}

system_login() {
  case "$1" in
    codex)
      timeout 8s codex login status </dev/null >/dev/null 2>&1
      ;;
    claude)
      reply=$(timeout 8s claude auth status --json </dev/null 2>/dev/null) || return 1
      printf '%s\n' "$reply" | jq -e 'type == "object" and .loggedIn == true' >/dev/null 2>&1
      ;;
  esac
}

agent_login() {
  if ! command -v "$1" >/dev/null 2>&1; then printf 'missing-cli\n'; return; fi
  inventory=$(timeout 8s "$orca_cmd" account list --agent "$1" --json </dev/null 2>/dev/null) || {
    printf 'orca-unavailable\n'
    return
  }
  source=$(printf '%s\n' "$inventory" | jq -er '
    if .ok != true or (.result.accounts | type) != "array" or (.result | has("activeAccountId") | not)
    then "orca-unavailable"
    else .result as $r | ($r.activeAccountIdsByRuntime.host // $r.activeAccountId) as $active
      | if $active == null or $active == "system" then "system"
        elif ($active|type) != "string" then "orca-unavailable"
        else [$r.accounts[] | select(.id == $active)] as $matching
          | if ($matching|length) != 1 or $matching[0].needsSignIn == true
               or $matching[0].runsOnSystemDefault == true
            then "needs-sign-in" else "managed-selected" end
        end
    end
  ' 2>/dev/null) || source=orca-unavailable
  if [ "$source" = system ]; then
    if system_login "$1"; then source=system-login-present; else source=needs-sign-in; fi
  fi
  printf '%s\n' "$source"
}

provider_login() {
  provider_tool=$1
  provider_host=$2
  if [ -z "$provider_host" ]; then printf 'not-checked\n'; return; fi
  if ! command -v "$provider_tool" >/dev/null 2>&1; then printf 'missing-cli\n'; return; fi
  if reply=$(GH_PROMPT_DISABLED=1 GLAB_NO_PROMPT=1 NO_PROMPT=1 GIT_TERMINAL_PROMPT=0 \
    timeout 12s "$provider_tool" api --hostname "$provider_host" --method GET user </dev/null 2>/dev/null) &&
     printf '%s\n' "$reply" | jq -e 'type == "object" and ((.id | type) == "number") and .id > 0' >/dev/null 2>&1; then
    printf 'authenticated\n'
  else
    printf 'not-verified\n'
  fi
}

# A secret-free status is available even before the Orca service and accounts exist.
mode=${1:-status}
if [ "$#" -gt 0 ]; then shift; fi
case "$mode" in
  startup)
    [ "$#" -eq 0 ] || usage
    tools=$(toolchain)
    for name in codex claude; do
      if system_login "$name"; then found=present; else found=not-detected; fi
      case "$name" in codex) codex_login=$found ;; claude) claude_login=$found ;; esac
    done
    jq -nc --argjson tools "$tools" --arg codex "$codex_login" --arg claude "$claude_login" \
      '{event:"orca-toolchain",tools:$tools,systemLogin:{$codex,$claude}}'
    printf '%s\n' "$tools" | jq -e 'all(.[]; . == true)' >/dev/null
    exit
    ;;
  status|worker-start) ;;
  *) usage ;;
esac

agent= github_host= gitlab_host= separated=false require_codex_sandbox=false
while [ "$#" -gt 0 ]; do
  case "$1" in
    --)
      [ "$mode" = worker-start ] || usage
      shift
      separated=true
      break
      ;;
    --agent)
      [ "$#" -ge 2 ] && [ -z "$agent" ] || usage
      case "$2" in codex|claude) agent=$2 ;; *) usage ;; esac
      shift 2
      ;;
    --github-host|--gitlab-host)
      [ "$#" -ge 2 ] && valid_host "$2" || usage
      case "$1" in
        --github-host) [ -z "$github_host" ] || usage; github_host=$2 ;;
        --gitlab-host) [ -z "$gitlab_host" ] || usage; gitlab_host=$2 ;;
      esac
      shift 2
      ;;
    --require-codex-sandbox)
      [ "$require_codex_sandbox" = false ] || usage
      require_codex_sandbox=true
      shift
      ;;
    *) usage ;;
  esac
done
[ "$require_codex_sandbox" = false ] || [ "$agent" != claude ] || usage
if [ "$mode" = worker-start ]; then
  [ "$separated" = true ] && [ -n "$agent" ] && [ "$#" -gt 0 ] || usage
  # Never attest this host and then silently dispatch a different agent or to another host.
  for arg in "$@"; do
    case "$arg" in --agent|--agent=*|--terminal|--terminal=*|--on|--on=*|--environment|--environment=*|--pairing-code|--pairing-code=*) usage ;; esac
  done
fi

tools=$(toolchain)
agent_status=not-checked
if [ -n "$agent" ]; then agent_status=$(agent_login "$agent"); fi
github_status=$(provider_login gh "$github_host")
gitlab_status=$(provider_login glab "$gitlab_host")
sandbox_status=not-checked
if [ "$require_codex_sandbox" = true ]; then
  sandbox_status=unavailable
  if timeout 12s codex sandbox -- /bin/true </dev/null >/dev/null 2>&1; then sandbox_status=available; fi
fi
summary=$(jq -nc --argjson tools "$tools" --arg agent "$agent" --arg agentStatus "$agent_status" \
  --arg github "$github_status" --arg gitlab "$gitlab_status" --arg codexSandbox "$sandbox_status" '
  {
    tools:$tools,agent:{id:($agent|select(length>0) // null),status:$agentStatus},
    providers:{$github,$gitlab},
    codexSandbox:$codexSandbox,
    ready: ((if $agent == "" then ($tools | all(.[]; . == true))
             else ($agentStatus == "managed-selected" or $agentStatus == "system-login-present") end)
           and ($github == "authenticated" or $github == "not-checked")
           and ($gitlab == "authenticated" or $gitlab == "not-checked")
           and ($codexSandbox != "unavailable"))
  }')
if [ "$mode" = worker-start ]; then
  printf '%s\n' "$summary" >&2
else
  printf '%s\n' "$summary"
fi
printf '%s\n' "$summary" | jq -e '.ready' >/dev/null || exit 1
if [ "$mode" = worker-start ]; then
  exec "$orca_cmd" orchestration worker-start --environment local --agent "$agent" "$@"
fi
