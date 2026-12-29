import {Desktop,taskLink} from './desktop.ts'
import { createHash } from 'node:crypto'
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
  // Only the pairing endpoint accepts a user-provided API address.
  orca.panels.handle('inbox.claim', async (input) => {
    if (!input || typeof input.id!=='string' || !/^[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}$/.test(input.id) ||
        typeof input.key!=='string' || !/^[a-f0-9]{64}$/.test(input.key) || !Number.isSafeInteger(input.revision) || input.revision<1) throw new Error('Invalid request')
    const response=object(await run('openreview-orca',['personal','claim',input.id,String(input.revision),input.key]))
    if (!exactText(response.id,36)) throw new Error('Missing receipt')
    return true
  })
  orca.panels.handle('inbox.personal', async (input) => {
    if (!input || Object.keys(input).some(k=>!["offset","search","focus"].includes(k)) || !Number.isSafeInteger(input.offset) || input.offset < 0 || input.offset > 1000000) throw new Error('Invalid page')
    const args=['personal','list',String(input.offset)]
    const focus=input.focus, search=input.search??''
    if(typeof search!=='string'||Buffer.byteLength(search)>256||search.includes('\0'))throw new Error('Invalid search')
    const hints:string[]=[]
    if(focus){
      if(!exactText(focus.repository,2560)||!exactText(focus.branch,1024)||!Array.isArray(focus.issues??[]))throw new Error('Invalid focus')
      const hash=(value:string)=>createHash('sha256').update(value).digest('hex')
      hints.push(hash(focus.repository),hash(focus.branch))
      for(const issue of (focus.issues??[]).slice(0,32)){
        if(typeof issue!=='string')continue
        const match=/^(.*?)(?:\/-)?\/issues\/([1-9]\d*)$/.exec(issue)
        if(match&&match[1]==='https://'+focus.repository)hints.push(hash(match[2]))
      }
    }
    if(hints.length||search)args.push('--filter',hints.join(','),search)
    const page=object(await run('openreview-orca',args))
    if (!exactText(page.subject, 256) || !Array.isArray(page.tasks) || page.tasks.length > 50) throw new Error('Invalid personal inbox')
    return { subject: page.subject, tasks: page.tasks.map(value => {
      const t = object(value)
      if (typeof t.id !== 'string' || !/^[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}$/.test(t.id) ||
          typeof t.revision !== 'number' || !Number.isSafeInteger(t.revision) || t.revision < 1 ||
          !Number.isSafeInteger(t.origin_number) || !exactText(t.repository, 512)) throw new Error('Invalid task')
      const phase = t.transfer
      const ready = phase === 'ready'
      const bound = t.receipt === 'bind' || t.receipt === 'report'
      const ask = !t.live_session && (!phase || phase === 'cloud') && ['received','awaiting_approval','execution_queued','executing','needs_attention'].includes(String(t.state))
      const syncing = !!t.live_session
      const action = syncing || (ready && t.cloud_requested_at && !t.decision) ? 'show' : ready ? (bound ? 'report' : 'bind') : ask ? 'request' : 'show'
      let state = label(t.pending || t.state)
      if (phase === 'cloud') state = t.state === 'awaiting_approval' ? '已交回云端，等待计划审批' : '已交回云端 · ' + state
      if (phase === 'requested') state = '等待审批'
      if (phase === 'reconciling') state = '等待云端核对'
      if (phase === 'declined') state = '接管申请已拒绝'
      if (ready) state = bound ? '工作树已绑定' : '可接手'
      if (ready && t.receipt === 'report') {
        state = '已回传提交'
        if (t.mirror === 'matched') state = '已核对，等待验收'
        if (t.mirror === 'stale') state = '核对已过期'
        if (t.mirror === 'head_mismatch' || t.mirror === 'base_mismatch') state = '分支或基线不符'
        if (t.mirror === 'matched' && t.cloud_requested_at && !t.decision) state = '等待管理员确认回交云端'
        if (t.decision === 'returned') state = '已退回，请修改后回传'
        if (exactText(t.mirror_checked_at, 64)) state += ' · ' + t.mirror_checked_at
      }
      if (syncing) state = t.live_conflicts ? '工作树同步冲突，请核对两端文件' : t.live_converged ? '工作树同步中，上次核对一致' : '工作树同步中，等待双端确认'
      if (syncing && t.live_repository) {
        const mode = t.live_worker ? 'Worker 协同编辑' : '仓库自动同步'
        state = mode + (t.live_conflicts ? ' · 存在冲突，请核对' : t.live_converged ? ' · 上次核对一致' : ' · 等待双端确认')
      } else if (!syncing && t.worker_available) state += ' · 可加入 Worker 协同编辑'
      const claim = ask && exactText(page.tenant,36) ? {id:t.id,revision:t.revision,key:createHash('sha256').update([page.subject,page.tenant,t.id,t.revision].join('\0')).digest('hex')} : null
      const handback = !syncing && ready && t.sync_available === true && t.receipt === 'report' && !t.decision && !t.cloud_requested_at && t.mirror === 'matched' && typeof t.head_sha === 'string' && /^[0-9a-f]{40}$/.test(t.head_sha) ? 'openreview-orca personal handback ' + t.id + ' --confirm ' + t.head_sha : undefined
      const link=taskLink(page,t)
      const updated = Date.parse(label(t.updated_at, 40))
      const title = label(t.title)
      const target = label(t.target_branch)
      const risk = label(t.merge_risk)
      const number = t.delivery_number
      const lab = t.provider === 'gitlab'
      // Derive the link from the verified repository identity. Never accept
      // a destination embedded in an Issue description or a task title.
      const delivery = link && (lab || t.provider === 'github') && typeof number === 'number' && Number.isSafeInteger(number) && number > 0
        ? {label: (lab ? 'MR !' : 'PR #') + number, url: 'https://' + link.repository + (lab ? '/-/merge_requests/' : '/pull/') + number}
        : undefined
      return { ...(link?{link}:{}), ...(handback?{handback}:{}), ...(claim?{claim}:{}), id: t.id, label: label(t.repository) + ' #' + t.origin_number, state,
        ...(title ? {title} : {}), ...(target ? {target} : {}), ...(delivery ? {delivery} : {}),
        ...(Number.isFinite(updated) ? {updated} : {}), ...(['low','medium','high'].includes(risk) ? {risk} : {}),
        command: t.worker_available && !syncing ? 'openreview-orca personal watch ' + t.id + ' --repo --worker' : 'openreview-orca personal ' + action + ' ' + t.id + (ask ? ' ' + t.revision : '') }
    }) }
  })
  const panels = new Map<string, EmployeeInbox>()
  const panelKey = (panel: PanelCaller) => JSON.stringify([panel.surface, panel.contributionId, panel.id])
  orca.panels.handle('inbox.refresh', async (input, { panel, signal }) => {
    if (!input || typeof input.github !== 'string' || typeof input.gitlab !== 'string' ||
        typeof input.environment !== 'string' || input.github.length > 253 ||
        input.gitlab.length > 2048 || (input.pages!==undefined&&(!Array.isArray(input.pages)||input.pages.length>6||input.pages.some(p=>!Number.isSafeInteger(p)||p<1||p>1000))) || input.environment.length > 100) throw new Error('Invalid inbox settings')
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

let desktop:Desktop|undefined
export async function deactivate(){await desktop?.close();desktop=undefined}
export default function activate(orca: OrcaWorkerApi): void {
  activateWith(orca, runCLI)
  const controller=desktop=new Desktop(orca,runCLI)
  orca.panels.handle('desktop.action',input=>controller.request(input))
  controller.start()
}
