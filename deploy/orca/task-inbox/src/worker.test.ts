import { assert, mockHost, mountWorker, test } from 'orca/testing'
import { object, type RunCLI } from './cli'
import {personal,whileAssigned} from './snapshot'
import { EmployeeInbox } from './inbox'
import { activateWith } from './worker'
import type { Lookup, Provider } from './protocol'

const options = { github: 'github.com', gitlab: 'gitlab.example.test', environment: 'Pilot' }
const repo = { github: 'team/api', gitlab: 'team/subgroup/api' }
const urls = (p: Provider, n: number) => 'https://' + options[p] + '/' + repo[p] + (p === 'gitlab' ? '/-' : '') + '/issues/' + n
const trees = ['code', 'review'].map((name) => ({
  id: 'repo-1::/fixtures/' + name, name, repo: 'API', hostId: 'local', kind: 'worktree', archived: false
}))
const identity = (name: string) => 'wt2:local:fixture-' + name

function row(p: Provider, n: number) {
  return {
    id: 800 + n, ...(p === 'github' ? { number: n, html_url: urls(p, n) } : { iid: n, project_id: 91, web_url: urls(p, n) }),
    state: p === 'github' ? 'open' : 'opened', title: 'Task ' + n, assignees: [{ id: n === 1 ? 101 : 202 }]
  }
}

type Edit = (args: string[], reply: unknown) => unknown
function fixture(id = 101) {
  const calls: string[][] = []
  const state = { id, route: 'env-pilot', revision: 1, runtime: 'fixture-runtime', edit: ((_, data) => data) as Edit }
  const run: RunCLI = async (tool, args) => {
    const call = [tool, ...args]
    calls.push(call)
    let data: unknown
    if (tool !== 'orca') {
      const p = tool === 'gh' ? 'github' : 'gitlab'
      const login = 'user-' + state.id
      if (args[0] === 'config') {
        assert.deepEqual(args, ['config', 'get', 'user', ...(p === 'gitlab' ? ['--global'] : []), '--host', options[p]])
        data = login
      } else {
        assert.deepEqual(args.slice(0, 5), ['api', '--hostname', options[p], '--method', 'GET'])
        const endpoint = args[5]
        if (endpoint === 'user') data = { id: state.id, [p === 'github' ? 'login' : 'username']: login }
        else if (endpoint === (p === 'github' ? 'user/issues?filter=assigned&state=open&sort=updated&per_page=30' :
          'issues?scope=assigned_to_me&state=opened&order_by=updated_at&sort=desc&per_page=30')) {
          const field = p === 'github' ? 'html_url' : 'web_url'
          data = [row(p, 1), row(p, 2), { ...row(p, 1), [field]: urls(p, 7) },
            { ...row(p, 1), [field]: 'https://another.example.test/team/api/issues/1' },
            { ...row(p, 1), assignees: [], assignee: { id } }, { ...row(p, 1), pull_request: {} }]
        } else {
          const n = Number(endpoint.split('/').pop())
          assert.equal(endpoint, (p === 'github' ? 'repos/team/api/issues/' : 'projects/91/issues/') + n)
          data = row(p, n)
        }
      }
    } else {
      let result: unknown
      const environment = args.at(-2)
      assert.deepEqual(args.slice(-3), ['--environment', environment, '--json'])
      if (args[0] === 'environment') {
        assert.deepEqual(args, ['environment', 'show', '--environment', options.environment, '--json'])
        result = { environment: { id: state.route, name: 'Pilot', pairingRevision: state.revision } }
      } else {
        assert.ok(environment === 'local' || environment === state.route)
        if (args[0] === 'status') result = { runtime: { state: 'ready', reachable: true } }
        else if (args[0] === 'project') result = { setups: [{ displayName: 'Admin only', path: '/other/repository', hostId: 'local' }] }
        else if (args[1] === 'ps') result = { worktrees: [{ name: 'Other work', agents: [{ kind: 'codex', state: 'running' }] }] }
        else if (args[0] === 'agent') {
          assert.deepEqual(args.slice(0, 3), ['agent', 'list', '--worktree'])
          const tree = trees.find((t) => 'identity:' + identity(t.name) === args[3])!
          result = {
            hostScope: { hostIds: [tree.hostId] }, truncated: false,
            agents: [{ agent: 'codex', state: 'blocked', hostId: tree.hostId, worktreeId: tree.id,
              lastAssistantMessage: 'private question', orcaSessionId: 'private-address' }]
          }
        } else if (args[0] === 'reference') {
          const url = args[2], p = url.startsWith('https://github.com/') ? 'github' : 'gitlab'
          const n = Number(url.split('/').pop())
          assert.ok(url === urls(p, n) || (p === 'gitlab' && url === urls(p, n).replace('/-/issues/', '/-/work_items/')))
          assert.equal(args[1], 'find')
          const selector = args[3] === '--worktree' ? args[4] : undefined
          const matches = (selector ? trees.filter((t) => 'identity:' + identity(t.name) === selector) : trees).map((workspace) => ({
            reference: { provider: p, type: 'issue', number: n, url, key: JSON.stringify([p, 'issue', options[p], url]) },
            workspace, agents: [{ mailbox: 'must-not-leave-worker' }]
          }))
          result = { kind: 'reference_matches', query: url, scope: { source: 'stored-metadata', includeArchived: false, ...(selector ? { worktree: selector } : {}) }, truncated: false, matches }
        } else if (args[1] === 'show') {
          const tree = trees.find((t) => 'id:' + t.id === args[3])!
          result = { worktree: {
            ...tree, path: '/fixtures/' + tree.name, repoId: 'repo-1', isArchived: false, isBare: false,
            git: { path: '/fixtures/' + tree.name, branch: 'refs/heads/' + tree.name, head: 'c'.repeat(40), isBare: false },
            identity: { key: identity(tree.name), executionHostId: tree.hostId }, environment: { id: environment },
            address: { worktree: 'identity:' + identity(tree.name), environment },
            linkedItems: (['github', 'gitlab'] as const).map((provider) => ({ provider, number: 1, type: 'issue', url: urls(provider, 1) }))
          } }
        } else {
          assert.deepEqual(args.slice(0, 3), ['worktree', 'activate', '--worktree'])
          const tree = trees.find((t) => 'identity:' + identity(t.name) === args[3])!
          result = { repoId: 'repo-1', worktreeId: tree.id, activated: true, hostWindow: 'requested' }
        }
      }
      data = { ok: true, result, _meta: { runtimeId: state.runtime } }
    }
    return state.edit(call, data)
  }
  return { state, calls, run, inbox: new EmployeeInbox(run) }
}

