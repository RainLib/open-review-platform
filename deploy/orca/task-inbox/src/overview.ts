import { label, object, type RunCLI } from './cli.ts'
import { checkRoute, nativeResult, type Route } from './native.ts'
import type { CloudView } from './protocol'

export async function cloudView(run: RunCLI, environment: string, route: Route | null): Promise<CloudView> {
  const out: CloudView = { environment, configured: false, observed: false, projects: [], worktrees: [] }
  if (!route) return out
  await checkRoute(run, route)
  async function rows(args: string[], key: string, target: Route): Promise<unknown[]> {
    const value = (await nativeResult(run, target, args))[key]
    if (!Array.isArray(value)) throw new Error('Orca snapshot unavailable')
    return value
  }
  const [setups, worktrees] = await Promise.allSettled([
    rows(['project', 'setups'], 'setups', route),
    rows(['worktree', 'ps', '--limit', '12'], 'worktrees', route)
  ])
  if (setups.status === 'fulfilled') {
    out.configured = true
    out.projects = setups.value.slice(0, 30).flatMap((entry) => {
      const row = object(entry)
      const name = label(row.displayName ?? row.projectName ?? row.projectId)
      const path = label(row.path, 300)
      return name && path ? [{ name, path, host: label(row.hostId) || environment }] : []
    })
  }
  if (worktrees.status === 'fulfilled') {
    out.observed = true
    out.worktrees = worktrees.value.slice(0, 12).flatMap((entry) => {
      const row = object(entry)
      const short = label(row.displayName ?? row.name ?? row.branch ?? row.path)
      const repo = label(row.repo)
      const name = short && repo ? repo + ' / ' + short : short
      if (!name) return []
      const agents = (Array.isArray(row.agents) ? row.agents : []).slice(0, 6).flatMap((value) => {
        const agent = object(value)
        const state = [label(agent.agentId ?? agent.agent ?? agent.kind ?? agent.name), label(agent.state ?? agent.status)].filter(Boolean).join(' · ')
        return state ? [state] : []
      })
      return [{ name, host: label(row.host ?? row.hostId) || environment, agents }]
    })
  }
  return out
}
