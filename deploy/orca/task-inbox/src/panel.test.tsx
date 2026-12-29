import { assert, mockHost, mount, test } from 'orca/testing'
import * as panel from './panel'
import type { CloudView, Inbox, Lookup } from './protocol'

const sample: Inbox = { key: 'snapshot', environment: 'local', sources: [
  { provider: 'github', host: 'github.com', account: 'alice', status: 'ready',
    issues: [{ key: 'issue-a', number: 7, title: 'Validate API', url: 'https://github.com/team/api/issues/7' }] },
  { provider: 'gitlab', host: 'gitlab.com', account: 'alice', status: 'ready', issues: [] }
] }
const matches: Lookup = { status: 'ready', truncated: false, worktrees: ['code', 'review'].map((name) =>
  ({ key: 'choice-' + name, name, repo: 'API', host: 'local', path: '/fixtures/' + name })) }
const cloud: CloudView = { environment: 'local', configured: true, observed: true,
  projects: [{ name: 'Other project', path: '/fixtures/other', host: 'local' }],
  worktrees: [{ name: 'unrelated', host: 'local', agents: ['codex · running'] }] }

test('selects an issue, shows all its matches, opens only the chosen one, and fetches the environment overview on demand', async () => {
  const calls: unknown[] = []
  const host = mockHost({ requests: {
    'inbox.refresh': () => { calls.push('refresh'); return sample },
    'inbox.dismiss': () => null,
    'inbox.lookup': (input) => { calls.push(input); return matches },
    'inbox.open': (input) => { calls.push(input); return { status: 'no-window' } },
    'inbox.overview': (input) => { calls.push(input); return cloud }
  } })
  const screen = await mount(panel, { host })
  try {
    await screen.select({ type: 'Tabs' }, 'issues')
    assert.ok(screen.find({ text: '#7 Validate API' }))
    assert.ok(screen.find({ text: '没有分配给你的开放 Issue。' }))
    assert.equal(screen.find({ text: 'unrelated · local · codex · running' }), null)
    assert.deepEqual(calls, ['refresh'])
    await screen.press({ text: '查看关联工作树' })
    assert.ok(screen.find({ text: '找到多个关联工作树，请选择要打开的一项。' }))
    assert.ok(screen.find({ text: 'local · /fixtures/review' }))
    assert.deepEqual(calls, ['refresh', { issue: 'issue-a' }])
    await screen.press({ text: '打开 review' })
    assert.ok(screen.find({ text: '该环境没有打开的 Orca 桌面窗口，工作树未打开。' }))
    assert.equal(screen.find({ text: '打开 code' }), null)
    await screen.select({ type: 'Tabs' }, 'settings')
    await screen.press({ text: '查看环境总览' })
    assert.ok(screen.find({ text: 'unrelated · local · codex · running' }))
    await screen.press({ text: '收起环境总览' })
    await screen.select({ type: 'Tabs' }, 'issues')
    await screen.press({ text: '刷新' })
    assert.deepEqual(calls, ['refresh', { issue: 'issue-a' }, { choice: 'choice-review' }, { snapshot: 'snapshot' }, 'refresh'])
    assert.deepEqual(screen.errors, [])
    assert.deepEqual(screen.warnings, [])
    assert.deepEqual(screen.refusals, [])
  } finally { await screen.unmount() }
})

test('shows the waiting cloud session on demand and keeps intervention in the original workspace', async () => {
  const screen = await mount(panel, { host: mockHost({ requests: {
    'inbox.refresh': () => ({ ...sample, environment: 'Pilot' }), 'inbox.dismiss': () => null,
    'inbox.lookup': () => matches,
    'inbox.sessions': (input) => {
      assert.equal(input.choice, 'choice-code')
      return { status: 'ready', sessions: [{ agent: 'codex', state: 'waiting' }], truncated: false }
    },
    'inbox.open': () => ({ status: 'accepted' })
  } }) })
  try {
    await screen.select({ type: 'Tabs' }, 'issues')
    await screen.press({ text: '查看关联工作树' })
    assert.equal(screen.find({ text: '等待人工' }), null)
    await screen.press({ text: '查看 code 会话' })
    assert.ok(screen.find({ text: '等待人工' }))
    assert.ok(screen.find({ text: '打开此工作树，在原会话查看问题并处理。' }))
    await screen.press({ text: '打开 code' })
    assert.ok(screen.find({ text: '在桌面的 Remote Orca Servers 选择已配对环境，再进入上面的工作树和原会话。' }))
    assert.deepEqual(screen.errors, [])
  } finally { await screen.unmount() }
})

