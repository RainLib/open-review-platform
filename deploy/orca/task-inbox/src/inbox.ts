import { randomUUID } from 'node:crypto'
import type { RunCLI } from './cli.ts'
import {
  activateTree,
  checkRoute,
  findTrees,
  resolveRoute,
  treeAddress,
  treeSessions,
  type NativeTree,
  type Route,
} from './native.ts'
import { cloudView } from './overview.ts'
import type { Inbox, InboxOptions, Lookup, OpenResult, SessionResult } from './protocol'
import { personal, StaleSelection, whileAssigned, type AssignedIssue } from './snapshot.ts'

type Selection = { issue: AssignedIssue; choices: Map<string, NativeTree> }
type Snapshot = {
  key: string
  environment: string
  route: Route | null
  issues: Map<string, AssignedIssue>
  selection?: Selection
}

function failure(error: unknown): { status: 'stale' | 'unavailable' } {
  return { status: error instanceof StaleSelection ? 'stale' : 'unavailable' }
}

// Each open panel owns a bounded, in-memory set of handles. No provider or worktree
// identity is accepted back from the renderer. A worker restart simply expires them.
export class EmployeeInbox {
  private snapshot?: Snapshot
  private readonly run: RunCLI
  constructor(run: RunCLI) {
    this.run = run
  }

  async refresh(options: InboxOptions, signal?: AbortSignal): Promise<Inbox> {
    const environment = options.environment.trim() || 'local'
    const state: Snapshot = { key: randomUUID(), environment, route: null, issues: new Map() }
    this.snapshot = state
    const labs = [
      ...new Set(
        options.gitlab
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean),
      ),
    ]
    if (labs.length > 5) throw new Error('Too many instances')
    if (!labs.length) labs.push('')
    const [results, route] = await Promise.all([
      Promise.all([
        personal(this.run, 'github', options.github, options.pages?.[0]),
        ...labs.map((host, i) => personal(this.run, 'gitlab', host, options.pages?.[i + 1])),
      ]),
      resolveRoute(this.run, environment).catch(() => null),
    ])
    if (state !== this.snapshot || signal?.aborted) throw new StaleSelection()
    state.route = route
    state.issues = new Map(results.flatMap((r) => [...r.issues]))
    return { key: state.key, environment, sources: results.map((r) => r.source) }
  }

  dismiss(snapshot?: string) {
    if (snapshot === undefined || snapshot === this.snapshot?.key) this.snapshot = undefined
  }

  async overview(snapshot: string, signal?: AbortSignal) {
    const state = this.snapshot
    if (!state || state.key !== snapshot) throw new StaleSelection()
    const result = await cloudView(this.run, state.environment, state.route)
    if (state !== this.snapshot || signal?.aborted) throw new StaleSelection()
    return result
  }

  private current(state: Snapshot, selection: Selection, signal?: AbortSignal) {
    if (this.snapshot !== state || state.selection !== selection || signal?.aborted) throw new StaleSelection()
  }

  async lookup(key: string, signal?: AbortSignal): Promise<Lookup> {
    const state = this.snapshot
    const issue = state?.issues.get(key)
    if (!state || !issue) return { status: 'stale' }
    const selection: Selection = { issue, choices: new Map() }
    state.selection = selection
    const route = state.route
    if (!route) return { status: 'unavailable' }
    try {
      const found = await whileAssigned(this.run, issue, async () => {
        this.current(state, selection, signal)
        await checkRoute(this.run, route)
        return findTrees(this.run, route, issue)
      })
      await checkRoute(this.run, route)
      this.current(state, selection, signal)
      const worktrees = found.trees.map((tree) => {
        const key = randomUUID()
        selection.choices.set(key, tree)
        return { key, name: tree.name, repo: tree.repo, path: tree.path, host: tree.host }
      })
      return { status: 'ready', worktrees, truncated: found.truncated }
    } catch (error) {
      return failure(error)
    }
  }

  private async verifyReference(route: Route, issue: AssignedIssue, tree: NativeTree, selector: string) {
    const found = await findTrees(this.run, route, issue, selector)
    if (
      found.truncated ||
      found.trees.length !== 1 ||
      found.trees[0].id !== tree.id ||
      found.trees[0].host !== tree.host
    )
      throw new StaleSelection()
  }

  async sessions(key: string, signal?: AbortSignal): Promise<SessionResult> {
    const state = this.snapshot
    const selection = state?.selection
    const tree = selection?.choices.get(key)
    const route = state?.route
    if (!state || !selection || !tree || !route) return { status: 'stale' }
    try {
      const result = await whileAssigned(this.run, selection.issue, async () => {
        this.current(state, selection, signal)
        await checkRoute(this.run, route)
        const address = await treeAddress(this.run, route, selection.issue, tree)
        const result = await treeSessions(this.run, route, tree, address.selector)
        await this.verifyReference(route, selection.issue, tree, address.selector)
        return result
      })
      await checkRoute(this.run, route)
      this.current(state, selection, signal)
      if (selection.choices.get(key) !== tree) throw new StaleSelection()
      return { status: 'ready', ...result }
    } catch (error) {
      return failure(error)
    }
  }

  async open(key: string, signal?: AbortSignal): Promise<OpenResult> {
    const state = this.snapshot
    const selection = state?.selection
    const tree = selection?.choices.get(key)
    const route = state?.route
    if (!state || !selection || !tree || !route) return { status: 'stale' }
    selection.choices.clear() // Consume once, even on timeout or a concurrent second press.
    try {
      const address = await whileAssigned(this.run, selection.issue, async () => {
        this.current(state, selection, signal)
        await checkRoute(this.run, route)
        const address = await treeAddress(this.run, route, selection.issue, tree)
        await this.verifyReference(route, selection.issue, tree, address.selector)
        return address
      })
      await checkRoute(this.run, route)
      this.current(state, selection, signal)
      return activateTree(this.run, route, tree, address)
    } catch (error) {
      return failure(error)
    }
  }
}
