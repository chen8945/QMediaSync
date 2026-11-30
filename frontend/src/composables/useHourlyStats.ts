import { onMounted, ref } from 'vue'
import { fetchHourlyStats, type HourlyStatsData } from '@/api/dashboard'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
export type { HourlyStat, HourlyStatsData } from '@/api/dashboard'

export function useHourlyStats() {
  const http = useHttpClient()
  const hourlyStats = ref<HourlyStatsData | null>(null)
  const hourlyStatsLoading = ref(false)
  const hasLoaded = ref(false)
  const hourlyStatsRefreshing = ref(false)

  const loadHourlyStats = async () => {
    if (hourlyStatsRefreshing.value) return
    hourlyStatsRefreshing.value = true
    try {
      hourlyStatsLoading.value = !hasLoaded.value
      hourlyStats.value = await fetchHourlyStats(http)
      hasLoaded.value = true
    } catch (error) {
      const parsed = parseHttpError(error, { fallbackMessage: '加载每小时请求统计失败' })
      if (parsed.shouldNotify) console.error('加载每小时请求统计错误：', parsed.diagnostics)
      if (!hasLoaded.value) {
        hourlyStats.value = null
      }
    } finally {
      hourlyStatsLoading.value = false
      hourlyStatsRefreshing.value = false
    }
  }

  onMounted(() => {
    loadHourlyStats()
  })

  return {
    hourlyStats,
    hourlyStatsLoading,
    hourlyStatsRefreshing,
    loadHourlyStats,
  }
}
