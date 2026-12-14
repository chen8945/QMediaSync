import { computed, ref, toValue, type ComputedRef, type MaybeRefOrGetter, type Ref } from 'vue'

export interface StatusFilterDef<T, K extends string = string> {
  value: K
  label: string
  /** 可选匹配函数；省略时视为匹配全部条目（如 'all' 分组）。 */
  match?: (item: T) => boolean
  disabled?: boolean
}

export interface StatusFilterResultOption<K extends string = string> {
  label: string
  value: K
  disabled?: boolean
}

export interface UseStatusFilterReturn<T, K extends string> {
  activeStatus: Ref<K>
  counts: ComputedRef<Record<K, number>>
  options: ComputedRef<StatusFilterResultOption<K>[]>
  filtered: ComputedRef<T[]>
}

export function useStatusFilter<T, K extends string>(
  items: MaybeRefOrGetter<readonly T[]>,
  defs: readonly StatusFilterDef<T, K>[],
  initialStatus?: K,
): UseStatusFilterReturn<T, K> {
  const fallbackStatus = (initialStatus ?? defs[0]?.value ?? ('' as K)) as K
  const activeStatus = ref<K>(fallbackStatus) as Ref<K>

  const summary = computed(() => {
    const list = toValue(items)
    const currentStatus = activeStatus.value
    const counts = {} as Record<K, number>
    for (const def of defs) {
      counts[def.value] = 0
    }

    const filtered: T[] = []
    const hasActiveDef = defs.some((def) => def.value === currentStatus)

    for (const item of list) {
      if (!hasActiveDef) {
        filtered.push(item)
      }
      for (const def of defs) {
        const matched = def.match ? def.match(item) : true
        if (matched) {
          counts[def.value] += 1
          if (def.value === currentStatus) {
            filtered.push(item)
          }
        }
      }
    }

    const options: StatusFilterResultOption<K>[] = defs.map((def) => ({
      label: `${def.label} (${counts[def.value]})`,
      value: def.value,
      ...(def.disabled !== undefined ? { disabled: def.disabled } : {}),
    }))

    return { counts, options, filtered }
  })

  const counts = computed(() => summary.value.counts)
  const options = computed(() => summary.value.options)
  const filtered = computed(() => summary.value.filtered)

  return {
    activeStatus,
    counts,
    options,
    filtered,
  }
}
