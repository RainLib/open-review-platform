import { defineCheck } from 'orca/testing'

const id = '05555555-1111-4111-8111-111111111111'
const repository = 'github.com/team/platform'
const branch = 'review/issue-28'
const device = {
  active: id,
  online: true,
  profiles: [{ id, workspace: 'open-review-lab', subject: 'engineer', label: 'Mac', api: 'https://example.invalid' }],
  current: { key: 'context', name: 'platform', repository, branch, head: '2ca4916b07dc', issues: ['#28'] },
  jobs: [],
  auto: false,
  update: '',
}
const link = {
  id,
  key: 'd'.repeat(64),
  worker: true,
  bound: false,
  ready: false,
  supported: true,
  active: '',
  repository,
  branch,
}
const task = {
  id,
  label: 'team/platform #28',
  state: 'executing',
  command: 'openreview-orca personal show ' + id,
  link,
}
const sources = () => ({ key: 'snapshot', environment: 'local', sources: [] })

export default defineCheck({
  paired: {
    requests: {
      'desktop.action': () => device,
      'inbox.refresh': sources,
      'inbox.personal': () => ({
        subject: 'engineer',
        tasks: [
          {
            id: 'b5555555-1111-4111-8111-111111111111',
            label: 'team/platform #29',
            state: 'awaiting_approval',
            command: 'openreview-orca personal list',
          },
          task,
        ],
      }),
    },
  },
  empty: {
    requests: {
      'desktop.action': () => ({ ...device, active: '', profiles: [], online: false }),
      'inbox.refresh': sources,
      'inbox.personal': () => ({ subject: 'engineer', tasks: [] }),
    },
  },
})
