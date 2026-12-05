import { onActivated, onBeforeUnmount, onDeactivated, watch } from 'vue'
import {
  closeSettingsNotification,
  notifySettingsFeedback,
  type SettingsFeedback,
  type SettingsNotificationOptions,
} from '@/utils/settingsFeedback'

export interface UseScopedSettingsFeedbackOptions {
  /** 附加活跃条件（如多标签页当前激活态），变为 `false` 时自动关闭本实例作用域通知。 */
  active?: () => boolean
}

export interface ScopedSettingsNotificationOptions<TScope extends string> extends Omit<
  SettingsNotificationOptions,
  'scope'
> {
  scope?: TScope
}

/**
 * 管理受组件生命周期与局部活跃条件约束的作用域设置反馈通知。
 *
 * 仅允许依赖 `vue` 与 `@/utils/settingsFeedback`，禁止引入 Element Plus 表单或弹窗组件，
 * 以避免污染共享分包或首屏边界。
 */
export function useScopedSettingsFeedback<TScope extends string>(
  scopes: readonly [TScope, ...TScope[]],
  options?: UseScopedSettingsFeedbackOptions,
) {
  let mounted = true
  let activated = true

  const isMounted = () => mounted

  const isActive = () => mounted && activated && (options?.active ? options.active() : true)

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

  if (options?.active) {
    watch(
      options.active,
      (val) => {
        if (!val) {
          close()
        }
      },
      { flush: 'sync' },
    )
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
