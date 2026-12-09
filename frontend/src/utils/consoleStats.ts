// 控制台仪表盘统计口径：只做纯计算，翻页与请求由调用方负责。
import type { ApiSyncRecord } from '@/api/syncRecords'

type FinishRecord = Pick<ApiSyncRecord, 'finish_at'>
type StatusRecord = Pick<ApiSyncRecord, 'status'>

export const countTodayCompleted = (
  records: readonly FinishRecord[],
  startOfTodaySeconds: number,
): number =>
  records.filter((record) => record.finish_at !== null && record.finish_at >= startOfTodaySeconds)
    .length

export const countRunningTasks = (
  records: readonly StatusRecord[],
  downloadProcessing: number,
  uploadProcessing: number,
): number =>
  records.filter((record) => record.status === 1).length + downloadProcessing + uploadProcessing

export const countMounts = (accountCount: number, localPathCount: number): number =>
  accountCount + localPathCount

export const isStatsCapped = (pagesRead: number, maxPages: number): boolean => pagesRead >= maxPages
