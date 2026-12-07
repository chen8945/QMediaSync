import {
  computed,
  inject,
  onActivated,
  onBeforeUnmount,
  onDeactivated,
  provide,
  ref,
  shallowRef,
  type ComputedRef,
  type InjectionKey,
  type ShallowRef,
} from 'vue'
import { useDeviceType } from '@/composables/useDeviceType'

export const mobileHeaderActionsKey: InjectionKey<ShallowRef<HTMLElement | null>> = Symbol(
  'qms-mobile-header-actions',
)

/**
 * 在应用根壳层（App.vue）提供移动端顶栏右侧动作槽的 DOM 目标引用。
 * 由 AppMobileHeader 写入实际容器节点并在卸载时清空；零 Element Plus 依赖。
 */
export function provideMobileHeaderTarget(): ShallowRef<HTMLElement | null> {
  const target = shallowRef<HTMLElement | null>(null)
  provide(mobileHeaderActionsKey, target)
  return target
}

/**
 * 页面级移动端顶栏动作传送目标。
 * 仅在当前处于移动端、组件处于活跃态（兼容 KeepAlive）且顶栏槽位已挂载时返回目标元素；
 * 在桌面端、独立单测挂载或 KeepAlive 失活时返回 null，避免泄露过期动作按钮。
 */
export function useMobileHeaderAction(): {
  mobileHeaderTarget: ComputedRef<HTMLElement | null>
} {
  const headerTarget = inject(mobileHeaderActionsKey, null)
  const { isMobile } = useDeviceType()
  const isActive = ref<boolean>(true)

  onActivated(() => {
    isActive.value = true
  })

  onDeactivated(() => {
    isActive.value = false
  })

  onBeforeUnmount(() => {
    isActive.value = false
  })

  const mobileHeaderTarget = computed<HTMLElement | null>(() => {
    if (!isMobile.value || !isActive.value) {
      return null
    }
    return headerTarget?.value ?? null
  })

  return {
    mobileHeaderTarget,
  }
}
