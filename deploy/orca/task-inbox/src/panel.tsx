import { atom, Badge, Button, Card, Heading, Input, Link, plugin, read, Row, Separator, set, Stack, Text, type PanelContext } from 'orca'
import type { Inbox, InboxOptions, PersonalSource } from './protocol'

const github = atom('github-host', 'github.com', { persist: 'plugin' })
const gitlab = atom('gitlab-host', 'gitlab.com', { persist: 'plugin' })
const environment = atom('orca-environment', 'local', { persist: 'plugin' })
const inbox = atom<Inbox | null>(null)
const loading = atom(false)
const error = atom(false)

const current = (): InboxOptions => ({ github: read(github), gitlab: read(gitlab), environment: read(environment) })

async function refresh(): Promise<void> {
  if (read(loading)) return
  const input = current()
  const requested = JSON.stringify(input)
  set(loading, true)
  set(error, false)
  set(inbox, null)
  try {
    const data = await plugin.request('inbox.refresh', input, { timeoutMs: 32000 })
    if (JSON.stringify(current()) === requested) set(inbox, data)
  } catch {
    set(error, true)
  } finally {
    set(loading, false)
  }
}

export function setup(ctx: PanelContext): () => void {
  void refresh()
  const timer = setInterval(() => {
    if (read(ctx.visible)) void refresh()
  }, 60000)
  return () => clearInterval(timer)
}

function Issues(source: PersonalSource) {
  const provider = source.provider === 'github' ? 'GitHub' : 'GitLab'
  return (
    <Card key={source.provider}>
      <Stack gap="xs">
        <Row justify="between">
          <Heading>{provider}</Heading>
          {source.account ? <Badge>{source.account}</Badge> : null}
        </Row>
        {source.status === 'account-changed' ? <Text muted>查询期间账号已切换，请刷新。</Text> : null}
        {source.status === 'unavailable' ? <Text muted>请在本机配置对应的 gh 或 glab 登录。</Text> : null}
        {source.status === 'ready' && source.issues.length === 0 ? <Text muted>没有分配给你的开放 Issue。</Text> : null}
        {source.issues.map((issue) => <Link key={issue.url} href={issue.url}>{'#' + issue.number + ' ' + issue.title}</Link>)}
      </Stack>
    </Card>
  )
}

export default function Panel() {
  const data = read(inbox)
  const busy = read(loading)
  const update = (target: typeof github) => (value: string) => {
    set(target, value)
    set(inbox, null)
  }
  return (
    <Stack gap="md">
      <Row justify="between">
        <Heading>我的任务</Heading>
        <Button onPress={refresh} disabled={busy}>{busy ? '刷新中' : '刷新'}</Button>
      </Row>
      <Text muted size="xs">只显示当前登录账号的开放 Issue。每源最多 30 项，可见时每分钟更新。</Text>
      <Input label="GitHub 主机" value={read(github)} onChange={update(github)} maxLength={253} />
      <Input label="GitLab 主机" value={read(gitlab)} onChange={update(gitlab)} maxLength={253} />
      <Input label="Orca 环境 ID 或名称" value={read(environment)} onChange={update(environment)} maxLength={100} />
      {read(error) ? <Text>读取失败，请重新刷新。</Text> : null}
      {data?.sources.map(Issues)}
      <Separator />
      <Heading>云端执行</Heading>
      {data ? (
        <Stack gap="xs">
          <Text muted>{data.cloud.environment} · 状态和调度以 Orca 原生视图为准</Text>
          <Text>{data.cloud.configured ? '已配置项目' : '暂时无法读取项目配置'}</Text>
          {data.cloud.projects.map((project) => <Text key={project.host + project.path}>{project.name} · {project.host} · {project.path}</Text>)}
          <Text>{data.cloud.observed ? '最近的工作区' : '暂时无法读取工作区'}</Text>
          {data.cloud.worktrees.map((tree, idx) => <Text key={tree.host + tree.name + idx}>{[tree.name, tree.host, tree.agents.join(' / ')].filter(Boolean).join(' · ')}</Text>)}
        </Stack>
      ) : null}
    </Stack>
  )
}
