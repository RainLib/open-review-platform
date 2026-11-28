// The release's server tarball does not include the desktop plugin test renderer.
import { deepEqual, equal, ok } from 'node:assert/strict'
import { runCLI } from '/tmp/openreview-task-inbox/src/cli.ts'
import { readInbox } from '/tmp/openreview-task-inbox/src/snapshot.ts'

const expected = process.argv[2]
ok(expected === 'alice' || expected === 'bob')
const reply = await readInbox(runCLI, { github: 'github.com', gitlab: 'gitlab.com', environment: 'local' })
const number = expected === 'alice' ? 11 : 22
deepEqual(reply.sources.map(({ account, issues }) => [account, issues.map((item) => item.number)]),
  [[expected, [number]], [expected, [number]]])
equal(reply.cloud.configured, true)
equal(reply.cloud.observed, true)
equal(reply.cloud.projects.length, expected === 'alice' ? 2 : 0)
console.log(JSON.stringify({
  account: expected,
  github: reply.sources[0].issues.length,
  gitlab: reply.sources[1].issues.length,
  nativeProjects: reply.cloud.projects.length,
  nativeWorktrees: reply.cloud.worktrees.length
}))
