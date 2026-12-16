import { exactText, label, object, type RunCLI } from './cli.ts'
import type { OpenResult, WorktreeSession } from './protocol'
import { StaleSelection, type AssignedIssue } from './snapshot.ts'

export type Route = { setting: string; id: string; revision: number | null; runtimeId: string }
export type NativeTree = { id: string; host: string; name: string; repo: string; path: string }

function unavailable(): never { throw new Error('Native Orca data unavailable') }

const safeEnvironment = (value: unknown): value is string => exactText(value, 100) && !value.startsWith('-')

async function savedEnvironment(run: RunCLI, setting: string) {
  if (setting === 'local') return { id: 'local', revision: null }
  if (!safeEnvironment(setting)) return unavailable()
  const reply = object(await run('orca', ['environment', 'show', '--environment', setting, '--json']))
  const env = object(object(reply.result).environment)
  if (reply.ok !== true || !safeEnvironment(env.id) || env.id === 'local' ||
      (setting !== env.id && setting !== env.name)) return unavailable()
  if (env.pairingRevision !== undefined && typeof env.pairingRevision !== 'number') return unavailable()
  return { id: env.id, revision: env.pairingRevision ?? null }
}

async function currentRuntime(run: RunCLI, id: string) {
  const reply = object(await run('orca', ['status', '--environment', id, '--json']))
  const runtime = object(object(reply.result).runtime)
  const runtimeId = object(reply._meta).runtimeId
  if (reply.ok !== true || runtime.reachable !== true || runtime.state !== 'ready' || !exactText(runtimeId, 256)) return unavailable()
  return runtimeId
}

export async function resolveRoute(run: RunCLI, setting: string): Promise<Route> {
  const saved = await savedEnvironment(run, setting)
  return { setting, ...saved, runtimeId: await currentRuntime(run, saved.id) }
}

export async function checkRoute(run: RunCLI, route: Route) {
  const current = await savedEnvironment(run, route.setting)
  if (current.id !== route.id || current.revision !== route.revision || await currentRuntime(run, route.id) !== route.runtimeId) throw new StaleSelection()
}

export async function nativeResult(run: RunCLI, route: Route, args: string[]) {
  const reply = object(await run('orca', [...args, '--environment', route.id, '--json']))
  if (reply.ok !== true) return unavailable()
  if (object(reply._meta).runtimeId !== route.runtimeId) throw new StaleSelection()
  return object(reply.result)
}

function exactReference(value: unknown, issue: AssignedIssue) {
  const ref = object(value)
  if (ref.provider !== issue.provider || ref.type !== 'issue' || ref.number !== issue.item.number) return false
  let url = ref.url
  if (url === undefined) {
    // Orca can retain a source-qualified reference without materializing its web URL.
    const source = object(object(ref.taskSourceContext).providerIdentity)
    if (source.provider !== issue.provider) return false
    if (source.provider === 'github' && (source.host === undefined || exactText(source.host, 253)) && exactText(source.owner, 256) && exactText(source.repo, 256)) {
      url = 'https://' + (source.host ?? 'github.com') + '/' + source.owner + '/' + source.repo + '/issues/' + ref.number
    } else if (source.provider === 'gitlab' && exactText(source.webUrl, 2048)) {
      url = source.webUrl.replace(/\/$/, '') + '/-/issues/' + ref.number
    }
  }
  if (!exactText(url, 2048)) return false
  // The native reference key treats public forge namespace casing and GitLab's two
  // issue routes as equivalent. Preserve any case-sensitive self-hosted GitLab prefix.
  const canonical = (link: string) => {
    if (issue.provider === 'gitlab') link = link.replace(/\/-\/work_items\/(\d+)$/, '/-/issues/$1')
    return issue.provider === 'github' || issue.host === 'gitlab.com' ? link.toLowerCase() : link
  }
  return canonical(url) === canonical(issue.item.url)
}