function choices(result: Lookup) {
  assert.ok(result.status === 'ready')
  return result.worktrees
}

test('reads only the selected assigned workspace and returns native session states without messages or addresses', async () => {
  const f = fixture()
  const inbox = await f.inbox.refresh(options)
  const tree = choices(await f.inbox.lookup(inbox.sources[0].issues[0].key))[0]
  assert.ok(!f.calls.some((call) => call[1] === 'agent'))
  assert.deepEqual(await f.inbox.sessions('unknown'), { status: 'stale' })
  assert.deepEqual(await f.inbox.sessions(tree.key), {
    status: 'ready', sessions: [{ agent: 'codex', state: 'blocked' }], truncated: false
  })
  assert.deepEqual(f.calls.filter((call) => call[1] === 'agent'), [
    ['orca', 'agent', 'list', '--worktree', 'identity:' + identity('code'), '--environment', 'env-pilot', '--json']
  ])
  f.state.edit = (args, reply) => {
    if (args[1] === 'agent') {
      const agents = object(object(reply).result).agents as unknown[]
      object(agents[0]).worktreeId = trees[1].id
    }
    return reply
  }
  assert.deepEqual(await f.inbox.sessions(tree.key), { status: 'stale' })
  f.state.edit = (args, reply) => {
    if (args[1] === 'agent') f.state.id = 202
    return reply
  }
  assert.deepEqual(await f.inbox.sessions(tree.key), { status: 'stale' })
  assert.ok(!f.calls.some((call) => call[2] === 'activate'))
})

