import { assert, mockHost, mountWorker, test } from 'orca/testing'
import { activateWith } from './worker'
import type { ReadJSON } from './snapshot'

const options = { github: 'github.com', gitlab: 'gitlab.example.test', environment: 'pilot' }

function fixture(id: number, changed = false): ReadJSON {
  const calls = new Map<string, number>()
  return async (tool, argv) => {
    if (tool === 'orca') {
      assert.deepEqual(argv.slice(-3), ['--environment', 'pilot', '--json'])
      return argv[0] === 'project'
        ? { ok: true, result: { setups: [{ projectId: 'github:team/api', path: '/home/orca/projects/api', hostId: 'local' }] } }
        : { ok: true, result: { worktrees: [{ name: 'api-fixture', hostId: 'local', agents: [{ kind: 'codex', state: 'running' }] }] } }
    }
    const github = tool === 'gh'
    const host = github ? options.github : options.gitlab
    assert.deepEqual(argv.slice(0, 3), ['api', '--hostname', host])
    const endpoint = argv[3]
    if (endpoint === 'user') {
      const n = (calls.get(tool) ?? 0) + 1
      calls.set(tool, n)
      const actual = changed && github && n > 1 ? id + 1 : id
      return { id: actual, [github ? 'login' : 'username']: 'user-' + actual }
    }
    assert.ok(endpoint.includes(github ? 'filter=assigned' : 'scope=assigned_to_me'))
    function row(owner: number, issue: number, url: string) {
      return {
        assignees: [{ id: owner }],
        state: github ? 'open' : 'opened',
        [github ? 'number' : 'iid']: issue,
        [github ? 'html_url' : 'web_url']: url,
        title: 'task-' + issue
      }
    }
    const repo = 'https://' + host + (github ? '/team/api/' : '/team/web/-/')
    return [
      row(101, 1, repo + 'issues/1'),
      row(202, 2, repo + 'issues/2'),
      row(id, 3, 'https://unrelated.example/team/api/issues/3')
    ]
  }
}

test('keeps both provider inboxes bound to each active user and only reads the selected Orca host', async () => {
  for (const [id, issue] of [[101, 1], [202, 2]]) {
    const instance = await mountWorker({ default: (orca) => activateWith(orca, fixture(id)) }, { host: mockHost({}) })
    const response = await instance.request('inbox.refresh', options)
    assert.deepEqual(response.sources.map(({ account, issues }) => [account, issues.map((task) => task.number)]),
      [['user-' + id, [issue]], ['user-' + id, [issue]]])
    assert.equal(response.cloud.projects[0].path, '/home/orca/projects/api')
    assert.equal(response.cloud.worktrees[0].name, 'api-fixture')
    assert.deepEqual(instance.refusals, [])
    await instance.deactivate()
  }
})

test('rejects account changes without losing the other provider', async () => {
  const instance = await mountWorker({ default: (orca) => activateWith(orca, fixture(101, true)) }, { host: mockHost({}) })
  const response = await instance.request('inbox.refresh', options)
  assert.deepEqual(response.sources.map(({ status, issues }) => [status, issues.length]), [['account-changed', 0], ['ready', 1]])
  await instance.deactivate()
})

test('never calls an invalid provider host and degrades when the Orca target is offline', async () => {
  const instance = await mountWorker({ default: (orca) => activateWith(orca, async (tool, argv) => {
    assert.ok(tool !== 'gh')
    if (tool === 'orca') throw new Error('offline')
    return fixture(101)(tool, argv)
  }) }, { host: mockHost({}) })
  const response = await instance.request('inbox.refresh', { ...options, github: '--malformed-host' })
  assert.equal(response.sources[0].status, 'unavailable')
  assert.equal(response.sources[1].status, 'ready')
  assert.equal(response.cloud.observed, false)
  await instance.deactivate()
})
