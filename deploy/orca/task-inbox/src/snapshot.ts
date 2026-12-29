import { randomUUID } from 'node:crypto'
import { exactText, label, object, type RunCLI } from './cli.ts'
import type { PersonalIssue, PersonalSource, Provider } from './protocol'

type Account = { id: number; login: string }
export type AssignedIssue = {
  provider: Provider
  host: string
  account: Account
  id: number
  endpoint: string
  item: PersonalIssue
}

export class StaleSelection extends Error {}

function hostname(input: string): string {
  const host = input.trim().toLowerCase()
  return host.length <= 253 &&
    /^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(host)
    ? host
    : ''
}

// A GitLab project namespace is relative to its registered web root.
function instance(input: string) {
  const raw = input
    .trim()
    .replace(/^https:\/\//i, '')
    .replace(/\/$/, '')
  if (!raw || raw.length > 512) return ''
  const [authority, ...parts] = raw.split('/')
  const [host, port, ...rest] = authority.split(':')
  if (
    !hostname(host) ||
    rest.length ||
    (authority.includes(':') && (!/^[1-9]\d{0,4}$/.test(port) || Number(port) > 65535))
  )
    return ''
  if (parts.some((s) => !s || s === '.' || s === '..' || !/^[A-Za-z0-9._~-]+$/.test(s))) return ''
  return [host.toLowerCase() + (port && port !== '443' ? ':' + port : ''), ...parts].join('/')
}
const positive = (value: unknown): value is number =>
  typeof value === 'number' && Number.isSafeInteger(value) && value > 0
const tool = (provider: Provider) => (provider === 'github' ? 'gh' : 'glab')
const get = (run: RunCLI, provider: Provider, host: string, endpoint: string) => {
  const authority = host.split('/')[0]
  const qualified = provider === 'gitlab' && (host !== authority || authority.includes(':'))
  const target = qualified ? 'https://' + host + '/api/v4/' + endpoint : endpoint
  return run(tool(provider), ['api', '--hostname', authority, '--method', 'GET', target])
}

async function activeAccount(run: RunCLI, provider: Provider, host: string): Promise<Account> {
  // An editable host must already have a personal login in this machine's CLI config.
  const args = ['config', 'get', 'user', ...(provider === 'gitlab' ? ['--global'] : []), '--host', host.split('/')[0]]
  const configured = await run(tool(provider), args)
  if (!exactText(configured, 255)) throw new Error('No local account')
  const user = object(await get(run, provider, host, 'user'))
  const login = provider === 'github' ? user.login : user.username
  if (!positive(user.id) || !exactText(login, 255) || login !== configured) throw new StaleSelection()
  return { id: user.id, login }
}

function assignedIssue(provider: Provider, host: string, account: Account, value: unknown) {
  const row = object(value)
  const github = provider === 'github'
  if (row.state !== (github ? 'open' : 'opened') || row.pull_request != null) return
  if (row.assignees !== undefined && !Array.isArray(row.assignees)) return
  const owners = Array.isArray(row.assignees) ? row.assignees : [row.assignee]
  if (!owners.some((owner) => object(owner).id === account.id)) return
  const number = github ? row.number : row.iid
  const url = github ? row.html_url : row.web_url
  if (!positive(row.id) || !positive(number) || !exactText(url, 2048) || !url.startsWith('https://' + host + '/'))
    return
  let path: string
  try {
    const parsed = new URL(url)
    if (
      parsed.origin + parsed.pathname !== url ||
      parsed.host !== host.split('/')[0] ||
      /%(2f|5c|00)/i.test(parsed.pathname)
    )
      return
    path = parsed.pathname.slice(host.length - host.split('/')[0].length)
  } catch {
    return
  }
  let endpoint: string
  if (github) {
    const match = /^\/([a-z0-9_.-]+\/[a-z0-9_.-]+)\/issues\/([1-9]\d*)$/i.exec(path)
    if (!match || match[2] !== String(number)) return
    endpoint = 'repos/' + match[1] + '/issues/' + number
  } else {
    const match = /^\/(?:[^/]+\/){2,}-\/(?:issues|work_items)\/([1-9]\d*)$/.exec(path)
    if (!match || match[1] !== String(number) || !positive(row.project_id)) return
    endpoint = 'projects/' + row.project_id + '/issues/' + number
  }
  const updated = Date.parse(label(row.updated_at, 40))
  return { id: row.id, endpoint, url, number, title: label(row.title), updated }
}

export async function personal(run: RunCLI, provider: Provider, input: string, page = 1) {
  const host = provider === 'gitlab' ? instance(input) : hostname(input)
  const source: PersonalSource = { provider, host, status: 'unavailable', account: '', issues: [] }
  const issues = new Map<string, AssignedIssue>()
  if (!host || !Number.isSafeInteger(page) || page < 1 || page > 1000) return { source, issues }
  try {
    const account = await activeAccount(run, provider, host)
    const rows = await get(
      run,
      provider,
      host,
      (provider === 'github'
        ? 'user/issues?filter=assigned&state=open&sort=updated&per_page=30'
        : 'issues?scope=assigned_to_me&state=opened&order_by=updated_at&sort=desc&per_page=30') +
        (page > 1 ? '&page=' + page : ''),
    )
    if (!Array.isArray(rows)) return { source, issues }
    const after = await activeAccount(run, provider, host)
    if (account.id !== after.id || account.login !== after.login) throw new StaleSelection()
    const seen = new Set<string>()
    for (const row of rows.slice(0, 30)) {
      const match = assignedIssue(provider, host, account, row)
      if (!match || !match.title || seen.has(match.url)) continue
      seen.add(match.url)
      const item = { key: randomUUID(), url: match.url, number: match.number, title: match.title,
        ...(Number.isFinite(match.updated) ? { updated: match.updated } : {}) }
      issues.set(item.key, { provider, host, account, id: match.id, endpoint: match.endpoint, item })
      source.issues.push(item)
    }
    source.page = page
    source.more = rows.length >= 30 && page < 1000
    source.status = 'ready'
    source.account = account.login
  } catch (error) {
    if (error instanceof StaleSelection) source.status = 'account-changed'
  }
  return { source, issues }
}

// Bracket native reads with the exact issue and active login. An action runs only after
// the second check, including when two local accounts are assigned to the same issue.
export async function whileAssigned<T>(run: RunCLI, issue: AssignedIssue, read: () => Promise<T>): Promise<T> {
  const { provider, host, account } = issue
  async function checkAccount() {
    const current = await activeAccount(run, provider, host)
    if (current.id !== account.id || current.login !== account.login) throw new StaleSelection()
  }
  async function checkIssue() {
    const row = assignedIssue(provider, host, account, await get(run, provider, host, issue.endpoint))
    if (!row || row.id !== issue.id || row.url !== issue.item.url || row.endpoint !== issue.endpoint)
      throw new StaleSelection()
  }
  await checkAccount()
  await checkIssue()
  const result = await read()
  await checkIssue()
  await checkAccount()
  return result
}
