import type { AxiosInstance } from 'axios'
import { SERVER_URL } from '@/constants/http'
import { HttpResponseError } from '@/http/errors'
import { getSettingsSaveResult, unwrapResponse } from './response'
import type { APIResponse, SettingsSaveResult } from './types'

export interface StrmResult {
  id: number
  parent_task_id: number
  upload_task_id: number
  sync_path_id: number
  directory_upload_rule_id?: number | null
  request_id?: string
  source: string
  task_type: string
  source_type?: string
  path?: string
  file_name: string
  directory_path: string
  status: string
  skip_reason?: string | null
  error_message?: string
  total_items?: number | null
  accepted_items?: number | null
  failed_items?: number | null
  skipped_items?: number | null
  changed_items?: number
  new_meta_items?: number
  refresh_media_servers?: boolean
  refresh_status?: string
  created_at?: number
  updated_at?: number
}

export interface StrmResultQuery {
  page: number
  page_size: number
  id?: number
  parent_task_id?: number
  upload_task_id?: number
  sync_path_id?: number
  directory_upload_rule_id?: number
  request_id?: string
  status?: string
  source?: string
  task_type?: string
  source_type?: string
}

export interface StrmTaskChildSummary {
  total: number
  pending: number
  running: number
  finalizing: number
  completed: number
  skipped: number
  failed: number
  cancelled: number
}

export interface StrmTaskDetail extends StrmResult {
  child_summary?: StrmTaskChildSummary
  children?: StrmResult[]
}

export interface StrmTaskDetailQuery {
  include_children?: boolean
  request_id?: string
}

export interface StrmTaskCancelResult {
  task: StrmResult
  cancelled_task_ids: number[]
  already_cancelled: boolean
}

export async function fetchStrmResults(
  http: AxiosInstance,
  params: StrmResultQuery,
): Promise<{ items: StrmResult[]; total: number }> {
  return unwrapResponse<{ items: StrmResult[]; total: number }>(
    await http.get(`${SERVER_URL}/strm/tasks`, { params }),
  ).data
}

export async function fetchStrmTaskDetail(
  http: AxiosInstance,
  id: number,
  params?: StrmTaskDetailQuery,
): Promise<StrmTaskDetail> {
  const response = await http.get<APIResponse<StrmTaskDetail>>(
    `${SERVER_URL}/strm/tasks/${id}`,
    params ? { params } : undefined,
  )
  const data = unwrapResponse(response).data
  if (!data || typeof data !== 'object' || Array.isArray(data) || typeof data.id !== 'number') {
    throw new HttpResponseError(response)
  }
  return data
}

export async function cancelStrmTask(
  http: AxiosInstance,
  id: number,
): Promise<SettingsSaveResult & { data: StrmTaskCancelResult }> {
  const response = await http.post<APIResponse<StrmTaskCancelResult>>(
    `${SERVER_URL}/strm/tasks/${id}/cancel`,
  )
  const data = unwrapResponse(response).data
  if (!data || typeof data !== 'object' || Array.isArray(data) || !data.task) {
    throw new HttpResponseError(response)
  }
  return { ...getSettingsSaveResult(response), data }
}

export function strmResultStatus(status: string): string {
  return (
    (
      {
        pending: '等待处理',
        running: '处理中',
        finalizing: '正在完成处理',
        waiting_children: '等待子项',
        completed: '已完成',
        failed: '失败',
        cancelled: '已取消',
        skipped: '已跳过',
      } as Record<string, string>
    )[status] ?? `未知状态（${status || '未记录'}）`
  )
}

export function strmRefreshStatus(status?: string): string {
  if (!status) return '未触发'
  return (
    (
      {
        not_requested: '未启用刷新',
        submitted: '已提交刷新',
        skipped: '已跳过',
        retrying: '刷新重试中',
        no_changes: '无变更',
        pending: '待刷新',
        none: '未触发',
        queued: '已加入刷新队列',
        completed: '已刷新',
        failed: '刷新失败',
      } as Record<string, string>
    )[status] ?? status
  )
}
