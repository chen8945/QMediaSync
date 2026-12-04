import { ElMessage } from 'element-plus'
import type { SettingsSaveResult } from '@/api/types'

export interface ShowOperationResultOptions {
  /** 当服务端未返回 message 但存在 warnings 时，是否在警告前拼接 fallbackMessage（默认 true）。 */
  includeFallbackWithWarnings?: boolean
}

export function showOperationResult(
  result: Pick<SettingsSaveResult, 'message' | 'warnings'>,
  fallbackMessage: string,
  options?: ShowOperationResultOptions,
): void {
  const serverMessage = result.message?.trim()
  if (result.warnings.length > 0) {
    const includeFallback = options?.includeFallbackWithWarnings ?? true
    const leadMessage = includeFallback ? serverMessage || fallbackMessage : serverMessage
    ElMessage.warning([leadMessage, ...result.warnings].filter(Boolean).join('；'))
    return
  }
  ElMessage.success(serverMessage || fallbackMessage)
}
