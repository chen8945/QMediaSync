import type { AxiosInstance } from 'axios'
import { SERVER_URL } from '@/const'
import { HttpResponseError } from '@/http/errors'
import { getSettingsSaveResult, unwrapResponse } from './response'
import type { APIResponse, SettingsSaveResult } from './types'
import type { UpdateChannelStatus } from './update'

export interface ProxySettings {
  http_proxy: string
  credentials_masked?: string
}

export interface ProxySettingsPayload {
  http_proxy: string
  preserve_proxy_credentials: boolean
}

export interface NetworkSettings {
  outbound_proxy_url: string
  http_proxy: string
  credentials_masked: boolean
  github_mirror_url: string
  builtin_github_mirror_url: string
  active_github_channel: UpdateChannelStatus
}

export interface UpdateNetworkSettingsPayload {
  outbound_proxy_url?: string
  http_proxy?: string
  preserve_proxy_credentials?: boolean
  github_mirror_url?: string
}

export type NetworkTestTarget = 'proxy' | 'github_mirror' | 'all'

export interface TestNetworkSettingsPayload {
  target?: NetworkTestTarget
  outbound_proxy_url?: string
  http_proxy?: string
  preserve_proxy_credentials?: boolean
  github_mirror_url?: string
  detailed?: 0 | 1
}

export interface NetworkProxyTestResult {
  success: boolean
  proxy_url: string
  error_message?: string
  detailed?: Record<string, unknown>
}

export interface NetworkMirrorTestResult {
  success: boolean
  mirror_url: string
  latency_ms: number
  error_message?: string
}

export interface NetworkTestResult {
  proxy?: NetworkProxyTestResult
  github_mirror?: NetworkMirrorTestResult
}

// 仅改写需要本地化的业务字段和文案，其他原因使用服务端消息。
export const proxySettingsPublicMessages: Readonly<Record<string, string>> = {
  出站代理连接测试失败: '出站代理连接测试失败，请检查代理配置和服务状态',
  'http_proxy：不能为空': '请输入代理服务器地址',
  'http_proxy：必须是有效的代理 URL': '代理地址格式不正确，请检查协议、主机和端口',
  'http_proxy：只支持 http、https、socks5、socks5h':
    '代理地址只支持 http、https、socks5 和 socks5h',
  'http_proxy：端口必须在 1-65535 之间': '代理端口必须在 1-65535 之间',
  'outbound_proxy_url：不能为空': '请输入代理服务器地址',
  'outbound_proxy_url：必须是有效的代理 URL': '代理地址格式不正确，请检查协议、主机和端口',
  'outbound_proxy_url：只支持 http、https、socks5、socks5h':
    '代理地址只支持 http、https、socks5 和 socks5h',
  'outbound_proxy_url：端口必须在 1-65535 之间': '代理端口必须在 1-65535 之间',
  'github_mirror_url：不能为空': '请输入 GitHub 更新加速镜像地址',
}

function isValidNetworkSettings(value: unknown): value is NetworkSettings {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return false
  const record = value as Record<string, unknown>
  return (
    typeof record.outbound_proxy_url === 'string' &&
    typeof record.credentials_masked === 'boolean' &&
    typeof record.github_mirror_url === 'string' &&
    typeof record.builtin_github_mirror_url === 'string' &&
    record.active_github_channel !== null &&
    typeof record.active_github_channel === 'object' &&
    !Array.isArray(record.active_github_channel)
  )
}

export async function fetchNetworkSettings(http: AxiosInstance): Promise<NetworkSettings> {
  const response = await http.get<APIResponse<NetworkSettings>>(`${SERVER_URL}/setting/network`)
  const data = unwrapResponse(response).data
  if (!isValidNetworkSettings(data)) throw new HttpResponseError(response)
  return data
}

export async function saveNetworkSettings(
  http: AxiosInstance,
  payload: UpdateNetworkSettingsPayload,
): Promise<SettingsSaveResult & { data: NetworkSettings }> {
  const response = await http.post<APIResponse<NetworkSettings>>(
    `${SERVER_URL}/setting/network`,
    payload,
    { headers: { 'Content-Type': 'application/json' } },
  )
  const data = unwrapResponse(response).data
  if (!isValidNetworkSettings(data)) throw new HttpResponseError(response)
  return { ...getSettingsSaveResult(response), data }
}

export async function testNetworkSettings(
  http: AxiosInstance,
  payload: TestNetworkSettingsPayload,
): Promise<SettingsSaveResult & { data: NetworkTestResult }> {
  const response = await http.post<APIResponse<NetworkTestResult>>(
    `${SERVER_URL}/setting/network/test`,
    payload,
    { headers: { 'Content-Type': 'application/json' }, timeout: 60000 },
  )
  const data = unwrapResponse(response).data
  if (!data || typeof data !== 'object' || Array.isArray(data)) {
    throw new HttpResponseError(response)
  }
  return { ...getSettingsSaveResult(response), data }
}

export async function fetchProxySettings(http: AxiosInstance): Promise<ProxySettings> {
  const response = await http.get<APIResponse<ProxySettings>>(`${SERVER_URL}/setting/http-proxy`)
  const data = unwrapResponse(response).data
  // 保存后的回读必须拿到实际脱敏地址，空响应不能被当成清空代理成功。
  if (!data || typeof data.http_proxy !== 'string') throw new HttpResponseError(response)
  return data
}

export async function saveProxySettings(
  http: AxiosInstance,
  payload: ProxySettingsPayload,
): Promise<SettingsSaveResult> {
  const response = await http.post<APIResponse<null>>(`${SERVER_URL}/setting/http-proxy`, payload, {
    headers: { 'Content-Type': 'application/json' },
  })
  return getSettingsSaveResult(response)
}

export async function testProxyConnection(
  http: AxiosInstance,
  payload: ProxySettingsPayload,
): Promise<SettingsSaveResult> {
  return getSettingsSaveResult(
    await http.post<APIResponse<null>>(`${SERVER_URL}/setting/test-http-proxy`, payload, {
      headers: { 'Content-Type': 'application/json' },
    }),
  )
}
