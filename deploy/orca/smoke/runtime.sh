#!/bin/sh
# Runs only in the disposable Docker scope created by ../smoke.sh.
set -eu
export GIT_AUTHOR_NAME=Fixture GIT_AUTHOR_EMAIL=fixture@example.test
export GIT_COMMITTER_NAME=Fixture GIT_COMMITTER_EMAIL=fixture@example.test
evidence="$HOME/pilot-evidence"
mkdir -p "$evidence" "$HOME/.local/bin"
orca-preflight status | jq -e '.ready and (.tools | all(.[]; . == true))'
if orca-preflight status --agent codex > "$evidence/unconfigured.json"; then
  printf '%s\n' 'An unconfigured agent was marked ready.' >&2
  exit 1
fi
jq -e '.ready == false and .agent.status == "needs-sign-in"' "$evidence/unconfigured.json"
before_runs=$(orca-ide orchestration run-list --environment local --json | jq -ce '.result.runs')
if orca-preflight worker-start --agent codex -- --spec 'This fixture must never be dispatched' \
    --worktree current --json > "$evidence/blocked-launch.json" 2>"$evidence/blocked-launch.log"; then
  printf '%s\n' 'An unconfigured agent was dispatched.' >&2
  exit 1
fi
[ ! -s "$evidence/blocked-launch.json" ] || { printf '%s\n' 'Blocked launch produced a native result.' >&2; exit 1; }
after_runs=$(orca-ide orchestration run-list --environment local --json | jq -ce '.result.runs')
[ "$before_runs" = "$after_runs" ] || { printf '%s\n' 'Blocked launch changed native Run state.' >&2; exit 1; }
printf '%s\n' 'No native dispatch was attempted without a local Agent login.'
if orca-preflight worker-start --agent codex -- --on other-host > /dev/null 2>&1; then
  exit 1
else
  [ "$?" -eq 2 ]
fi

install -m 0755 /tmp/orca-smoke/managed-account.sh "$HOME/.local/bin/fixture-accounts"
export ORCA_FIXTURE_MANAGED=selected
ORCA_CLI_COMMAND="$HOME/.local/bin/fixture-accounts" orca-preflight status --agent codex |
  jq -e '.ready and .agent.status == "managed-selected"'
for mode in expired fallback; do
  if ORCA_FIXTURE_MANAGED="$mode" ORCA_CLI_COMMAND="$HOME/.local/bin/fixture-accounts" \
    orca-preflight status --agent codex > "$evidence/managed-$mode.json"; then exit 1; fi
  jq -e '.ready == false and .agent.status == "needs-sign-in"' "$evidence/managed-$mode.json"
done
unset ORCA_FIXTURE_MANAGED

printf '%s\n' alice > "$HOME/pilot-principal"
for tool in gh glab; do install -m 0755 /tmp/orca-smoke/providers.sh "$HOME/.local/bin/$tool"; done
if orca-preflight status --github-host github.com --gitlab-host gitlab.com > "$evidence/providers-before.json"; then exit 1; fi
jq -e '.ready == false and .providers.github=="not-verified" and .providers.gitlab=="not-verified"' "$evidence/providers-before.json"
GH_TOKEN=test-ambient orca-provider-login github github.com > "$evidence/github-login.json" 2>"$evidence/github-login.log"
GLAB_TOKEN=test-ambient orca-provider-login gitlab gitlab.com > "$evidence/gitlab-login.json" 2>"$evidence/gitlab-login.log"
[ ! -s "$evidence/github-login.log" ] && [ ! -s "$evidence/gitlab-login.log" ]
jq -e '.ready and .providers.github=="authenticated"' "$evidence/github-login.json"
jq -e '.ready and .providers.gitlab=="authenticated"' "$evidence/gitlab-login.json"

node_path=$(find /opt/orca/runtimes -path '*/bin/node' -type f | head -1)
ln -s "$node_path" "$HOME/.local/bin/node"
printf '%s\n' '#!/bin/bash' 'exec -a codex "$HOME/.local/bin/node" /tmp/orca-smoke/codex-fixture.mjs "$@"' > "$HOME/.local/bin/codex"
chmod 0755 "$HOME/.local/bin/codex"
if orca-preflight status --agent codex --require-codex-sandbox > "$evidence/sandbox-unavailable.json"; then exit 1; fi
jq -e '.ready == false and .agent.status == "system-login-present" and .codexSandbox == "unavailable"' \
  "$evidence/sandbox-unavailable.json"
ORCA_FIXTURE_SANDBOX=available orca-preflight status --agent codex --require-codex-sandbox |
  jq -e '.ready and .codexSandbox == "available"'

