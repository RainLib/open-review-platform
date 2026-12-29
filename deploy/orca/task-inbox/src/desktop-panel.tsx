import {
  atom,
  Badge,
  Row,
  Button,
  Card,
  CodeView,
  Collapsible,
  Heading,
  Link,
  Input,
  plugin,
  read,
  set,
  Stack,
  Text,
} from 'orca'
import type { DesktopView, DesktopRequest, TaskLink } from './protocol'

const view = atom<DesktopView | null>(null)
const aliases = atom<Record<string, string>>('account-names', {}, { persist: 'plugin' })
const endpoint = atom('')
const workspace = atom('')
const code = atom('')
const pairingOpen = atom(false)
const busy = atom(false)
const notice = atom('')
const confirm = atom('')
const localDiff = atom<{ task: string; data: NonNullable<DesktopView['preview']> } | null>(null)
const review = atom<{ task: string; data: NonNullable<DesktopView['review']> } | null>(null)
let refreshQueue: ((reset: boolean) => void) | undefined
let generation = 0
let clearIdentity: (() => void) | undefined

async function send(input: DesktopRequest) {
  if (read(busy)) return
  const n = ++generation
  const status = input.action === 'status'
  const changing = ['pair', 'forget', 'switch'].includes(input.action)
  set(busy, true)
  if (!status) {
    set(confirm, '')
    set(notice, '')
    set(review, null)
    set(localDiff, null)
  }
  if (changing) {
    clearIdentity?.()
    set(code, '')
    set(view, null)
  }
  try {
    const data = await plugin.request('desktop.action', input, { timeoutMs: 120000 })
    if (generation !== n) return
    const prior = read(view),
      old = read(review)
    if (!changing && prior && prior.active !== data.active) clearIdentity?.()
    set(view, data)
    if (changing) {
      set(pairingOpen,false)
      set(endpoint, '')
      set(workspace, '')
      if (input.action === 'forget' && input.id) {
        const names = { ...read(aliases) }
        delete names[input.id]
        set(aliases, names)
      }
    }
    if (data.message) set(notice, data.message)
    if (
      old &&
      (data.active !== prior?.active ||
        data.current?.key !== prior?.current?.key ||
        !data.jobs.some((j) => j.id === old.task && j.conflicts.some((c) => c.digest === old.data.digest)))
    )
      set(review, null)
    if (data.active !== prior?.active || data.current?.key !== prior?.current?.key || (data.active && !data.online)) {
      set(localDiff, null)
      set(review, null)
    }
    if (data.preview && input.link) set(localDiff, { task: input.link.id, data: data.preview })
    if (data.review && input.link) set(review, { task: input.link.id, data: data.review })
    if (
      changing ||
      data.active !== prior?.active ||
      data.online !== prior?.online ||
      !status ||
      data.jobs.length ||
      data.current?.key !== prior?.current?.key
    )
      refreshQueue?.(changing || prior?.active !== data.active || data.current?.key !== prior?.current?.key)
    return true
  } catch {
    if (generation !== n) return
    set(review, null)
    set(localDiff, null)
    if (status) set(view, null)
    set(
      notice,
      changing
        ? '配对或切换未确认。刷新后在登录列表重试确认，配对码过期后请重新配对。'
        : status
          ? '请安装新版 openreview-orca 并检查连接。'
          : input.action === 'finish'
            ? '结束未确认。请确认对端在线、已同步且无冲突，刷新后核对会话再恢复监听。'
            : '操作未确认。请核对任务状态、工作树、分支和基线后刷新。',
    )
  } finally {
    if (n === generation) set(busy, false)
  }
}

