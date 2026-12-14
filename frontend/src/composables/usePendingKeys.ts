import {
  computed,
  readonly,
  shallowRef,
  toValue,
  type ComputedRef,
  type MaybeRefOrGetter,
  type Ref,
} from 'vue'

export type PendingKeyGroup<K> =
  { isPending: (key: K) => boolean } | MaybeRefOrGetter<ReadonlySet<K>>

export interface UsePendingKeysReturn<K> {
  pendingKeys: Readonly<Ref<ReadonlySet<K>>>
  isPending: (key: K) => boolean
  isAnyPending: (key: K, ...groups: readonly PendingKeyGroup<K>[]) => boolean
  hasAnyPending: ComputedRef<boolean>
  run: <T>(key: K, fn: () => Promise<T>) => Promise<T | undefined>
}

const hasKeyInGroup = <K>(group: PendingKeyGroup<K>, key: K): boolean => {
  if (
    typeof group === 'object' &&
    group !== null &&
    'isPending' in group &&
    typeof group.isPending === 'function'
  ) {
    return group.isPending(key)
  }
  return toValue(group as MaybeRefOrGetter<ReadonlySet<K>>).has(key)
}

export function usePendingKeys<K = number>(): UsePendingKeysReturn<K> {
  const pendingSet = shallowRef<ReadonlySet<K>>(new Set<K>())

  const isPending = (key: K): boolean => pendingSet.value.has(key)

  const isAnyPending = (key: K, ...groups: readonly PendingKeyGroup<K>[]): boolean => {
    if (isPending(key)) return true
    return groups.some((group) => hasKeyInGroup(group, key))
  }

  const hasAnyPending = computed(() => pendingSet.value.size > 0)

  const run = async <T>(key: K, fn: () => Promise<T>): Promise<T | undefined> => {
    if (pendingSet.value.has(key)) {
      return undefined
    }
    const nextAdd = new Set(pendingSet.value)
    nextAdd.add(key)
    pendingSet.value = nextAdd
    try {
      return await fn()
    } finally {
      if (pendingSet.value.has(key)) {
        const nextDelete = new Set(pendingSet.value)
        nextDelete.delete(key)
        pendingSet.value = nextDelete
      }
    }
  }

  return {
    pendingKeys: readonly(pendingSet) as Readonly<Ref<ReadonlySet<K>>>,
    isPending,
    isAnyPending,
    hasAnyPending,
    run,
  }
}
