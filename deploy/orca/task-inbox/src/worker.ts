import type { OrcaWorkerApi, PanelCaller } from 'orca/worker'
import { exactText, label, object, runCLI, type RunCLI } from './cli.ts'
import { EmployeeInbox } from './inbox.ts'

function handle(input: unknown, name: string): string {
  const row = object(input)
  const value = row[name]
  if (Object.keys(row).length !== 1 || !exactText(value, 64)) throw new Error('Invalid selection')
  return value
}

export function activateWith(orca: OrcaWorkerApi, run: RunCLI): void {
  // Never pass panel-controlled URLs, commands, credentials or working directories.
  orca.panels.handle('inbox.personal', async (input) => {
    if (!input || Object.keys(input).length !== 1 || !Number.isSafeInteger(input.offset) || input.offset < 0 || input.offset > 1000000) throw new Error('Invalid page')
    const page = object(await run('openreview-orca', ['personal', 'list', String(input.offset)]))
    if (!exactText(page.subject, 256) || !Array.isArray(page.tasks) || page.tasks.length > 50) throw new Error('Invalid personal inbox')
    return { subject: page.subject, tasks: page.tasks.map(value => {
      const t = object(value)
      if (typeof t.id !== 'string' || !/^[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}$/.test(t.id) ||
          typeof t.revision !== 'number' || !Number.isSafeInteger(t.revision) || t.revision < 1 ||
          !Number.isSafeInteger(t.origin_number) || !exactText(t.repository, 512)) throw new Error('Invalid task')
      const phase = t.transfer
      const ready = phase === 'ready'
      const bound = t.receipt === 'bind' || t.receipt === 'report'
      const ask = !phase && ['received','awaiting_approval','execution_queued','executing','needs_attention'].includes(String(t.state))
      const action = ready ? (bound ? 'report' : 'bind') : ask ? 'request' : 'show'
      let state = label(t.pending || t.state)
      if (phase === 'requested') state = '等待审批'
      if (phase === 'reconciling') state = '等待云端核对'
      if (phase === 'declined') state = '接管申请已拒绝'
      if (ready) state = bound ? '工作树已绑定' : '可接手'
      if (ready && t.receipt === 'report') {
        state = '已回传提交'
        if (t.mirror === 'matched') state = '已核对，等待验收'
        if (t.mirror === 'stale') state = '核对已过期'
        if (t.mirror === 'head_mismatch' || t.mirror === 'base_mismatch') state = '分支或基线不符'
        if (t.decision === 'returned') state = '已退回，请修改后回传'
        if (exactText(t.mirror_checked_at, 64)) state += ' · ' + t.mirror_checked_at
      }
      return { id: t.id, label: label(t.repository) + ' #' + t.origin_number, state,
        command: 'openreview-orca personal ' + action + ' ' + t.id + (ask ? ' ' + t.revision : '') }
    }) }
  })
  const panels = new Map<string, EmployeeInbox>()
  const panelKey = (panel: PanelCaller) => JSON.stringify([panel.surface, panel.contributionId, panel.id])
  orca.panels.handle('inbox.refresh', async (input, { panel, signal }) => {
    if (!input || typeof input.github !== 'string' || typeof input.gitlab !== 'string' ||
        typeof input.environment !== 'string' || input.github.length > 253 ||
        input.gitlab.length > 253 || input.environment.length > 100) throw new Error('Invalid inbox settings')
    const key = panelKey(panel)
    let inbox = panels.get(key)
    if (!inbox) {
      if (panels.size >= 32) {
        const oldest = panels.keys().next().value!
        panels.get(oldest)?.dismiss()
        panels.delete(oldest)
      }
      inbox = new EmployeeInbox(run)
    }
    panels.delete(key)
    panels.set(key, inbox)
    return inbox.refresh(input, signal)
  })
  orca.panels.handle('inbox.dismiss', (input, { panel }) => {
    panels.get(panelKey(panel))?.dismiss(handle(input, 'snapshot'))
    return null
  })
  orca.panels.handle('inbox.lookup', (input, { panel, signal }) =>
    panels.get(panelKey(panel))?.lookup(handle(input, 'issue'), signal) ?? { status: 'stale' as const })
  orca.panels.handle('inbox.open', (input, { panel, signal }) =>
    panels.get(panelKey(panel))?.open(handle(input, 'choice'), signal) ?? { status: 'stale' as const })
  orca.panels.handle('inbox.sessions', (input, { panel, signal }) =>
    panels.get(panelKey(panel))?.sessions(handle(input, 'choice'), signal) ?? { status: 'stale' as const })
  orca.panels.handle('inbox.overview', (input, { panel, signal }) => {
    const inbox = panels.get(panelKey(panel))
    if (!inbox) throw new Error('Refresh the inbox')
    return inbox.overview(handle(input, 'snapshot'), signal)
  })
}

export default function activate(orca: OrcaWorkerApi): void {
  activateWith(orca, runCLI)
}
