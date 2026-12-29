import {DesktopPanel,Controls,connectDesktop,relation,queueFocus} from './desktop-panel'
import { atom, Badge, Button, Card, Collapsible, Heading, Input, Link, plugin, read, Row, Separator, set, Stack, Text, type PanelContext } from 'orca'
import type { PersonalQueue, CloudView, Inbox, InboxOptions, Lookup, OpenResult, PersonalSource, SessionResult, WorktreeChoice } from './protocol'

const github = atom('github-host', 'github.com', { persist: 'plugin' })
const gitlab = atom('gitlab-host', 'gitlab.com', { persist: 'plugin' })
const environment = atom('orca-environment', 'local', { persist: 'plugin' })
const inbox = atom<{ data: Inbox; settings: string } | null>(null)
const personal = atom<PersonalQueue | 'loading' | 'offline' | null>(null)
const search=atom('')
const pageOffset = atom(0)
let personalGeneration = 0
async function loadPersonal(offset: number) {
  const generation = ++personalGeneration
  set(personal, 'loading')
  try {
    const current = queueFocus()
    const focus = current && { repository: current.repository, branch: current.branch, issues: current.issues ?? [] }
    const data = await plugin.request('inbox.personal', {
      offset, search: read(search), ...(focus ? { focus } : {}),
    }, { timeoutMs: 12000 })
    if (generation === personalGeneration) { set(personal, data); set(pageOffset, offset) }
  } catch {
    if (generation === personalGeneration) set(personal, 'offline')
  }
}
async function claimPersonal(claim:NonNullable<PersonalQueue['tasks'][number]['claim']>) {
  const generation=++personalGeneration
  set(personal,'loading')
  try {
    await plugin.request('inbox.claim',claim,{timeoutMs:20000})
    if(generation===personalGeneration) await loadPersonal(read(pageOffset))
  } catch {
    if(generation===personalGeneration) set(personal,'offline')
  }
}
function Personal() {
  const q = read(personal)
  const offset = read(pageOffset)
  return <Stack gap="xs">
    <Input label="查找平台任务 · 仓库、编号或任务 ID" value={read(search)} maxLength={80} onChange={(v)=>{set(search,v);personalGeneration++;set(pageOffset,0);set(personal,null)}}/>
    <Button disabled={q === 'loading'} onPress={() => loadPersonal(0)}>{q === 'loading' ? '正在同步' : '同步平台待办'}</Button>
    {q === 'offline' ? <Text>请确认已安装 openreview-orca 并配置个人登录。终端可运行 openreview-orca personal list 检查。</Text> : null}
    {q && typeof q === 'object' ? <Stack gap="xs">
      <Text>{'平台身份 · ' + q.subject}</Text>
      <Text muted>确认可接手后再绑定分支。配对模式下终端命令需设置 OPENREVIEW_DESKTOP=1。</Text>
      {!q.tasks.length ? <Text>本页暂无平台待办</Text> : null}
      {[...q.tasks].sort((a,b)=>relation(b.link)-relation(a.link)).map(t => <Card key={t.id}><Stack gap="xs"><Text>{t.label + ' · ' + t.state}</Text>{Controls(t.link)}<Text>{t.command}</Text>{t.handback?<Text>{"停止写入后回交，自动同步已提交源码。含未提交修改时追加 --include-worktree · "+t.handback}</Text>:null}{t.claim?<Button onPress={()=>{if(t.claim) void claimPersonal(t.claim)}}>申请接管</Button>:null}</Stack></Card>)}
      {offset ? <Button onPress={() => loadPersonal(offset - 50)}>上一页</Button> : null}
      {q.tasks.length === 50 ? <Button onPress={() => loadPersonal(offset + 50)}>下一页</Button> : null}
      <Button onPress={() => { personalGeneration++; set(personal, null) }}>清除平台视图</Button>
    </Stack> : null}
  </Stack>
}
const loading = atom(false)
const error = atom(false)
const expired = atom(false)
type Detail = {
  issue: string
  result?: Lookup
  sessions?: { choice: string; result?: SessionResult }
  opening?: boolean
  receipt?: { tree: WorktreeChoice; status: OpenResult['status'] }
}
const detail = atom<Detail | null>(null)
const overview = atom<CloudView | 'loading' | 'unavailable' | null>(null)
let inboxRequest: AbortController | undefined
let detailRequest: AbortController | undefined
let overviewRequest: AbortController | undefined

