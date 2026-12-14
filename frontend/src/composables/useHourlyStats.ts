import { onActivated, onBeforeUnmount, onDeactivated, onMounted, ref } from 'vue'
import {
  fetchDailyRequestStats,
  fetchHourlyStats,
  type DailyStatsData,
  type HourlyStatsData,
} from '@/api/dashboard'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'

export type { DailyStat, DailyStatsData, HourlyStat, HourlyStatsData } from '@/api/dashboard'

export type RequestStatsRange = '24h' | '7d'

const DAILY_STATS_RANGE_DAYS = 7

export function useHourlyStats() {
  const http = useHttpClient()
  const requestGate = useActiveRequestGate()
  const range = ref<RequestStatsRange>('24h')
  const hourlyStats = ref<HourlyStatsData | null>(null)
  const dailyStats = ref<DailyStatsData | null>(null)
  const hourlyStatsLoading = ref(false)
  const hourlyStatsRefreshing = ref(false)
  const hasLoadedByRange: Record<RequestStatsRange, boolean> = {
    '24h': false,
    '7d': false,
  }
  let activeController: AbortController | null = null
  let pendingVisibleRefresh = false

  const abortActiveRequest = () => {
    if (activeController) {
      activeController.abort()
      activeController = null
    }
  }

  const loadHourlyStats = async (options?: { force?: boolean }) => {
    if (!requestGate.isActive()) return
    if (typeof document !== 'undefined' && document.hidden) {
      pendingVisibleRefresh = true
      return
    }
    if (hourlyStatsRefreshing.value && !options?.force) return

    abortActiveRequest()
    const targetRange = range.value
    const requestId = requestGate.next()
    const controller = new AbortController()
    activeController = controller

    hourlyStatsRefreshing.value = true
    hourlyStatsLoading.value = !hasLoadedByRange[targetRange]
    try {
      if (targetRange === '24h') {
        const result = await fetchHourlyStats(http, controller.signal)
        if (!requestGate.isCurrent(requestId)) return
        hourlyStats.value = result
        hasLoadedByRange['24h'] = true
      } else {
        const result = await fetchDailyRequestStats(http, DAILY_STATS_RANGE_DAYS, controller.signal)
        if (!requestGate.isCurrent(requestId)) return
        dailyStats.value = result
        hasLoadedByRange['7d'] = true
      }
    } catch (error) {
      if (!requestGate.isCurrent(requestId)) return
      const fallbackMessage =
        targetRange === '24h' ? '加载每小时请求统计失败' : '加载每日请求统计失败'
      const logPrefix =
        targetRange === '24h' ? '加载每小时请求统计错误：' : '加载每日请求统计错误：'
      const parsed = parseHttpError(error, { fallbackMessage })
      if (parsed.shouldNotify) console.error(logPrefix, parsed.diagnostics)
      if (!hasLoadedByRange[targetRange]) {
        if (targetRange === '24h') {
          hourlyStats.value = null
        } else {
          dailyStats.value = null
        }
      }
    } finally {
      if (activeController === controller) {
        activeController = null
      }
      if (requestGate.isCurrent(requestId)) {
        hourlyStatsLoading.value = false
        hourlyStatsRefreshing.value = false
      }
    }
  }

  const setRange = (nextRange: RequestStatsRange) => {
    if (range.value === nextRange) return
    range.value = nextRange
    pendingVisibleRefresh = false
    void loadHourlyStats({ force: true })
  }

  const handleVisibilityChange = () => {
    if (!requestGate.isActive()) return
    if (document.hidden) {
      if (activeController !== null) {
        pendingVisibleRefresh = true
      }
      abortActiveRequest()
      hourlyStatsLoading.value = false
      hourlyStatsRefreshing.value = false
      return
    }
    if (pendingVisibleRefresh) {
      pendingVisibleRefresh = false
      void loadHourlyStats({ force: true })
    }
  }

  onMounted(() => {
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', handleVisibilityChange)
    }
    void loadHourlyStats()
  })

  onActivated(() => {
    if (pendingVisibleRefresh && (typeof document === 'undefined' || !document.hidden)) {
      pendingVisibleRefresh = false
      void loadHourlyStats({ force: true })
    }
  })

  onDeactivated(() => {
    abortActiveRequest()
    hourlyStatsLoading.value = false
    hourlyStatsRefreshing.value = false
  })

  onBeforeUnmount(() => {
    if (typeof document !== 'undefined') {
      document.removeEventListener('visibilitychange', handleVisibilityChange)
    }
    abortActiveRequest()
    hourlyStatsLoading.value = false
    hourlyStatsRefreshing.value = false
  })

  return {
    range,
    hourlyStats,
    dailyStats,
    hourlyStatsLoading,
    hourlyStatsRefreshing,
    loadHourlyStats,
    setRange,
  }
}
