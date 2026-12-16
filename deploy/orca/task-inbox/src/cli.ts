import { execFile } from 'node:child_process'
import { homedir } from 'node:os'
import { delimiter, join } from 'node:path'

export type RunCLI = (tool: 'gh' | 'glab' | 'orca' | 'openreview-orca', argv: string[]) => Promise<unknown>

export const object = (value: unknown): Record<string, unknown> =>
  value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : {}
export const label = (value: unknown, max = 180): string =>
  typeof value === 'string' ? value.replace(/[\x00-\x1f\x7f]/g, ' ').trim().slice(0, max) : ''
export const exactText = (value: unknown, max: number): value is string =>
  typeof value === 'string' && value.length > 0 && value.length <= max && value.trim() === value && !/[\x00-\x1f\x7f]/.test(value)

export const runCLI: RunCLI = (tool, argv) => new Promise((resolve, reject) => {
  const executable = tool === 'orca'
    ? process.env.ORCA_CLI_COMMAND || (process.platform === 'linux' ? 'orca-ide' : 'orca')
    : tool
  const fallback = process.platform === 'win32' ? [] : [
    join(homedir(), '.local', 'bin'), ...(process.platform === 'darwin' ? ['/opt/homebrew/bin'] : []), '/usr/local/bin', '/usr/bin'
  ]
  const path = [process.env.PATH, ...fallback].filter(Boolean).join(delimiter)
  const env: NodeJS.ProcessEnv = { ...process.env, PATH: path, GH_PROMPT_DISABLED: '1', GIT_TERMINAL_PROMPT: '0', NO_PROMPT: '1' }
  if (tool !== 'openreview-orca') delete env.OPENREVIEW_USER_TOKEN
  if (tool === 'orca') {
    delete env.ORCA_PAIRING_CODE
    delete env.ORCA_ENVIRONMENT
  } else {
    // An environment-wide automation token is not a personal login or scoped to a typed host.
    for (const key of ['GH_TOKEN', 'GITHUB_TOKEN', 'GH_ENTERPRISE_TOKEN', 'GITHUB_ENTERPRISE_TOKEN',
      'GITLAB_TOKEN', 'GITLAB_ACCESS_TOKEN', 'GLAB_TOKEN', 'OAUTH_TOKEN', 'CI_JOB_TOKEN']) {
      delete env[key]
    }
  }
  execFile(executable, argv, {
    encoding: 'utf8',
    timeout: tool === 'orca' && argv[1] === 'activate' ? 45000 : 9000,
    maxBuffer: 1024 * 1024,
    env
  }, (error, stdout) => {
    if (error) return reject(new Error('CLI request unavailable'))
    try {
      // Only the host-specific, non-secret login name uses the CLIs' plain-text config output.
      resolve(tool !== 'orca' && argv[0] === 'config' ? stdout.trim() : JSON.parse(stdout))
    } catch {
      reject(new Error('CLI did not return JSON'))
    }
  })
})
