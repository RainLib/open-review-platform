import { createHash } from 'node:crypto'
import { isAbsolute } from 'node:path'
import { spawn } from 'node:child_process'
import { createInterface } from 'node:readline'
import type { OrcaWorkerApi } from 'orca/worker'
import { exactText, execution, label, object, type Execution, type RunCLI } from './cli.ts'
import { nativeResult, resolveRoute, checkRoute, activateTree, type Route } from './native.ts'
import type { DesktopRequest, DesktopView, TaskLink } from './protocol'

const nil = '00000000-0000-0000-0000-000000000000'
const uuid = (s: unknown): s is string =>
  typeof s === 'string' && /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/.test(s) && s !== nil
const digest = (s: unknown): s is string => typeof s === 'string' && /^[0-9a-f]{64}$/.test(s)
const hash = (...parts: unknown[]) => createHash('sha256').update(parts.join('\0')).digest('hex')
function requireState(ok: unknown): asserts ok {
  if (!ok) throw new Error('Refresh desktop state')
}
type Row = Record<string, unknown>
function canonical(t: Row) {
  requireState(
    exactText(t.api_base_url, 2048) &&
      exactText(t.repository, 512) &&
      /^[\w.-]+(?:\/[\w.-]+)+$/.test(t.repository) &&
      !t.repository.split('/').some((s) => s === '.' || s === '..'),
  )
  const api = new URL(t.api_base_url)
  requireState(api.protocol === 'https:' && !api.username && !api.password && !api.search && !api.hash)
  return (
    (api.host === 'api.github.com' ? 'github.com' : api.host) +
    api.pathname.replace(/\/$/, '').replace(/\/api\/v[34]$/, '') +
    '/' +
    t.repository
  )
}
export function taskLink(page: Row, t: Row): TaskLink | undefined {
  if (!uuid(page.tenant) || !exactText(page.subject, 256) || !uuid(t.id) || !Number.isSafeInteger(t.revision)) return
  let repository: string
  try {
    repository = canonical(t)
  } catch {
    return
  }
  const active = uuid(t.live_session) ? t.live_session : ''
  const issue =
    t.origin_kind === 'issue' && Number.isSafeInteger(t.origin_number) && Number(t.origin_number) > 0
      ? 'https://' + repository + (t.provider === 'gitlab' ? '/-/issues/' : '/issues/') + t.origin_number
      : undefined
  return {
    id: t.id,
    head: label(t.head_sha, 40),
    ...(issue ? { issue } : {}),
    key: hash(page.subject, page.tenant, t.id, t.revision),
    repository,
    branch: exactText(t.branch, 1024) ? t.branch : 'review/' + t.id,
    worker: active ? t.live_worker === true : t.worker_available === true,
    active,
    ready: t.transfer === 'ready',
    bound: ['bind', 'report'].includes(String(t.receipt)),
    supported: !active || t.live_repository === true,
  }
}

type Job = DesktopView['jobs'][number]
type Listener = (args: string[], opts: Execution, event: (data: Row) => void, closed: () => void) => () => Promise<void>
export const listen: Listener = (args, opts, event, closed) => {
  const { executable, env } = execution('openreview-orca', opts)
  const child = spawn(executable, args, { cwd: opts.cwd, env, stdio: ['pipe', 'pipe', 'ignore'] })
  child.on('error', () => {})
  child.stdin.on('error', () => {})
  const done = new Promise<void>((resolve) =>
    child.once('close', () => {
      closed()
      resolve()
    }),
  )
  createInterface({ input: child.stdout }).on('line', (line) => {
    try {
      event(object(JSON.parse(line)))
    } catch {
      child.stdin.end()
    }
  })
  return async () => {
    child.stdin.end()
    child.kill('SIGTERM')
    await done
  }
}
type Entry = { reviewed?: string; job: Job; stop?: () => Promise<void>; session: string; key: string; context: string }

function copy(value: unknown) {
  const f = object(value)
  if (f.at_base === true) return '〔与基线一致〕'
  if (f.deleted === true) return '〔文件已删除〕'
  requireState(typeof f.text === 'string')
  return f.text
}
// Bound both computation and panel messages. Never persist conflict contents.
export function compareFiles(a: string, b: string) {
  const left = a.split('\n'),
    right = b.split('\n')
  let i = 0,
    end = 0
  while (i < left.length && i < right.length && left[i] === right[i]) i++
  while (end < Math.min(left.length, right.length) - i && left[left.length - end - 1] === right[right.length - end - 1])
    end++
  const rows = [
    '@@ ' + (i + 1) + ' @@',
    ...left.slice(Math.max(i - 2, 0), i).map((x) => ' ' + x),
    ...left.slice(i, left.length - end).map((x) => '- ' + x),
    ...right.slice(i, right.length - end).map((x) => '+ ' + x),
  ]
  return rows.join('\n')
}
const preview = (s: string) => (s.length > 12000 ? s.slice(0, 12000) + '\n… 预览已截断' : s)
type Tree = {
  head: string
  issues: string[]
  id: string
  path: string
  branch: string
  repoId: string
  selector: string
  name: string
  repository: string
  key: string
}