for repository in api web; do
  checkout="$HOME/projects/$repository"
  mkdir -p "$checkout/.agents/skills/pilot-check"
  git -C "$checkout" init -qb main
  case "$repository" in
    api) remote=https://github.com/openreview-fixture/api.git ;;
    web) remote=https://gitlab.com/openreview-fixture/web.git ;;
  esac
  git -C "$checkout" remote add origin "$remote"
  printf '%s\n' "# $repository fixture" > "$checkout/README.md"
  printf '%s\n' 'Use the tracked pilot skill to validate this fixture.' > "$checkout/AGENTS.md"
  mkdir -p "$checkout/.agents/skills/openreview-work-planner"
  cp /tmp/orca-smoke/openreview-planner-skill.md "$checkout/.agents/skills/openreview-work-planner/SKILL.md"
  printf '%s\n' '---' 'name: pilot-check' 'description: Verify a disposable worktree.' '---' \
    'Read the exact commit SHA before reporting a review.' > "$checkout/.agents/skills/pilot-check/SKILL.md"
  git -C "$checkout" add .
  git -C "$checkout" commit -qm fixture
done
jq -n '[
  {id:"github:openreview-fixture/api",path:"/home/orca/projects/api",name:"API"},
  {id:"git:gitlab.com/openreview-fixture/web",path:"/home/orca/projects/web",name:"Web"}
]' > "$evidence/projects.json"
orca-register-projects "$evidence/projects.json" > "$evidence/config-first.json"
orca-register-projects "$evidence/projects.json" > "$evidence/config-replay.json"
jq -es '.[0].result.setups == .[1].result.setups and (.[0].result.setups | length == 2)' \
  "$evidence/config-first.json" "$evidence/config-replay.json" >/dev/null

orca_local() { orca-ide "$@" --environment local --json; }
term=$(orca_local terminal create --worktree "path:$HOME/projects/api" --title 'Pilot coordinator' | jq -er '.result.terminal.handle')
run=$(orca_local orchestration run-create --from "$term" --objective 'Disposable Docker Issue and Review workflow' | jq -er '.result.runId')
printf '%s\n' "$run" > "$evidence/run-id"

start_task() {
  stage=$1
  checkout=$2
  base=$3
  spec=$4
  dependencies=$5
  repo_id=$(orca_local worktree list | jq -er --arg path "$checkout" '.result.worktrees[]|select(.path==$path)|.repoId')
  task=$(orca_local orchestration task-create --run "$run" --from "$term" --task-title "$stage" \
    --spec-file "$spec" --deps "$dependencies" | jq -er '.result.taskId')
  printf '%s\n' "$task" > "$evidence/$stage.task"
  orca-preflight worker-start --agent codex --github-host github.com --gitlab-host gitlab.com -- \
    --run "$run" --from "$term" --task "$task" \
    --worktree new-top-level --repo "id:$repo_id" --base-branch "$base" \
    --setup skip --name "$stage" --keep-open --timeout-ms 15000 --json > "$evidence/$stage.start.json"
  jq -e '.ok and (.result.state=="ready" or .result.state=="starting")' "$evidence/$stage.start.json" >/dev/null
}

report() {
  task_file=$1
  phase=$2
  test_task=$(cat "$task_file")
  count=0
  file="$evidence/$phase.jsonl"
  # Wait for the deterministic worker's own evidence file without consuming the Run's mailbox.
  while [ "$count" -lt 20 ]; do
    if [ -f "$file" ] && jq -e --arg id "$test_task" 'select(.task==$id)' "$file" >/dev/null; then
      jq -ce --arg id "$test_task" 'select(.task==$id and .accepted and .outcome=="succeeded")' "$file"
      return
    fi
    sleep 1
    count=$((count+1))
  done
  printf 'Missing completion for %s\n' "$test_task" >&2
  return 1
}