test('two local accounts see only their own validated open issues, with zero background reference or overview requests', async () => {
  for (const id of [101, 202]) {
    const f = fixture(id)
    const worker = await mountWorker({ default: (orca) => activateWith(orca, f.run) }, { host: mockHost({}) })
    try {
      const response = await worker.request('inbox.refresh', options)
      for (const source of response.sources) {
        assert.equal(source.account, 'user-' + id)
        assert.deepEqual(source.issues.map((it) => it.url), [urls(source.provider, id === 101 ? 1 : 2)])
      }
      assert.deepEqual(f.calls.filter((c) => c[0] === 'orca').map((c) => c[1]), ['environment', 'status'])
      const admin = await worker.request('inbox.overview', { snapshot: response.key })
      assert.equal(admin.projects[0].name, 'Admin only')
      assert.deepEqual(admin.worktrees[0].agents, ['codex · running'])
      assert.deepEqual(worker.refusals, [])
    } finally { await worker.deactivate() }
  }
})

test('local and paired choices open only an explicitly selected Git worktree for the exact GitHub or GitLab issue', async () => {
  for (const environment of ['local', 'Pilot']) {
    for (const provider of ['github', 'gitlab'] as const) {
      const f = fixture()
      const inbox = await f.inbox.refresh({ ...options, environment })
      const issue = inbox.sources.find((s) => s.provider === provider)!.issues[0]
      const found = choices(await f.inbox.lookup(issue.key))
      assert.deepEqual(found.map((t) => t.name), ['code', 'review'])
      assert.ok(!JSON.stringify(found).includes('must-not-leave-worker'))
      assert.deepEqual(f.calls.filter((c) => c[2] === 'activate'), [])
      assert.deepEqual(await f.inbox.open(found[1].key), { status: 'requested' })
      assert.deepEqual(await f.inbox.open(found[1].key), { status: 'stale' })
      const target = environment === 'local' ? 'local' : 'env-pilot'
      const selector = 'identity:' + identity('review')
      assert.deepEqual(f.calls.filter((c) => c[1] === 'reference').map((c) => c.slice(1)), [
        ['reference', 'find', issue.url, '--environment', target, '--json'],
        ['reference', 'find', issue.url, '--worktree', selector, '--environment', target, '--json']
      ])
      assert.deepEqual(f.calls.filter((c) => c[2] === 'activate'), [['orca', 'worktree', 'activate', '--worktree', selector, '--environment', target, '--json']])
    }
  }
})

test('rejects forged panel inputs, foreign panel handles, switched issues and old refreshes', async () => {
  const f = fixture()
  const worker = await mountWorker({ default: (orca) => activateWith(orca, f.run) }, { host: mockHost({}) })
  try {
    const data = await worker.request('inbox.refresh', options)
    const issue = data.sources[0].issues[0]
    const before = f.calls.length
    assert.deepEqual(await worker.request('inbox.lookup', { issue: issue.url }), { status: 'stale' })
    assert.deepEqual(await worker.request('inbox.lookup', { issue: issue.key }, { panel: 'another-panel' }), { status: 'stale' })
    await assert.rejects(worker.request('inbox.lookup', { issue: issue.key, host: 'other.example', environment: 'local' } as { issue: string }))
    assert.deepEqual(await worker.request('inbox.open', { choice: 'active' }), { status: 'stale' })
    assert.equal(f.calls.length, before)
    const first = choices(await worker.request('inbox.lookup', { issue: issue.key }))[0]
    const second = choices(await worker.request('inbox.lookup', { issue: data.sources[1].issues[0].key }))[0]
    assert.deepEqual(await worker.request('inbox.open', { choice: first.key }), { status: 'stale' })
    await worker.request('inbox.refresh', { ...options, environment: 'local' })
    assert.deepEqual(await worker.request('inbox.open', { choice: second.key }), { status: 'stale' })
    assert.deepEqual(await worker.request('inbox.lookup', { issue: issue.key }), { status: 'stale' })
    assert.equal(f.calls.filter((c) => c[2] === 'activate').length, 0)
  } finally { await worker.deactivate() }
})

