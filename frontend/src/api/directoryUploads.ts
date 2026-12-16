import type { AxiosInstance } from 'axios'
import { SERVER_URL } from '@/constants/http'
import { HttpResponseError, type HttpErrorResponse } from '@/http/errors'
import type {
  DirectoryUploadOverwriteMode,
  DirectoryUploadRule,
  DirectoryUploadSourceType,
  DirectoryUploadWatchMode,
} from '@/types/directoryUpload'
import { getSettingsSaveResult, unwrapResponse } from './response'
import type { APIResponse, SettingsSaveResult } from './types'

export interface DirectoryUploadListParams {
  sync_path_id?: number
  account_id?: number
  source_type?: DirectoryUploadSourceType
  enabled?: boolean
  unbound?: boolean
}

export interface DirectoryUploadListResult {
  items: DirectoryUploadRule[]
  total: number
}

export interface SaveDirectoryUploadPayload {
  sync_path_id?: number | null
  account_id?: number
  name?: string
  source_type?: DirectoryUploadSourceType | ''
  enabled?: boolean
  monitor_path: string
  remote_root_path: string
  remote_root_id?: string
  recursive?: boolean
  upload_metadata?: boolean
  watch_mode?: DirectoryUploadWatchMode
  startup_scan_enabled?: boolean
  processed_cache_ttl_seconds?: number
  delete_source_after_success?: boolean
  ignore_patterns?: string[]
  overwrite_mode?: DirectoryUploadOverwriteMode
  strm_enabled?: boolean
  local_strm_path?: string
  custom_strm_config?: boolean
  strm_base_url?: string
  strm_url_path_mode?: -1 | 1 | 2 | 3
  video_exts_json?: string
  meta_exts_json?: string
  exclude_names_json?: string
  exclude_name_regexes_json?: string
  video_exts?: string[]
  meta_exts?: string[]
  exclude_names?: string[]
  exclude_name_regexes?: string[]
  min_video_size_bytes?: number | null
  refresh_media_servers?: boolean
}

export interface DirectoryUploadRuleScanResult {
  rule_id: number
  accepted: number
}

// 仅改写需要本地化的业务字段和文案，其他原因使用服务端消息。
export const directoryUploadPublicMessages: Readonly<Record<string, string>> = {
  'monitor_path：监控目录不能为空': '请选择或填写本地监控目录',
  'remote_root_path：远端上传根目录不能为空': '请选择远端上传根目录',
  'sync_path_id：sync_path_id 必须是正整数': '请选择有效的同步目录',
  'source_type：source_type 仅支持 115、baidupan 或 openlist':
    '网盘来源仅支持 115、百度网盘或 OpenList',
  'watch_mode：watch_mode 仅支持 auto、fsnotify 或 polling': '请选择有效的监控方式',
  'overwrite_mode：overwrite_mode 仅支持 skip_same、fail_conflict 或 replace_conflict':
    '请选择有效的文件冲突处理策略',
  'processed_cache_ttl_seconds：不能为负数': '已处理文件缓存时长不能为负数',
  'min_video_size_bytes：不能小于 0': '最小视频大小不能小于 0',
  'min_video_size_bytes：取值超出允许范围': '最小视频大小超出允许范围',
}

const isRecord = (value: unknown): value is Record<string, unknown> =>
  value !== null && typeof value === 'object' && !Array.isArray(value)

const unwrapDirectoryUploadRule = (
  response: HttpErrorResponse & { data: APIResponse<DirectoryUploadRule> },
): DirectoryUploadRule => {
  const data = unwrapResponse(response).data
  if (!isRecord(data) || typeof data.id !== 'number' || data.id <= 0) {
    throw new HttpResponseError(response)
  }
  return data
}

const baseURL = `${SERVER_URL}/directory-uploads`

export async function listDirectoryUploads(
  http: AxiosInstance,
  params?: DirectoryUploadListParams,
): Promise<DirectoryUploadListResult> {
  const response = await http.get<
    APIResponse<{ items: DirectoryUploadRule[] | null; total?: number }>
  >(baseURL, params ? { params } : undefined)
  const data = unwrapResponse(response).data
  if (!isRecord(data) || (data.items !== null && !Array.isArray(data.items))) {
    throw new HttpResponseError(response)
  }
  const items = data.items ?? []
  return {
    items,
    total: typeof data.total === 'number' ? data.total : items.length,
  }
}

