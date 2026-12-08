import type { AxiosInstance } from 'axios'
import { SERVER_URL } from '@/constants/http'
import { HttpResponseError } from '@/http/errors'
import { emitDirectoryOperationSubmitted } from '@/composables/useDirectoryOperationsBus'
import type { APIFieldError, APIResponse, SettingsSaveResult } from './types'
import { unwrapResponse } from './response'

export interface DirectoryOperation {
  id: number
  kind: string
  target_id: number
  status: 'pending' | 'running' | 'completed' | 'failed'
  created_at: number
  updated_at: number
  result: {
    data: unknown
    message: string
    warnings?: string[]
    error_code?: string
    field_errors?: APIFieldError[]
  }
}

export const directoryOperationRequest = (key?: string) => ({
  headers: {
    Prefer: 'respond-async',
    'Idempotency-Key': key || globalThis.crypto?.randomUUID?.() || `${Date.now()}-${Math.random()}`,
  },
})

// 受理只解除页面等待，最终成功或失败由目录操作结果确认。
export function readDirectoryOperationSubmission(response: {
  status: number
  data: unknown
}): SettingsSaveResult | undefined {
  if (response.status !== 202) return undefined
  const result = unwrapResponse<{ operation: DirectoryOperation }>(response)
  const operation = result.data?.operation
  if (!operation || !Number.isSafeInteger(operation.id) || operation.id <= 0) {
    throw new HttpResponseError(response)
  }
  emitDirectoryOperationSubmitted(operation.id)
  return { warnings: result.warnings, message: result.message, submitted: true }
}

export async function fetchDirectoryOperations(http: AxiosInstance, signal?: AbortSignal) {
  const response = await http.get<APIResponse<{ items: DirectoryOperation[] }>>(
    `${SERVER_URL}/directory-operations`,
    { signal },
  )
  const data = unwrapResponse(response).data
  if (!data || !Array.isArray(data.items)) throw new HttpResponseError(response)
  return data.items
}

export async function fetchDirectoryOperation(
  http: AxiosInstance,
  id: number,
  signal?: AbortSignal,
) {
  const response = await http.get<APIResponse<DirectoryOperation>>(
    `${SERVER_URL}/directory-operations/${id}`,
    { signal },
  )
  const data = unwrapResponse(response).data
  if (!data || data.id !== id) throw new HttpResponseError(response)
  return data
}
