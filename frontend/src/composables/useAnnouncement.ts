import { onMounted, ref } from 'vue'
import { fetchAnnouncements, type Announcement } from '@/api/dashboard'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'

export type { Announcement } from '@/api/dashboard'

// 后端公告拉取总超时为 20s（含 10s 直连首包预算与内置加速节点回退），前端放宽至 22s 避免回退成功前提前掐断。
const ANNOUNCEMENT_FETCH_TIMEOUT_MS = 22_000

export function useAnnouncement() {
  const http = useHttpClient()
  const announcementList = ref<Announcement[]>([])
  const announcementLoading = ref(false)

  const loadAnnouncements = async () => {
    try {
      announcementLoading.value = true
      announcementList.value = await fetchAnnouncements(http, {
        timeout: ANNOUNCEMENT_FETCH_TIMEOUT_MS,
      })
    } catch (error) {
      const parsed = parseHttpError(error, { fallbackMessage: '加载公告列表失败' })
      if (parsed.shouldNotify) console.error('加载公告列表错误：', parsed.diagnostics)
      announcementList.value = []
    } finally {
      announcementLoading.value = false
    }
  }

  onMounted(() => {
    loadAnnouncements()
  })

  return {
    announcementList,
    announcementLoading,
    loadAnnouncements,
  }
}