test('excludes folders, archives, unrelated issue URLs, PRs and environment-wide rows, and identifies malformed or truncated searches', async () => {
  const f = fixture()
  const issue = (await f.inbox.refresh(options)).sources[0].issues[0]
  function search(edit: (result: Record<string, unknown>) => unknown) {
    f.state.edit = (c, raw) => c[1] === 'reference' ? { ...object(raw), result: edit(object(object(raw).result)) } : raw
    return f.inbox.lookup(issue.key)
  }
  const empty = await search((result) => {
    const [match] = result.matches as { workspace: object; reference: object }[]
    return { ...result, matches: [
      { ...match, workspace: { ...match.workspace, kind: 'folder' } }, { ...match, workspace: { ...match.workspace, archived: true } },
      { ...match, reference: { ...match.reference, url: 'https://github.com/other/api/issues/1' } },
      { ...match, reference: { ...match.reference, provider: 'gitlab' } }, { ...match, reference: { ...match.reference, type: 'pr' } }
    ] }
  })
  assert.deepEqual(empty, { status: 'ready', worktrees: [], truncated: false })
  assert.deepEqual(await search((r) => ({ ...r, matches: [], truncated: true })), { status: 'ready', worktrees: [], truncated: true })
  for (const change of [{ kind: 'worktree_list' }, { query: urls('gitlab', 1) }, { matches: [{}] }, { scope: {} }, { truncated: null }]) {
    assert.deepEqual(await search((r) => ({ ...r, ...change })), { status: 'unavailable' })
  }
  assert.equal(f.calls.filter((c) => c[2] === 'activate' || c[2] === 'ps').length, 0)
})

test('supports native GitHub namespace casing, source-qualified links and GitLab issue work-item URLs', async () => {
  for (const provider of ['github', 'gitlab'] as const) {
    const f = fixture()
    f.state.edit = (call, reply) => {
      if (call[0] === 'glab' && call[1] === 'api' && call.at(-1) !== 'user') {
        const workItem = (row: Record<string, unknown>) => ({ ...row, web_url: String(row.web_url).replace('/-/issues/', '/-/work_items/') })
        return Array.isArray(reply) ? reply.map(workItem) : workItem(object(reply))
      }
      if (call[1] !== 'reference') return reply
      const result = object(object(reply).result)
      const matches = (result.matches as { reference: object }[]).map((m, index) => {
        const source = { provider: 'github', owner: 'Team', repo: 'API', host: 'github.com' }
        const link = provider === 'gitlab' ? { url: urls('gitlab', 1) } : index === 0
          ? { url: 'https://github.com/Team/API/issues/1' } : { url: undefined, taskSourceContext: { providerIdentity: source } }
        return { ...m, reference: { ...m.reference, ...link } }
      })
      return { ...object(reply), result: { ...result, matches } }
    }
    const issue = (await f.inbox.refresh(options)).sources.find((s) => s.provider === provider)!.issues[0]
    const found = choices(await f.inbox.lookup(issue.key))
    assert.equal(found.length, 2)
    assert.deepEqual(await f.inbox.open(found[1].key), { status: 'requested' })
  }
})

test('a restarted runtime after the scoped reference read is rejected before activation', async () => {
  const f = fixture()
  const inbox = await f.inbox.refresh({ ...options, environment: 'local' })
  const tree = choices(await f.inbox.lookup(inbox.sources[0].issues[0].key))[0]
  f.state.edit = (c, r) => {
    if (c[1] === 'reference' && c.includes('--worktree')) f.state.runtime = 'replacement-runtime'
    return r
  }
  assert.deepEqual(await f.inbox.open(tree.key), { status: 'stale' })
  assert.equal(f.calls.filter((c) => c[2] === 'activate').length, 0)
})

