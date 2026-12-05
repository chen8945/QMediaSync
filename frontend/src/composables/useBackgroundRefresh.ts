import { computed, ref } from 'vue'

/**
 * 管理页面首屏加载与后台静默刷新状态。
 *
 * `runRefresh` 仅在 `loader` 返回值严格不为 `false` 时将 `hasLoaded` 置为 `true`；
 * 返回 `false` 代表未应用有效列表快照（如被请求门控丢弃或请求失败），因此不会误置 `hasLoaded = true`。
 */
export function useBackgroundRefresh() {
  const hasLoaded = ref(false)
  const isRefreshing = ref(false)

  const initialLoading = computed(() => !hasLoaded.value && isRefreshing.value)
  const backgroundRefreshing = computed(() => hasLoaded.value && isRefreshing.value)

  /**
   * 执行单次互斥刷新。
   *
   * 已有请求进行中时直接返回 `undefined`；当 `loader` 返回 `false` 时保留现有 `hasLoaded` 状态。
   */
  const runRefresh = async <T>(loader: () => Promise<T>): Promise<T | undefined> => {
    if (isRefreshing.value) {
      return undefined
    }

    isRefreshing.value = true
    try {
      const result = await loader()
      if (result !== false) {
        hasLoaded.value = true
      }
      return result
    } finally {
      isRefreshing.value = false
    }
  }

  return {
    hasLoaded,
    isRefreshing,
    initialLoading,
    backgroundRefreshing,
    runRefresh,
  }
}