const current = (): InboxOptions => ({ github: read(github), gitlab: read(gitlab), environment: read(environment) })
function displayed() {
  const view = read(inbox)
  return view?.settings === JSON.stringify(current()) ? view.data : null
}

function clearView() {
  inboxRequest?.abort()
  detailRequest?.abort()
  overviewRequest?.abort()
  const previous = read(inbox)?.data
  if (previous) void plugin.request('inbox.dismiss', { snapshot: previous.key }).catch(() => {})
  set(inbox, null)
  set(detail, null)
  set(overview, null)
  set(error, false)
  set(expired, false)
  set(loading, false)
}

async function refresh(pages?:number[]) {
  clearView()
  const request = inboxRequest = new AbortController()
  const input = current()
  set(loading, true)
  try {
    const data = await plugin.request('inbox.refresh', pages?{...input,pages}:input, { signal: request.signal, timeoutMs: 60000 })
    const settings = JSON.stringify(input)
    if (!request.signal.aborted && JSON.stringify(current()) === settings) set(inbox, { data, settings })
  } catch {
    if (!request.signal.aborted) set(error, true)
  } finally {
    if (!request.signal.aborted) set(loading, false)
  }
}

async function lookup(snapshot: string, issue: string) {
  if (snapshot !== displayed()?.key) return
  detailRequest?.abort()
  const request = detailRequest = new AbortController()
  set(detail, { issue })
  try {
    const result = await plugin.request('inbox.lookup', { issue }, { signal: request.signal, timeoutMs: 90000 })
    if (!request.signal.aborted) {
      if (result.status === 'stale') expireView()
      else set(detail, { issue, result })
    }
  } catch {
    if (!request.signal.aborted) set(detail, { issue, result: { status: 'unavailable' } })
  }
}

async function inspectSessions(snapshot: string, issue: string, choice: string) {
  const selected = read(detail)
  if (snapshot !== displayed()?.key || selected?.issue !== issue || selected.opening || selected.receipt ||
      selected.result?.status !== 'ready' || !selected.result.worktrees.some((tree) => tree.key === choice)) return
  detailRequest?.abort()
  const request = detailRequest = new AbortController()
  set(detail, { ...selected, sessions: { choice } })
  try {
    const result = await plugin.request('inbox.sessions', { choice }, { signal: request.signal, timeoutMs: 90000 })
    if (request.signal.aborted) return
    if (result.status === 'stale') expireView()
    else set(detail, { ...selected, sessions: { choice, result } })
  } catch {
    if (!request.signal.aborted) set(detail, { ...selected, sessions: { choice, result: { status: 'unavailable' } } })
  }
}

async function open(snapshot: string, issue: string, tree: WorktreeChoice) {
  const selected = read(detail)
  if (snapshot !== displayed()?.key || selected?.issue !== issue || selected.opening || selected.receipt ||
      selected.result?.status !== 'ready' || !selected.result.worktrees.some((item) => item.key === tree.key)) return
  detailRequest?.abort()
  const request = detailRequest = new AbortController()
  set(detail, { ...selected, opening: true })
  try {
    const receipt = await plugin.request('inbox.open', { choice: tree.key }, { signal: request.signal, timeoutMs: 120000 })
    if (!request.signal.aborted) {
      if (receipt.status === 'stale') expireView()
      else set(detail, { issue, receipt: { tree, status: receipt.status } })
    }
  } catch {
    if (!request.signal.aborted) set(detail, { issue, receipt: { tree, status: 'unconfirmed' } })
  }
}

function expireView() {
  clearView()
  set(expired, true)
}

async function toggleOverview(snapshot: string) {
  if (snapshot !== displayed()?.key) return
  overviewRequest?.abort()
  if (read(overview)) {
    set(overview, null)
    return
  }
  const request = overviewRequest = new AbortController()
  set(overview, 'loading')
  try {
    const result = await plugin.request('inbox.overview', { snapshot }, { signal: request.signal, timeoutMs: 32000 })
    if (!request.signal.aborted) set(overview, result)
  } catch {
    if (!request.signal.aborted) set(overview, 'unavailable')
  }
}