parent=https://github.com/openreview-fixture/aggregate/issues/42
for repository in api web; do
  checkout="$HOME/projects/$repository"
  case "$repository" in
    api) issue=https://github.com/openreview-fixture/api/issues/11; change=https://github.com/openreview-fixture/api/pull/12 ;;
    web) issue=https://gitlab.com/openreview-fixture/web/-/issues/22; change=https://gitlab.com/openreview-fixture/web/-/merge_requests/23 ;;
  esac
  code="pilot-$repository-code"
  verify="pilot-$repository-review"
  base=$(git -C "$checkout" rev-parse HEAD)
  request=""
  if [ "$repository" = api ]; then request="PILOT_ASK"; fi
  printf '%s\n' "PILOT_CODE $request. Use the tracked pilot-check skill. Work only in this fixture. Issue: $issue." \
    'Placement: local Docker runtime (local), requested Linux verification.' > "$evidence/$code.txt"
  if [ "$repository" = api ]; then
    # A worker can ask while its launch is still being acknowledged.
    start_task "$code" "$checkout" "$base" "$evidence/$code.txt" '[]' &
    launch=$!
    if ! timeout 20 sh -c 'until test -s "$1"; do sleep 0.2; done' _ "$evidence/pending-question.json"; then
      cat "$evidence/code.jsonl" >&2 || true
      exit 1
    fi
    task=$(cat "$evidence/$code.task")
    dispatch=$(jq -er --arg task "$task" 'select(.task==$task)|.dispatch' "$evidence/pending-question.json")
    question=$(jq -er '.id' "$evidence/pending-question.json")
    waiting_tree=$(jq -er '.cwd' "$evidence/pending-question.json")
    [ "$(git -C "$waiting_tree" rev-parse HEAD)" = "$base" ]
    [ -z "$(git -C "$waiting_tree" status --porcelain)" ]
    orca_local orchestration inbox --terminal "run:$run" --run "$run" --full > "$evidence/question-inbox.json"
    if ! jq -e \
      --arg id "$question" --arg run "$run" --arg dispatch "$dispatch" --arg task "$task" \
      '.result.messages | any(.[]; .id==$id and .run_id==$run and .from_handle==("dispatch:"+$dispatch) and .to_handle==("run:"+$run) and .type=="question" and (.payload|fromjson|.taskId==$task and .dispatchId==$dispatch))' "$evidence/question-inbox.json" >/dev/null; then
      jq -c '.result.messages[] | {id,run_id,from_handle,to_handle,type}' "$evidence/question-inbox.json" >&2
      exit 1
    fi
    orca_local orchestration reply --id "$question" --run "$run" --from "$term" --body 'Use the stable format for this fixture.' | jq -e '.ok' >/dev/null
    wait "$launch"
    jq -e --arg dispatch "$dispatch" '.result.dispatchId==$dispatch' "$evidence/$code.start.json" >/dev/null
  else
    start_task "$code" "$checkout" "$base" "$evidence/$code.txt" '[]'
  fi
  report "$evidence/$code.task" code > "$evidence/$code.result.json"
  if [ "$repository" = api ]; then
    jq -e --arg dispatch "$dispatch" --arg tree "$waiting_tree" '.dispatch==$dispatch and .cwd==$tree' "$evidence/$code.result.json" >/dev/null
    printf '%s\n' 'Original Linux Dispatch received the human answer and resumed in the same worktree.'
  fi
  candidate=$(jq -er '.sha' "$evidence/$code.result.json")
  [ "$candidate" != "$base" ]
  code_workspace=$(jq -er '.result.workspace' "$evidence/$code.start.json")
  orca_local reference add "$parent" "$issue" "$change" --worktree "id:$code_workspace" \
    | jq -e '.ok and (.result.references | length == 3)' >/dev/null

  printf '%s\n' "PILOT_REVIEW candidate=$candidate. Read the tracked pilot-check skill, inspect the exact local candidate and do not edit files. Draft reference: $change." \
    'Placement: local Docker runtime (local), requested Linux verification.' > "$evidence/$verify.txt"
  deps=$(jq -nc --arg id "$(cat "$evidence/$code.task")" '[$id]')
  start_task "$verify" "$checkout" "$candidate" "$evidence/$verify.txt" "$deps"
  report "$evidence/$verify.task" review > "$evidence/$verify.result.json"
  [ "$(jq -er '.sha' "$evidence/$verify.result.json")" = "$candidate" ]
  [ "$(jq -er '.cwd' "$evidence/$verify.result.json")" != "$(jq -er '.cwd' "$evidence/$code.result.json")" ]
  [ -z "$(git -C "$(jq -er '.cwd' "$evidence/$verify.result.json")" status --porcelain)" ]
  review_workspace=$(jq -er '.result.workspace' "$evidence/$verify.start.json")
  orca_local reference add "$parent" "$issue" "$change" --worktree "id:$review_workspace" \
    | jq -e '.ok and (.result.references | length == 3)' >/dev/null
  jq -nc --arg repo "$repository" --arg sha "$candidate" --arg issue "$issue" --arg draft "$change" \
    '{repo:$repo,verified_sha:$sha,issue_fixture:$issue,draft_fixture:$draft,independent_review:true}'
done
orca_local orchestration task-list --run "$run" | jq -e '.ok and (.result.tasks | length == 4 and all(.[]; .status=="completed"))' >/dev/null