export function connectDesktop(refresh: (reset: boolean) => void, visible: () => boolean, resetIdentity: () => void) {
  clearIdentity = resetIdentity
  refreshQueue = refresh
  void send({ action: 'status' })
  const timer = setInterval(() => {
    if (visible()) void send({ action: 'status' })
  }, 8000)
  return () => {
    generation++
    clearInterval(timer)
    refreshQueue = undefined
    clearIdentity = undefined
    set(code, '')
    set(review, null)
    set(localDiff, null)
    set(view, null)
    set(busy, false)
    set(confirm, '')
  }
}
function button(title: string, input: DesktopRequest, warning?: string) {
  const key = [input.id, input.action, input.link?.id, input.link?.active, input.digest, input.context].join('/')
  const armed = !!warning && read(confirm) === key
  return (
    <Stack gap="xs">
      {armed ? <Text>{warning}</Text> : null}
      <Button
        size="sm"
        tone={armed || input.action === 'abort' || input.action === 'forget' ? 'danger' : 'accent'}
        variant={armed || ['pair', 'prepare', 'report'].includes(input.action) ? 'solid' : 'outline'}
        disabled={read(busy)}
        onPress={() => {
          if (warning && !armed && (input.action === 'start' || input.action === 'reconcile')) {
            void send({ ...input, action: 'preflight' }).then((ok) => {
              if (ok) set(confirm, key)
            })
          } else if (warning && !armed) set(confirm, key)
          else void send(input)
        }}
      >
        {armed ? '确认' + title : title}
      </Button>
      {armed ? <Button onPress={() => set(confirm, '')}>取消</Button> : null}
    </Stack>
  )
}
function listenerName(job: DesktopView['jobs'][number], jobs: DesktopView['jobs']) {
  const others = jobs.filter((j) => j.id !== job.id && j.label === job.label)
  if (job.label && !others.length) return job.label
  let length = 8
  while (length < job.id.length && others.some((j) => j.id.startsWith(job.id.slice(0, length)))) length++
  return (job.label ? job.label + ' · ' : '') + '任务 ' + job.id.slice(0, length)
}

export function DesktopPanel(accounts: () => void) {
  const v = read(view),
    active = v?.profiles.find((p) => p.id === v.active)
  return (
    <Stack gap="sm">
      <Row justify="between" align="center" wrap>
        <Heading level={2}>{active?.workspace || '我的任务'}</Heading>
        <Badge tone={active ? (v?.online ? 'success' : 'warning') : 'neutral'}>
          {active ? (v?.online ? '在线' : '等待心跳') : '未配对'}
        </Badge>
      </Row>
      <Row justify="between" align="center" wrap>
        <Text size="sm" muted>
          {active ? read(aliases)[active.id] || active.label || '本机设备' : '未关联平台账号'}
        </Text>
        <Button variant="outline" size="sm" icon="settings" onPress={accounts}>
          {active ? '切换账号' : '关联账号'}
        </Button>
      </Row>
      {v?.current ? (
        <Row align="center" wrap gap="xs">
          <Text muted size="sm">
            {v.current.repository.split('/').slice(-2).join('/')}
          </Text>
          {v.current.issues?.slice(0, 2).map((issue, i) => {
            const match = /\/(?:issues|work_items)\/(\d+)$/.exec(issue)
            return match ? <Badge key={i}>{'Issue #' + match[1]}</Badge> : null
          })}
        </Row>
      ) : (
        <Text muted size="sm">
          {active ? '请在 Orca 选择一个工作树。' : '可沿用终端登录，或在账号页配对工作区。'}
        </Text>
      )}
      {read(notice) ? <Text tone="warning">{read(notice)}</Text> : null}
      {v?.jobs.map((j) => (
        <Stack key={j.id} gap="xs">
          <Row justify="between" wrap>
            <Badge tone={j.conflicts.length ? 'warning' : 'accent'}>{j.state}</Badge>
            <Text muted size="xs">
              {'同步版本 ' + j.version + ' · ' + j.conflicts.length + ' 个冲突'}
            </Text>
          </Row>
          {j.state.startsWith('已暂停') || j.state.startsWith('监听已停止') ? (
            <Text size="sm">{listenerName(j, v.jobs)}</Text>
          ) : (
            button('暂停监听 · ' + listenerName(j, v.jobs), { action: 'pause', id: j.id }, '仅暂停此任务在本机的监听，保留两端文件。')
          )}
        </Stack>
      ))}
    </Stack>
  )
}

