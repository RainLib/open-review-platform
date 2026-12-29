import { DesktopPanel, DesktopSettings, Controls, connectDesktop, relation, queueFocus } from './desktop-panel'
import {
  atom,
  Badge,
  Button,
  Card,
  Collapsible,
  Heading,
  Input,
  Link,
  plugin,
  read,
  Row,
  CodeView,
  Tabs,
  Tab,
  set,
  Stack,
  Text,
  type PanelContext,
} from 'orca'
import type {
  PersonalQueue,
  CloudView,
  Inbox,
  InboxOptions,
  Lookup,
  OpenResult,
  PersonalSource,
  SessionResult,
  WorktreeChoice,
} from './protocol'

const github = atom('github-host', 'github.com', { persist: 'plugin' })
const gitlab = atom('gitlab-host', 'gitlab.com', { persist: 'plugin' })
const environment = atom('orca-environment', 'local', { persist: 'plugin' })
const inbox = atom<{ data: Inbox; settings: string } | null>(null)
const personal = atom<PersonalQueue | 'loading' | 'offline' | null>(null)
const search = atom('')
const issueFilter = atom('')
const activeTab = atom('tasks')
const pageOffset = atom(0)
let personalGeneration = 0
async function loadPersonal(offset: number) {
  const generation = ++personalGeneration
  set(personal, 'loading')
  try {
    const current = queueFocus()
    const focus = current && { repository: current.repository, branch: current.branch, issues: current.issues ?? [] }
    const data = await plugin.request(
      'inbox.personal',
      {
        offset,
        search: read(search),
        ...(focus ? { focus } : {}),
      },
      { timeoutMs: 12000 },
    )
    if (generation === personalGeneration) {
      set(personal, data)
      set(pageOffset, offset)
    }
  } catch {
    if (generation === personalGeneration) set(personal, 'offline')
  }
}
async function claimPersonal(claim: NonNullable<PersonalQueue['tasks'][number]['claim']>) {
  const generation = ++personalGeneration
  set(personal, 'loading')
  try {
    await plugin.request('inbox.claim', claim, { timeoutMs: 20000 })
    if (generation === personalGeneration) await loadPersonal(read(pageOffset))
  } catch {
    if (generation === personalGeneration) set(personal, 'offline')
  }
}
const stages: Record<string, string> = {
  received: '已接收',
  awaiting_approval: '等待审批',
  execution_queued: '等待节点',
  executing: '执行中',
  needs_attention: '需处理',
  completed: '已交付',
  cancelled: '已取消',
  reviewing: '复审中',
  awaiting_acceptance: '待验收',
  accepted: '已验收',
  changes_requested: '待返工',
  superseded: '已被替代',
  approve: '待审批',
  answer: '等待答复',
  merge: '待合并',
  accept: '待验收',
  plan: '待规划',
}

function updatedLabel(at: number) {
  const d = new Date(at)
  const now = new Date()
  if (d.toDateString() === now.toDateString()) {
    return '今天 ' + String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0') + ' 更新'
  }
  return (
    (d.getFullYear() === now.getFullYear() ? '' : d.getFullYear() + '年') +
    (d.getMonth() + 1) +
    '月' +
    d.getDate() +
    '日更新'
  )
}

const taskTips: Record<string, string> = {
  待验收: '核对交付内容和复审结果，在平台确认验收。',
  待审批: '检查实施范围及验收条件，批准后继续执行。',
  等待审批: '等待管理员确认，暂时无需操作。',
  待规划: '补充需求和验收条件，生成实施计划。',
  待返工: '查看修改意见，在原工作树继续。',
  执行中: 'Orca 正在处理任务，可在工作树中查看进展。',
  等待答复: '有待答复的问题，请在原会话中回复。',
  等待节点: '计划已批准，正在等待可用节点。',
  待合并: '请在平台查看风险判断和分支保护状态。',
  复审中: '正在检查最新交付的提交。',
}

