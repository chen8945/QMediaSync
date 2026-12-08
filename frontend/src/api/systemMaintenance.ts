import type { AxiosInstance } from 'axios'
import { SERVER_URL } from '@/constants/http'
import { HttpResponseError } from '@/http/errors'
import { getSettingsSaveResult, unwrapResponse } from './response'
import type { APIResponse, SettingsSaveResult } from './types'

export interface DatabaseCleanupRequest {
  clean_sync_and_transfer: boolean
  clean_media_server_history: boolean
  clean_sessions_and_temp: boolean
  clean_scrape_records: boolean
  clean_failed_backups: boolean
  compact_database: boolean
}

export interface DatabaseCleanupResult {
  total_deleted: number
  sync_and_transfer: number
  media_server_history: number
  sessions_and_temp: number
  scrape_records: number
  failed_backups: number
  compacted: boolean
  summary: string
}

export interface DeleteAllTablesResult {
  restart_required?: boolean
}

export async function repairDatabase(http: AxiosInstance): Promise<SettingsSaveResult> {
  return getSettingsSaveResult(await http.post<APIResponse<null>>(`${SERVER_URL}/database/repair`))
}

export async function cleanupDatabase(
  http: AxiosInstance,
  payload: DatabaseCleanupRequest,
  options?: { timeout?: number },
): Promise<SettingsSaveResult & { data: DatabaseCleanupResult }> {
  const response = await http.post<APIResponse<DatabaseCleanupResult>>(
    `${SERVER_URL}/database/cleanup`,
    payload,
    options,
  )
  const data = unwrapResponse(response).data
  if (
    !data ||
    typeof data !== 'object' ||
    Array.isArray(data) ||
    typeof data.total_deleted !== 'number' ||
    typeof data.summary !== 'string'
  ) {
    throw new HttpResponseError(response)
  }
  return { ...getSettingsSaveResult(response), data }
}

export async function deleteAllTables(
  http: AxiosInstance,
): Promise<SettingsSaveResult & { data: DeleteAllTablesResult }> {
  const response = await http.post<APIResponse<DeleteAllTablesResult | null>>(
    `${SERVER_URL}/database/delete-all-table`,
  )
  const result = unwrapResponse(response)
  const data =
    result.data && typeof result.data === 'object' && !Array.isArray(result.data) ? result.data : {}
  return { ...getSettingsSaveResult(response), data }
}
