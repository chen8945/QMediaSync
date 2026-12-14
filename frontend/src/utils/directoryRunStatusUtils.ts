// 同步目录与刮削目录运行状态的展示映射。
// 返回的状态类名（status-running 等）由各页面自身的卡片样式定义。

export const DirectoryRunState = {
  Idle: 0,
  Waiting: 1,
  Running: 2,
} as const

export type DirectoryRunStateValue = (typeof DirectoryRunState)[keyof typeof DirectoryRunState]

export interface DirectoryRunStatusRow {
  is_running: number
}

export type DirectoryRunStatusTone = 'running' | 'waiting' | 'idle'

const getRunStateValue = (target: DirectoryRunStatusRow | number): number =>
  typeof target === 'number' ? target : target.is_running

export function isDirectoryIdle(target: DirectoryRunStatusRow | number): boolean {
  return getRunStateValue(target) === DirectoryRunState.Idle
}

export function isDirectoryWaiting(target: DirectoryRunStatusRow | number): boolean {
  return getRunStateValue(target) === DirectoryRunState.Waiting
}

export function isDirectoryRunning(target: DirectoryRunStatusRow | number): boolean {
  return getRunStateValue(target) === DirectoryRunState.Running
}

// 获取目录运行状态样式类
export function getDirectoryRunStatusClass(row: DirectoryRunStatusRow): string {
  if (isDirectoryRunning(row)) return 'status-running'
  if (isDirectoryWaiting(row)) return 'status-waiting'
  return 'status-idle'
}

// 获取目录运行状态卡片色调（与 EntityCardStatusTone 对齐）
export function getDirectoryRunStatusTone(row: DirectoryRunStatusRow): DirectoryRunStatusTone {
  if (isDirectoryRunning(row)) return 'running'
  if (isDirectoryWaiting(row)) return 'waiting'
  return 'idle'
}

// 获取目录运行状态文本
export function getDirectoryRunStatusText(row: DirectoryRunStatusRow): string {
  if (isDirectoryRunning(row)) return '运行中'
  if (isDirectoryWaiting(row)) return '等待中'
  return '空闲'
}