function TaskCard(task: PersonalQueue['tasks'][number]) {
  const [stage, ...notes] = task.state.split(' · ').map((part) => stages[part] ?? part)
  const warning = /冲突|核对已过期|需处理|拒绝|不符|退回|待返工|等待答复/.test(task.state + stage)
  const link = task.link
  const match = relation(link)
  const passive = link && !link.ready && !link.worker
  const fromInbox = displayed()
    ?.sources.flatMap((s) => s.issues)
    .find((i) => i.url === link?.issue)
  const title = task.title || fromInbox?.title
  return (
    <Card key={task.id}>
      <Stack gap="sm">
        <Row justify="between" align="center" gap="xs" wrap>
          <Badge tone={warning ? 'warning' : stage === '执行中' ? 'success' : 'accent'}>{stage}</Badge>
          {task.updated ? (
            <Text muted size="xs">
              {updatedLabel(task.updated)}
            </Text>
          ) : null}
        </Row>
        <Text weight="semibold">{title || task.label}</Text>
        <Row wrap gap="xs">
          {title ? (
            <Text muted size="xs">
              {task.label}
            </Text>
          ) : null}
          {task.target ? (
            <Text muted size="xs">
              {'→ ' + task.target}
            </Text>
          ) : null}
          {passive && match >= 2 ? (
            <Badge tone={match === 3 ? 'success' : 'neutral'}>
              {match === 3 ? '同一分支' : '同一 Issue · 分支不同'}
            </Badge>
          ) : null}
          {task.risk ? (
            <Badge tone={task.risk === 'low' ? 'success' : task.risk === 'high' ? 'danger' : 'warning'}>
              {task.risk === 'low' ? '低风险' : task.risk === 'high' ? '高风险' : '中风险'}
            </Badge>
          ) : null}
        </Row>
        {notes.length || taskTips[stage] ? (
          <Text muted size="sm">
            {notes.join(' · ') || taskTips[stage]}
          </Text>
        ) : null}
        {link?.issue || task.delivery ? (
          <Row wrap gap="md" align="center">
            {task.delivery ? <Link href={task.delivery.url}>{'查看 ' + task.delivery.label + ' ↗'}</Link> : null}
            {link?.issue ? <Link href={link.issue}>原始 Issue ↗</Link> : null}
          </Row>
        ) : null}
        {Controls(link)}
        {task.claim ? (
          <Button
            size="sm"
            variant="outline"
            onPress={() => {
              if (task.claim) void claimPersonal(task.claim)
            }}
          >
            申请接管
          </Button>
        ) : null}
        <Collapsible key={'commands-' + task.id} title="任务详情与终端命令">
          <Stack gap="xs">
            <Text muted size="xs">
              {'任务 · ' + task.id}
            </Text>
            {link ? <Text size="xs">{'任务分支 · ' + link.branch}</Text> : null}
            <Text muted size="xs">
              确认可接手后再绑定分支。配对模式需设置 OPENREVIEW_DESKTOP=1。
            </Text>
            <CodeView label="本机执行" language="shell" code={task.command} wrap />
            {task.handback ? (
              <Stack gap="xs">
                <Text muted size="xs">
                  停止写入后回交。含未提交修改时追加 --include-worktree。
                </Text>
                <CodeView label="回交" language="shell" code={task.handback} wrap />
              </Stack>
            ) : null}
          </Stack>
        </Collapsible>
      </Stack>
    </Card>
  )
}