export class Desktop {
  private jobs = new Map<string, Entry>()
  private busy = false
  private disposed = false
  private online = ''
  private update = ''
  private auto = false
  private timer?: ReturnType<typeof setInterval>
  private orca: Pick<OrcaWorkerApi, 'host' | 'storage'>
  private run: RunCLI
  private launch: Listener
  constructor(orca: Pick<OrcaWorkerApi, 'host' | 'storage'>, run: RunCLI, launch: Listener = listen) {
    this.orca = orca
    this.run = run
    this.launch = launch
  }
  private async cli(args: string[], opts: Execution = {}) {
    return object(await this.run('openreview-orca', args, opts))
  }
  private async show(route: Route, ref: unknown): Promise<Tree> {
    requireState(exactText(ref, 8192))
    // workspace.readContext can return the same identity selector as address.worktree.
    const byIdentity = ref.startsWith('identity:')
    const query = byIdentity ? ref : 'id:' + ref
    const t = object((await nativeResult(this.run, route, ['worktree', 'show', '--worktree', query])).worktree)
    const id = t.id
    const git = object(t.git),
      address = object(t.address),
      identity = object(t.identity)
    requireState(
      t.hostId === 'local' &&
        object(t.environment).id === 'local' &&
        address.environment === 'local' &&
        exactText(id, 8192) &&
        (byIdentity ? t.identity != null : id === ref) &&
        exactText(t.repoId, 1024) &&
        exactText(t.path, 4096) &&
        isAbsolute(t.path) &&
        id === t.repoId + '::' + t.path &&
        t.isBare === false &&
        t.isArchived === false &&
        git.path === t.path &&
        git.isBare === false,
    )
    const selector = t.identity == null ? 'id:' + id : 'identity:' + identity.key
    requireState(
      address.worktree === selector &&
        (!byIdentity || ref === selector) &&
        (t.identity == null || (identity.executionHostId === 'local' && exactText(identity.key, 8192))),
    )
    const actual = await this.cli(['desktop', 'context'], { cwd: t.path })
    requireState(
      actual.root === t.path &&
        exactText(actual.branch, 1024) &&
        exactText(actual.repository, 2048) &&
        label(git.branch, 1040).replace(/^refs\/heads\//, '') === actual.branch,
    )
    const issues = Array.isArray(t.linkedItems)
      ? t.linkedItems
          .slice(0, 100)
          .map(object)
          .flatMap((r) =>
            r.type === 'issue' &&
            exactText(r.url, 2048) &&
            r.url.startsWith('https://' + actual.repository + '/') &&
            !/[?#]/.test(r.url)
              ? [r.url.replace('/-/work_items/', '/-/issues/')]
              : [],
          )
      : []
    return {
      issues,
      id,
      path: t.path,
      branch: actual.branch,
      repoId: t.repoId,
      selector,
      name: label(t.name) || label(t.displayName),
      repository: actual.repository,
      head: label(actual.head, 40),
      key: hash(route.runtimeId, id, selector, actual.branch, actual.repository, actual.head),
    }
  }
  private async focused() {
    const ctx = await this.orca.host.call('workspace.readContext', {})
    if (!ctx?.workspaceId) return
    const route = await resolveRoute(this.run, 'local')
    const tree = await this.show(route, ctx.workspaceId)
    requireState(tree.branch === ctx.branch.replace(/^refs\/heads\//, ''))
    return tree
  }
  private async prepare(t: Row, l: TaskLink, opts: Execution) {
    const route = await resolveRoute(this.run, 'local')
    const native = (...args: string[]) => nativeResult(this.run, route, args)
    const repos = await native('repo', 'list')
    requireState(Array.isArray(repos.repos) && !repos.truncated)
    const localRepos = repos.repos
      .map(object)
      .filter((r) => r.kind === 'git' && (!r.hostId || r.hostId === 'local') && !r.sshConnectionId)
    let matches = localRepos.filter((r) => object(r.gitRemoteIdentity).canonicalKey === l.repository)
    if (!matches.length) {
      const current = await this.focused()
      if (current?.repository === l.repository) matches = localRepos.filter((r) => r.id === current.repoId)
    }
    requireState(
      matches.length === 1 &&
        exactText(matches[0].id, 1024) &&
        exactText(matches[0].path, 4096) &&
        isAbsolute(matches[0].path),
    )
    const repo = matches[0].id,
      root = matches[0].path
    await this.cli(['personal', 'inspect', l.id], { ...opts, cwd: root })
    const rows = await native('worktree', 'list', '--repo', 'id:' + repo)
    requireState(Array.isArray(rows.worktrees) && !rows.truncated)
    const candidates = rows.worktrees
      .map(object)
      .filter(
        (w) =>
          w.repoId === repo && label(w.branch || object(w.git).branch, 1040).replace(/^refs\/heads\//, '') === l.branch,
      )
    requireState(candidates.length <= 1)
    let id = candidates[0]?.id
    if (!id) {
      requireState(
        !l.bound &&
          typeof t.base_sha === 'string' &&
          /^[0-9a-f]{40}$/.test(t.base_sha) &&
          Number.isSafeInteger(t.origin_number) &&
          Number(t.origin_number) > 0,
      )
      await checkRoute(this.run, route)
      const args = [
        'worktree',
        'create',
        '--repo',
        'id:' + repo,
        '--name',
        'review-' + l.id,
        '--base-branch',
        t.base_sha,
        '--branch',
        l.branch,
        '--setup',
        'skip',
        '--no-parent',
      ]
      if (l.issue) args.push('--reference', l.issue)
      id = object((await native(...args)).worktree).id
    }
    const tree = await this.show(route, id)
    requireState(tree.repoId === repo && tree.branch === l.branch && tree.repository === l.repository)
    const local = { ...opts, cwd: tree.path, branch: tree.branch, head: tree.head }
    const verified = await this.cli(['personal', 'inspect', l.id], local)
    requireState(
      verified.root === tree.path &&
        verified.branch === l.branch &&
        ((l.bound && !l.worker) || verified.head === t.base_sha),
    )
    // An existing bound tree can be opened for inspection after a commit.
    // Activation alone never updates a binding or uploads any file.
    if (l.ready && !l.bound && !l.worker) await this.cli(['personal', 'bind', l.id], local)
    await checkRoute(this.run, route)
    const opened = await activateTree(this.run, route, { ...tree, repo, host: 'local' }, tree)
    return ['requested', 'accepted'].includes(opened.status)
      ? '已请求 Orca 打开工作树'
      : '工作树已就绪，请在 Orca 中确认窗口'
  }
  private async pause(entry: Entry) {
    await entry.stop?.()
    entry.stop = undefined
    entry.job.state = '已暂停'
  }
  private running() {
    return [...this.jobs.values()].some((j) => j.stop)
  }
  private async upgrade() {
    requireState(!this.running() && !this.disposed)
    await this.orca.storage.set('last-update', Date.now())
    try {
      const res = object(
        await this.run('orca', ['plugin', 'update', 'local.openreview-task-inbox', '--environment', 'local', '--json']),
      )
      this.update = res.approval ? '等待 Orca 授权' : res.ok === true ? '已检查安装来源' : '更新未确认'
    } catch {
      this.update = '更新失败，请核对安装来源'
    }
    await this.orca.storage.set('update-result', this.update)
  }
  async tick() {
    if (this.busy || this.disposed) return
    this.auto = (await this.orca.storage.get('auto-update')) === true
    const active = (await this.cli(['desktop', 'profiles']).catch(() => ({ active: '' }))).active
    if (!active) this.online = ''
    if (active)
      try {
        this.online = String((await this.cli(['desktop', 'pulse'])).active)
      } catch {
        this.online = ''
      }
    const last = Number(await this.orca.storage.get('last-update'))
    if (this.auto && !this.running() && !this.busy && Date.now() - last >= 86400000)
      await this.request({ action: 'update' })
  }
  start() {
    const tick = () =>
      void this.tick().catch(() => {
        this.online = ''
      })
    tick()
    this.timer = setInterval(tick, 30000)
  }
  async close() {
    this.disposed = true
    clearInterval(this.timer)
    await Promise.all([...this.jobs.values()].map((e) => this.pause(e)))
  }
  private async act(input: DesktopRequest, device: string, view: DesktopView) {
    const { action, link, digest: key } = input
    requireState(link && uuid(link.id) && digest(link.key))
    const id = link.id
    const page = await this.cli(['personal', 'show', id], { device, task: link.key })
    requireState(Array.isArray(page.tasks) && page.tasks.length === 1)
    const t = object(page.tasks[0]),
      l = taskLink(page, t)
    requireState(
      l &&
        l.id === id &&
        l.key === link.key &&
        l.active === link.active &&
        l.worker === link.worker &&
        l.branch === link.branch &&
        l.repository === link.repository &&
        (l.supported || ['finish', 'abort', 'prepare'].includes(action)) &&
        l.head === link.head &&
        (l.ready || l.worker),
    )
    const opts: Execution = { device, task: l.key, session: l.active || nil, branch: l.branch }
    const entry = this.jobs.get(id)
    if (action === 'prepare') {
      view.message = await this.prepare(t, l, opts)
      return
    }
    if (action === 'abort') {
      requireState(l.active)
      if (entry) await this.pause(entry)
      await this.cli(['personal', 'watch-abort', id, '--session', l.active, ...(l.worker ? [] : ['--discard'])], opts)
      this.jobs.delete(id)
      view.message = '已放弃同步，保留两端磁盘文件'
      return
    }
    const tree = await this.focused()
    requireState(tree && tree.key === input.context && tree.repository === l.repository && tree.branch === l.branch)
    opts.cwd = tree.path
    opts.head = tree.head
    const verified = await this.cli(['personal', 'inspect', id], opts)
    requireState(verified.root === tree.path && verified.branch === l.branch)
    if (action === 'preflight' || action === 'diff') {
      const report = await this.cli(['personal', 'preflight', id], opts)
      const issues = report.issues
      requireState(Array.isArray(issues) && issues.length <= 32 && issues.every((s) => typeof s === 'string'))
      const limits = report.limits ? object(report.limits) : undefined
      const scope = limits
        ? (limits.verified ? '可同步节点 ' + limits.ready_nodes : '未取得仓库实时限制，使用默认值，路径权限待核实') +
          ' · 文件 ' +
          report.paths +
          '/' +
          limits.max_files +
          ' · 预计补丁 ' +
          (report.estimate_unknown ? '超限或未知' : report.estimated_bytes) +
          '/' +
          limits.max_bytes +
          ' 字节\n'
        : ''
      view.message =
        scope +
        (l.worker ? '仅检查个人回交范围，Worker 仍按协同规则验收。' : '回交预检 · ') +
        (issues.length
          ? issues.join('\n') + (report.truncated ? '\n仅显示前 32 项。' : '')
          : '文件范围通过，仍需回报提交、匹配镜像并审批。工作区修改需显式包含。')
      if (action === 'preflight') return
    }
    if (action === 'diff') {
      const index = input.index ?? 0
      requireState(Number.isInteger(index) && index >= 0 && index < 4096)
      const f = await this.cli(['personal', 'diff', id, String(index)], opts)
      if (f.count === 0) {
        view.message += '\n当前工作树没有可同步的文件变更'
        return
      }
      requireState(f.index === index && typeof f.count === 'number' && f.count > index && exactText(f.path, 256))
      view.preview = { path: f.path, index, count: f.count, diff: preview(compareFiles(copy(f.base), copy(f.local))) }
      return
    }
    if (action === 'report') {
      requireState(l.bound && !l.worker && !l.active && !entry?.stop)
      await this.cli(['personal', 'report', id], opts)
      view.message = '已回报本地提交'
      return
    }
    const advanced = !l.worker && verified.head !== t.head_sha
    if (l.worker) requireState(verified.head === t.base_sha)
    if (advanced)
      requireState(
        l.active &&
          ['finish', 'reconcile', 'review', 'local', 'remote'].includes(action) &&
          verified.head === tree.head &&
          /^[a-f0-9]{40}$/.test(tree.head),
      )
    if (action === 'reconcile') requireState(advanced)
    if (action === 'finish') {
      requireState(l.active)
      if (entry) await this.pause(entry)
      await this.cli(['personal', 'watch-stop', id, '--session', l.active], opts)
      this.jobs.delete(id)
      view.message = '服务端已确认结束同步'
      return
    }
    const args = ['personal', 'watch', id, '--repo', '--supervised']
    if (l.worker) args.push('--worker')
    if (advanced) args.push('--reconcile-head', tree.head)
    if (l.active) args.push('--session', l.active)
    if (action === 'review' || action === 'local' || action === 'remote') {
      requireState(
        digest(key) &&
          entry &&
          entry.session === l.active &&
          entry.context === tree.key &&
          entry.key === l.key &&
          entry.job.conflicts.some((x) => x.digest === key),
      )
      const result = await this.cli(['personal', 'watch-review', id, '--conflict', key], opts)
      requireState(
        result.digest === key &&
          exactText(result.path, 1024) &&
          entry.job.conflicts.some((x) => x.digest === key && x.path === result.path),
      )
      if (action === 'review') {
        const personal = copy(result.personal),
          remote = copy(result.remote)
        entry.reviewed = key
        view.review = {
          path: result.path,
          digest: key,
          personal: preview(personal),
          remote: preview(remote),
          diff: preview(compareFiles(personal, remote)),
        }
        return
      }
      requireState(entry.reviewed === key)
      entry.reviewed = undefined
      await this.pause(entry)
      args.push('--resolve-' + action, key)
    } else requireState((action === 'start' || action === 'reconcile') && !entry?.stop)
    requireState(!this.disposed && (l.worker || l.bound) && (entry || this.jobs.size < 64))
    // Keep the verified source with the listener even when its task leaves the visible page.
    const issue = l.issue?.split('/').pop()
    const source = label(t.repository, 512) + (issue ? ' · Issue #' + issue : '')
    const job: Job = { id, label: source, state: '连接中', version: 0, conflicts: [] }
    const active: Entry = { job, session: l.active, key: l.key, context: tree.key }
    this.jobs.set(id, active)
    active.stop = this.launch(
      args,
      opts,
      (r) => {
        if (r.offline === true) {
          job.state = '断线，正在重试'
          return
        }
        if (!uuid(r.session) || !Number.isSafeInteger(r.version)) return
        requireState(!active.session || active.session === r.session)
        active.session = r.session
        job.state = l.worker ? 'Worker 协同中' : '监听中'
        job.version = Number(r.version)
        if (r.scan === true)
          job.conflicts = Object.entries(object(r.conflicts)).flatMap(([path, d]) =>
            digest(d) && exactText(path, 1024) ? [{ path, digest: d }] : [],
          )
        if (!job.conflicts.some((c) => c.digest === active.reviewed)) active.reviewed = undefined
      },
      () => {
        active.stop = undefined
        job.state = '监听已停止，请检查登录、分支和会话'
      },
    )
  }
  async request(input: DesktopRequest): Promise<DesktopView> {
    requireState(!this.busy && !this.disposed)
    this.busy = true
    try {
      const { action, id } = input
      const view: DesktopView = { profiles: [], active: '', auto: false, update: '', jobs: [], online: false }
      let profiles: Row
      if (action === 'pair' || action === 'switch' || action === 'forget') {
        requireState(!this.running())
        if (action === 'pair') {
          requireState(
            exactText(input.api, 2048) &&
              exactText(input.workspace, 100) &&
              typeof input.code === 'string' &&
              /^[a-f0-9]{32}$/.test(input.code),
          )
          profiles = await this.cli(['desktop', 'pair'], {
            input: JSON.stringify({ api: input.api, workspace: input.workspace, code: input.code }),
          })
        } else {
          requireState(uuid(id))
          profiles = await this.cli(['desktop', action, id])
        }
        this.jobs.clear()
        this.online = action === 'forget' ? '' : String(profiles.active)
      } else {
        if (action === 'pause') {
          requireState(uuid(id))
          const entry = this.jobs.get(id)
          requireState(entry)
          await this.pause(entry)
        }
        if (action === 'auto') {
          requireState(typeof input.enabled === 'boolean')
          await this.orca.storage.set('auto-update', input.enabled)
          this.auto = input.enabled
        }
        if (action === 'update') await this.upgrade()
        profiles = await this.cli(['desktop', 'profiles'])
        if (!['status', 'pause', 'auto', 'update'].includes(action)) {
          requireState(typeof profiles.active === 'string' && profiles.active === input.id)
          await this.act(input, profiles.active, view)
        }
      }
      requireState(Array.isArray(profiles.profiles) && typeof profiles.active === 'string')
      view.active = profiles.active
      view.profiles = profiles.profiles.map(object).map((p) => {
        requireState(uuid(p.id))
        return {
          id: p.id,
          pending: p.pending === true,
          subject: label(p.subject),
          label: label(p.label),
          workspace: label(p.workspace),
          api: label(p.api),
        }
      })
      view.online = !!view.active && this.online === view.active
      view.auto = (await this.orca.storage.get('auto-update')) === true
      view.update = this.update || label(await this.orca.storage.get('update-result'))
      view.jobs = [...this.jobs.values()].map((x) => ({ ...x.job }))
      const tree = await this.focused().catch(() => undefined)
      if (tree)
        view.current = {
          issues: tree.issues,
          name: tree.name,
          head: tree.head,
          repository: tree.repository,
          branch: tree.branch,
          key: tree.key,
        }
      return view
    } finally {
      this.busy = false
    }
  }
}
