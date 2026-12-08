import type { AxiosInstance } from 'axios'
import { SERVER_URL } from '@/const'
import { HttpResponseError, type ParsedHttpError } from '@/http/errors'
import { isAPIResponse } from '@/http/envelope'
import type { LogLevel } from '@/types/log'
import { getSettingsSaveResult, unwrapResponse } from './response'
import type { APIResponse, SettingsSaveResult } from './types'

export interface StrmSettings {
  video_ext_arr: string[]
  min_video_size: number
  meta_ext_arr: string[]
  cron: string
  strm_base_url: string
  upload_meta: 0 | 1 | 2
  download_meta: 0 | 1
  delete_dir: 0 | 1
  strm_preload_enabled: 0 | 1
  multi_playback_enabled: 0 | 1
  local_proxy: 0 | 1
  exclude_name_arr: string[]
  exclude_name_regex_arr: string[]
  add_path: 1 | 2 | 3
  check_meta_mtime: 0 | 1
}

export interface StrmDefaultsSettings {
  video_ext_arr: string[]
  min_video_size: number
  meta_ext_arr: string[]
  cron: string
  strm_base_url: string
  upload_meta: 0 | 1 | 2
  download_meta: 0 | 1
  delete_dir: 0 | 1
  local_proxy: 0 | 1
  exclude_name_arr: string[]
  exclude_name_regex_arr: string[]
  add_path: 1 | 2 | 3
  check_meta_mtime: 0 | 1
}

export type SaveStrmDefaultsPayload = Omit<StrmDefaultsSettings, 'local_proxy'> & {
  local_proxy?: 0 | 1
}

export interface PlaybackSettings {
  local_proxy: 0 | 1
  multi_playback_enabled: 0 | 1
  strm_preload_enabled: 0 | 1
  url_validity_check_enabled: 0 | 1
  url_validity_check_timeout_seconds: number
}

export type UpdatePlaybackSettingsPayload = Partial<PlaybackSettings>

export interface TransferProviderSettings {
  download_threads: number
  upload_threads: number
  file_detail_threads: number
  openlist_qps: number
  openlist_retry: number
  openlist_retry_delay: number
  baidupan_api_qps: number
  file_list_page_size: number
  upload_rapid_wait_enabled: 0 | 1
  upload_rapid_wait_timeout_seconds: number
  upload_rapid_wait_interval_seconds: number
  upload_rapid_wait_min_size: number
  upload_rapid_wait_force_size: number
  upload_rapid_wait_skip_upload: 0 | 1
}

export type TransferProviderSettingsPayload = Omit<
  TransferProviderSettings,
  | 'upload_threads'
  | 'baidupan_api_qps'
  | 'upload_rapid_wait_enabled'
  | 'upload_rapid_wait_timeout_seconds'
  | 'upload_rapid_wait_interval_seconds'
  | 'upload_rapid_wait_min_size'
  | 'upload_rapid_wait_force_size'
  | 'upload_rapid_wait_skip_upload'
> &
  Partial<
    Pick<
      TransferProviderSettings,
      | 'upload_threads'
      | 'baidupan_api_qps'
      | 'upload_rapid_wait_enabled'
      | 'upload_rapid_wait_timeout_seconds'
      | 'upload_rapid_wait_interval_seconds'
      | 'upload_rapid_wait_min_size'
      | 'upload_rapid_wait_force_size'
      | 'upload_rapid_wait_skip_upload'
    >
  >

export interface AccessSecuritySettings {
  trusted_origins: string[]
  trusted_proxies: string[]
  default_trusted_proxies: string[]
}

export interface UpdateAccessSecurityPayload {
  trusted_origins?: string[]
  trusted_proxies?: string[]
}

export interface AdvancedSettings {
  cache_size_bytes: number
  cache_size_mb: number
  min_cache_size_bytes: number
  max_cache_size_bytes: number
  default_cache_size_bytes: number
  auth_server: string
  new_auth_server: string
  baidupan_app_id: string
  log_level: string
}

export interface UpdateAdvancedSettingsPayload {
  cache_size_bytes?: number
  cache_size_mb?: number
  auth_server?: string
  new_auth_server?: string
  baidupan_app_id?: string
  log_level?: string
}

export interface ThreadSettings {
  download_threads: number
  upload_threads?: number
  file_detail_threads: number
  openlist_qps: number
  openlist_retry: number
  openlist_retry_delay: number
  baidupan_api_qps?: number
  file_list_page_size: number
  url_validity_check_enabled?: 0 | 1
  url_validity_check_timeout_seconds?: number
  upload_rapid_wait_enabled?: 0 | 1
  upload_rapid_wait_timeout_seconds?: number
  upload_rapid_wait_interval_seconds?: number
  upload_rapid_wait_min_size?: number
  upload_rapid_wait_force_size?: number
  upload_rapid_wait_skip_upload?: 0 | 1
}