function Personal() {
  const q = read(personal)
  const offset = read(pageOffset)
  const tasks = q && typeof q === 'object' ? [...q.tasks].sort((a, b) => relation(b.link) - relation(a.link)) : []
  const connected = tasks.filter((t) => relation(t.link) === 3)
  return (
    <Stack gap="sm">
      <Row justify="between" align="center" wrap>
        <Heading level={3}>平台待办</Heading>
        <Button variant="ghost" size="sm" icon="refresh" disabled={q === 'loading'} onPress={() => loadPersonal(0)}>
          {q === 'loading' ? '正在同步' : '同步平台待办'}
        </Button>
      </Row>
      <Input
        type="search"
        labelHidden
        label="查找平台任务 · 仓库、编号或任务 ID"
        placeholder="搜索任务标题、仓库或编号"
        onSubmit={() => loadPersonal(0)}
        value={read(search)}
        maxLength={80}
        onChange={(v) => {
          set(search, v)
          personalGeneration++
          set(pageOffset, 0)
          set(personal, null)
        }}
      />
      {q === 'offline' ? (
        <Text tone="warning" size="sm">
          待办暂时不可用。请检查个人登录和 openreview-orca 连接后重试。
        </Text>
      ) : null}
      {!q ? (
        <Text muted size="sm">
          点击「同步平台待办」加载当前筛选结果。
        </Text>
      ) : null}
      {q && typeof q === 'object' ? (
        <Stack gap="sm">
          <Text muted size="xs">
            {[
              '本页 ' + tasks.length + ' 项',
              connected.length ? connected.length + ' 项在当前分支' : '',
              tasks.some((t) => relation(t.link) === 2) ? '相关 Issue 已置顶' : '',
            ]
              .filter(Boolean)
              .join(' · ')}
          </Text>
          {!tasks.length ? <Text muted>本页暂无平台待办</Text> : null}
          {tasks.map(TaskCard)}
          <Row justify="between" wrap>
            {offset ? (
              <Button size="sm" onPress={() => loadPersonal(offset - 50)}>
                上一页
              </Button>
            ) : null}
            {q.tasks.length >= 50 ? (
              <Button size="sm" onPress={() => loadPersonal(offset + 50)}>
                下一页
              </Button>
            ) : null}
            <Button
              variant="ghost"
              size="sm"
              onPress={() => {
                personalGeneration++
                set(personal, null)
              }}
            >
              清除平台视图
            </Button>
          </Row>
        </Stack>
      ) : null}
    </Stack>
  )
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

async function refresh(pages?: number[]) {
  clearView()
  const request = (inboxRequest = new AbortController())
  const input = current()
  set(loading, true)
  try {
    const data = await plugin.request('inbox.refresh', pages ? { ...input, pages } : input, {
      signal: request.signal,
      timeoutMs: 60000,
    })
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
  const request = (detailRequest = new AbortController())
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
  if (
    snapshot !== displayed()?.key ||
    selected?.issue !== issue ||
    selected.opening ||
    selected.receipt ||
    selected.result?.status !== 'ready' ||
    !selected.result.worktrees.some((tree) => tree.key === choice)
  )
    return
  detailRequest?.abort()
  const request = (detailRequest = new AbortController())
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
  if (
    snapshot !== displayed()?.key ||
    selected?.issue !== issue ||
    selected.opening ||
    selected.receipt ||
    selected.result?.status !== 'ready' ||
    !selected.result.worktrees.some((item) => item.key === tree.key)
  )
    return
  detailRequest?.abort()
  const request = (detailRequest = new AbortController())
  set(detail, { ...selected, opening: true })
  try {
    const receipt = await plugin.request(
      'inbox.open',
      { choice: tree.key },
      { signal: request.signal, timeoutMs: 120000 },
    )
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
  const request = (overviewRequest = new AbortController())
  set(overview, 'loading')
  try {
    const result = await plugin.request('inbox.overview', { snapshot }, { signal: request.signal, timeoutMs: 32000 })
    if (!request.signal.aborted) set(overview, result)
  } catch {
    if (!request.signal.aborted) set(overview, 'unavailable')
  }
}

export function setup(ctx: PanelContext): () => void {
  const disconnect = connectDesktop(
    (reset) => {
      if (reset) {
        personalGeneration++
        set(personal, null)
        set(pageOffset, 0)
      }
      if (read(personal) !== 'loading') void loadPersonal(read(pageOffset))
    },
    () => read(ctx.visible),
    () => {
      personalGeneration++
      set(personal, null)
      set(pageOffset, 0)
      set(search, '')
      set(issueFilter, '')
      void refresh()
    },
  )
  void refresh()
  const timer = setInterval(() => {
    const selected = read(detail)
    const waiting =
      selected &&
      (selected.opening ||
        (!selected.result && !selected.receipt) ||
        (selected.sessions && !selected.sessions.result))
    if (read(ctx.visible) && !read(loading) && !waiting && read(overview) !== 'loading')
      void refresh(displayed()?.sources.map((s) => s.page || 1))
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
  unavailable: '无法验证当前指派或访问该环境的工作树，请检查个人登录和 Orca 连接。',
}

const sessionLabel = { waiting: '等待人工', blocked: '需要人工处理', working: '执行中', done: '已结束' }

function SessionStatus(result?: SessionResult) {
  if (!result) return <Text muted>正在读取会话状态…</Text>
  if (result.status !== 'ready') return <Text muted>暂时无法确认会话状态。</Text>
  return (
    <Stack gap="xs">
      {result.sessions.map((s, i) => (
        <Row key={i}>
          <Text>{s.agent}</Text>
          <Badge>{sessionLabel[s.state]}</Badge>
        </Row>
      ))}
      {!result.sessions.length && !result.truncated ? <Text muted>当前工作树没有可见的 Agent 会话。</Text> : null}
      {result.truncated ? <Text muted>仅显示 Orca 已返回的会话。</Text> : null}
      {result.sessions.some((s) => s.state === 'waiting' || s.state === 'blocked') ? (
        <Text muted>打开此工作树，在原会话查看问题并处理。</Text>
      ) : null}
    </Stack>
  )
}

function Worktrees(snapshot: string, selected: Detail) {
  if (selected.receipt)
    return (
      <Stack gap="xs">
        <Text>{selected.receipt.tree.repo + ' / ' + selected.receipt.tree.name}</Text>
        <Text>{receiptText[selected.receipt.status]}</Text>
        {displayed()?.environment !== 'local' &&
        ['accepted', 'no-window', 'window-unavailable', 'unconfirmed'].includes(selected.receipt.status) ? (
          <Text muted>在桌面的 Remote Orca Servers 选择已配对环境，再进入上面的工作树和原会话。</Text>
        ) : null}
      </Stack>
    )
  const result = selected.result
  if (!result) return <Text muted>正在核对当前指派并查询工作树…</Text>
  if (result.status !== 'ready') return <Text>{receiptText[result.status]}</Text>
  return (
    <Stack gap="xs">
      {result.worktrees.length === 0 ? (
        <Text muted>
          {result.truncated ? '当前结果中没有关联的 Git 工作树。' : '所选环境没有关联此 Issue 的 Git 工作树。'}
        </Text>
      ) : null}
      {result.worktrees.length > 1 ? <Text>找到多个关联工作树，请选择要打开的一项。</Text> : null}
      {result.truncated ? <Text>Orca 的查询结果已截断，仅显示已返回的工作树。</Text> : null}
      {result.worktrees.map((tree) => (
        <Stack key={tree.key} gap="xs">
          <Text>{tree.repo + ' / ' + tree.name}</Text>
          <Text muted size="xs">
            {tree.host + ' · ' + tree.path}
          </Text>
          <Row wrap>
            <Button disabled={selected.opening} onPress={() => open(snapshot, selected.issue, tree)}>
              {'打开 ' + tree.name}
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={selected.opening}
              onPress={() => inspectSessions(snapshot, selected.issue, tree.key)}
            >
              {'查看 ' + tree.name + ' 会话'}
            </Button>
          </Row>
          {selected.sessions?.choice === tree.key ? SessionStatus(selected.sessions.result) : null}
        </Stack>
      ))}
      {selected.opening ? <Text muted>正在核对关联并请求打开…</Text> : null}
    </Stack>
  )
}

function Issues(snapshot: string, source: PersonalSource, index: number) {
  const page = source.page || 1
  const turn = (value: number) => {
    const state = displayed()
    if (state?.key === snapshot) void refresh(state.sources.map((s, i) => (i === index ? value : s.page || 1)))
  }
  const selected = read(detail)
  const query = read(issueFilter).trim().toLowerCase()
  const current = queueFocus()
  const repoName = (url: string) =>
    url.slice(('https://' + source.host + '/').length).replace(/\/(?:-\/)?(?:issues|work_items)\/\d+$/, '')
  const focus = (url: string) =>
    current?.issues?.includes(url) ? 2 : current?.repository === source.host + '/' + repoName(url) ? 1 : 0
  const rows = source.issues
    .filter(
      (issue) =>
        !query || (repoName(issue.url) + ' #' + issue.number + ' ' + issue.title).toLowerCase().includes(query),
    )
    .sort((a, b) => focus(b.url) - focus(a.url))
  const name = source.provider === 'github' ? 'GitHub' : 'GitLab'
  return (
    <Stack gap="sm" key={source.provider + index}>
      <Row justify="between" align="center" wrap>
        <Text weight="semibold">{name + (source.account ? '  /  ' + source.account : '')}</Text>
        {source.status === 'ready' ? <Badge>{rows.length + ' 项'}</Badge> : <Badge tone="warning">未连接</Badge>}
      </Row>
      {source.host && !['github.com', 'gitlab.com'].includes(source.host) ? (
        <Text muted size="xs">
          {source.host}
        </Text>
      ) : null}
      {source.status === 'account-changed' ? <Text muted>查询期间账号已切换，请刷新。</Text> : null}
      {source.status === 'unavailable' ? (
        <Text muted size="sm">
          {'无法读取指派，请检查 ' + (source.provider === 'github' ? 'gh' : 'glab') + ' 登录或更改连接设置。'}
        </Text>
      ) : null}
      {source.status === 'ready' && !rows.length ? (
        <Text muted size="sm">
          {query ? '本页没有匹配的 Issue。' : '没有分配给你的开放 Issue。'}
        </Text>
      ) : null}
      {rows.map((issue) => {
        const active = selected?.issue === issue.key
        const match = focus(issue.url)
        return (
          <Card key={issue.key}>
            <Stack gap="sm">
              <Row align="center" justify="between" gap="xs" wrap>
                <Text muted size="xs">
                  {repoName(issue.url)}
                </Text>
                {issue.updated ? (
                  <Text muted size="xs">
                    {updatedLabel(issue.updated)}
                  </Text>
                ) : null}
                {match ? (
                  <Badge tone={match === 2 ? 'success' : 'accent'}>{match === 2 ? '当前 Issue' : '当前仓库'}</Badge>
                ) : null}
              </Row>
              <Text weight="semibold">{'#' + issue.number + ' ' + issue.title}</Text>
              <Row justify="start" align="center" gap="md" wrap>
                <Button
                  icon="branch"
                  size="sm"
                  variant={active ? 'solid' : 'outline'}
                  onPress={() => lookup(snapshot, issue.key)}
                >
                  {active ? '重新查询工作树' : '查看关联工作树'}
                </Button>
                <Link href={issue.url}>打开 Issue ↗</Link>
              </Row>
              {active ? Worktrees(snapshot, selected) : null}
            </Stack>
          </Card>
        )
      })}
      {page > 1 || source.more ? (
        <Row justify="between" align="center" wrap>
          {page > 1 ? (
            <Button size="sm" variant="outline" onPress={() => turn(page - 1)}>
              上一页指派
            </Button>
          ) : null}
          <Text muted size="xs">
            {'第 ' + page + ' 页'}
          </Text>
          {source.more ? (
            <Button size="sm" variant="outline" onPress={() => turn(page + 1)}>
              下一页指派
            </Button>
          ) : null}
        </Row>
      ) : null}
    </Stack>
  )
}

function Overview(data: CloudView) {
  return (
    <Stack gap="xs">
      <Text>{data.configured ? '已配置项目' : '暂时无法读取项目配置'}</Text>
      {data.projects.map((p) => (
        <Text key={p.host + p.path}>
          {p.name} · {p.host} · {p.path}
        </Text>
      ))}
      <Text>{data.observed ? '最近的工作区' : '暂时无法读取工作区'}</Text>
      {data.worktrees.map((t, i) => (
        <Text key={t.host + t.name + i}>{[t.name, t.host, t.agents.join(' / ')].filter(Boolean).join(' · ')}</Text>
      ))}
    </Stack>
  )
}

export default function Panel() {
  const data = displayed()
  const cloud = data ? read(overview) : null
  const update = (target: typeof github) => (value: string) => {
    clearView()
    set(target, value)
  }
  return (
    <Stack gap="sm">
      {DesktopPanel(() => set(activeTab, 'settings'))}
      <Tabs label="任务视图" value={read(activeTab)} onChange={(v) => set(activeTab, v)}>
        <Tab value="tasks" label="待办" icon="layers">
          {Personal()}
        </Tab>
        <Tab value="issues" label="Issue" icon="link">
          <Stack gap="sm">
            <Row justify="between" align="center" wrap>
              <Heading level={3}>指派给我</Heading>
              <Button icon="refresh" size="sm" variant="ghost" onPress={() => refresh()} disabled={read(loading)}>
                {read(loading) ? '刷新中' : '刷新'}
              </Button>
            </Row>
            <Input
              label="筛选本页 Issue"
              type="search"
              labelHidden
              placeholder="搜索本页标题、仓库或编号"
              value={read(issueFilter)}
              maxLength={100}
              onChange={(v) => set(issueFilter, v)}
            />
            {read(loading) ? (
              <Text muted size="sm">
                正在核对指派…
              </Text>
            ) : null}
            {read(error) ? <Text tone="warning">读取失败，请重新刷新。</Text> : null}
            {read(expired) ? <Text tone="warning">{receiptText.stale}</Text> : null}
            {data?.sources.map((source, i) => Issues(data.key, source, i))}
            <Collapsible key="hosts" title="连接设置">
              <Stack gap="xs">
                <Input label="GitHub 主机" value={read(github)} onChange={update(github)} maxLength={253} />
                <Input label="GitLab 主机" value={read(gitlab)} onChange={update(gitlab)} maxLength={2048} />
                <Text muted size="xs">
                  支持 HTTPS 子路径。多个 GitLab 实例用逗号分隔，最多 5 个。
                </Text>
                <Input
                  label="Orca 环境 ID 或名称"
                  value={read(environment)}
                  onChange={update(environment)}
                  maxLength={100}
                />
              </Stack>
            </Collapsible>
          </Stack>
        </Tab>
        <Tab value="settings" label="账号与设置" icon="settings">
          <Stack gap="sm">
            {DesktopSettings()}
            <Heading level={3}>代码平台账号</Heading>
            {data?.sources.map((s, i) => (
              <Row key={s.provider + i} justify="between" align="center" wrap>
                <Text>{s.host || (s.provider === 'github' ? 'GitHub' : 'GitLab')}</Text>
                <Badge tone={s.status === 'ready' ? 'success' : 'warning'}>
                  {s.status === 'ready' && s.account ? s.account : '未连接'}
                </Badge>
              </Row>
            ))}
            <Text muted size="sm">
              在终端切换后，点击下方按钮重新读取。切换会影响本机使用对应命令行的其他项目。
            </Text>
            <Collapsible title="如何切换 GitHub 或 GitLab 账号">
              <Stack gap="sm">
                <Text size="sm">GitHub 已登录多个账号时，用 gh auth switch 选择。新增账号用 gh auth login。</Text>
                <Text size="sm">
                  GitLab 用 glab auth login 按提示选择目标实例并登录。可在 Issue 页的连接设置中修改主机。
                </Text>
                <Text muted size="xs">
                  不要在插件输入密码或访问令牌。平台配对码只用于关联 Open Review。
                </Text>
              </Stack>
            </Collapsible>
            <Button size="sm" icon="refresh" disabled={read(loading)} onPress={() => refresh()}>
              刷新代码平台账号
            </Button>
            <Button variant="outline" size="sm" disabled={!data} onPress={() => data && toggleOverview(data.key)}>
              {cloud ? '收起环境总览' : '查看环境总览'}
            </Button>
            {cloud === 'loading' ? (
              <Text muted>正在读取环境总览…</Text>
            ) : cloud === 'unavailable' ? (
              <Text>暂时无法读取环境总览，请刷新。</Text>
            ) : cloud ? (
              Overview(cloud)
            ) : null}
          </Stack>
        </Tab>
      </Tabs>
    </Stack>
  )
}
