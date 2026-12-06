import { onActivated, onBeforeUnmount, onDeactivated } from 'vue'
import {
  closeSettingsNotification,
  notifySettingsFeedback,
  type SettingsFeedback,
  type SettingsNotificationOptions,
} from '@/utils/settingsFeedback'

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
) {
  let mounted = true
  let activated = true

  const isMounted = () => mounted

  const isActive = () => mounted && activated

  const close = (scope?: TScope) => {
    if (scope !== undefined) {
      closeSettingsNotification(scope)
      return
    }
    for (const item of scopes) {
      closeSettingsNotification(item)
    }
  }

  const notify = (
    feedback: SettingsFeedback,
    notifyOptions?: ScopedSettingsNotificationOptions<TScope>,
  ) => {
    if (!isActive()) {
      return null
    }
    return notifySettingsFeedback(feedback, {
      ...notifyOptions,
      scope: notifyOptions?.scope ?? scopes[0],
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