export function setup(ctx: PanelContext): () => void {
  const disconnect=connectDesktop((reset)=>{
    if(reset){personalGeneration++;set(personal,null);set(pageOffset,0)}
    if(read(personal)!=='loading')void loadPersonal(read(pageOffset))
  },()=>read(ctx.visible))
  void refresh()
  const timer = setInterval(() => {
    const selected = read(detail)
    const waiting = selected && (selected.opening || (!selected.result && !selected.receipt) || (selected.sessions && !selected.sessions.result))
    if (read(ctx.visible) && !read(loading) && !waiting && read(overview) !== 'loading') void refresh(displayed()?.sources.map(s=>s.page||1))
  }, 60000)
  return () => {
    disconnect()
    clearInterval(timer)
    inboxRequest?.abort()
    detailRequest?.abort()
    overviewRequest?.abort()
  }
}

const receiptText: Record<OpenResult['status'], string> = {
  requested: '已请求该环境的 Orca 窗口打开工作树，请在窗口中查看。',
  accepted: 'Orca 已接受打开请求。此版本未提供桌面窗口回执。',
  'no-window': '该环境没有打开的 Orca 桌面窗口，工作树未打开。',
  'window-unavailable': '无法连接该环境的 Orca 桌面窗口，工作树未打开。',
  unconfirmed: '无法确认打开请求的结果，请先检查该环境的 Orca 窗口。',
  stale: '账号、指派、环境或工作树关联已变化，请刷新任务后重新选择。',
  unavailable: '无法验证当前指派或访问该环境的工作树，请检查个人登录和 Orca 连接。'
}

const sessionLabel = { waiting: '等待人工', blocked: '需要人工处理', working: '执行中', done: '已结束' }

function SessionStatus(result?: SessionResult) {
  if (!result) return <Text muted>正在读取会话状态…</Text>
  if (result.status !== 'ready') return <Text muted>暂时无法确认会话状态。</Text>
  return <Stack gap="xs">
    {result.sessions.map((s, i) => <Row key={i}>
      <Text>{s.agent}</Text><Badge>{sessionLabel[s.state]}</Badge>
    </Row>)}
    {!result.sessions.length && !result.truncated ? <Text muted>当前工作树没有可见的 Agent 会话。</Text> : null}
    {result.truncated ? <Text muted>仅显示 Orca 已返回的会话。</Text> : null}
    {result.sessions.some((s) => s.state === 'waiting' || s.state === 'blocked') ?
      <Text muted>打开此工作树，在原会话查看问题并处理。</Text> : null}
  </Stack>
}

function Worktrees(snapshot: string, selected: Detail) {
  if (selected.receipt) return <Stack gap="xs">
    <Text>{selected.receipt.tree.repo + ' / ' + selected.receipt.tree.name}</Text>
    <Text>{receiptText[selected.receipt.status]}</Text>
    {displayed()?.environment !== 'local' && ['accepted', 'no-window', 'window-unavailable', 'unconfirmed'].includes(selected.receipt.status) ?
      <Text muted>在桌面的 Remote Orca Servers 选择已配对环境，再进入上面的工作树和原会话。</Text> : null}
  </Stack>
  const result = selected.result
  if (!result) return <Text muted>正在核对当前指派并查询工作树…</Text>
  if (result.status !== 'ready') return <Text>{receiptText[result.status]}</Text>
  return <Stack gap="xs">
    {result.worktrees.length === 0 ? <Text muted>{result.truncated ? '当前结果中没有关联的 Git 工作树。' : '所选环境没有关联此 Issue 的 Git 工作树。'}</Text> : null}
    {result.worktrees.length > 1 ? <Text>找到多个关联工作树，请选择要打开的一项。</Text> : null}
    {result.truncated ? <Text>Orca 的查询结果已截断，仅显示已返回的工作树。</Text> : null}
    {result.worktrees.map((tree) => <Stack key={tree.key} gap="xs">
      <Text>{tree.repo + ' / ' + tree.name}</Text>
      <Text muted size="xs">{tree.host + ' · ' + tree.path}</Text>
      <Row>
        <Button disabled={selected.opening} onPress={() => open(snapshot, selected.issue, tree)}>{'打开 ' + tree.name}</Button>
        <Button variant="outline" size="sm" disabled={selected.opening} onPress={() => inspectSessions(snapshot, selected.issue, tree.key)}>{'查看 ' + tree.name + ' 会话'}</Button>
      </Row>
      {selected.sessions?.choice === tree.key ? SessionStatus(selected.sessions.result) : null}
    </Stack>)}
    {selected.opening ? <Text muted>正在核对关联并请求打开…</Text> : null}
  </Stack>
}

