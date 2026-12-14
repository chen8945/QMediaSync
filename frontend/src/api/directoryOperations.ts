import type { AxiosInstance } from 'axios'
import { SERVER_URL } from '@/constants/http'
import { isAPIResponse } from '@/http/envelope'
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

let fallbackIdempotencySeq = 0

export function createDirectoryOperationIdempotencyKey(): string {
  return (
    globalThis.crypto?.randomUUID?.() ||
    `${Date.now()}-${++fallbackIdempotencySeq}-${Math.random().toString(36).slice(2)}`
  )
}

/**
 * 判断一次目录操作提交失败后是否应立即轮换幂等键：
 * - 无 HTTP 响应（超时、断网、主动取消）时服务端可能已受理，必须保留原键；
 * - 409 IDEMPOTENCY_CONFLICT 表示同键请求仍在处理中，同样保留原键；
 * - 反向代理等非 APIResponse 包络的 5xx 响应（如 502/503/504 超时或断连）可能发生在后端已受理之后，同样保留原键；
 * - 收到其余确定性 HTTP 4xx 或 QMS APIResponse 5xx 响应后立即轮换新键，避免再次保存重放旧失败结果。
 */
export function shouldRotateDirectoryOperationIdempotencyKey(failure: {
  response?: { status: number; data: unknown }
  diagnostics?: { errorCode?: string }
}): boolean {
  if (!failure.response || failure.response.status < 400) {
    return false
  }
  if (failure.response.status >= 500 && !isAPIResponse(failure.response)) {
    return false
  }
  return failure.diagnostics?.errorCode !== 'IDEMPOTENCY_CONFLICT'
}

export const directoryOperationRequest = (key?: string) => ({
  headers: {
    Prefer: 'respond-async',
    'Idempotency-Key': key || createDirectoryOperationIdempotencyKey(),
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
