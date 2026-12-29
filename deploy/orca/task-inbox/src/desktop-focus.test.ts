import { assert, test } from 'orca/testing'
import { Desktop } from './desktop'
import type { RunCLI } from './cli'

const root = '/fixtures/local'
const tree = {
  id: 'repo::' + root, path: root, repoId: 'repo', displayName: 'fix-review',
  isBare: false, isArchived: false, hostId: 'local', environment: { id: 'local' },
  git: { path: root, isBare: false, branch: 'refs/heads/fix' },
  linkedItems: [{ type: 'issue', url: 'https://github.com/team/api/issues/7' }],
}
const identity = { key: 'test-worktree', executionHostId: 'local' }
const selector = 'identity:' + identity.key
const modern = { ...tree, identity, address: { environment: 'local', worktree: selector } }
const legacy = { ...tree, address: { environment: 'local', worktree: 'id:' + tree.id } }

async function resolve(workspaceId: string, reply: unknown, branch = 'fix') {
  const calls: string[] = []
  const run: RunCLI = async (tool, args) => {
    if (tool === 'openreview-orca') {
      if (args[1] === 'profiles') return { profiles: [], active: '' }
      if (args[1] === 'context') return { root, repository: 'github.com/team/api', branch: 'fix', head: 'a'.repeat(40) }
      throw Error('unplanned CLI command')
    }
    if (args[0] === 'worktree') calls.push(args[3])
    return {
      ok: true, _meta: { runtimeId: 'local-test' },
      result: args[0] === 'status' ? { runtime: { state: 'ready', reachable: true } } : { worktree: reply },
    }
  }
  const host = { host: { call: async () => ({ workspaceId, branch }) }, storage: { get: async () => null } }
  const d = new Desktop(host as unknown as ConstructorParameters<typeof Desktop>[0], run)
  const v = await d.request({ action: 'status' })
  return { current: v.current, calls }
}

test('uses the Orca identity selector, verifies the repository and retains its issue', async () => {
  const { current, calls } = await resolve(selector, modern)
  assert.deepEqual(calls, [selector])
  assert.equal(current?.name, 'fix-review')
  assert.equal(current?.branch, 'fix')
  assert.deepEqual(current?.issues, ['https://github.com/team/api/issues/7'])
  assert.equal((await resolve(tree.id, modern)).current?.key, current?.key)
})
test('keeps raw worktree IDs working', async () => {
  const { current, calls } = await resolve(tree.id, legacy)
  assert.deepEqual(calls, ['id:' + tree.id])
  assert.equal(current?.branch, 'fix')
})
test('rejects mismatched selector, execution host, path or branch without a fallback', async () => {
  for (const result of [await resolve('identity:other', modern), await resolve(selector, legacy),
      await resolve(selector, { ...modern, identity: { ...identity, executionHostId: 'other' } }),
      await resolve(selector, { ...modern, path: '/fixtures/other' }), await resolve(selector, modern, 'elsewhere')]) {
    assert.equal(result.current, undefined)
    assert.equal(result.calls.length, 1)
  }
})