test('distinguishes a complete empty lookup, truncated results, failed access and an expired assignment', async () => {
  let result: Lookup = { status: 'ready', truncated: false, worktrees: [] }
  const host = mockHost({ requests: {
    'inbox.refresh': () => sample, 'inbox.dismiss': () => null, 'inbox.lookup': () => result
  } })
  const screen = await mount(panel, { host })
  try {
    await screen.select({ type: 'Tabs' }, 'issues')
    await screen.press({ text: '查看关联工作树' })
    assert.ok(screen.find({ text: '所选环境没有关联此 Issue 的 Git 工作树。' }))
    result = { status: 'ready', truncated: true, worktrees: [] }
    await screen.press({ text: '重新查询工作树' })
    assert.ok(screen.find({ text: 'Orca 的查询结果已截断，仅显示已返回的工作树。' }))
    result = { status: 'unavailable' }
    await screen.press({ text: '重新查询工作树' })
    assert.ok(screen.find({ text: '无法验证当前指派或访问该环境的工作树，请检查个人登录和 Orca 连接。' }))
    result = { status: 'stale' }
    await screen.press({ text: '重新查询工作树' })
    assert.equal(screen.find({ text: '#7 Validate API' }), null)
    assert.ok(screen.find({ text: '账号、指派、环境或工作树关联已变化，请刷新任务后重新选择。' }))
  } finally { await screen.unmount() }
})

test('ignores late lookup results after an environment edit, even when the user types the previous name again', async () => {
  let started!: () => void, finish!: (result: Lookup) => void
  const pending = new Promise<Lookup>((resolve) => { finish = resolve })
  const called = new Promise<void>((resolve) => { started = resolve })
  const dismissals: unknown[] = []
  const screen = await mount(panel, { host: mockHost({ requests: {
    'inbox.refresh': () => sample, 'inbox.lookup': () => { started(); return pending },
    'inbox.dismiss': (input) => { dismissals.push(input); return null }
  } }) })
  try {
    await screen.select({ type: 'Tabs' }, 'issues')
    await screen.toggle({ testId: 'hosts' })
    const lookup = screen.press({ text: '查看关联工作树' })
    await called
    const edit = screen.type({ type: 'Input', label: 'Orca 环境 ID 或名称' }, 'Pilot', { replace: true })
    finish(matches)
    await Promise.all([lookup, edit])
    await screen.type({ type: 'Input', label: 'Orca 环境 ID 或名称' }, 'local', { replace: true })
    assert.equal(screen.find({ text: '打开 code' }), null)
    assert.equal(screen.find({ text: '#7 Validate API' }), null)
    assert.deepEqual(dismissals, [{ snapshot: 'snapshot' }])
    assert.deepEqual(screen.errors, [])
  } finally { await screen.unmount() }
})

test('a late open receipt cannot replace the result for a newly selected issue', async () => {
  const second = { key: 'issue-b', number: 8, title: 'Validate web', url: 'https://gitlab.com/team/web/-/issues/8' }
  const data = { ...sample, sources: [sample.sources[0], { ...sample.sources[1], issues: [second] }] }
  let started!: () => void, finish!: () => void
  const called = new Promise<void>((resolve) => { started = resolve })
  const pending = new Promise<void>((resolve) => { finish = resolve })
  const screen = await mount(panel, { host: mockHost({ requests: {
    'inbox.refresh': () => data,
    'inbox.lookup': (input) => input.issue === second.key ? { status: 'ready', truncated: false, worktrees: [] } : matches,
    'inbox.open': async () => { started(); await pending; return { status: 'requested' } }
  } }) })
  try {
    await screen.select({ type: 'Tabs' }, 'issues')
    await screen.press(screen.findAll({ text: '查看关联工作树' })[0])
    const opening = screen.press({ text: '打开 review' })
    await called
    const switching = screen.press({ text: '查看关联工作树' })
    finish()
    await Promise.all([opening, switching])
    assert.ok(screen.find({ text: '所选环境没有关联此 Issue 的 Git 工作树。' }))
    assert.equal(screen.find({ text: '已请求该环境的 Orca 窗口打开工作树，请在窗口中查看。' }), null)
  } finally { await screen.unmount() }
})

