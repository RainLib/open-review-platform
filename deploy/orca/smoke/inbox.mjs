// Runs in the two disposable containers from smoke.sh. Providers are offline fixtures;
// all worktree searches, exact addresses and activation receipts come from native Orca.
import { deepEqual, equal, ok } from 'node:assert/strict'
import { readFileSync, writeFileSync } from 'node:fs'
import { homedir } from 'node:os'
import { runCLI } from '/tmp/openreview-task-inbox/src/cli.ts'
import { EmployeeInbox } from '/tmp/openreview-task-inbox/src/inbox.ts'

const expected = process.argv[2]
ok(expected === 'alice' || expected === 'bob')
equal(homedir(), '/home/orca')
equal(readFileSync('/home/orca/pilot-principal', 'utf8').trim(), expected)
// The second container starts with only the synthetic Bob principal and no project state.
if (expected === 'bob') {
  for (const cli of ['gh', 'glab']) writeFileSync('/home/orca/.fixture-login-' + cli, 'enrolled\n')
}
const inbox = new EmployeeInbox(runCLI)
const reply = await inbox.refresh({ github: 'github.com', gitlab: 'gitlab.com', environment: 'local' })
deepEqual(reply.sources.map(({ account, issues }) => [account, issues.map((item) => item.number)]),
  expected === 'alice' ? [['alice', [11]], ['alice', [22]]] : [['bob', [22]], ['bob', [11]]])

const results = []
for (const source of reply.sources) {
  const found = await inbox.lookup(source.issues[0].key)
  equal(found.status, 'ready')
  if (expected === 'alice') {
    const repo = source.provider === 'github' ? 'api' : 'web'
    const prefix = '/home/orca/orca/workspaces/' + repo + '/pilot-' + repo
    for (const stage of ['code', 'review']) ok(found.worktrees.some((tree) => tree.path === prefix + '-' + stage))
    const choice = found.worktrees.find((tree) => tree.path === prefix + '-review')
    const receipt = await inbox.open(choice.key)
    ok(['accepted', 'no-window'].includes(receipt.status), JSON.stringify(receipt))
    deepEqual(await inbox.open(choice.key), { status: 'stale' })
    results.push({ provider: source.provider, matches: found.worktrees.length, activation: receipt.status })
  } else {
    deepEqual(found.worktrees, [])
    results.push({ provider: source.provider, matches: 0 })
  }
}
const overview = await inbox.overview(reply.key)
equal(overview.configured, true)
equal(overview.observed, true)
equal(overview.projects.length, expected === 'alice' ? 2 : 0)
console.log(JSON.stringify({ account: expected, issues: results, environmentProjects: overview.projects.length }))
