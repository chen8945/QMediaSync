export type ConsoleStatusType = 'running' | 'queued' | 'failed' | 'idle' | 'done'

export interface ConsoleStatItem {
  label: string
  value: string | number
  hint?: string
  trend?: boolean
  prefix?: string
}

export interface ConsoleLogEntry {
  time: string
  level: string
  message: string
  scope?: string
}