test('paired task controls require a second action and display a bounded diff', async () => {
 const actions:string[]=[]
 const id='05555555-1111-4111-8111-111111111111'
 const link={id,key:'d'.repeat(64),repository:'github.com/team/api',branch:'review/'+id,worker:true,active:'',ready:false,bound:false,supported:true}
 const screen=await mount(panel,{host:mockHost({requests:{
 'inbox.refresh':()=>sample,
 'inbox.personal':()=>({subject:'engineer',tasks:[{id,link,label:'team/api #7',state:'executing',command:'personal show'}]}),
 'desktop.action':req=>{
 actions.push(req.action)
 return {active:id,profiles:[{id,label:'Mac',api:'https://example.invalid',workspace:'lab',subject:'engineer'}],current:{key:'context',repository:link.repository,name:'api',branch:link.branch},jobs:[],auto:false,update:'',online:true,
 ...(req.action==='diff'?{preview:{path:'main.go',count:1,index:0,diff:'- old\n+ new'}}:{})}
 }
 }})})
 try{
 assert.ok(screen.find({text:'lab'}))
 assert.ok(screen.find({text:'在线'}))
 assert.ok(screen.find({text:'执行中'}))
 assert.ok(screen.find({testId:'commands-' + id}))
 assert.ok(screen.find({text:'当前工作树已关联'}))
 await screen.press({text:'查看本地差异'})
 assert.ok(screen.find({text:'main.go · 1 / 1'}))
 await screen.press({text:'加入 Worker 协同'})
 assert.deepEqual(actions,['status','diff','preflight'])
 await screen.press({text:'确认加入 Worker 协同'})
 assert.deepEqual(actions,['status','diff','preflight','start'])
 assert.deepEqual(screen.errors,[])
 }finally{await screen.unmount()}
})

test('identifies listeners independently of the current page and confirms only the chosen task', async () => {
  const paused: string[] = []
  const jobs = ['team/api · Issue #7', 'team/ui · Issue #8', 'team/api · Issue #7'].map((label, i) => ({
    id: '05555555-' + (1100 + i) + '-4111-8111-111111111111', label, state: '监听中', version: 4, conflicts: [],
  }))
  const screen = await mount(panel, { host: mockHost({ requests: {
    'inbox.refresh': () => sample, 'inbox.dismiss': () => null,
    'inbox.personal': () => ({ subject: 'member', tasks: [] }),
    'desktop.action': req => {
      if (req.action === 'pause' && req.id) paused.push(req.id)
      return {
        profiles: [{ id: 'local', label: 'Mac', api: 'https://example.invalid', workspace: 'lab', subject: 'member' }],
        active: 'local', online: true, auto: false, update: '',
        jobs: jobs.map(job => paused.includes(job.id) ? { ...job, state: '已暂停' } : job),
      }
    },
  } }) })
  try {
    const target = '暂停监听 · team/ui · Issue #8'
    assert.ok(screen.find({ text: '暂停监听 · team/api · Issue #7 · 任务 05555555-1100' }))
    assert.ok(screen.find({ text: '暂停监听 · team/api · Issue #7 · 任务 05555555-1102' }))
    await screen.press({ text: target })
    await screen.press({ text: '取消' })
    assert.deepEqual(paused, [])
    await screen.press({ text: target })
    await screen.press({ text: '确认' + target })
    assert.deepEqual(paused, [jobs[1].id])
    assert.ok(screen.find({ text: 'team/ui · Issue #8' }))
    assert.equal(screen.find({ text: target }), null)
    assert.deepEqual(screen.errors, [])
  } finally { await screen.unmount() }
})

test('sends a JSON-compatible queue request even when there is no focused worktree', async () => {
  const requests: unknown[] = []
  const screen = await mount(panel, { host: mockHost({ requests: {
    'inbox.refresh': () => sample, 'inbox.dismiss': () => null,
    'desktop.action': () => ({ profiles: [], active: '', jobs: [], auto: false, online: false, update: '' }),
    'inbox.personal': input => { requests.push(input); return { subject: 'member', tasks: [] } },
  } }) })
  try {
    await screen.press({ text: '同步平台待办' })
    assert.deepEqual(requests.at(-1), { offset: 0, search: '' })
    assert.ok(screen.find({ text: '本页暂无平台待办' }))
  } finally { await screen.unmount() }
})

