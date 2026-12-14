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

  // 计数与选项仅依赖源列表，不读取 activeStatus，避免切换筛选状态时重建 options 引用打断移动端滑块过渡。
  const countsAndOptions = computed(() => {
    const list = toValue(items)
    const nextCounts = {} as Record<K, number>
    for (const def of defs) {
      nextCounts[def.value] = 0
    }

    for (const item of list) {
      for (const def of defs) {
        const matched = def.match ? def.match(item) : true
        if (matched) {
          nextCounts[def.value] += 1
        }
      }
    }

    const nextOptions: StatusFilterResultOption<K>[] = defs.map((def) => ({
      label: `${def.label} (${nextCounts[def.value]})`,
      value: def.value,
      ...(def.disabled !== undefined ? { disabled: def.disabled } : {}),
    }))

    return { counts: nextCounts, options: nextOptions }
  })

  const counts = computed(() => countsAndOptions.value.counts)
  const options = computed(() => countsAndOptions.value.options)

  const filtered = computed<T[]>(() => {
    const list = toValue(items)
    const currentStatus = activeStatus.value
    const activeDef = defs.find((def) => def.value === currentStatus)
    if (!activeDef || !activeDef.match) {
      return [...list]
    }
    return list.filter((item) => activeDef.match!(item))
  })

  return {
    activeStatus,
    counts,
    options,
    filtered,
  }
}
