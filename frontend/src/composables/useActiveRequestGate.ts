import { onActivated, onBeforeUnmount, onDeactivated } from 'vue'

export interface ActiveRequestGate {
  next: () => number
  invalidate: () => void
  isCurrent: (requestId: number) => boolean
}

export interface UseActiveRequestGateOptions {
  /** 附加活跃条件；将与组件生命周期状态共同决定请求是否有效。 */
  isActive?: () => boolean
  /** KeepAlive 失活时是否自动失效旧请求，默认 `true`。 */
  invalidateOnDeactivate?: boolean
}

export function createActiveRequestGate(isActive: () => boolean): ActiveRequestGate {
  let currentRequestId = 0

  const next = () => {
    currentRequestId += 1
    return currentRequestId
  }

  const invalidate = () => {
    currentRequestId += 1
  }

  const isCurrent = (requestId: number) => isActive() && requestId === currentRequestId

  return {
    next,
    invalidate,
    isCurrent,
  }
}

/**
 * 绑定组件生命周期的请求代次门控。
 *
 * 建议在 `<script setup>` 顶部（业务自身的 `onActivated` 之前）声明，
 * 以确保 KeepAlive 重激活时先将内部 `lifecycleActive` 恢复为 `true`。
 */
export function useActiveRequestGate(options?: UseActiveRequestGateOptions): ActiveRequestGate {
  let lifecycleActive = true
  const invalidateOnDeactivate = options?.invalidateOnDeactivate ?? true

  const gate = createActiveRequestGate(
    () => lifecycleActive && (options?.isActive ? options.isActive() : true),
  )

  onActivated(() => {
    lifecycleActive = true
  })

  onDeactivated(() => {
    if (invalidateOnDeactivate) {
      lifecycleActive = false
      gate.invalidate()
    }
  })

  onBeforeUnmount(() => {
    lifecycleActive = false
    gate.invalidate()
  })

  return gate
}
