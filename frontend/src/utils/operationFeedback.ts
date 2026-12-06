import { ElMessage } from 'element-plus'
import type { SettingsSaveResult } from '@/api/types'

export interface ShowOperationResultOptions {
  /** 当服务端未返回 message 但存在 warnings 时，是否在警告前拼接 fallbackMessage（默认 true）。 */
  includeFallbackWithWarnings?: boolean
  /** 覆盖 Element Plus 消息提示的自动关闭毫秒数；未传入时使用默认时长。 */
  duration?: number
}

export function showOperationResult(
  result: Pick<SettingsSaveResult, 'message' | 'warnings'>,
  fallbackMessage: string,
  options?: ShowOperationResultOptions,
): void {
  const serverMessage = result.message?.trim()
  const duration = options?.duration
  if (result.warnings.length > 0) {
    const includeFallback = options?.includeFallbackWithWarnings ?? true
    const leadMessage = includeFallback ? serverMessage || fallbackMessage : serverMessage
    const message = [leadMessage, ...result.warnings].filter(Boolean).join('；')
    if (duration !== undefined) {
      ElMessage.warning({ message, duration })
    } else {
      ElMessage.warning(message)
    }
    return
  }
  const message = serverMessage || fallbackMessage
  if (duration !== undefined) {
    ElMessage.success({ message, duration })
  } else {
    ElMessage.success(message)
  }
}