export interface LogSettings {
  level: LogLevel
  maxSizeMB: number
  maxBackups: number
  maxAgeDays: number
}

export interface LogSettingsResponse extends Omit<LogSettings, 'level'> {
  level: string
  levels: string[]
}

// 仅改写需要本地化的业务字段和文案，其他原因使用服务端消息。
export const systemSettingsPublicMessages: Readonly<Record<string, string>> = {
  'strm_base_url：不能为空': '请输入 STRM 直连地址',
  'strm_base_url：必须是有效的 HTTP URL': 'STRM 直连地址必须是有效的 HTTP URL',
  'strm_base_url：只支持 http 或 https': 'STRM 直连地址只支持 HTTP 或 HTTPS',
  'strm_base_url：端口必须在 1-65535 之间': 'STRM 直连地址的端口必须在 1-65535 之间',
  'cron：不能为空': '请输入 Cron 表达式',
  'cron：仅支持 5 位 cron 表达式或 robfig 描述符': '仅支持 5 位 Cron 表达式或 robfig 描述符',
  '仅支持 5 位 cron 表达式或 robfig 描述符': '仅支持 5 位 Cron 表达式或 robfig 描述符',
  'min_video_size：取值超出允许范围': '最小文件大小不能小于 0',
  'video_ext_arr：不能包含空值': '视频文件扩展名不能包含空值',
  'video_ext_arr：不能包含空白字符': '视频文件扩展名不能包含空白字符',
  'video_ext_arr：扩展名必须以 . 开头': '视频文件扩展名必须以 . 开头',
  'meta_ext_arr：不能包含空值': '元数据扩展名不能包含空值',
  'meta_ext_arr：不能包含空白字符': '元数据扩展名不能包含空白字符',
  'meta_ext_arr：扩展名必须以 . 开头': '元数据扩展名必须以 . 开头',
  'local_proxy：不是允许的取值': '本地代理播放设置无效',
  'strm_preload_enabled：不是允许的取值': 'STRM 预加载设置无效',
  'multi_playback_enabled：不是允许的取值': '115 多端播放设置无效',
  'upload_meta：不是允许的取值': '网盘不存在的元数据处理设置无效',
  'download_meta：不是允许的取值': '下载元数据设置无效',
  'delete_dir：不是允许的取值': '空目录处理设置无效',
  'add_path：不是允许的取值': 'STRM 链接路径设置无效',
  'check_meta_mtime：不是允许的取值': '元数据修改时间检查设置无效',
  'download_threads：取值超出允许范围': '同时下载任务数必须在 1 到 10 之间',
  'upload_threads：取值超出允许范围': '同时上传任务数必须在 1 到 10 之间',
  'file_detail_threads：取值超出允许范围': '115 接口 QPS 必须在 2 到 10 之间',
  'openlist_qps：取值超出允许范围': 'OpenList 接口并发数必须在 2 到 10 之间',
  'openlist_retry：取值超出允许范围': 'OpenList 重试次数必须在 1 到 10 之间',
  'openlist_retry_delay：取值超出允许范围': 'OpenList 重试延迟必须在 30 到 3600 秒之间',
  'baidupan_api_qps：取值超出允许范围': '百度网盘接口 QPS 必须在 1 到 10 之间',
  'file_list_page_size：取值超出允许范围': '文件列表分页大小必须在 100 到 1150 之间',
  'url_validity_check_enabled：不是允许的取值': 'URL 有效性检查设置无效',
  'url_validity_check_timeout_seconds：取值超出允许范围': 'URL 有效性检查超时必须在 1 到 9 秒之间',
  'upload_rapid_wait_enabled：不是允许的取值': '秒传等待设置无效',
  'upload_rapid_wait_timeout_seconds：取值超出允许范围': '秒传等待超时必须在 0 到 86400 秒之间',
  'upload_rapid_wait_interval_seconds：取值超出允许范围': '秒传等待间隔必须在 1 到 3600 秒之间',
  'upload_rapid_wait_min_size：取值超出允许范围': '秒传等待最小文件大小不能小于 0',
  'upload_rapid_wait_force_size：取值超出允许范围': '强制等待文件大小不能小于 0',
  'upload_rapid_wait_skip_upload：不是允许的取值': '秒传等待跳过上传设置无效',
  'level：必须是 debug、info、warn 或 error': '日志等级必须是 debug、info、warn 或 error',
  'log_level：必须是 debug、info、warn 或 error': '日志等级必须是 debug、info、warn 或 error',
  'maxSizeMB：取值超出允许范围': '单文件最大大小必须在 1 到 1024 MB 之间',
  'maxBackups：取值超出允许范围': '保留备份数必须在 1 到 100 之间',
  'maxAgeDays：取值超出允许范围': '保留天数必须在 1 到 365 之间',
  'auth_server：必须是有效的 HTTP URL': '115 授权中转地址必须是有效的 HTTP URL',
  'auth_server：只支持 http 或 https': '115 授权中转地址只支持 HTTP 或 HTTPS',
  'new_auth_server：必须是有效的 HTTP URL': '新版授权中转地址必须是有效的 HTTP URL',
  'new_auth_server：只支持 http 或 https': '新版授权中转地址只支持 HTTP 或 HTTPS',
  'baidupan_app_id：长度超出允许范围': '百度网盘 AppID 长度必须在 1 到 128 个字符之间',
}

