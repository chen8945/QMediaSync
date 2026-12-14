import { ElNotification, type NotificationHandle } from 'element-plus'
import type { SettingsSaveResult } from '@/api/types'
import { MOBILE_BREAKPOINT_PX } from '@/constants/layout'
import { registerSettingsFeedbackCloser } from '@/utils/settingsFeedbackRegistry'

export interface SettingsFeedback {
  title: string
  type: 'success' | 'warning' | 'error' | 'info'
  description: string
}

export interface SettingsNotificationOptions {
  scope?: string
  duration?: number
}

export interface SettingsSaveFeedbackOptions {
  successTitle: string
  warningTitle?: string
  fallbackMessage: string
  /** 当服务端未返回 message 但存在 warnings 时，是否在警告前拼接 fallbackMessage（默认 false）。 */
  includeFallbackWithWarnings?: boolean
}

const DEFAULT_SAVE_WARNING_TITLE = '设置已保存，尚未完全生效'

/**
 * 将 `SettingsSaveResult` 转换为 `SettingsFeedback`。
 *
 * 存在警告时返回 `type: 'warning'`，标题优先使用 `warningTitle`（默认 `'设置已保存，尚未完全生效'`），
 * 描述按 `；` 拼接服务端 `message`（可选回退 `fallbackMessage`）与 `warnings`；
 * 无警告时返回 `type: 'success'`，描述优先使用服务端非空 `message`，缺省回退 `fallbackMessage`。
 */
export function buildSettingsSaveFeedback(
  result: Pick<SettingsSaveResult, 'message' | 'warnings'>,
  options: SettingsSaveFeedbackOptions,
): SettingsFeedback {
  const serverMessage = result.message?.trim()
  if (result.warnings.length > 0) {
    const leadMessage = options.includeFallbackWithWarnings
      ? serverMessage || options.fallbackMessage
      : serverMessage
    return {
      title: options.warningTitle ?? DEFAULT_SAVE_WARNING_TITLE,
      type: 'warning',
      description:
        [leadMessage, ...result.warnings].filter(Boolean).join('；') || options.fallbackMessage,
    }
  }
  return {
    title: options.successTitle,
    type: 'success',
    description: serverMessage || options.fallbackMessage,
  }
}

export const SHORT_SUCCESS_DURATION_MS = 3500
export const LONG_SUCCESS_DURATION_MS = 5500
export const LONG_DESCRIPTION_THRESHOLD = 28

const DESKTOP_NOTIFICATION_OFFSET = 4
const MOBILE_MIN_NOTIFICATION_OFFSET = 56
const MOBILE_HEADER_GAP_PX = 12
const ELEMENT_NOTIFICATION_GAP_PX = 16

export const getNotificationOffset = (): number => {
  if (typeof window === 'undefined' || window.innerWidth > MOBILE_BREAKPOINT_PX) {
    return DESKTOP_NOTIFICATION_OFFSET
  }
  const mobileHeader = document.querySelector<HTMLElement>('.qms-mobile-header')
  if (mobileHeader) {
    const rect = mobileHeader.getBoundingClientRect()
    if (rect.bottom > 0) {
      return Math.max(
        MOBILE_MIN_NOTIFICATION_OFFSET,
        Math.ceil(rect.bottom) + MOBILE_HEADER_GAP_PX - ELEMENT_NOTIFICATION_GAP_PX,
      )
    }
  }
  return MOBILE_MIN_NOTIFICATION_OFFSET
}

const activeScopedNotifications = new Map<string, NotificationHandle>()

const closeHandleSafely = (handle: NotificationHandle): void => {
  try {
    handle.close()
  } catch {
    // 通知实例可能已提前卸载或关闭，忽略重复关闭异常。
  }
}

/** 在右上角展示设置或操作结果浮动通知，并按 scope 替换同域旧通知。 */
export function notifySettingsFeedback(
  feedback: SettingsFeedback,
  options?: SettingsNotificationOptions,
): NotificationHandle {
  const scope = options?.scope
  if (scope) {
    const prev = activeScopedNotifications.get(scope)
    if (prev) {
      activeScopedNotifications.delete(scope)
      closeHandleSafely(prev)
    }
  }

  const duration =
    options?.duration !== undefined
      ? options.duration
      : feedback.type === 'warning' || feedback.type === 'error'
        ? 0
        : (feedback.description ?? '').trim().length >= LONG_DESCRIPTION_THRESHOLD
          ? LONG_SUCCESS_DURATION_MS
          : SHORT_SUCCESS_DURATION_MS

  let initialized = false
  let closedDuringInit = false
  const handle = ElNotification[feedback.type]({
    title: feedback.title,
    message: feedback.description,
    duration,
    position: 'top-right',
    showClose: true,
    customClass: `qms-settings-notification qms-settings-notification--${feedback.type}`,
    offset: getNotificationOffset(),
    onClose: () => {
      if (!initialized) {
        closedDuringInit = true
        return
      }
      if (scope && activeScopedNotifications.get(scope) === handle) {
        activeScopedNotifications.delete(scope)
      }
    },
  })
  initialized = true

  if (scope && !closedDuringInit) {
    activeScopedNotifications.set(scope, handle)
  }

  return handle
}

/** 关闭指定 scope 的通知；未传 scope 时关闭并清空全部受追踪通知。 */
export function closeSettingsNotification(scope?: string): void {
  if (scope !== undefined) {
    const handle = activeScopedNotifications.get(scope)
    if (!handle) return
    activeScopedNotifications.delete(scope)
    closeHandleSafely(handle)
    return
  }

  const handles = [...activeScopedNotifications.values()]
  activeScopedNotifications.clear()
  for (const handle of handles) {
    closeHandleSafely(handle)
  }
}

registerSettingsFeedbackCloser(() => closeSettingsNotification())
