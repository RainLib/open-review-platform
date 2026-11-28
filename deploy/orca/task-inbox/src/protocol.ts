export type Provider = 'github' | 'gitlab'

export type InboxOptions = {
  github: string
  gitlab: string
  environment: string
}

export type PersonalIssue = {
  url: string
  title: string
  number: number
}

export type PersonalSource = {
  provider: Provider
  host: string
  account: string
  status: 'ready' | 'unavailable' | 'account-changed'
  issues: PersonalIssue[]
}

export type CloudView = {
  environment: string
  configured: boolean
  observed: boolean
  projects: { name: string; path: string; host: string }[]
  worktrees: { name: string; host: string; agents: string[] }[]
}

export type Inbox = {
  sources: PersonalSource[]
  cloud: CloudView
}

declare module 'orca' {
  interface PluginRequests {
    'inbox.refresh': { input: InboxOptions; output: Inbox }
  }
}
