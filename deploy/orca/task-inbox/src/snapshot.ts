import type { CloudView, Inbox, InboxOptions, PersonalSource, Provider } from './protocol'

export type ReadJSON = (tool: 'gh' | 'glab' | 'orca', argv: string[]) => Promise<unknown>

type Obj = Record<string, unknown>
const object = (value: unknown): Obj =>
  value && typeof value === 'object' && !Array.isArray(value) ? (value as Obj) : {}
const list = (value: unknown): unknown[] => (Array.isArray(value) ? value : [])
const clean = (value: unknown, max = 180): string =>
  typeof value === 'string' ? value.replace(/[\x00-\x1f\x7f]/g, ' ').trim().slice(0, max) : ''
const number = (value: unknown): number =>
  typeof value === 'number' && Number.isSafeInteger(value) && value > 0 ? value : 0

function hostname(value: string): string {
  const valueTrimmed = value.trim().toLowerCase()
  if (!/^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(valueTrimmed)) {
    return ''
  }
  return valueTrimmed.length <= 253 ? valueTrimmed : ''
}

function issueURL(value: unknown, host: string): string {
  if (typeof value !== 'string' || value.length > 2048) return ''
  try {
    const url = new URL(value)
    if (url.protocol !== 'https:' || url.host !== host || url.username || url.password || url.search || url.hash) return ''
    return /^\/(?:[^/]+\/)+issues\/\d+$/.test(url.pathname) ? url.href : ''
  } catch {
    return ''
  }
}

async function personal(readJSON: ReadJSON, provider: Provider, input: string): Promise<PersonalSource> {
  const host = hostname(input)
  const result: PersonalSource = { provider, host, status: 'unavailable', account: '', issues: [] }
  if (!host) return result
  const github = provider === 'github'
  const tool = github ? 'gh' : 'glab'
  const request = (endpoint: string) => readJSON(tool, ['api', '--hostname', host, endpoint])
  try {
    // Both endpoints use the active, machine-local CLI login, never a team token from the panel.
    const before = object(await request('user'))
    const id = number(before.id)
    const account = clean(github ? before.login : before.username)
    if (!id || !account) return result
    const assigned = await request(github
      ? 'user/issues?filter=assigned&state=open&sort=updated&per_page=30'
      : 'issues?scope=assigned_to_me&state=opened&order_by=updated_at&sort=desc&per_page=30')
    if (!Array.isArray(assigned)) return result
    const after = object(await request('user'))
    if (number(after.id) !== id || clean(github ? after.login : after.username) !== account) {
      return { ...result, status: 'account-changed' }
    }
    const seen = new Set<string>()
    for (const value of assigned.slice(0, 30)) {
      const row = object(value)
      if (row.state !== (github ? 'open' : 'opened') || row.pull_request) continue
      const owners = [...list(row.assignees), row.assignee].map((person) => number(object(person).id))
      if (!owners.includes(id)) continue
      const url = issueURL(github ? row.html_url : row.web_url, host)
      const item = number(github ? row.number : row.iid)
      const title = clean(row.title)
      if (!url || !title || !item || seen.has(url)) continue
      seen.add(url)
      result.issues.push({ url, title, number: item })
    }
    return { ...result, account, status: 'ready' }
  } catch {
    // A failed or unconfigured source must not prevent the other source from rendering.
    return result
  }
}

async function cloudView(readJSON: ReadJSON, environmentInput: string): Promise<CloudView> {
  const environment = environmentInput.trim() || 'local'
  const out: CloudView = { environment, configured: false, observed: false, projects: [], worktrees: [] }
  if (environment.length > 100 || /^-|[\x00-\x1f\x7f]/.test(environment)) return out
  async function rows(args: string[], key: string): Promise<unknown[]> {
    const reply = object(await readJSON('orca', [...args, '--environment', environment, '--json']))
    const value = object(reply.result)[key]
    if (reply.ok !== true || !Array.isArray(value)) throw new Error('Orca snapshot not available')
    return value
  }
  const [setups, worktrees] = await Promise.allSettled([
    rows(['project', 'setups'], 'setups'),
    rows(['worktree', 'ps', '--limit', '12'], 'worktrees')
  ])
  if (setups.status === 'fulfilled') {
    out.configured = true
    out.projects = setups.value.slice(0, 30).flatMap((entry) => {
      const row = object(entry)
      const name = clean(row.displayName ?? row.projectName ?? row.projectId)
      const path = clean(row.path, 300)
      return name && path ? [{ name, path, host: clean(row.hostId) || environment }] : []
    })
  }
  if (worktrees.status === 'fulfilled') {
    out.observed = true
    out.worktrees = worktrees.value.slice(0, 12).flatMap((entry) => {
      const row = object(entry)
      const short = clean(row.displayName ?? row.name ?? row.branch ?? row.path)
      const repo = clean(row.repo)
      const name = short && repo ? repo + ' / ' + short : short
      if (!name) return []
      const agents = list(row.agents).slice(0, 6).flatMap((value) => {
        const agent = object(value)
        const label = clean(agent.agentId ?? agent.agent ?? agent.kind ?? agent.name)
        const state = clean(agent.state ?? agent.status)
        const hint = [label, state].filter(Boolean).join(' · ')
        return hint ? [hint] : []
      })
      return [{ name, host: clean(row.host ?? row.hostId) || environment, agents }]
    })
  }
  return out
}

export async function readInbox(readJSON: ReadJSON, options: InboxOptions): Promise<Inbox> {
  const [github, gitlab, cloud] = await Promise.all([
    personal(readJSON, 'github', options.github),
    personal(readJSON, 'gitlab', options.gitlab),
    cloudView(readJSON, options.environment)
  ])
  return { sources: [github, gitlab], cloud }
}