// 字段路径确定条目位置，Go regexp 的动态错误原文不进入公开反馈。
export function strmRegexValidationIssue(
  error: ParsedHttpError,
): { position: number; reason: 'empty' | 'invalid' } | undefined {
  if (error.response?.status !== 400 || !isAPIResponse(error.response)) return undefined
  const body = error.response.data
  if (
    body === null ||
    typeof body !== 'object' ||
    !('field_errors' in body) ||
    !Array.isArray(body.field_errors)
  )
    return undefined
  for (const item of body.field_errors) {
    if (
      !item ||
      typeof item !== 'object' ||
      typeof item.field !== 'string' ||
      typeof item.message !== 'string'
    )
      continue
    const match = /^exclude_name_regex_arr\[(0|[1-9]\d{0,8})\]$/.exec(item.field)
    if (match)
      return {
        position: Number(match[1]) + 1,
        reason: item.message === '正则表达式不能为空' ? 'empty' : 'invalid',
      }
  }
}

export async function fetchStrmSettings(http: AxiosInstance): Promise<StrmSettings> {
  return unwrapResponse(
    await http.get<APIResponse<StrmSettings>>(`${SERVER_URL}/setting/strm-config`),
  ).data
}

export async function saveStrmSettings(
  http: AxiosInstance,
  payload: StrmSettings,
): Promise<SettingsSaveResult> {
  return getSettingsSaveResult(
    await http.post<APIResponse<null>>(`${SERVER_URL}/setting/strm-config`, payload, {
      headers: { 'Content-Type': 'application/json' },
    }),
  )
}

export async function fetchCronTimes(
  http: AxiosInstance,
  cron: string,
): Promise<(string | number)[]> {
  return (
    unwrapResponse(
      await http.get<APIResponse<(string | number)[] | null>>(`${SERVER_URL}/setting/cron`, {
        params: { cron },
      }),
    ).data ?? []
  )
}

export async function fetchThreadSettings(http: AxiosInstance): Promise<ThreadSettings> {
  return unwrapResponse(
    await http.get<APIResponse<ThreadSettings>>(`${SERVER_URL}/setting/threads`),
  ).data
}

export async function saveThreadSettings(
  http: AxiosInstance,
  payload: ThreadSettings,
): Promise<SettingsSaveResult> {
  const response = await http.post<APIResponse<null>>(`${SERVER_URL}/setting/threads`, payload)
  return getSettingsSaveResult(response)
}

export async function fetchLogSettings(http: AxiosInstance): Promise<LogSettingsResponse> {
  return unwrapResponse(
    await http.get<APIResponse<LogSettingsResponse>>(`${SERVER_URL}/setting/log`),
  ).data
}

export async function saveLogSettings(
  http: AxiosInstance,
  payload: LogSettings,
): Promise<LogSettingsResponse & SettingsSaveResult> {
  const response = await http.post<APIResponse<LogSettingsResponse>>(
    `${SERVER_URL}/setting/log`,
    payload,
  )
  const data = unwrapResponse(response).data
  if (!data || typeof data !== 'object' || Array.isArray(data))
    throw new HttpResponseError(response)
  return { ...data, ...getSettingsSaveResult(response) }
}

const isRecord = (value: unknown): value is Record<string, unknown> =>
  value !== null && typeof value === 'object' && !Array.isArray(value)

export async function fetchStrmDefaults(http: AxiosInstance): Promise<StrmDefaultsSettings> {
  const response = await http.get<APIResponse<StrmDefaultsSettings>>(
    `${SERVER_URL}/setting/strm-defaults`,
  )
  const data = unwrapResponse(response).data
  if (!isRecord(data)) throw new HttpResponseError(response)
  return data as unknown as StrmDefaultsSettings
}

export async function saveStrmDefaults(
  http: AxiosInstance,
  payload: SaveStrmDefaultsPayload,
): Promise<SettingsSaveResult & { data: StrmDefaultsSettings }> {
  const response = await http.post<APIResponse<StrmDefaultsSettings>>(
    `${SERVER_URL}/setting/strm-defaults`,
    payload,
    { headers: { 'Content-Type': 'application/json' } },
  )
  const data = unwrapResponse(response).data
  if (!isRecord(data)) throw new HttpResponseError(response)
  return { ...getSettingsSaveResult(response), data: data as unknown as StrmDefaultsSettings }
}

