import type { AxiosInstance } from 'axios'
import { SERVER_URL } from '@/const'
import { getSettingsSaveResult, unwrapResponse } from './response'
import type { APIResponse, SettingsSaveResult } from './types'

export interface DailyRequestStat {
  date: string
  total_requests: number
  throttled_requests: number
  avg_duration: string | number
}

export interface DailyStatsData {
  start_date: string
  end_date: string
  total_requests: number
  total_throttled: number
  daily_stats: DailyRequestStat[]
  query_time_range_days: number
}

export interface QueueRateLimitInput {
  qps: number
  qpm: number
  qph: number
}

export interface DirectoryUploadRuntimeStatus {
  rule_id: number
  configured_mode: string
  actual_mode: string
  fallback_reason: string
  last_scan_at: number
  last_scan_duration_ms: number
  last_scan_candidates: number
  last_scan_skipped: number
  last_error: string
  pending_count: number
}

export async function fetchDailyStats(
  http: AxiosInstance,
  startDate?: string,
  endDate?: string,
): Promise<DailyStatsData> {
  return unwrapResponse(
    await http.get<APIResponse<DailyStatsData>>(`${SERVER_URL}/115/stats/daily`, {
      params: { start_date: startDate, end_date: endDate },
    }),
  ).data
}

export async function cleanOldRequestStats(
  http: AxiosInstance,
  days: number,
): Promise<SettingsSaveResult> {
  return getSettingsSaveResult(
    await http.post<APIResponse<null>>(`${SERVER_URL}/115/stats/clean`, { days }),
  )
}

export async function setQueueRateLimit(
  http: AxiosInstance,
  input: QueueRateLimitInput,
): Promise<SettingsSaveResult> {
  return getSettingsSaveResult(
    await http.post<APIResponse<null>>(`${SERVER_URL}/115/queue/rate-limit`, input),
  )
}

export async function fetchDirectoryUploadRuntimeStatuses(
  http: AxiosInstance,
): Promise<DirectoryUploadRuntimeStatus[]> {
  return unwrapResponse(
    await http.get<APIResponse<{ items: DirectoryUploadRuntimeStatus[] }>>(
      `${SERVER_URL}/directory-upload/runtime-status`,
    ),
  ).data.items
}
