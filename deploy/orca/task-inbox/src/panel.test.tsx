import { assert, mockHost, mount, test } from 'orca/testing'
import * as panel from './panel'
import type { Inbox } from './protocol'

const sample: Inbox = {
  sources: [
    { provider: 'github', host: 'github.com', account: 'alice', status: 'ready',
      issues: [{ number: 7, title: 'Validate API', url: 'https://github.com/team/api/issues/7' }] },
    { provider: 'gitlab', host: 'gitlab.com', account: 'alice', status: 'ready', issues: [] }
  ],
  cloud: {
    environment: 'pilot',
    configured: true,
    observed: true,
    projects: [{ name: 'API', path: '/home/orca/projects/api', host: 'local' }],
    worktrees: [{ name: 'api-checkout', host: 'local', agents: ['codex · running'] }]
  }
}

test('renders an issue link and native execution summary and supports refresh', async () => {
  let calls = 0
  const host = mockHost({ requests: { 'inbox.refresh': () => {
    calls++
    return sample
  } } })
  const screen = await mount(panel, { host })
  try {
    await screen.settled()
    assert.ok(screen.find({ text: '我的任务' }))
    assert.ok(screen.find({ text: '#7 Validate API' }), JSON.stringify({ tree: screen.tree(), errors: screen.errors }))
    assert.ok(screen.find({ text: 'api-checkout · local · codex · running' }))
    await screen.press({ text: '刷新' })
    assert.equal(calls, 2)
    assert.deepEqual(screen.errors, [])
    assert.deepEqual(screen.refusals, [])
  } finally {
    await screen.unmount()
  }
})