export async function fetchPlaybackSettings(http: AxiosInstance): Promise<PlaybackSettings> {
  const response = await http.get<APIResponse<PlaybackSettings>>(`${SERVER_URL}/setting/playback`)
  const data = unwrapResponse(response).data
  if (!isRecord(data)) throw new HttpResponseError(response)
  return data as unknown as PlaybackSettings
}

export async function savePlaybackSettings(
  http: AxiosInstance,
  payload: UpdatePlaybackSettingsPayload,
): Promise<SettingsSaveResult & { data: PlaybackSettings }> {
  const response = await http.post<APIResponse<PlaybackSettings>>(
    `${SERVER_URL}/setting/playback`,
    payload,
    { headers: { 'Content-Type': 'application/json' } },
  )
  const data = unwrapResponse(response).data
  if (!isRecord(data)) throw new HttpResponseError(response)
  return { ...getSettingsSaveResult(response), data: data as unknown as PlaybackSettings }
}

export async function fetchTransferProviderSettings(
  http: AxiosInstance,
): Promise<TransferProviderSettings> {
  const response = await http.get<APIResponse<TransferProviderSettings>>(
    `${SERVER_URL}/setting/transfer-providers`,
  )
  const data = unwrapResponse(response).data
  if (!isRecord(data)) throw new HttpResponseError(response)
  return data as unknown as TransferProviderSettings
}

export async function saveTransferProviderSettings(
  http: AxiosInstance,
  payload: TransferProviderSettingsPayload,
): Promise<SettingsSaveResult & { data: TransferProviderSettings }> {
  const response = await http.post<APIResponse<TransferProviderSettings>>(
    `${SERVER_URL}/setting/transfer-providers`,
    payload,
    { headers: { 'Content-Type': 'application/json' } },
  )
  const data = unwrapResponse(response).data
  if (!isRecord(data)) throw new HttpResponseError(response)
  return { ...getSettingsSaveResult(response), data: data as unknown as TransferProviderSettings }
}

function isStringArray(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((item) => typeof item === 'string')
}

function isValidAccessSecuritySettings(value: unknown): value is AccessSecuritySettings {
  return (
    isRecord(value) &&
    isStringArray(value.trusted_origins) &&
    isStringArray(value.trusted_proxies) &&
    isStringArray(value.default_trusted_proxies)
  )
}

export async function fetchAccessSecuritySettings(
  http: AxiosInstance,
): Promise<AccessSecuritySettings> {
  const response = await http.get<APIResponse<AccessSecuritySettings>>(
    `${SERVER_URL}/setting/access-security`,
  )
  const data = unwrapResponse(response).data
  if (!isValidAccessSecuritySettings(data)) throw new HttpResponseError(response)
  return data
}

export async function saveAccessSecuritySettings(
  http: AxiosInstance,
  payload: UpdateAccessSecurityPayload,
): Promise<SettingsSaveResult & { data: AccessSecuritySettings }> {
  const response = await http.post<APIResponse<AccessSecuritySettings>>(
    `${SERVER_URL}/setting/access-security`,
    payload,
    { headers: { 'Content-Type': 'application/json' } },
  )
  const data = unwrapResponse(response).data
  if (!isValidAccessSecuritySettings(data)) throw new HttpResponseError(response)
  return { ...getSettingsSaveResult(response), data }
}

function isValidAdvancedSettings(value: unknown): value is AdvancedSettings {
  return (
    isRecord(value) &&
    typeof value.cache_size_bytes === 'number' &&
    typeof value.cache_size_mb === 'number' &&
    typeof value.auth_server === 'string' &&
    typeof value.new_auth_server === 'string' &&
    typeof value.baidupan_app_id === 'string' &&
    typeof value.log_level === 'string'
  )
}

export async function fetchAdvancedSettings(http: AxiosInstance): Promise<AdvancedSettings> {
  const response = await http.get<APIResponse<AdvancedSettings>>(`${SERVER_URL}/setting/advanced`)
  const data = unwrapResponse(response).data
  if (!isValidAdvancedSettings(data)) throw new HttpResponseError(response)
  return data
}

export async function saveAdvancedSettings(
  http: AxiosInstance,
  payload: UpdateAdvancedSettingsPayload,
): Promise<SettingsSaveResult & { data: AdvancedSettings }> {
  const response = await http.post<APIResponse<AdvancedSettings>>(
    `${SERVER_URL}/setting/advanced`,
    payload,
    { headers: { 'Content-Type': 'application/json' } },
  )
  const data = unwrapResponse(response).data
  if (!isValidAdvancedSettings(data)) throw new HttpResponseError(response)
  return { ...getSettingsSaveResult(response), data }
}
