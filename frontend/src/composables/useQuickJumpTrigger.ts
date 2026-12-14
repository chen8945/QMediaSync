import {
  computed,
  inject,
  provide,
  toValue,
  type ComputedRef,
  type InjectionKey,
  type MaybeRefOrGetter,
} from 'vue'

export interface QuickJumpTriggerContext {
  open: () => void
  enabled: ComputedRef<boolean>
}

export const quickJumpTriggerKey: InjectionKey<QuickJumpTriggerContext> =
  Symbol('qms-quick-jump-trigger')

/** 检测当前客户端是否位于 Apple 平台，用于展示平台对应的快捷键标签。 */
export function isMacPlatform(): boolean {
  if (typeof navigator === 'undefined') return false
  const nav = navigator as Navigator & { userAgentData?: { platform?: string } }
  const platform = nav.userAgentData?.platform || navigator.platform || navigator.userAgent || ''
  return /mac|iphone|ipad|ipod/i.test(platform)
}

/**
 * 在应用根壳层（App.vue）提供全局快速跳转触发器，供页头与移动顶栏调用。
 * 保持纯 Vue InjectionKey 实现，避免共享原语反向依赖 store、api 或 views。
 */
export function provideQuickJumpTrigger(
  openFn: () => void,
  enabled: MaybeRefOrGetter<boolean> = true,
): QuickJumpTriggerContext {
  const isEnabled = computed(() => Boolean(toValue(enabled)))
  const context: QuickJumpTriggerContext = {
    open: () => {
      if (!isEnabled.value) return
      openFn()
    },
    enabled: isEnabled,
  }
  provide(quickJumpTriggerKey, context)
  return context
}

/**
 * 读取应用壳层注入的快速跳转触发器。
 * 未提供（如组件单测独立挂载）或当前处于未登录/认证隔离页时，canOpenQuickJump 为 false。
 */
export function useQuickJumpTrigger(): {
  canOpenQuickJump: ComputedRef<boolean>
  openQuickJump: (() => void) | null
} {
  const context = inject(quickJumpTriggerKey, null)
  const canOpenQuickJump = computed(() => Boolean(context && context.enabled.value))
  return {
    canOpenQuickJump,
    openQuickJump: context ? context.open : null,
  }
}
