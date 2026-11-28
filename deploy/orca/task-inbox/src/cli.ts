import { execFile } from 'node:child_process'
import type { ReadJSON } from './snapshot'

export const runCLI: ReadJSON = (tool, argv) => new Promise((resolve, reject) => {
  const executable = tool === 'orca'
    ? process.env.ORCA_CLI_COMMAND || (process.platform === 'linux' ? 'orca-ide' : 'orca')
    : tool
  const tail = process.platform === 'darwin' ? ':/opt/homebrew/bin:/usr/local/bin:/usr/bin' : ':/usr/local/bin:/usr/bin'
  const path = (process.env.PATH || '/usr/bin') + tail
  const env = { ...process.env, PATH: path, GH_PROMPT_DISABLED: '1', GIT_TERMINAL_PROMPT: '0', NO_PROMPT: '1' }
  if (tool !== 'orca') {
    // An environment-wide automation token is not a personal login or scoped to a typed host.
    for (const key of ['GH_TOKEN', 'GITHUB_TOKEN', 'GH_ENTERPRISE_TOKEN', 'GITHUB_ENTERPRISE_TOKEN',
      'GITLAB_TOKEN', 'GITLAB_ACCESS_TOKEN', 'GLAB_TOKEN', 'OAUTH_TOKEN', 'CI_JOB_TOKEN']) {
      delete (env as NodeJS.ProcessEnv)[key]
    }
  }
  execFile(executable, argv, {
    encoding: 'utf8',
    timeout: 9000,
    maxBuffer: 1024 * 1024,
    env
  }, (error, stdout) => {
    if (error) return reject(new Error('Read-only CLI query unavailable'))
    try {
      resolve(JSON.parse(stdout))
    } catch {
      reject(new Error('CLI did not return JSON'))
    }
  })
})
