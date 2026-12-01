import type { OrcaWorkerApi, PanelCaller } from 'orca/worker'
import { exactText, object, runCLI, type RunCLI } from './cli.ts'
import { EmployeeInbox } from './inbox.ts'

function handle(input: unknown, name: string): string {
  const row = object(input)
  const value = row[name]
  if (Object.keys(row).length !== 1 || !exactText(value, 64)) throw new Error('Invalid selection')
  return value
}

export function activateWith(orca: OrcaWorkerApi, run: RunCLI): void {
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