test('limits queue focus to repository, branch and issue hints on a paired device', async () => {
  const requests: unknown[] = []
  const repository = 'github.com/team/api'
  const branch = 'feature'
  const screen = await mount(panel, { host: mockHost({ requests: {
    'inbox.refresh': () => sample, 'inbox.dismiss': () => null,
    'desktop.action': () => ({
      profiles: [{ id: 'local', label: 'Mac', api: 'https://example.invalid', workspace: 'lab', subject: 'member' }],
      active: 'local', online: true, current: { repository, branch, key: 'context', name: 'local tree' },
      jobs: [], auto: false, update: '',
    }),
    'inbox.personal': input => { requests.push(input); return { subject: 'member', tasks: [] } },
  } }) })
  try {
    await screen.press({ text: '同步平台待办' })
    assert.deepEqual(requests.at(-1), { offset: 0, search: '', focus: { repository, branch, issues: [] } })
    assert.deepEqual(screen.errors, [])
  } finally { await screen.unmount() }
})

test('keeps an issue-only match distinct from a bound branch and hides raw identifiers until expanded', async () => {
  const id = '25555555-1111-4111-8111-111111111111'
  const repository = 'github.com/team/api'
  const issue = 'https://github.com/team/api/issues/7'
  const link = { id, repository, issue, key:'d'.repeat(64), branch:'review/'+id, worker:false, active:'', ready:false, bound:false, supported:false }
  const screen = await mount(panel, { host: mockHost({ requests: {
    'inbox.refresh': () => sample,
    'desktop.action': () => ({
      profiles:[{id, workspace:'lab', subject:'dev', label:'Mac', api:'https://example.invalid'}],
      active:id, online:true, jobs:[], auto:false, update:'',
      current: {repository, branch:'other', name:'api', key:'local', issues:[issue]},
    }),
    'inbox.personal': () => ({subject:'dev', tasks:[{id,link,label:'team/api #7',state:'awaiting_acceptance',command:'personal show'}]}),
  } }) })
  try {
    assert.ok(screen.find({text:'Issue #7'}))
    assert.ok(screen.find({text:'同一 Issue · 分支不同'}))
    assert.equal(screen.find({text:'当前工作树已关联'}),null)
    assert.equal(screen.find({text:'任务分支 · '+link.branch}),null)
    await screen.toggle({testId:'commands-'+id})
    assert.ok(screen.find({text:'任务分支 · '+link.branch}))
    assert.deepEqual(screen.errors,[])
  } finally { await screen.unmount() }
})

test('groups Issue actions with the matching title and filters within the loaded page', async () => {
  const screen = await mount(panel, {host:mockHost({requests:{
    'inbox.refresh':()=>sample,
    'inbox.lookup':()=>matches,
    'inbox.dismiss':()=>null,
  }})})
  try {
    await screen.select({type:'Tabs'},'issues')
    await screen.type({label:'筛选本页 Issue'},'missing',{replace:true})
    assert.equal(screen.find({text:'查看关联工作树'}),null)
    await screen.type({label:'筛选本页 Issue'},'team/api',{replace:true})
    assert.ok(screen.find({text:'#7 Validate API'}))
    assert.ok(screen.find({text:'打开 Issue ↗'}))
    await screen.press({text:'查看关联工作树'})
    assert.ok(screen.find({text:'打开 code'}))
    assert.deepEqual(screen.errors,[])
  } finally {await screen.unmount()}
})

test('switches saved accounts without exposing the previous personal queue and supports pairing', async () => {
  const profiles = ['first','second'].map(id=>({id, label:id+' Mac', workspace:'lab',subject:id,api:'https://example.invalid'}))
  let active = 'first'
  const screen=await mount(panel,{host:mockHost({requests:{
    'desktop.action':req=>{
      if(req.action==='switch')active=String(req.id)
      return {profiles,active,online:true,jobs:[],auto:false,update:''}
    },
    'inbox.refresh':()=>sample, 'inbox.dismiss':()=>null,
    'inbox.personal':()=>({subject:active,tasks:[{id:active,label:'team/demo #4',title:active+' work',state:'executing',command:'personal show'}]}),
  }})})
  try {
    assert.ok(screen.find({text:'first work'}))
    await screen.press({text:'切换账号'})
    assert.ok(screen.find({text:'second Mac'}))
    await screen.press({text:'切换至此账号'})
    assert.equal(active,'second')
    await screen.toggle({testId:'add-account'})
    await screen.press({text:'沿用当前工作区地址'})
    assert.equal(screen.valueOf({label:'工作区标识'}),'lab')
    await screen.select({type:'Tabs'},'tasks')
    assert.equal(screen.find({text:'first work'}),null)
    assert.ok(screen.find({text:'second work'}))
    assert.deepEqual(screen.errors,[])
  }finally{await screen.unmount()}
})
