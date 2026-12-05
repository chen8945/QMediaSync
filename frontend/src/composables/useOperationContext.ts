import {
  onActivated,
  onBeforeUnmount,
  onDeactivated,
  ref,
  shallowRef,
  toRaw,
  type Ref,
  type ShallowRef,
} from 'vue'

export type OperationContextSnapshot<
  TPayload extends Record<string, unknown> = Record<string, never>,
> = TPayload & {
  contextVersion: number
}

export interface UseOperationContextOptions {
  /** 附加活跃条件；返回 `false` 时旧快照视为失效。 */
  isActive?: () => boolean
  /** 每次上下文失效时触发的清理钩子。 */
  onInvalidate?: () => void
}

export interface OperationContext<
  TPayload extends Record<string, unknown> = Record<string, never>,
> {
  active: ShallowRef<OperationContextSnapshot<TPayload> | null>
  version: Ref<number>
  invalidate: () => void
  start: (
    ...[payload]: Record<never, never> extends TPayload ? [payload?: TPayload] : [payload: TPayload]
  ) => OperationContextSnapshot<TPayload>
  isCurrent: (
    snapshot: OperationContextSnapshot<TPayload> | null | undefined,
    predicate?: (current: OperationContextSnapshot<TPayload>) => boolean,
  ) => boolean
  finish: (
    snapshot: OperationContextSnapshot<TPayload> | null | undefined,
    predicate?: (current: OperationContextSnapshot<TPayload>) => boolean,
  ) => boolean
}

/**
 * 为跨异步确认、弹窗编辑或队列变更操作提供生命周期绑定与代次保护。
 *
 * 新操作调用 `start` 时使此前未完成操作失效，KeepAlive 失活或组件卸载时自动失效并触发 `onInvalidate`。
 */
export function useOperationContext<
  TPayload extends Record<string, unknown> = Record<string, never>,
>(options?: UseOperationContextOptions): OperationContext<TPayload> {
  let lifecycleActive = true
  const version: Ref<number> = ref(0)
  const active: ShallowRef<OperationContextSnapshot<TPayload> | null> = shallowRef(null)

  const invalidate = () => {
    active.value = null
    version.value += 1
    options?.onInvalidate?.()
  }

  const start = (
    ...[payload]: Record<never, never> extends TPayload ? [payload?: TPayload] : [payload: TPayload]
  ): OperationContextSnapshot<TPayload> => {
    invalidate()
    const snapshot = {
      ...(payload ?? {}),
      contextVersion: version.value,
    } as OperationContextSnapshot<TPayload>
    active.value = snapshot
    return snapshot
  }

  const isCurrent = (
    snapshot: OperationContextSnapshot<TPayload> | null | undefined,
    predicate?: (current: OperationContextSnapshot<TPayload>) => boolean,
  ): boolean => {
    if (!lifecycleActive) {
      return false
    }
    if (options?.isActive && !options.isActive()) {
      return false
    }
    const current = active.value
    if (!snapshot || !current) {
      return false
    }
    if (
      toRaw(current) !== toRaw(snapshot) ||
      current.contextVersion !== snapshot.contextVersion ||
      snapshot.contextVersion !== version.value
    ) {
      return false
    }
    return predicate ? predicate(current) : true
  }

  const finish = (
    snapshot: OperationContextSnapshot<TPayload> | null | undefined,
    predicate?: (current: OperationContextSnapshot<TPayload>) => boolean,
  ): boolean => {
    if (!isCurrent(snapshot, predicate)) {
      return false
    }
    active.value = null
    return true
  }

  onActivated(() => {
    lifecycleActive = true
  })

  onDeactivated(() => {
    lifecycleActive = false
    invalidate()
  })

  onBeforeUnmount(() => {
    lifecycleActive = false
    invalidate()
  })

  return {
    active,
    version,
    invalidate,
    start,
    isCurrent,
    finish,
  }
}
