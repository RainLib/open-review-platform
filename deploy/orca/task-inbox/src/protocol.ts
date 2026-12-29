export type Provider = 'github' | 'gitlab'

export type InboxOptions = {
  pages?: number[]
  github: string
  gitlab: string
  environment: string
}

export type PersonalIssue = {
  updated?: number
  key: string
  url: string
  title: string
  number: number
}

export type PersonalSource = {
  page?:number; more?:boolean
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
  tasks: {
    id: string; link?: TaskLink; label: string; state: string; command: string; handback?: string
    title?: string; target?: string; risk?: string; updated?: number; delivery?: { label: string; url: string }
    claim?: { id: string; revision: number; key: string }
  }[]
}

declare module 'orca' {
  interface PluginRequests {
    'desktop.action': {input:DesktopRequest;output:DesktopView}
    'inbox.claim': { input: {id:string;revision:number;key:string};output: boolean }
    'inbox.personal': { input: { offset: number; focus?: Pick<NonNullable<DesktopView["current"]>, "repository" | "branch" | "issues">;search?:string }; output: PersonalQueue }
    'inbox.refresh': { input: InboxOptions; output: Inbox }
    'inbox.dismiss': { input: { snapshot: string }; output: null }
    'inbox.lookup': { input: { issue: string }; output: Lookup }
    'inbox.sessions': { input: { choice: string }; output: SessionResult }
    'inbox.open': { input: { choice: string }; output: OpenResult }
    'inbox.overview': { input: { snapshot: string }; output: CloudView }
  }
}

export type TaskLink = {
 head?:string; id:string; key:string; issue?:string; repository:string; branch:string; worker:boolean; active:string; ready:boolean; bound:boolean; supported:boolean
}
export type DesktopRequest = {
 action:'preflight'|'reconcile'|'status'|'diff'|'pair'|'switch'|'forget'|'prepare'|'start'|'pause'|'finish'|'abort'|'review'|'local'|'remote'|'auto'|'update'|'report'
 id?:string; workspace?:string; api?:string; code?:string; enabled?:boolean
 index?:number; link?:TaskLink; digest?:string; context?:string
}
export type DesktopView={
 active:string; profiles:{pending?:boolean;id:string;workspace:string;label:string;subject:string;api:string}[]
 current?:{head?:string;key:string;repository:string;branch:string;name:string; issues?:string[]}
 jobs:{id:string;label?:string;state:string;version:number;conflicts:{path:string;digest:string}[]}[]
 auto:boolean; update:string; message?:string; online:boolean
 preview?:{path:string;diff:string;index:number;count:number}
 review?:{path:string;digest:string;personal:string;remote:string;diff:string}
}
