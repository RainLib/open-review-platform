#!/bin/sh
# Offline fixture for the two documented "assigned to me" requests.
set -eu
[ -z "${GH_TOKEN:-}" ] && [ -z "${GLAB_TOKEN:-}" ] || exit 7
[ "$#" -eq 4 ] && [ "$1" = api ] && [ "$2" = --hostname ] || exit 2
login=$(cat "$HOME/pilot-principal")
case "$login" in alice) user_id=101 ;; bob) user_id=202 ;; *) exit 3 ;; esac

case "$(basename "$0"):$3" in
  gh:github.com)
    name_key=login
    url_key=html_url
    number_key=number
    url_prefix=https://github.com/openreview-fixture/api/issues
    state=open
    query='user/issues?filter=assigned&state=open&sort=updated&per_page=30'
    ;;
  glab:gitlab.com)
    name_key=username
    url_key=web_url
    number_key=iid
    url_prefix=https://gitlab.com/openreview-fixture/web/-/issues
    state=opened
    query='issues?scope=assigned_to_me&state=opened&order_by=updated_at&sort=desc&per_page=30'
    ;;
  *) exit 4 ;;
esac

if [ "$4" = user ]; then
  jq -n --argjson id "$user_id" --arg key "$name_key" --arg login "$login" '{id:$id,($key):$login}'
elif [ "$4" = "$query" ]; then
  # Return both accounts' issues intentionally. The view must still isolate by actual assignee.
  jq -n --arg u "$url_key" --arg n "$number_key" --arg prefix "$url_prefix" --arg state "$state" '
    [{assignees:[{id:101}],($n):11,($u):($prefix+"/11"),state:$state,title:"Alice fixture"},
     {assignees:[{id:202}],($n):22,($u):($prefix+"/22"),state:$state,title:"Bob fixture"}]
  '
else
  exit 5
fi
