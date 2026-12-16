#!/bin/sh
# Apply additive repo-to-host configuration through the native Orca CLI.
set -eu
if [ "$#" -ne 1 ]; then
  printf 'Usage: orca-register-projects <projects.json>\n' >&2
  exit 2
fi
manifest=$1
orca_cmd=${ORCA_CLI_COMMAND:-orca-ide}
call_orca() (
  if response=$("$orca_cmd" "$@") && [ -n "$response" ] &&
     printf '%s\n' "$response" | jq -e '.ok == true' >/dev/null 2>&1; then
    printf '%s\n' "$response"
    exit 0
  fi
  if message=$(printf '%s\n' "$response" | jq -er '.error.message | select(type == "string" and length > 0)' 2>/dev/null) &&
     [ -n "$message" ]; then
    printf '%s\n' "$message" >&2
  else
    printf '%s\n' 'Orca project configuration did not return a successful receipt.' >&2
  fi
  exit 1
)
jq -e '
  type == "array" and length > 0 and length <= 100
  and all(.[];
    type == "object" and (keys == ["id", "name", "path"])
    and (.id | type == "string" and test("^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$"))
    and (.name | type == "string" and length > 0 and length <= 100 and (test("[[:cntrl:]]") | not))
    and (.path | type == "string" and startswith("/") and length <= 500 and (test("[[:cntrl:]]") | not)))
  and (map(.id) | length == (unique | length))
  and (map(.path) | length == (unique | length))
' "$manifest" >/dev/null

snapshot=$(call_orca project setups --environment local --host local --json)
printf '%s\n' "$snapshot" | jq -e '.ok == true and (.result.setups | type == "array")' >/dev/null
row=0
length=$(jq 'length' "$manifest")
# Detect exact matches and all conflicts before registering anything.
while [ "$row" -lt "$length" ]; do
  project=$(jq -r --argjson i "$row" '.[$i].id' "$manifest")
  checkout=$(jq -r --argjson i "$row" '.[$i].path' "$manifest")
  [ "$(git -C "$checkout" rev-parse --show-toplevel)" = "$checkout" ] || {
    printf 'Not a Git checkout root: %s\n' "$checkout" >&2
    exit 1
  }
  printf '%s\n' "$snapshot" | jq -e --arg id "$project" --arg path "$checkout" '
    all(.result.setups[]; (.projectId == $id) == (.path == $path))
  ' >/dev/null || {
    printf 'Existing host setup conflicts with %s at %s\n' "$project" "$checkout" >&2
    exit 1
  }
  row=$((row+1))
done
row=0
while [ "$row" -lt "$length" ]; do
  project=$(jq -r --argjson i "$row" '.[$i].id' "$manifest")
  checkout=$(jq -r --argjson i "$row" '.[$i].path' "$manifest")
  name=$(jq -r --argjson i "$row" '.[$i].name' "$manifest")
  if ! printf '%s\n' "$snapshot" | jq -e --arg id "$project" --arg path "$checkout" '
    any(.result.setups[]; .projectId == $id and .path == $path)
  ' >/dev/null; then
    call_orca project setup-existing-folder --environment local --host local \
      --project "$project" --path "$checkout" --kind git --display-name "$name" --json >/dev/null
  fi
  row=$((row+1))
done
call_orca project setups --environment local --host local --json