export function DesktopSettings() {
  const v = read(view)
  const active = v?.profiles.find((p) => p.id === v.active)
  const page =
    active && /^https:\/\/[a-zA-Z0-9.-]+(:[0-9]+)?$/.test(active.api) && /^[a-zA-Z0-9_-]+$/.test(active.workspace)
      ? active.api + '/' + active.workspace + '/agent-work?devices=1#orca-devices'
      : ''
  const profiles = [...(v?.profiles ?? [])].sort(
    (a, b) =>
      Number(b.id === v?.active) - Number(a.id === v?.active) ||
      a.label.localeCompare(b.label) ||
      a.id.localeCompare(b.id),
  )
  return (
    <Stack gap="sm">
      <Heading level={3}>平台账号</Heading>
      <Text size="sm" muted>
        切换账号会刷新平台待办。GitHub 和 GitLab 的个人指派使用各自的登录。
      </Text>
      {profiles.map((p, i) => (
        <Card key={p.id}>
          <Stack gap="xs">
            <Row align="center" justify="between" wrap>
              <Text weight="semibold">{read(aliases)[p.id] || p.label || '设备 ' + (i + 1)}</Text>
              {p.id === v?.active ? <Badge tone="success">使用中</Badge> : null}
            </Row>
            <Text size="sm">{p.workspace}</Text>
            <Text muted size="xs">
              {p.api}
            </Text>
            {p.id !== v?.active || p.pending
              ? button(p.pending ? '重试确认' : '切换至此账号', { action: 'switch', id: p.id })
              : null}
            <Collapsible title="修改备注与管理登录">
              <Stack gap="xs">
                <Input
                  label="本机账号备注"
                  placeholder="例如 工作账号"
                  maxLength={48}
                  value={read(aliases)[p.id] || ''}
                  onChange={(s) => set(aliases, { ...read(aliases), [p.id]: s })}
                />
                <Text muted size="xs">
                  {'账号标识 · ' + p.subject}
                </Text>
                {button(
                  '移除本机登录',
                  { action: 'forget', id: p.id },
                  '仅删除本机凭据。如需撤销设备，请前往网页「我的 Orca 设备」。',
                )}
              </Stack>
            </Collapsible>
          </Stack>
        </Card>
      ))}
      {profiles.length === 1 ? (
        <Text size="sm" muted>
          当前只关联了一个账号。添加第二个账号后，可在这里直接切换。
        </Text>
      ) : null}
      <Collapsible key="add-account" title="添加账号或工作区" open={read(pairingOpen)} onChange={open=>{set(pairingOpen,open);if(!open)set(code,'')}}>
        <Stack gap="sm">
          <Text size="sm">1. 在网页使用目标账号登录，打开任务中心的「我的 Orca 设备」，生成配对码。</Text>
          {page ? (
            <Row>
              <Link href={page}>打开设备管理 ↗</Link>
            </Row>
          ) : null}
          <Text size="sm">2. 核对网页上的 API 地址和工作区，输入 5 分钟内有效的一次性配对码。</Text>
          {active ? (
            <Button
              variant="outline"
              size="sm"
              onPress={() => {
                set(endpoint, active.api)
                set(workspace, active.workspace)
                set(code, '')
              }}
            >
              沿用当前工作区地址
            </Button>
          ) : null}
          <Input
            label="控制面 API"
            placeholder="https://api.example.com"
            value={read(endpoint)}
            maxLength={2048}
            onChange={(s) => set(endpoint, s)}
          />
          <Input label="工作区标识" value={read(workspace)} maxLength={100} onChange={(s) => set(workspace, s)} />
          <Input
            type="password"
            label="一次性配对码"
            value={read(code)}
            maxLength={32}
            onChange={(s) => set(code, s)}
          />
          {button('配对并登录', {
            action: 'pair',
            api: read(endpoint).trim(),
            workspace: read(workspace).trim(),
            code: read(code).trim(),
          })}
        </Stack>
      </Collapsible>
      {v?.current ? (
        <Collapsible title="当前工作树详情">
          <Stack gap="xs">
            <Text size="xs">{'工作树 · ' + v.current.name}</Text>
            <Text size="xs">{'仓库 · ' + v.current.repository}</Text>
            <Text size="xs">{'分支 · ' + v.current.branch}</Text>
            {v.current.head ? <Text size="xs">{'提交 · ' + v.current.head}</Text> : null}
            {v.current.issues?.map((issue, i) => (
              <Text muted size="xs" key={i}>
                {issue}
              </Text>
            ))}
          </Stack>
        </Collapsible>
      ) : null}
      <Collapsible title="插件更新 · 1.0.4">
        <Stack gap="xs">
          <Text muted>沿用 Orca 的安装来源。自动更新每天检查一次，监听期间暂缓。新增权限须手动批准。</Text>
          {v?.update ? <Text>{v.update}</Text> : null}
          {button(v?.auto ? '关闭自动更新' : '开启自动更新', { action: 'auto', enabled: !v?.auto })}
          {button('检查并更新', { action: 'update' }, '更新可能会重新加载插件。')}
        </Stack>
      </Collapsible>
    </Stack>
  )
}
export function Controls(link?: TaskLink) {
  const v = read(view)
  if (!link || !v) return null
  const associated = relation(link)
  if (!link.worker && !link.ready) return null
  const here = v.current?.repository === link.repository && v.current.branch === link.branch
  const opts = { id: v.active, link, context: v.current?.key }
  const changed =
    here && !link.worker && link.bound && !!link.head && !!v.current?.head && link.head !== v.current.head
  const job = v.jobs.find((j) => j.id === link.id)
  const running = job && !job.state.startsWith('已暂停') && !job.state.startsWith('监听已停止')
  const diff = read(review),
    local = read(localDiff)
  return (
    <Stack gap="xs">
      {here ? (
        <Badge tone="success">当前工作树已关联</Badge>
      ) : associated === 2 ? (
        <Badge tone="accent">关联当前 Issue</Badge>
      ) : v.current?.repository === link.repository ? (
        <Text muted>同一仓库 · 需切换至任务分支</Text>
      ) : null}
      {!here || (link.ready && !link.bound)
        ? button(link.ready && !link.bound ? '接手并打开工作树' : '打开或创建工作树', { ...opts, action: 'prepare' })
        : null}
      {changed ? (
        <Text>
          {'提交已变化 · ' +
            link.head?.slice(0, 12) +
            ' → ' +
            v.current?.head?.slice(0, 12) +
            (link.active ? '。核对差异后恢复同步，结束后回报新提交。' : '。请先回报新提交。')}
        </Text>
      ) : null}
      {here && !link.supported ? <Text>指定文件模式，请在原终端恢复监听。</Text> : null}
      {changed && link.active && link.supported && !running
        ? button(
            '核对新提交并恢复同步',
            { ...opts, action: 'reconcile' },
            '只允许当前已绑定分支向前推进。将按新提交重新扫描，并保留未解决冲突。',
          )
        : null}
      {here && link.supported && !changed && (link.worker || link.bound) && !running
        ? button(
            link.active ? '恢复同步' : link.worker ? '加入 Worker 协同' : '开启仓库同步',
            { ...opts, action: 'start' },
            '将双向同步允许的源码变更，包括未提交修改和删除。',
          )
        : null}
      {here && (link.worker || link.bound) ? (
        <Row wrap gap="xs">
          {button('查看本地差异', { ...opts, action: 'diff' })}
          {button('回交预检', { ...opts, action: 'preflight' })}
        </Row>
      ) : null}
      {here && local?.task === link.id ? (
        <Stack gap="xs">
          <Text>{local.data.path + ' · ' + (local.data.index + 1) + ' / ' + local.data.count}</Text>
          <CodeView label="− 基线  /  + 本地" language="diff" code={local.data.diff} wrap />
          {local.data.index > 0
            ? button('上一个文件', { ...opts, action: 'diff', index: local.data.index - 1 })
            : null}
          {local.data.index + 1 < local.data.count
            ? button('下一个文件', { ...opts, action: 'diff', index: local.data.index + 1 })
            : null}
          <Button onPress={() => set(localDiff, null)}>关闭本地差异</Button>
        </Stack>
      ) : null}
      {here && link.bound && !link.active && !running ? button('回报提交', { ...opts, action: 'report' }) : null}
      {here &&
        job?.conflicts.map((c) => (
          <Card key={c.digest}>
            <Stack gap="xs">
              <Text>{c.path}</Text>
              {button('查看差异', { ...opts, action: 'review', digest: c.digest })}
              {diff?.task === link.id && diff.data.digest === c.digest ? (
                <Stack gap="xs">
                  <CodeView label="− 本地  /  + 对端" language="diff" code={diff.data.diff} wrap />
                  <Collapsible title="两端内容">
                    <Stack gap="xs">
                      <CodeView label="本地" code={diff.data.personal} wrap />
                      <CodeView label="对端" code={diff.data.remote} wrap />
                    </Stack>
                  </Collapsible>
                  {button('保留本地', { ...opts, action: 'local', digest: c.digest }, '将以本地版本解决该冲突。')}
                  {button('采用对端', { ...opts, action: 'remote', digest: c.digest }, '本地版本将被替换或删除。')}
                  <Button onPress={() => set(review, null)}>关闭差异</Button>
                </Stack>
              ) : null}
            </Stack>
          </Card>
        ))}
      {here && link.active
        ? button('结束同步', { ...opts, action: 'finish' }, '先暂停监听，再由服务端核对两端是否一致。')
        : null}
      {link.active
        ? button(
            link.worker ? '放弃协同' : '放弃本次同步',
            { ...opts, action: 'abort' },
            '此操作将删除服务端会话和冲突记录，不合并也不删除两端磁盘文件。请先保存两端修改。',
          )
        : null}
    </Stack>
  )
}
export function queueFocus() {
  const v = read(view)
  return v?.active && v.online ? v.current : undefined
}
export function relation(link?: TaskLink) {
  const tree = read(view)?.current
  if (!tree || !link || tree.repository !== link.repository) return 0
  return tree.branch === link.branch ? 3 : link.issue && tree.issues?.includes(link.issue) ? 2 : 1
}
