import { computed, reactive, toValue, watch, type ComputedRef, type MaybeRefOrGetter } from 'vue'
import { useRoute, useRouter } from 'vue-router'

export interface HashTabItem<K extends string = string> {
  value: K
  label: string
}

export interface UseHashTabsOptions<K extends string = string> {
  tabs: MaybeRefOrGetter<readonly HashTabItem<K>[]>
  defaultTab: MaybeRefOrGetter<K>
  resolveHash?: (rawHash: string) => K | null
  onBeforeSelect?: (nextTab: K) => boolean | void
  /** 为 true 时暂停将当前标签记入 visited（例如处理旧 hash 重定向期间）。 */
  skipVisit?: MaybeRefOrGetter<boolean>
}

export function useHashTabs<K extends string>(
  options: UseHashTabsOptions<K>,
): {
  activeTab: ComputedRef<K>
  visited: Readonly<Set<K>>
  isVisited: (tab: K) => boolean
  selectTab: (tab: K) => boolean
} {
  const route = useRoute()
  const router = useRouter()
  const validTabValues = computed(() => new Set<K>(toValue(options.tabs).map((tab) => tab.value)))

  const activeTab = computed<K>(() => {
    const rawHash = route.hash.replace(/^#/, '')
    if (options.resolveHash) {
      const resolved = options.resolveHash(rawHash)
      if (resolved !== null && validTabValues.value.has(resolved)) {
        return resolved
      }
    }
    if (validTabValues.value.has(rawHash as K)) {
      return rawHash as K
    }
    return toValue(options.defaultTab)
  })

  const visited = reactive(new Set<K>()) as Set<K>
  watch(
    [activeTab, () => Boolean(toValue(options.skipVisit))],
    ([tab, skip]) => {
      if (skip) return
      visited.add(tab)
    },
    { immediate: true },
  )

  const isVisited = (tab: K): boolean => visited.has(tab)

  const selectTab = (tab: K): boolean => {
    if (!validTabValues.value.has(tab)) return false
    if (options.onBeforeSelect?.(tab) === false) return false
    void router.replace({
      path: route.path,
      query: route.query,
      hash: `#${tab}`,
    })
    return true
  }

  return {
    activeTab,
    visited,
    isVisited,
    selectTab,
  }
}
