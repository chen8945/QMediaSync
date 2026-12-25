import type { AxiosInstance } from 'axios'
import { SERVER_URL } from '@/constants/http'
import { unwrapResponse } from './response'
import type { APIResponse } from './types'

export interface Announcement {
  id?: number | string
  time: string
  title: string
  content: string
}

export interface HourlyStat {
  hour_ts: number
  total_requests: number
  throttled_requests: number
  avg_duration: number
}

export interface HourlyStatsData {
  start_date: string
  end_date: string
  total_requests: number
  total_throttled: number
  hourly_stats: HourlyStat[]
  query_time_range_days: number
}

export interface DailyStat {
  date: string
  total_requests: number
  throttled_requests: number
  avg_duration: number
}

export interface DailyStatsData {
  start_date: string
  end_date: string
  total_requests: number
  total_throttled: number
  daily_stats: DailyStat[]
  query_time_range_days: number
}

export interface QueueStats {
  avg_response_time_ms: number
  is_throttled: boolean
  last_throttle_time: number | string | null
  qph_count: number
  qpm_count: number
  qps_count: number
  qps_limit?: number
  throttle_recover_time: string | null
  throttle_wait_time: string
  throttled_count: number
  throttled_elapsed_time: string
  throttled_remaining_time: string
  time_window_seconds: number
  total_requests: number
}

export interface DashboardAccountsSummary {
  available: boolean
  total: number
  unauthorized: number
  by_source_type: Record<string, number>
}

export interface DashboardSyncSummary {
  available: boolean
  total: number
  running: number
  waiting: number
  cron_enabled: number
  failed_24h: number
}

export interface DashboardQueuesSummary {
  available: boolean
  upload_active: number
  upload_failed: number
  download_active: number
  download_failed: number
}

export interface DashboardScrapeSummary {
  available: boolean
  total: number
  running: number
  failed_24h: number
  failed_total: number
}

export interface DashboardMediaLibrarySummary {
  available: boolean
  emby_configured: boolean
  emby_sync_enabled: boolean
  emby_last_sync_at: number
  emby_last_status: string
  jellyfin_configured: boolean
  jellyfin_sync_enabled: boolean
  jellyfin_last_sync_at: number
  jellyfin_last_status: string
}

export interface DashboardBackupSummary {
  available: boolean
  cron_enabled: boolean
  cron_expression: string
  last_success_at: number
  overdue_days_threshold: number
  is_overdue: boolean
}

export type DashboardRecentActivityKind = 'sync' | 'scrape' | 'upload' | 'backup'

export interface DashboardRecentActivityItem {
  id: number | string
  kind: DashboardRecentActivityKind
  title: string
  status: string
  finished_at: number
  route_path: string
}

export interface DashboardRecentActivitiesSummary {
  available: boolean
  items: DashboardRecentActivityItem[]
}

export type DashboardUpcomingTaskKind =
  'sync' | 'scrape' | 'media_library' | 'backup' | 'update' | 'maintenance'

export interface DashboardUpcomingTaskItem {
  id: string
  kind: DashboardUpcomingTaskKind
  title: string
  cron_expression: string
  next_run_at: number
  route_path: string
}

export interface DashboardUpcomingTasksSummary {
  available: boolean
  items: DashboardUpcomingTaskItem[]
}

export interface DashboardOnboardingSummary {
  available: boolean
  has_account: boolean
  has_sync_path: boolean
  has_strm_or_media_library: boolean
  has_completed_sync: boolean
  all_done: boolean
}

export type DashboardSummarySection =
  | 'accounts'
  | 'sync'
  | 'queues'
  | 'scrape'
  | 'media_library'
  | 'backup'
  | 'recent_activities'
  | 'upcoming_tasks'
  | 'onboarding'

export interface DashboardSummary {
  accounts: DashboardAccountsSummary
  sync: DashboardSyncSummary
  queues: DashboardQueuesSummary
  scrape: DashboardScrapeSummary
  media_library: DashboardMediaLibrarySummary
  backup: DashboardBackupSummary
  recent_activities: DashboardRecentActivitiesSummary
  upcoming_tasks: DashboardUpcomingTasksSummary
  onboarding: DashboardOnboardingSummary
}

const formatLocalDateParam = (date: Date): string => {
  const year = date.getFullYear()
  const month = String(date.getMonth() + 1).padStart(2, '0')
  const day = String(date.getDate()).padStart(2, '0')
  return `${year}-${month}-${day}`
}

export async function fetchAnnouncements(http: AxiosInstance): Promise<Announcement[]> {
  return (
    unwrapResponse(await http.get<APIResponse<Announcement[] | null>>(`${SERVER_URL}/announce`))
      .data ?? []
  )
}

export async function fetchDashboardSummary(
  http: AxiosInstance,
  signal?: AbortSignal,
  sections?: readonly DashboardSummarySection[],
): Promise<DashboardSummary> {
  const params = sections && sections.length > 0 ? { sections: sections.join(',') } : undefined
  const config =
    params || signal
      ? {
          ...(params ? { params } : {}),
          ...(signal ? { signal } : {}),
        }
      : undefined
  return unwrapResponse(
    await http.get<APIResponse<DashboardSummary>>(`${SERVER_URL}/dashboard/summary`, config),
  ).data
}

export async function fetchHourlyStats(
  http: AxiosInstance,
  signal?: AbortSignal,
): Promise<HourlyStatsData | null> {
  return unwrapResponse(
    await http.get<APIResponse<HourlyStatsData | null>>(
      `${SERVER_URL}/115/stats/hourly`,
      signal ? { signal } : undefined,
    ),
  ).data
}

export async function fetchDailyRequestStats(
  http: AxiosInstance,
  days?: number,
  signal?: AbortSignal,
): Promise<DailyStatsData | null> {
  let params: { start_date: string; end_date: string } | undefined
  if (typeof days === 'number' && Number.isFinite(days) && days > 0) {
    const endDate = new Date()
    const startDate = new Date(endDate)
    startDate.setDate(endDate.getDate() - Math.max(0, Math.floor(days) - 1))
    params = {
      start_date: formatLocalDateParam(startDate),
      end_date: formatLocalDateParam(endDate),
    }
  }
  const config =
    params || signal
      ? {
          ...(params ? { params } : {}),
          ...(signal ? { signal } : {}),
        }
      : undefined
  return unwrapResponse(
    await http.get<APIResponse<DailyStatsData | null>>(`${SERVER_URL}/115/stats/daily`, config),
  ).data
}

export async function fetchQueueStats(http: AxiosInstance): Promise<QueueStats | null> {
  return unwrapResponse(
    await http.get<APIResponse<QueueStats | null>>(`${SERVER_URL}/115/queue/stats`),
  ).data
}
