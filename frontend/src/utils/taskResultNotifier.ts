import { h } from 'vue'
import { ElNotification, type NotificationHandle } from 'element-plus'
import { getNotificationOffset } from '@/utils/settingsFeedback'
import { registerGlobalTaskAuthClearHandler } from '@/utils/taskToastPrefs'

export interface TaskResultNotificationPayload {
  title: string
  message: string
  outcome: 'failure' | 'success'
  actionLabel?: string
  onAction?: () => void
}

const FAILURE_DURATION_MS = 6000
const SUCCESS_DURATION_MS = 4000

const activeHandles = new Set<NotificationHandle>()

const closeHandleSafely = (handle: NotificationHandle): void => {
  try {
    handle.close()
  } catch {
    // 通知实例可能已关闭或卸载，忽略重复关闭异常。
  }
}

/** 关闭所有仍在显示的后台任务结果提示。 */
export function closeAllTaskResultNotifications(): void {
  const handles = [...activeHandles]
  activeHandles.clear()
  for (const handle of handles) {
    closeHandleSafely(handle)
  }
}

registerGlobalTaskAuthClearHandler(closeAllTaskResultNotifications)

/** 在右上角展示后台任务结果轻提示，并附带可点击的快捷查看动作。 */
export function showTaskResultNotification(
  payload: TaskResultNotificationPayload,
): NotificationHandle {
  let handleRef: NotificationHandle | null = null
  let closedDuringInit = false

  const handleActionClick = () => {
    payload.onAction?.()
    if (handleRef) {
      activeHandles.delete(handleRef)
      closeHandleSafely(handleRef)
    }
  }

  const contentNode = h('div', { class: 'qms-task-toast-body' }, [
    h('span', { class: 'qms-task-toast-text' }, payload.message),
    payload.onAction
      ? h(
          'button',
          {
            type: 'button',
            class: 'qms-task-toast-action',
            onClick: handleActionClick,
          },
          payload.actionLabel ?? '查看',
        )
      : null,
  ])

  const variant = payload.outcome === 'failure' ? 'error' : 'success'
  const handle = ElNotification[variant]({
    title: payload.title,
    message: contentNode,
    duration: payload.outcome === 'failure' ? FAILURE_DURATION_MS : SUCCESS_DURATION_MS,
    position: 'top-right',
    showClose: true,
    customClass: `qms-settings-notification qms-settings-notification--${variant} qms-task-result-notification`,
    offset: getNotificationOffset(),
    onClose: () => {
      if (!handleRef) {
        closedDuringInit = true
        return
      }
      activeHandles.delete(handleRef)
    },
  })

  handleRef = handle
  if (!closedDuringInit) {
    activeHandles.add(handle)
  }
  return handle
}
