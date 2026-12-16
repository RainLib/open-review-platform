export type Provider = 'github' | 'gitlab'

export type InboxOptions = {
  github: string
  gitlab: string
  environment: string
}

export type PersonalIssue = {
  key: string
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
  key: string
  environment: string
  sources: PersonalSource[]
}

export type WorktreeChoice = { key: string; name: string; repo: string; path: string; host: string }
export type Lookup =
  | { status: 'ready'; worktrees: WorktreeChoice[]; truncated: boolean }
  | { status: 'stale' | 'unavailable' }
export type OpenResult = { status: 'requested' | 'accepted' | 'no-window' | 'window-unavailable' | 'unconfirmed' | 'stale' | 'unavailable' }
export type WorktreeSession = { agent: string; state: 'working' | 'waiting' | 'blocked' | 'done' }
export type SessionResult =
  | { status: 'ready'; sessions: WorktreeSession[]; truncated: boolean }
  | { status: 'stale' | 'unavailable' }

export type PersonalQueue = {
  subject: string
  tasks: { id: string; label: string; state: string; command: string }[]
}

declare module 'orca' {
  interface PluginRequests {
    'inbox.personal': { input: { offset: number }; output: PersonalQueue }
    'inbox.refresh': { input: InboxOptions; output: Inbox }
    'inbox.dismiss': { input: { snapshot: string }; output: null }
    'inbox.lookup': { input: { issue: string }; output: Lookup }
    'inbox.sessions': { input: { choice: string }; output: SessionResult }
    'inbox.open': { input: { choice: string }; output: OpenResult }
    'inbox.overview': { input: { snapshot: string }; output: CloudView }
  }
}
