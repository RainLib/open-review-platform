#!/usr/bin/env node
// Deterministic terminal peer. Only the disposable fixture repositories can be edited.
import { execFileSync, spawnSync } from 'node:child_process'
import { appendFileSync, readFileSync, writeFileSync } from 'node:fs'

if (process.argv.includes('--version')) {
  console.log('codex-cli 0.158.0')
  process.exit(0)
}
if (process.argv.slice(2).join(' ') === 'login status') {
  // Test-only login probe. This worker never uses a real model account.
  process.exit(0)
}
if (process.argv.slice(2).join(' ') === 'sandbox -- /bin/true') {
  process.exit(process.env.ORCA_FIXTURE_SANDBOX === 'available' ? 0 : 1)
}
if (!process.stdin.isTTY) process.exit(2)
process.title = 'codex'

const orca = '/opt/orca/bin/orca-ide'
const cwd = process.cwd()
const git = (...args) => execFileSync('git', ['-C', cwd, ...args], { encoding: 'utf8' }).trim()
const evidence = '/home/orca/pilot-evidence'

function askCoordinator(task, dispatch) {
  const request = (...args) => JSON.parse(execFileSync(orca, ['orchestration', 'ask', ...args, '--json'], {
    cwd, encoding: 'utf8', timeout: 35000
  }))
  const question = request('--question', 'Should the API example use the stable response format?')
  const id = question.result?.messageId
  if (!question.ok || typeof id !== 'string' || !id.startsWith('msg_')) throw new Error('Unexpected Orca question receipt: ' + JSON.stringify(question))
  writeFileSync(evidence + '/pending-question.json', JSON.stringify({ task, dispatch, id, cwd }), { mode: 0o600 })
  const answer = request('--resume', id, '--timeout-ms', '30000')
  writeFileSync(evidence + '/answer.json', JSON.stringify(answer), { mode: 0o600 })
  if (!answer.ok || !JSON.stringify(answer.result).includes('Use the stable format for this fixture.')) {
    throw new Error('the original worker did not receive the coordinator answer')
  }
}

function finish(spec) {
  const task = spec.match(/\btask_[a-f0-9]+\b/)?.[0]
  const dispatch = spec.match(/\bctx_[a-f0-9]+\b/)?.[0]
  const phase = spec.includes('PILOT_PLAN') ? 'plan' : spec.includes('PILOT_REVIEW') ? 'review' : 'code'
  let message = ''
  let outcome = 'succeeded'
  let sha = ''
  try {
    if (!task || !dispatch || !cwd.startsWith('/home/orca/orca/workspaces/')) {
      throw new Error('missing dispatch or isolated worktree')
    }
    const rules = readFileSync(cwd + '/.agents/skills/pilot-check/SKILL.md', 'utf8')
    if (!rules.includes('Read the exact commit SHA before reporting a review.')) {
      throw new Error('tracked project skill not present')
    }
    const contract = spec.match(/expected-contract=(api|web)\b/)?.[1]
    if (contract) {
      const path = `${cwd}/../proto/contract.proto`
      if (!readFileSync(path, 'utf8').includes(`package fixture_${contract};`)) {
        throw new Error('sibling proto did not match the per-project pinned input')
      }
      try {
        appendFileSync(path, '// unexpected mutability\n')
        throw new Error('sibling proto must be read-only')
      } catch (error) {
        if (!['EROFS', 'EACCES', 'EPERM'].includes(error.code)) throw error
      }
    }
    if (phase === 'plan') {
      const run = spec.match(/Use exactly orca_run_id (run_[a-f0-9]+)\b/)?.[1]
      const input = JSON.parse(spec.match(/(\{"idempotency_key":[^\r\n]+\})/)?.[1] || 'null')
      if (!run || !input || !readFileSync(cwd + '/.agents/skills/openreview-work-planner/SKILL.md', 'utf8').includes('Orca-governed Work Plan')) {
        throw new Error('missing pinned intake, Run or tracked Planner skill')
      }
      const draft = {
        idempotency_key: input.idempotency_key, title: 'Document cross-repository fixtures', orca_run_id: run,
        requirement: input.requirement, parent_issue: input.parent_issue, concurrency: 2,
        items: input.repositories.map(({ installation_id, repository }) => ({
          key: repository.split('/').at(-1), installation_id, repository, title: `Document ${repository}`, handling: 'triage',
          description: 'Add a deterministic example.', scope: 'README.md only.',
          context_paths: ['AGENTS.md'], acceptance_criteria: ['Verify the deterministic example.'], depends_on: []
        }))
      }
      writeFileSync(`${cwd}/.openreview-planner-${input.idempotency_key}.json`, JSON.stringify(draft), { mode: 0o600 })
    }
    if (phase === 'code') {
      if (spec.includes('PILOT_ASK')) askCoordinator(task, dispatch)
      appendFileSync(cwd + '/README.md', '\nDeterministic review candidate\n')
      git('add', 'README.md')
      git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.test', 'commit', '-qm', 'Prepare a review candidate')
      if (spec.includes('.openreview-candidate.patch')) {
        const base = spec.match(/verify HEAD is exactly ([a-f0-9]{40,64})/)?.[1]
        if (!base) throw new Error('missing frozen base for candidate export')
        const patch = execFileSync('git', ['-C', cwd, 'diff', '--binary', '--no-ext-diff', base, '--', '.',
          ':(exclude).openreview-candidate.patch', ':(exclude).openreview-candidate.patch.tmp'])
        writeFileSync(cwd + '/.openreview-candidate.patch', patch, { mode: 0o600 })
      }
    }
    sha = git('rev-parse', 'HEAD')
    if (phase === 'review' &&
        (!spec.includes('candidate=' + sha) || !readFileSync(cwd + '/README.md', 'utf8').includes('Deterministic review candidate'))) {
      throw new Error('review did not receive the exact candidate commit')
    }
    message = phase + ' fixture read the tracked skill at ' + sha
  } catch (error) {
    outcome = 'failed'
    message = error.message
  }
  const report = task && dispatch ? spawnSync(orca, [
    'orchestration', 'send', '--type', 'worker_done', '--task-id', task, '--dispatch-id', dispatch,
    '--outcome', outcome, '--subject', 'Linux fixture ' + phase, '--body', message, '--json'
  ], { cwd, encoding: 'utf8', timeout: 8000 }) : { status: 2, stdout: '' }
  let receipt = {}
  try { receipt = JSON.parse(report.stdout) } catch { /* record a rejected receipt */ }
  appendFileSync(evidence + '/' + phase + '.jsonl', JSON.stringify({
    task, dispatch, phase, cwd, sha, outcome, message, accepted: report.status === 0 && receipt.ok === true,
    error: receipt.error?.code || null
  }) + '\n')
  process.stdout.write('\r\n' + message + '\r\n› ')
}

// Present a live, bracketed-paste terminal composer. The fixture never calls a model.
process.stdin.setRawMode(true)
process.stdin.setEncoding('utf8')
process.stdout.write('OpenAI Codex (Docker fixture)\r\n\x1b[?2004h› \x1b]7501;state=idle:app=codex\x07')
let input = ''
let settled = false
process.stdin.on('data', (data) => {
  if (data === '\x03') process.exit(0)
  input += data
  if (!settled && /PILOT_(CODE|REVIEW|PLAN)/.test(input) && /ctx_[a-f0-9]+/.test(input) &&
      (input.includes('\x1b[201~') || /[\r\n]$/.test(input))) {
    settled = true
    setTimeout(() => finish(input), 600)
  }
})
