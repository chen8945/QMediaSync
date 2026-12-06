// 同步目录与刮削目录运行状态的展示映射。
// 返回的状态类名（status-running 等）由各页面自身的卡片样式定义。

export interface DirectoryRunStatusRow {
  is_running: number
}

export type DirectoryRunStatusTone = 'running' | 'waiting' | 'idle'

// 获取目录运行状态样式类
export function getDirectoryRunStatusClass(row: DirectoryRunStatusRow): string {
  if (row.is_running === 2) return 'status-running'
  if (row.is_running === 1) return 'status-waiting'
  return 'status-idle'
}

// 获取目录运行状态卡片色调（与 EntityCardStatusTone 对齐）
export function getDirectoryRunStatusTone(row: DirectoryRunStatusRow): DirectoryRunStatusTone {
  if (row.is_running === 2) return 'running'
  if (row.is_running === 1) return 'waiting'
  return 'idle'
}

// 获取目录运行状态文本
export function getDirectoryRunStatusText(row: DirectoryRunStatusRow): string {
  if (row.is_running === 2) return '运行中'
  if (row.is_running === 1) return '等待中'
  return '空闲'
}