test('account, assignment, exact metadata, route and runtime are rechecked before any activation', async () => {
  const edits: Edit[] = [
    (c, r) => c[1] === 'config' ? 'other-account' : r,
    (c, r) => c.at(-1) === 'user' ? { ...object(r), id: 999 } : r,
    (c, r) => c.at(-1) === 'repos/team/api/issues/1' ? { ...object(r), assignees: [{ id: 202 }] } : r,
    (c, r) => c.at(-1) === 'repos/team/api/issues/1' ? { ...object(r), state: 'closed' } : r,
    (c, r) => c.at(-1) === 'repos/team/api/issues/1' ? { ...object(r), id: 9001 } : r,
    (c, r) => c.at(-1) === 'repos/team/api/issues/1' ? { ...object(r), html_url: urls('github', 2) } : r,
    (c, r) => c[2] === 'show' && c[1] === 'worktree' ? { ...object(r), result: { worktree: { ...object(object(object(r).result).worktree), linkedItems: [] } } } : r,
    (c, r) => c[2] === 'show' && c[1] === 'worktree' ? { ...object(r), result: { worktree: { ...object(object(object(r).result).worktree), hostId: 'ssh:other' } } } : r,
    (c, r) => c[1] === 'reference' ? { ...object(r), result: { ...object(object(r).result), matches: [] } } : r,
    (c, r) => c[1] === 'environment' ? { ...object(r), result: { environment: { id: 'another', name: 'Pilot', pairingRevision: 1 } } } : r,
    (c, r) => c[1] === 'environment' ? { ...object(r), result: { environment: { id: 'env-pilot', name: 'Pilot', pairingRevision: 2 } } } : r,
    (c, r) => c[1] === 'worktree' ? { ...object(r), _meta: { runtimeId: 'restarted' } } : r
  ]
  for (const edit of edits) {
    const f = fixture()
    const issue = (await f.inbox.refresh(options)).sources[0].issues[0]
    const tree = choices(await f.inbox.lookup(issue.key))[0]
    f.state.edit = edit
    assert.deepEqual(await f.inbox.open(tree.key), { status: 'stale' })
    assert.equal(f.calls.filter((c) => c[2] === 'activate').length, 0)
  }
})

test('account switches mid-refresh or mid-lookup and local authentication failures never expose the matching results', async () => {
  const f = fixture()
  let reads = 0
  f.state.edit = (c, r) => c[0] === 'gh' && c.at(-1) === 'user' && ++reads === 2 ? { ...object(r), id: 909 } : r
  assert.deepEqual((await f.inbox.refresh(options)).sources.map((s) => [s.status, s.issues.length]), [['account-changed', 0], ['ready', 1]])
  const issue = (await f.inbox.refresh(options)).sources[0].issues[0]
  reads = 0
  f.state.edit = (c, r) => c.at(-1) === 'repos/team/api/issues/1' && ++reads === 2 ? { ...object(r), assignees: [] } : r
  assert.deepEqual(await f.inbox.lookup(issue.key), { status: 'stale' })
  f.state.edit = (c, r) => { if (c[1] === 'config' || c[1] === 'status') throw new Error('offline'); return r }
  assert.deepEqual((await f.inbox.refresh({ ...options, github: '--malformed', environment: '--help' })).sources.map((s) => s.status), ['unavailable', 'unavailable'])
  assert.ok(!f.calls.some((c) => c.includes('--malformed') || c.includes('--help')))
})

test('new and legacy activation receipts require the exact target and never claim desktop navigation', async () => {
  for (const [fields, status] of [
    [{ hostWindow: undefined }, 'accepted'], [{ hostWindow: 'none' }, 'no-window'], [{ hostWindow: 'unavailable' }, 'window-unavailable'],
    [{ hostWindow: 'unknown' }, 'unconfirmed'], [{ activated: undefined }, 'unconfirmed'], [{ activated: 'true' }, 'unconfirmed'],
    [{ repoId: 'another' }, 'unconfirmed'], [{ worktreeId: trees[1].id }, 'unconfirmed']
  ] as const) {
    const f = fixture()
    const issue = (await f.inbox.refresh(options)).sources[0].issues[0]
    const tree = choices(await f.inbox.lookup(issue.key))[0]
    f.state.edit = (c, raw) => c[2] === 'activate' ? { ...object(raw), result: { ...object(object(raw).result), ...fields } } : raw
    assert.deepEqual(await f.inbox.open(tree.key), { status })
    assert.equal(f.calls.filter((c) => c[2] === 'activate').length, 1)
  }
})

