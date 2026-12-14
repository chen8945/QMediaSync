import { onActivated, onBeforeUnmount, onDeactivated, onMounted, ref } from 'vue'
import { fetchDashboardSummary, type DashboardSummary } from '@/api/dashboard'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useRealtimeEvent } from '@/composables/useRealtimeEvents'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'

const SSE_REFRESH_DEBOUNCE_MS = 1200

export function useDashboardSummary() {
  const http = useHttpClient()
  const requestGate = useActiveRequestGate()
  const summary = ref<DashboardSummary | null>(null)
  const summaryLoading = ref(false)
  const summaryRefreshing = ref(false)
  const summaryLoaded = ref(false)
  const summaryError = ref(false)

  let activeController: AbortController | null = null
  let debounceTimer: ReturnType<typeof setTimeout> | null = null
  let pendingRefreshOnVisible = false

  const clearDebounceTimer = () => {
    if (debounceTimer !== null) {
      clearTimeout(debounceTimer)
      debounceTimer = null
    }
  }

  const abortActiveRequest = () => {
    if (activeController) {
      activeController.abort()
      activeController = null
    }
  }

  const loadSummary = async (options?: { silent?: boolean }) => {
    if (!requestGate.isActive()) return
    if (typeof document !== 'undefined' && document.hidden) {
      pendingRefreshOnVisible = true
      return
    }

    clearDebounceTimer()
    abortActiveRequest()

    const requestId = requestGate.next()
    const controller = new AbortController()
    activeController = controller

    summaryRefreshing.value = true
    summaryLoading.value = !summaryLoaded.value && !options?.silent

    try {
      const data = await fetchDashboardSummary(http, controller.signal)
      if (!requestGate.isCurrent(requestId)) return
      summary.value = data
      summaryLoaded.value = true
      summaryError.value = false
    } catch (error) {
      if (!requestGate.isCurrent(requestId)) return
      const parsed = parseHttpError(error, { fallbackMessage: '加载系统总览失败' })
      if (parsed.shouldNotify) {
        console.error('加载系统总览错误：', parsed.diagnostics)
      }
      summaryError.value = true
    } finally {
      if (activeController === controller) {
        activeController = null
      }
      if (requestGate.isCurrent(requestId)) {
        summaryLoading.value = false
        summaryRefreshing.value = false
      }
    }
  }

  // SSE 仅作为失效通知防抖触发只读补读，绝不直接改写总览快照。
  const scheduleInvalidationRefresh = () => {
    if (!requestGate.isActive()) return
    if (typeof document !== 'undefined' && document.hidden) {
      pendingRefreshOnVisible = true
      return
    }
    clearDebounceTimer()
    debounceTimer = setTimeout(() => {
      debounceTimer = null
      void loadSummary({ silent: true })
    }, SSE_REFRESH_DEBOUNCE_MS)
  }

  const handleVisibilityChange = () => {
    if (!requestGate.isActive()) return
    if (document.hidden) {
      if (debounceTimer !== null || activeController !== null) {
        pendingRefreshOnVisible = true
      }
      clearDebounceTimer()
      abortActiveRequest()
      summaryLoading.value = false
      summaryRefreshing.value = false
      return
    }
    if (pendingRefreshOnVisible) {
      pendingRefreshOnVisible = false
      void loadSummary({ silent: summaryLoaded.value })
    }
  }

  useRealtimeEvent(
    'strm_sync_task_complete',
    scheduleInvalidationRefresh,
    scheduleInvalidationRefresh,
  )
  useRealtimeEvent('sync_task_updated', scheduleInvalidationRefresh)
  useRealtimeEvent('scraper_task_complete', scheduleInvalidationRefresh)
  useRealtimeEvent('upload_queue_status_changed', scheduleInvalidationRefresh)
  useRealtimeEvent('download_queue_status_changed', scheduleInvalidationRefresh)

  onMounted(() => {
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', handleVisibilityChange)
    }
    void loadSummary()
  })

  onActivated(() => {
    if (pendingRefreshOnVisible && (typeof document === 'undefined' || !document.hidden)) {
      pendingRefreshOnVisible = false
      void loadSummary({ silent: summaryLoaded.value })
    }
  })

  onDeactivated(() => {
    clearDebounceTimer()
    abortActiveRequest()
    summaryLoading.value = false
    summaryRefreshing.value = false
  })

  onBeforeUnmount(() => {
    if (typeof document !== 'undefined') {
      document.removeEventListener('visibilitychange', handleVisibilityChange)
    }
    clearDebounceTimer()
    abortActiveRequest()
    summaryLoading.value = false
    summaryRefreshing.value = false
  })

  return {
    summary,
    summaryLoading,
    summaryRefreshing,
    summaryLoaded,
    summaryError,
    loadSummary,
  }
}
