#!/bin/sh
# Offline personal CLI login, assigned-issue and exact issue fixtures.
set -eu
[ -z "${GH_TOKEN:-}" ] && [ -z "${GLAB_TOKEN:-}" ] || exit 7
tool=$(basename "$0")
if [ "${1:-}" = auth ]; then
  [ "$#" -eq 7 ] && [ "$2" = login ] && [ "$3" = --hostname ] &&
    [ "$5" = --git-protocol ] && [ "$6" = https ] || exit 2
  case "$tool:$4:$7" in
    gh:github.com:--with-token) marker=synthetic-github-mount-for-smoke ;;
    glab:gitlab.com:--stdin) marker=synthetic-gitlab-mount-for-smoke ;;
    *) exit 4 ;;
  esac
  IFS= read -r delivered
  [ "$delivered" = "$marker" ]
  printf '%s\n' 'enrolled' > "$HOME/.fixture-login-$tool"
  # The real helper must not relay native CLI auth stdout or stderr.
  printf '%s\n' "$delivered" >&2
  printf '%s\n' "$delivered"
  exit
fi
login=$(cat "$HOME/pilot-principal")
case "$login" in alice) user_id=101 ;; bob) user_id=202 ;; *) exit 3 ;; esac
[ -s "$HOME/.fixture-login-$tool" ] || exit 8
if [ "$1" = config ]; then
  case "$tool:$*" in
    'gh:config get user --host github.com'|'glab:config get user --global --host gitlab.com') printf '%s\n' "$login"; exit ;;
    *) exit 2 ;;
  esac
fi
[ "$#" -eq 6 ] && [ "$1" = api ] && [ "$2" = --hostname ] && [ "$4" = --method ] && [ "$5" = GET ] || exit 2
endpoint=$6

case "$tool:$3" in
  gh:github.com)
    name_key=login
    url_key=html_url
    number_key=number
    url_prefix=https://github.com/openreview-fixture/api/issues
    state=open
    detail=repos/openreview-fixture/api/issues
    alice=11
    bob=22
    query='user/issues?filter=assigned&state=open&sort=updated&per_page=30'
    ;;
  glab:gitlab.com)
    name_key=username
    url_key=web_url
    number_key=iid
    url_prefix=https://gitlab.com/openreview-fixture/web/-/issues
    state=opened
    detail=projects/51/issues
    alice=22
    bob=11
    query='issues?scope=assigned_to_me&state=opened&order_by=updated_at&sort=desc&per_page=30'
    ;;
  *) exit 4 ;;
esac

if [ "$endpoint" = user ]; then
  jq -n --argjson id "$user_id" --arg key "$name_key" --arg login "$login" '{id:$id,($key):$login}'
else
  case "$endpoint" in
    "$query") item=0 ;;
    "$detail/$alice"|"$detail/$bob") item=${endpoint##*/} ;;
    *) exit 5 ;;
  esac
  # The list deliberately includes both accounts. Detail and list agree on immutable identity.
  jq -n --arg u "$url_key" --arg n "$number_key" --arg prefix "$url_prefix" --arg state "$state" \
    --argjson alice "$alice" --argjson bob "$bob" --argjson item "$item" '
    def issue($owner; $num; $title):
      {id:(800 + $num), project_id:51, assignees:[{id:$owner}], ($n):$num,
       ($u):($prefix + "/" + ($num | tostring)), state:$state, title:$title};
    [issue(101; $alice; "Alice fixture"), issue(202; $bob; "Bob fixture")] |
    if $item == 0 then . else map(select(.[$n] == $item))[0] end
  '
fi
