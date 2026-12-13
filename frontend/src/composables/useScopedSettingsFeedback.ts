import { onActivated, onBeforeUnmount, onDeactivated, watch } from 'vue'
import {
  closeSettingsNotification,
  notifySettingsFeedback,
  type SettingsFeedback,
  type SettingsNotificationOptions,
} from '@/utils/settingsFeedback'

export interface ScopedSettingsFeedbackOptions {
  isActive?: () => boolean
}

export interface ScopedSettingsNotificationOptions<TScope extends string> extends Omit<
  SettingsNotificationOptions,
  'scope'
> {
  scope?: TScope
}

/**
 * 管理受组件生命周期约束的作用域设置反馈通知。
 *
 * 仅允许依赖 `vue` 与 `@/utils/settingsFeedback`，禁止引入 Element Plus 表单或弹窗组件，
 * 以避免污染共享分包或首屏边界。
 */
export function useScopedSettingsFeedback<TScope extends string>(
  scopes: readonly [TScope, ...TScope[]],
  options?: ScopedSettingsFeedbackOptions,
) {
  let mounted = true
  let activated = true
  const pendingByScope = new Map<
    TScope,
    {
      feedback: SettingsFeedback
      notifyOptions?: ScopedSettingsNotificationOptions<TScope>
    }
  >()

  const isMounted = () => mounted

  const isActive = () => mounted && activated && (options?.isActive ? options.isActive() : true)

  const closeVisible = (scope?: TScope) => {
    if (scope !== undefined) {
      closeSettingsNotification(scope)
      return
    }
    for (const item of scopes) {
      closeSettingsNotification(item)
    }
  }

  const close = (scope?: TScope) => {
    if (scope !== undefined) {
      pendingByScope.delete(scope)
      closeVisible(scope)
      return
    }
    pendingByScope.clear()
    closeVisible()
  }

  const notify = (
    feedback: SettingsFeedback,
    notifyOptions?: ScopedSettingsNotificationOptions<TScope>,
  ) => {
    const scope = notifyOptions?.scope ?? scopes[0]
    if (!isActive()) {
      if (mounted && activated && options?.isActive && !options.isActive()) {
        if (feedback.type === 'warning' || feedback.type === 'error') {
          pendingByScope.set(scope, { feedback, notifyOptions })
        } else {
          pendingByScope.delete(scope)
        }
      }
      return null
    }
    pendingByScope.delete(scope)
    return notifySettingsFeedback(feedback, {
      ...notifyOptions,
      scope,
    })
  }

  if (options?.isActive) {
    watch(options.isActive, (active) => {
      if (!active) {
        closeVisible()
        return
      }
      if (mounted && activated && pendingByScope.size > 0) {
        const queued = [...pendingByScope.entries()]
        pendingByScope.clear()
        for (const [scope, item] of queued) {
          notifySettingsFeedback(item.feedback, {
            ...item.notifyOptions,
            scope,
          })
        }
      }
    })
  }

  onActivated(() => {
    activated = true
  })

  onDeactivated(() => {
    activated = false
    close()
  })

  onBeforeUnmount(() => {
    mounted = false
    activated = false
    close()
  })

  return {
    isMounted,
    isActive,
    close,
    notify,
  }
}
