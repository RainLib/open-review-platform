import { execFile } from 'node:child_process'
import { homedir } from 'node:os'
import { delimiter, join } from 'node:path'

export type Execution = {
  cwd?: string
  input?: string
  device?: string
  task?: string
  head?: string
  branch?: string
  session?: string
}
export type RunCLI = (
  tool: 'gh' | 'glab' | 'orca' | 'openreview-orca',
  argv: string[],
  options?: Execution,
) => Promise<unknown>

export const object = (value: unknown): Record<string, unknown> =>
  value && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : {}
export const label = (value: unknown, max = 180): string =>
  typeof value === 'string'
    ? value
        .replace(/[\x00-\x1f\x7f]/g, ' ')
        .trim()
        .slice(0, max)
    : ''
export const exactText = (value: unknown, max: number): value is string =>
  typeof value === 'string' &&
  value.length > 0 &&
  value.length <= max &&
  value.trim() === value &&
  !/[\x00-\x1f\x7f]/.test(value)

export function execution(tool: Parameters<RunCLI>[0], options: Execution = {}) {
  const executable =
    tool === 'orca' ? process.env.ORCA_CLI_COMMAND || (process.platform === 'linux' ? 'orca-ide' : 'orca') : tool
  const fallback =
    process.platform === 'win32'
      ? []
      : [
          join(homedir(), '.local', 'bin'),
          ...(process.platform === 'darwin' ? ['/opt/homebrew/bin'] : []),
          '/usr/local/bin',
          '/usr/bin',
        ]
  const path = [process.env.PATH, ...fallback].filter(Boolean).join(delimiter)
  const env: NodeJS.ProcessEnv = {
    ...process.env,
    PATH: path,
    GH_PROMPT_DISABLED: '1',
    GIT_TERMINAL_PROMPT: '0',
    NO_PROMPT: '1',
  }
  if (tool === 'glab') {
    delete env.GITLAB_HOST
    env.GLAB_NO_PROMPT = '1'
    env.GLAB_SEND_TELEMETRY = 'false'
    env.GLAB_CHECK_UPDATE = 'false'
  }
  if (tool !== 'openreview-orca') delete env.OPENREVIEW_USER_TOKEN
  if (tool === 'orca') {
    delete env.ORCA_PAIRING_CODE
    delete env.ORCA_ENVIRONMENT
  } else {
    // An environment-wide automation token is not a personal login or scoped to a typed host.
    for (const key of [
      'GH_TOKEN',
      'GITHUB_TOKEN',
      'GH_ENTERPRISE_TOKEN',
      'GITHUB_ENTERPRISE_TOKEN',
      'GITLAB_TOKEN',
      'GITLAB_ACCESS_TOKEN',
      'GLAB_TOKEN',
      'OAUTH_TOKEN',
      'CI_JOB_TOKEN',
    ]) {
      delete env[key]
    }
  }
  for (const key of Object.keys(env)) if (key.startsWith('OPENREVIEW_EXPECT_')) delete env[key]
  if (tool === 'openreview-orca') {
    env.OPENREVIEW_DESKTOP = '1'
    for (const [key, value] of Object.entries({
      DEVICE: options.device,
      TASK: options.task,
      SESSION: options.session,
      BRANCH: options.branch,
      HEAD: options.head,
    }))
      if (value !== undefined) env['OPENREVIEW_EXPECT_' + key] = value
  }
  return { executable, env }
}

export const runCLI: RunCLI = (tool, argv, options = {}) =>
  new Promise((resolve, reject) => {
    const { executable, env } = execution(tool, options)
    if (tool === 'glab' && argv[0] === 'api' && argv[1] === '--hostname' && argv[2]?.includes(':')) {
      env.GITLAB_HOST = 'https://' + argv[2]
      argv = [argv[0], ...argv.slice(3)]
    }
    const child = execFile(
      executable,
      argv,
      {
        cwd: options.cwd,
        encoding: 'utf8',
        timeout:
          argv[1] === 'watch-stop'
            ? 40000
            : tool === 'orca' && ['create', 'activate', 'update'].includes(argv[1])
              ? 60000
              : options.input
                ? 18000
                : 9000,
        maxBuffer:
          tool === 'openreview-orca' && ['watch-review', 'diff'].includes(argv[1]) ? 16 * 1024 * 1024 : 1024 * 1024,
        env,
      },
      (error, stdout) => {
        if (error && tool === 'orca' && argv[0] === 'plugin' && error.code === 3) return resolve({ approval: true })
        if (error) return reject(new Error('CLI request unavailable'))
        try {
          // Only the host-specific, non-secret login name uses the CLIs' plain-text config output.
          resolve(tool !== 'orca' && argv[0] === 'config' ? stdout.trim() : JSON.parse(stdout))
        } catch {
          reject(new Error('CLI did not return JSON'))
        }
      },
    )
    child.stdin?.on('error', () => {})
    child.stdin?.end(options.input)
  })
