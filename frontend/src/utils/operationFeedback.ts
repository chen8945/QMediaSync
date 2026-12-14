import { ElMessage } from 'element-plus'
import type { SettingsSaveResult } from '@/api/types'
import { isRequestCanceledError } from '@/http/errors'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'

export interface ShowOperationResultOptions {
  /** 当服务端未返回 message 但存在 warnings 时，是否在警告前拼接 fallbackMessage（默认 true）。 */
  includeFallbackWithWarnings?: boolean
  /** 覆盖 Element Plus 消息提示的自动关闭毫秒数；未传入时使用默认时长。 */
  duration?: number
  /** 当操作结果为异步已提交（`data.status === 'submitted'`）且无服务端 message 时的提示文案。 */
  submittedMessage?: string
}

export type OperationResultLike = Pick<SettingsSaveResult, 'message' | 'warnings'> & {
  data?: unknown
}

export interface CreateErrorReporterOptions {
  isActive?: () => boolean
  ignoreMessageBoxCancel?: boolean
}

const DEFAULT_SUBMITTED_MESSAGE = '已提交，等待后台处理'

const isSubmittedResult = (result: OperationResultLike): boolean =>
  result.data !== null &&
  typeof result.data === 'object' &&
  (result.data as { status?: unknown }).status === 'submitted'

export function showOperationResult(
  result: OperationResultLike,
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
  if (isSubmittedResult(result)) {
    const message = serverMessage || options?.submittedMessage || DEFAULT_SUBMITTED_MESSAGE
    if (duration !== undefined) {
      ElMessage.info({ message, duration })
    } else {
      ElMessage.info(message)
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

export function createErrorReporter(
  publicMessages: Readonly<Record<string, string>> = {},
  options?: CreateErrorReporterOptions,
): (error: unknown, fallbackMessage: string) => void {
  const ignoreMessageBoxCancel = options?.ignoreMessageBoxCancel ?? true
  return (error: unknown, fallbackMessage: string) => {
    if (options?.isActive && !options.isActive()) return
    if (ignoreMessageBoxCancel && isMessageBoxCancelError(error)) return
    if (isRequestCanceledError(error)) return
    notifyHttpError(error, fallbackMessage, {
      fallbackMessage,
      publicMessages,
    })
  }
}
