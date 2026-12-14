import { onScopeDispose, readonly, ref, toValue, watch, type MaybeRefOrGetter, type Ref } from 'vue'

export interface UseDelayedFlagOptions {
  /** 源状态变为 true 后延迟显示的毫秒数（默认 200ms）。 */
  delay?: number
  /** 显示后最少保持可见的毫秒数，避免短闪（默认 300ms）。 */
  minVisible?: number
}

const DEFAULT_DELAY_MS = 200
const DEFAULT_MIN_VISIBLE_MS = 300

export function useDelayedFlag(
  source: MaybeRefOrGetter<boolean>,
  options?: UseDelayedFlagOptions,
): Readonly<Ref<boolean>> {
  const delay = Math.max(0, options?.delay ?? DEFAULT_DELAY_MS)
  const minVisible = Math.max(0, options?.minVisible ?? DEFAULT_MIN_VISIBLE_MS)

  const visible = ref(false)
  let shownAt = 0
  let showTimer: ReturnType<typeof setTimeout> | null = null
  let hideTimer: ReturnType<typeof setTimeout> | null = null

  const clearShowTimer = (): void => {
    if (showTimer !== null) {
      clearTimeout(showTimer)
      showTimer = null
    }
  }

  const clearHideTimer = (): void => {
    if (hideTimer !== null) {
      clearTimeout(hideTimer)
      hideTimer = null
    }
  }

  const clearTimers = (): void => {
    clearShowTimer()
    clearHideTimer()
  }

  watch(
    () => Boolean(toValue(source)),
    (active) => {
      if (active) {
        clearHideTimer()
        if (visible.value) return
        if (delay === 0) {
          clearShowTimer()
          visible.value = true
          shownAt = Date.now()
          return
        }
        if (showTimer === null) {
          showTimer = setTimeout(() => {
            showTimer = null
            if (Boolean(toValue(source))) {
              visible.value = true
              shownAt = Date.now()
            }
          }, delay)
        }
        return
      }

      clearShowTimer()
      if (!visible.value) return

      const elapsed = Date.now() - shownAt
      const remaining = minVisible - elapsed
      if (remaining <= 0) {
        clearHideTimer()
        visible.value = false
        return
      }

      if (hideTimer === null) {
        hideTimer = setTimeout(() => {
          hideTimer = null
          if (!Boolean(toValue(source))) {
            visible.value = false
          }
        }, remaining)
      }
    },
    { immediate: true, flush: 'sync' },
  )

  onScopeDispose(() => {
    clearTimers()
  })

  return readonly(visible)
}
