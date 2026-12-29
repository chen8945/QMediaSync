import type { AxiosInstance } from 'axios'
import { SERVER_URL } from '@/constants/http'
import { HttpResponseError } from '@/http/errors'
import { getSettingsSaveResult, unwrapResponse } from './response'
import type { APIResponse, SettingsSaveResult } from './types'

export interface UpdateInfo {
  version: string
  published_at?: number
  date: string
  note: string
  url: string
  latest?: boolean
  current?: boolean
  has_update?: boolean
}

export interface UpdateStatusSummary {
  auto_check_enabled: boolean
  check_supported?: boolean
  has_update: boolean
  latest_version: string
  current_version: string
  is_prerelease_current: boolean
  checked_at: number
  online_update_supported: boolean
  auto_update_eligible: boolean
}

export interface UpdateSettings {
  auto_check_update: boolean
  auto_update: boolean
  update_check_cron: string
  online_update_supported: boolean
  is_prerelease_current: boolean
  auto_update_eligible: boolean
}

export interface UpdateSettingsPayload {
  auto_check_update: boolean
  auto_update: boolean
  update_check_cron?: string
}

export interface SaveUpdateSettingsResult extends SettingsSaveResult {
  settings: UpdateSettings
}

export type UpdateChannel = 'github'
export type UpdateChannelMode = 'custom_mirror' | 'proxy' | 'direct' | 'builtin_mirror'
export type UpdateStatus =
  'idle' | 'downloading' | 'install' | 'completed' | 'failed' | 'cancelled' | ''

export interface UpdateChannelStatus {
  mode: UpdateChannelMode
  label: string
  mirror_url: string
  proxy_configured: boolean
}

export interface UpdateProgress {
  progress: number
  total_size: number
  downloaded: number
  status: UpdateStatus
  version?: string
  error_message?: string
}

// 仅改写需要本地化的业务字段和文案，其他原因使用服务端消息。
export const updatePublicMessages: Readonly<Record<string, string>> = {
  'version：不能为空': '请选择更新版本',
  'version：版本号格式不正确': '版本号格式不正确',
  'channel：不是允许的取值': '更新渠道无效',
}

// 后端下载阶段允许直接向用户透传的安全脱敏失败文案白名单，其余未知原因统一回退通用提示。
export const allowedUpdateFailureMessages: ReadonlySet<string> = new Set([
  '无法连接自定义 GitHub 镜像，请检查自定义 GitHub 镜像地址设置后重试',
  '无法通过出站代理连接 GitHub，请检查代理设置后重试',
])

export function isValidUpdateStatusSummary(raw: unknown): raw is UpdateStatusSummary {
  if (!raw || typeof raw !== 'object') return false
  const record = raw as Record<string, unknown>
  return (
    typeof record.auto_check_enabled === 'boolean' &&
    (record.check_supported === undefined || typeof record.check_supported === 'boolean') &&
    typeof record.has_update === 'boolean' &&
    typeof record.latest_version === 'string' &&
    typeof record.current_version === 'string' &&
    typeof record.is_prerelease_current === 'boolean' &&
    typeof record.checked_at === 'number' &&
    Number.isFinite(record.checked_at) &&
    typeof record.online_update_supported === 'boolean' &&
    typeof record.auto_update_eligible === 'boolean'
  )
}

function isValidUpdateSettings(raw: unknown): raw is UpdateSettings {
  if (!raw || typeof raw !== 'object') return false
  const record = raw as Record<string, unknown>
  return (
    typeof record.auto_check_update === 'boolean' &&
    typeof record.auto_update === 'boolean' &&
    typeof record.update_check_cron === 'string' &&
    typeof record.online_update_supported === 'boolean' &&
    typeof record.is_prerelease_current === 'boolean' &&
    typeof record.auto_update_eligible === 'boolean'
  )
}

export async function fetchUpdateList(
  http: AxiosInstance,
  channel: UpdateChannel = 'github',
  force = false,
): Promise<UpdateInfo[]> {
  return unwrapResponse(
    await http.get<APIResponse<UpdateInfo[]>>(
      `${SERVER_URL}/update/last?channel=${channel}${force ? '&force=1' : ''}`,
    ),
  ).data
}

export async function fetchUpdateChannel(http: AxiosInstance): Promise<UpdateChannelStatus> {
  const response = await http.get<APIResponse<UpdateChannelStatus>>(`${SERVER_URL}/update/channel`)
  const data = unwrapResponse(response).data
  if (
    !data ||
    typeof data !== 'object' ||
    typeof data.mode !== 'string' ||
    typeof data.label !== 'string' ||
    typeof data.mirror_url !== 'string' ||
    typeof data.proxy_configured !== 'boolean'
  ) {
    throw new HttpResponseError(response)
  }
  return data
}

export async function fetchUpdateProgress(http: AxiosInstance): Promise<UpdateProgress | null> {
  return unwrapResponse(
    await http.get<APIResponse<UpdateProgress | null>>(`${SERVER_URL}/update/progress`),
  ).data
}

export async function startUpdate(
  http: AxiosInstance,
  version: string,
  channel: UpdateChannel = 'github',
): Promise<void> {
  unwrapResponse(
    await http.post<APIResponse<UpdateProgress>>(`${SERVER_URL}/update/to-version`, {
      version,
      channel,
    }),
  )
}

export async function cancelUpdate(http: AxiosInstance): Promise<SettingsSaveResult> {
  return getSettingsSaveResult(
    await http.post<APIResponse<UpdateProgress>>(`${SERVER_URL}/update/cancel`),
  )
}

export async function fetchIsFnOS(http: AxiosInstance): Promise<boolean> {
  return unwrapResponse(await http.get<APIResponse<boolean>>(`${SERVER_URL}/path/is-fn-os`)).data
}

export async function fetchUpdateStatus(http: AxiosInstance): Promise<UpdateStatusSummary> {
  const response = await http.get<APIResponse<UpdateStatusSummary>>(`${SERVER_URL}/update/status`)
  const data = unwrapResponse(response).data
  if (!isValidUpdateStatusSummary(data)) {
    throw new HttpResponseError(response)
  }
  return data
}

export async function fetchUpdateSettings(http: AxiosInstance): Promise<UpdateSettings> {
  const response = await http.get<APIResponse<UpdateSettings>>(`${SERVER_URL}/setting/update`)
  const data = unwrapResponse(response).data
  if (!isValidUpdateSettings(data)) {
    throw new HttpResponseError(response)
  }
  return data
}

export async function saveUpdateSettings(
  http: AxiosInstance,
  payload: UpdateSettingsPayload,
): Promise<SaveUpdateSettingsResult> {
  const response = await http.post<APIResponse<UpdateSettings>>(
    `${SERVER_URL}/setting/update`,
    payload,
  )
  const { data, warnings, message } = unwrapResponse(response)
  if (!isValidUpdateSettings(data)) {
    throw new HttpResponseError(response)
  }
  const result: SaveUpdateSettingsResult = message?.trim()
    ? { settings: data, warnings, message }
    : { settings: data, warnings }
  return result
}