function Issues(snapshot: string, source: PersonalSource,index:number) {
  const page=source.page||1
  const turn=(value:number)=>{const state=displayed();if(state?.key===snapshot)void refresh(state.sources.map((s,i)=>i===index?value:s.page||1))}
  const selected = read(detail)
  return <Card key={source.provider+index}><Stack gap="xs">
    <Row justify="between">
      <Heading>{source.provider === 'github' ? 'GitHub' : 'GitLab'}</Heading>
      {source.account ? <Badge>{source.account}</Badge> : null}
    </Row>
    {source.host ? <Text muted size="xs">{source.host}</Text> : null}
    {source.status === 'account-changed' ? <Text muted>查询期间账号已切换，请刷新。</Text> : null}
    {source.status === 'unavailable' ? <Text muted>无法读取个人指派，请检查本机对应的 gh 或 glab 登录。</Text> : null}
    {source.status === 'ready' && source.issues.length === 0 ? <Text muted>没有分配给你的开放 Issue。</Text> : null}
    {page>1||source.more?<Row>
     {page>1?<Button onPress={()=>turn(page-1)}>上一页指派</Button>:null}
     <Text>{'第 '+page+' 页'}</Text>
     {source.more?<Button onPress={()=>turn(page+1)}>下一页指派</Button>:null}
    </Row>:null}
    {source.issues.map((issue) => <Stack key={issue.key} gap="xs">
      <Link href={issue.url}>{'#' + issue.number + ' ' + issue.title}</Link>
      <Text muted size="xs">{issue.url.split('/').slice(3, -2).filter((part) => part !== '-').join('/')}</Text>
      <Button variant="outline" size="sm" onPress={() => lookup(snapshot, issue.key)}>
        {selected?.issue === issue.key ? '重新查询工作树' : '查看关联工作树'}
      </Button>
      {selected?.issue === issue.key ? Worktrees(snapshot, selected) : null}
    </Stack>)}
  </Stack></Card>
}

function Overview(data: CloudView) {
  return <Stack gap="xs">
    <Text>{data.configured ? '已配置项目' : '暂时无法读取项目配置'}</Text>
    {data.projects.map((p) => <Text key={p.host + p.path}>{p.name} · {p.host} · {p.path}</Text>)}
    <Text>{data.observed ? '最近的工作区' : '暂时无法读取工作区'}</Text>
    {data.worktrees.map((t, i) => <Text key={t.host + t.name + i}>{[t.name, t.host, t.agents.join(' / ')].filter(Boolean).join(' · ')}</Text>)}
  </Stack>
}

export default function Panel() {
  const data = displayed()
  const cloud = data ? read(overview) : null
  const update = (target: typeof github) => (value: string) => {
    clearView()
    set(target, value)
  }
  return <Stack gap="md">
    <Row justify="between">
      <Heading>我的任务</Heading>
      <Button onPress={()=>refresh()} disabled={read(loading)}>{read(loading) ? '刷新中' : '刷新'}</Button>
    </Row>
    {DesktopPanel()}
    {Personal()}
    <Separator />
    <Text muted size="xs">显示本机个人账号最近获派的开放 Issue，每个来源每页 30 项。</Text>
    <Text>{'工作树环境 · ' + (data?.environment || read(environment).trim() || 'local')}</Text>
    {read(error) ? <Text>读取失败，请重新刷新。</Text> : null}
    {read(expired) ? <Text>{receiptText.stale}</Text> : null}
    {data?.sources.map((source,i) => Issues(data.key, source,i))}
    <Text muted>GitLab 支持 HTTPS 子路径，例如 git.example.com:8443/team。多个实例用逗号分隔，最多 5 个。</Text>
    <Collapsible title="连接设置">
      <Stack gap="xs">
        <Input label="GitHub 主机" value={read(github)} onChange={update(github)} maxLength={253} />
        <Input label="GitLab 主机" value={read(gitlab)} onChange={update(gitlab)} maxLength={2048} />
        <Input label="Orca 环境 ID 或名称" value={read(environment)} onChange={update(environment)} maxLength={100} />
      </Stack>
    </Collapsible>
    <Separator />
    <Heading>管理 · 环境总览</Heading>
    <Text muted size="xs">查看整个环境的项目配置和最近工作区。企业任务授权由 Open Review 控制台管理。</Text>
    <Button disabled={!data} onPress={() => data && toggleOverview(data.key)}>{cloud ? '收起环境总览' : '查看环境总览'}</Button>
    {cloud === 'loading' ? <Text muted>正在读取环境总览…</Text> : cloud === 'unavailable' ? <Text>暂时无法读取环境总览，请刷新。</Text> : cloud ? Overview(cloud) : null}
  </Stack>
}