export async function getDirectoryUpload(
  http: AxiosInstance,
  id: number,
): Promise<DirectoryUploadRule> {
  const response = await http.get<APIResponse<DirectoryUploadRule>>(`${baseURL}/${id}`)
  return unwrapDirectoryUploadRule(response)
}

export async function createDirectoryUpload(
  http: AxiosInstance,
  payload: SaveDirectoryUploadPayload,
): Promise<SettingsSaveResult & { data: DirectoryUploadRule }> {
  const response = await http.post<APIResponse<DirectoryUploadRule>>(baseURL, payload, {
    headers: { 'Content-Type': 'application/json' },
  })
  return { ...getSettingsSaveResult(response), data: unwrapDirectoryUploadRule(response) }
}

export async function updateDirectoryUpload(
  http: AxiosInstance,
  id: number,
  payload: SaveDirectoryUploadPayload,
): Promise<SettingsSaveResult & { data: DirectoryUploadRule }> {
  const response = await http.put<APIResponse<DirectoryUploadRule>>(`${baseURL}/${id}`, payload, {
    headers: { 'Content-Type': 'application/json' },
  })
  return { ...getSettingsSaveResult(response), data: unwrapDirectoryUploadRule(response) }
}

export async function setDirectoryUploadEnabled(
  http: AxiosInstance,
  id: number,
  enabled: boolean,
): Promise<SettingsSaveResult & { data: DirectoryUploadRule }> {
  const response = await http.post<APIResponse<DirectoryUploadRule>>(
    `${baseURL}/${id}/enabled`,
    { enabled },
    { headers: { 'Content-Type': 'application/json' } },
  )
  return { ...getSettingsSaveResult(response), data: unwrapDirectoryUploadRule(response) }
}

export async function deleteDirectoryUpload(
  http: AxiosInstance,
  id: number,
): Promise<SettingsSaveResult & { data: { id: number } }> {
  const response = await http.delete<APIResponse<{ id: number } | null>>(`${baseURL}/${id}`)
  const result = unwrapResponse(response)
  const deletedId =
    isRecord(result.data) && typeof result.data.id === 'number' ? result.data.id : id
  return { ...getSettingsSaveResult(response), data: { id: deletedId } }
}

export async function bindDirectoryUpload(
  http: AxiosInstance,
  id: number,
  syncPathId: number,
): Promise<SettingsSaveResult & { data: DirectoryUploadRule }> {
  const response = await http.post<APIResponse<DirectoryUploadRule>>(
    `${baseURL}/${id}/bind`,
    { sync_path_id: syncPathId },
    { headers: { 'Content-Type': 'application/json' } },
  )
  return { ...getSettingsSaveResult(response), data: unwrapDirectoryUploadRule(response) }
}

export async function unbindDirectoryUpload(
  http: AxiosInstance,
  id: number,
): Promise<SettingsSaveResult & { data: DirectoryUploadRule }> {
  const response = await http.post<APIResponse<DirectoryUploadRule>>(`${baseURL}/${id}/unbind`)
  return { ...getSettingsSaveResult(response), data: unwrapDirectoryUploadRule(response) }
}

export async function scanDirectoryUpload(
  http: AxiosInstance,
  id: number,
): Promise<SettingsSaveResult & { data: DirectoryUploadRuleScanResult }> {
  const response = await http.post<APIResponse<DirectoryUploadRuleScanResult>>(
    `${baseURL}/${id}/scan`,
    undefined,
    { timeout: 600000 },
  )
  const data = unwrapResponse(response).data
  if (
    !isRecord(data) ||
    typeof data.rule_id !== 'number' ||
    typeof data.accepted !== 'number' ||
    !Number.isSafeInteger(data.accepted) ||
    data.accepted < 0
  ) {
    throw new HttpResponseError(response)
  }
  return { ...getSettingsSaveResult(response), data }
}