test('changing selection, dismissing, aborting or switching accounts during an in-flight open cancels the native action', async () => {
  for (const switchDuringOpen of ['lookup', 'dismiss', 'abort', 'account']) {
    const f = fixture()
    const inbox = await f.inbox.refresh(options)
    const tree = choices(await f.inbox.lookup(inbox.sources[0].issues[0].key))[0]
    let reached!: () => void, resume!: () => void
    const atFind = new Promise<void>((resolve) => { reached = resolve })
    const gate = new Promise<void>((resolve) => { resume = resolve })
    f.state.edit = async (c, raw) => {
      if (c[1] === 'reference' && c.includes('--worktree')) { reached(); await gate }
      return raw
    }
    const controller = new AbortController()
    const opening = f.inbox.open(tree.key, controller.signal)
    await atFind
    assert.deepEqual(await f.inbox.open(tree.key), { status: 'stale' })
    if (switchDuringOpen === 'lookup') await f.inbox.lookup(inbox.sources[1].issues[0].key)
    if (switchDuringOpen === 'dismiss') f.inbox.dismiss(inbox.key)
    if (switchDuringOpen === 'abort') controller.abort()
    if (switchDuringOpen === 'account') f.state.id = 202
    resume()
    assert.deepEqual(await opening, { status: 'stale' })
    assert.equal(f.calls.filter((c) => c[2] === 'activate').length, 0)
  }
})

test('personal queue permits only a bounded list and never renders credentials or raw commands', async () => {
  const task = '11111111-1111-4111-8111-111111111111'
  const run: RunCLI = async (name, args) => {
    assert.equal(name, 'openreview-orca')
    assert.deepEqual(args, ['personal', 'list', '0'])
    return { subject: 'employee', tasks: [{ id: task, revision: 2, repository: 'team/repo', origin_number: 42,
      transfer: 'ready', command: 'ignore-me', reconciliation: 'private', token: 'fixture' }] }
  }
  const worker = await mountWorker({ default: (orca) => activateWith(orca, run) }, { host: mockHost({}) })
  try {
    await assert.rejects(worker.request('inbox.personal', { offset: -1 }))
    const q = await worker.request('inbox.personal', { offset: 0 })
    assert.deepEqual(q, { subject: 'employee', tasks: [{ id: task, label: 'team/repo #42', state: '可接手', command: 'openreview-orca personal bind ' + task }] })
  } finally { await worker.deactivate() }
})

test('GitLab paths and ports isolate identical assignments, including pagination and readback',async()=>{
 const seen:string[]=[]
 const host='forge.example.test:8443'
 const run:RunCLI=async (_tool,args)=>{
  if(args[0]==='config'){assert.equal(args.at(-1),host);return 'engineer'}
  assert.equal(args[2],host)
  const url=args.at(-1)!
  seen.push(url)
  if(url.endsWith('/user'))return {id:101,username:'engineer'}
  const root=url.split('/api/v4/')[0]
  const item={...row('gitlab',1),web_url:root+'/team/project/-/issues/1'}
  if(url.endsWith('/projects/91/issues/1'))return item
  return [item,{...item,web_url:'https://'+host+'/foreign/team/project/-/issues/1'}]
 }
 for(const prefix of ['SiteA','site-b']){
  const base='https://'+host+'/'+prefix
  const data=await personal(run,'gitlab',base+'/',2)
  assert.equal(data.source.status,'ready')
  assert.equal(data.source.issues.length,1)
  assert.equal(data.source.page,2)
  const selected=data.issues.get(data.source.issues[0].key)!
  assert.equal(await whileAssigned(run,selected,async()=>1),1)
  assert.ok(seen.some(url=>url.endsWith('&page=2')))
  assert.ok(seen.some(url=>url.endsWith('/projects/91/issues/1')))
  assert.ok(seen.every(url=>url.startsWith(base+'/api/v4/')))
  seen.length=0
 }
 for(const bad of ['http://'+host,host+'/../x',host+'/x%2Fy',host+'/x?y',host+'/x#y']){
  assert.equal((await personal(run,'gitlab',bad)).source.status,'unavailable')
 }
 assert.equal(seen.length,0)
})
