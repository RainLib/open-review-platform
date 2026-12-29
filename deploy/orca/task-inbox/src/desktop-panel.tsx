import { atom, Button, Card, CodeView, Collapsible, Heading, Input, plugin, read, set, Stack, Text } from 'orca'
import type { DesktopView, DesktopRequest, TaskLink } from './protocol'

const view = atom<DesktopView | null>(null)
const endpoint = atom('')
const workspace = atom('')
const code = atom('')
const busy = atom(false)
const notice = atom('')
const confirm = atom('')
const localDiff = atom<{ task: string; data: NonNullable<DesktopView['preview']> } | null>(null)
const review = atom<{ task: string; data: NonNullable<DesktopView['review']> } | null>(null)
let refreshQueue: ((reset: boolean) => void) | undefined
let generation = 0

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
    set(code, '')
    set(view, null)
  }
  try {
    const data = await plugin.request('desktop.action', input, { timeoutMs: 120000 })
    if (generation !== n) return
    const prior = read(view),
      old = read(review)
    set(view, data)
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

export function connectDesktop(refresh: (reset: boolean) => void, visible: () => boolean) {
  refreshQueue = refresh
  void send({ action: 'status' })
  const timer = setInterval(() => {
    if (visible()) void send({ action: 'status' })
  }, 8000)
  return () => {
    generation++
    clearInterval(timer)
    refreshQueue = undefined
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
export function DesktopPanel() {
  const v = read(view),
    active = v?.profiles.find((p) => p.id === v.active)
  return (
    <Stack gap="xs">
      <Heading>个人工作区</Heading>
      {active ? (
        <Text>{active.workspace + ' · ' + active.subject + ' · ' + (v?.online ? '在线' : '等待心跳')}</Text>
      ) : (
        <Text muted>可配对 LayerQuill 或沿用终端个人登录</Text>
      )}
      {v?.current ? (
        <Text>{v.current.repository + ' · ' + v.current.branch + ' · ' + v.current.name}</Text>
      ) : (
        <Text muted>请选择本机 Orca Git 工作树</Text>
      )}
      {read(notice) ? <Text>{read(notice)}</Text> : null}
      <Collapsible title="登录与切换工作区">
        <Stack gap="xs">
          {v?.profiles.map((p) => (
            <Card key={p.id}>
              <Stack gap="xs">
                <Text>{p.workspace + ' · ' + p.subject + ' · ' + p.label + ' · ' + p.api}</Text>
                {p.id !== v.active ? (
                  button(p.pending ? '重试确认' : '切换工作区', { action: 'switch', id: p.id })
                ) : (
                  <Text muted>当前工作区</Text>
                )}
                {button(
                  '移除本机登录',
                  { action: 'forget', id: p.id },
                  '仅删除本机凭据。如需撤销设备，请前往 LayerQuill。',
                )}
              </Stack>
            </Card>
          ))}
          <Text>从 LayerQuill 任务页的「我的 Orca 设备」生成配对码。仅向可信控制面配对。</Text>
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
      <Collapsible title="插件更新 · 1.0.3">
        <Stack gap="xs">
          <Text muted>沿用 Orca 的安装来源。自动更新每天检查一次，监听期间暂缓。新增权限须手动批准。</Text>
          {v?.update ? <Text>{v.update}</Text> : null}
          {button(v?.auto ? '关闭自动更新' : '开启自动更新', { action: 'auto', enabled: !v?.auto })}
          {button('检查并更新', { action: 'update' }, '更新可能会重新加载插件。')}
        </Stack>
      </Collapsible>
      {v?.jobs.map((j) => (
        <Card key={j.id}>
          <Stack gap="xs">
            <Text>
              {j.id.slice(0, 8) + ' · ' + j.state + ' · v' + j.version + ' · ' + j.conflicts.length + ' 个冲突'}
            </Text>
            {button('暂停本机监听', { action: 'pause', id: j.id })}
          </Stack>
        </Card>
      ))}
    </Stack>
  )
}
export function Controls(link?: TaskLink) {
  const v = read(view)
  if (!link || !v) return null
  const associated = relation(link)
  if (!link.worker && !link.ready)
    return associated ? <Text muted>{associated > 1 ? '关联当前工作树' : '同一仓库'}</Text> : null
  const here = v.current?.repository === link.repository && v.current.branch === link.branch
  const opts = { id: v.active, link, context: v.current?.key }
  const changed = here && !link.worker && link.bound && !!link.head && !!v.current?.head && link.head !== v.current.head
  const job = v.jobs.find((j) => j.id === link.id)
  const running = job && !job.state.startsWith('已暂停') && !job.state.startsWith('监听已停止')
  const diff = read(review),
    local = read(localDiff)
  return (
    <Stack gap="xs">
      {here ? (
        <Text>当前工作树已关联</Text>
      ) : associated === 2 ? (
        <Text>关联当前 Issue</Text>
      ) : v.current?.repository === link.repository ? (
        <Text muted>{'同仓库 · 目标分支 ' + link.branch}</Text>
      ) : null}
      {button(link.ready && !link.bound ? '接手并打开工作树' : '打开或创建工作树', { ...opts, action: 'prepare' })}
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
      {here && (link.worker || link.bound) ? button('回交预检', { ...opts, action: 'preflight' }) : null}
      {here && (link.worker || link.bound) ? button('查看本地差异', { ...opts, action: 'diff' }) : null}
      {here && local?.task === link.id ? (
        <Stack gap="xs">
          <Text>{local.data.path + ' · ' + (local.data.index + 1) + ' / ' + local.data.count}</Text>
          <CodeView label="− 基线  /  + 本地" language="diff" code={local.data.diff} wrap />
          {local.data.index > 0 ? button('上一个文件', { ...opts, action: 'diff', index: local.data.index - 1 }) : null}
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