export async function findTrees(run: RunCLI, route: Route, issue: AssignedIssue, selector?: string) {
  const args = ['reference', 'find', issue.item.url]
  if (selector) args.push('--worktree', selector)
  const result = await nativeResult(run, route, args)
  const scope = object(result.scope)
  if (result.kind !== 'reference_matches' || result.query !== issue.item.url ||
      scope.source !== 'stored-metadata' || scope.includeArchived !== false || scope.worktree !== selector ||
      scope.repo !== undefined || !Array.isArray(result.matches) || typeof result.truncated !== 'boolean') return unavailable()

  const trees = new Map<string, NativeTree>()
  for (const value of result.matches) {
    const match = object(value)
    const ref = object(match.reference)
    const tree = object(match.workspace)
    if (!exactText(ref.key, 4096) || !exactText(ref.provider, 128) || !exactText(ref.type, 128) ||
        !Number.isSafeInteger(ref.number) || (ref.url !== undefined && !exactText(ref.url, 2048)) || !Array.isArray(match.agents) ||
        (tree.kind !== 'worktree' && tree.kind !== 'folder') || typeof tree.archived !== 'boolean') return unavailable()
    if (tree.kind === 'folder' || tree.archived || !exactReference(ref, issue)) continue
    const id = tree.id
    const host = tree.hostId
    if (!exactText(id, 8192) || !exactText(host, 256)) return unavailable()
    const parts = /^([^:]+)::((?:\/|[a-z]:[\\/]|\\\\).*)$/i.exec(id)
    if (!parts || !exactText(tree.name, 1024) || !exactText(tree.repo, 1024)) return unavailable()
    trees.set(JSON.stringify([host, id]), { id, host, path: parts[2], name: label(tree.name), repo: label(tree.repo) })
  }
  return { trees: [...trees.values()], truncated: result.truncated }
}

// The reference search supplies workspace membership. Only the selected row needs a
// native show to obtain an address which disambiguates the execution host.
export async function treeAddress(run: RunCLI, route: Route, issue: AssignedIssue, chosen: NativeTree) {
  const byId = 'id:' + chosen.id
  const result = await nativeResult(run, route, ['worktree', 'show', '--worktree', byId])
  const tree = object(result.worktree)
  const address = object(tree.address)
  const identity = object(tree.identity)
  if (tree.id !== chosen.id || tree.hostId !== chosen.host || tree.path !== chosen.path ||
      !exactText(tree.repoId, 1024) || tree.id !== tree.repoId + '::' + tree.path ||
      tree.isArchived !== false || tree.isBare !== false || address.environment !== route.id ||
      object(tree.environment).id !== route.id || !Array.isArray(tree.linkedItems) ||
      !tree.linkedItems.some((ref) => exactReference(ref, issue))) throw new StaleSelection()
  const git = object(tree.git)
  if (git.path !== chosen.path || git.isBare !== false || !(exactText(git.head, 128) || exactText(git.branch, 4096))) return unavailable()
  const selector = address.worktree
  if (!exactText(selector, 8224)) return unavailable()
  if (tree.identity != null) {
    if (!exactText(identity.key, 8192) || identity.executionHostId !== chosen.host || selector !== 'identity:' + identity.key) return unavailable()
  } else if (selector !== byId) return unavailable()
  return { selector, repoId: tree.repoId }
}

export async function treeSessions(run: RunCLI, route: Route, tree: NativeTree, selector: string) {
  const result = await nativeResult(run, route, ['agent', 'list', '--worktree', selector])
  const scope = object(result.hostScope)
  if (!Array.isArray(scope.hostIds) || !scope.hostIds.includes(tree.host) ||
      !Array.isArray(result.agents) || typeof result.truncated !== 'boolean') return unavailable()
  const sessions: WorktreeSession[] = []
  for (const entry of result.agents) {
    const row = object(entry)
    if (row.worktreeId !== tree.id || row.hostId !== tree.host) throw new StaleSelection()
    if (!exactText(row.agent, 128) || (row.state !== 'working' && row.state !== 'waiting' &&
        row.state !== 'blocked' && row.state !== 'done')) return unavailable()
    // Agent list may include the last message and session address. The personal
    // inbox displays only the native state; the conversation stays in Orca.
    sessions.push({ agent: row.agent, state: row.state })
  }
  return { sessions, truncated: result.truncated }
}

export async function activateTree(run: RunCLI, route: Route, tree: NativeTree, address: { selector: string; repoId: string }): Promise<OpenResult> {
  // A lost or malformed reply may follow an accepted action. Never retry it automatically.
  try {
    const result = await nativeResult(run, route, ['worktree', 'activate', '--worktree', address.selector])
    if (result.activated !== true || result.worktreeId !== tree.id || result.repoId !== address.repoId) return { status: 'unconfirmed' }
    switch (result.hostWindow) {
      case 'requested': return { status: 'requested' }
      case 'none': return { status: 'no-window' }
      case 'unavailable': return { status: 'window-unavailable' }
      case undefined: return { status: 'accepted' } // Native 1.4.278 omits the window receipt.
      default: return { status: 'unconfirmed' }
    }
  } catch {
    return { status: 'unconfirmed' }
  }
}
