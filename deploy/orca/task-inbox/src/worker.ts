import type { OrcaWorkerApi } from 'orca/worker'
import { runCLI } from './cli'
import { readInbox, type ReadJSON } from './snapshot'

export function activateWith(orca: OrcaWorkerApi, reader: ReadJSON): void {
  orca.panels.handle('inbox.refresh', async (input) => {
    if (!input || typeof input.github !== 'string' || typeof input.gitlab !== 'string' ||
        typeof input.environment !== 'string' || input.github.length > 300 ||
        input.gitlab.length > 300 || input.environment.length > 120) {
      throw new Error('Invalid inbox settings')
    }
    return readInbox(reader, input)
  })
}

export default function activate(orca: OrcaWorkerApi): void {
  activateWith(orca, runCLI)
}
