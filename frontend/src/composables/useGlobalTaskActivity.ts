import { onBeforeUnmount, watch } from 'vue'
import { useRoute } from 'vue-router'
import { on as subscribeRealtime, realtimeConnectionState } from '@/composables/useRealtimeEvents'
import { useAuthStore } from '@/stores/auth'
import {
  clearActiveTaskTitleCount,
  isAuthIsolatedRoute,
  setActiveTaskTitleCount,
} from '@/utils/documentTitle'
import { registerGlobalTaskAuthClearHandler, useTaskToastPrefs } from '@/utils/taskToastPrefs'

const MAX_TRACKED_ACTIVE_TASKS = 64

const addBoundedKey = (set: Set<string>, key: string): void => {
  if (set.has(key)) return
  if (set.size >= MAX_TRACKED_ACTIVE_TASKS) {
    const oldest = set.values().next().value
    if (oldest !== undefined) {
      set.delete(oldest)
    }
  }
  set.add(key)
}

const toNormalizedId = (value: unknown): string | null => {
  if (typeof value === 'number') {
    return Number.isFinite(value) ? String(value) : null
  }
  if (typeof value === 'string') {
    const trimmed = value.trim()
    return trimmed ? trimmed : null
  }
  return null
}

const resolveTaskKey = (prefix: string, data: Record<string, unknown>): string => {
  const taskId = toNormalizedId(data.task_id)
  if (taskId) {
    return `${prefix}:${taskId}`
  }
  const syncId = toNormalizedId(data.sync_id)
  if (syncId) {
    return `${prefix}:sync:${syncId}`
  }
  return `${prefix}:default`
}

const resolveDirectoryOpKey = (data: Record<string, unknown>): string | null => {
  const opId = toNormalizedId(data.id)
  return opId ? `dir:${opId}` : null
}

/**
 * 订阅全局实时任务事件，在已认证且非隔离路由期间同步浏览器标签页活跃任务计数。
 */
export function useGlobalTaskActivity() {
  const route = useRoute()
  const authStore = useAuthStore()
  const { prefs: taskToastPrefs } = useTaskToastPrefs()

  const activeSyncTasks = new Set<string>()
  const activeScrapeTasks = new Set<string>()
  const activeDirectoryOps = new Set<string>()
  let uploadQueueRunning = false
  let downloadQueueRunning = false
  let unsubscribers: Array<() => void> = []

  const syncTitleCount = () => {
    const syncCount = activeSyncTasks.size
    const scrapeCount = activeScrapeTasks.size
    const dirOpCount = activeDirectoryOps.size
    const uploadCount = uploadQueueRunning ? 1 : 0
    const downloadCount = downloadQueueRunning ? 1 : 0
    const total = syncCount + scrapeCount + dirOpCount + uploadCount + downloadCount

    if (total === 0) {
      setActiveTaskTitleCount(0)
      return
    }

    const activeKinds = [
      syncCount > 0 ? '同步中' : '',
      scrapeCount > 0 ? '刮削中' : '',
      uploadCount > 0 ? '上传中' : '',
      downloadCount > 0 ? '下载中' : '',
      dirOpCount > 0 ? '处理中' : '',
    ].filter(Boolean)

    const label = activeKinds.length === 1 ? activeKinds[0] : '运行中'
    setActiveTaskTitleCount(total, label)
  }

  const clearTrackedTasks = () => {
    activeSyncTasks.clear()
    activeScrapeTasks.clear()
    activeDirectoryOps.clear()
    uploadQueueRunning = false
    downloadQueueRunning = false
    clearActiveTaskTitleCount()
  }

  const unsubscribeAll = () => {
    for (const unsubscribe of unsubscribers) {
      unsubscribe()
    }
    unsubscribers = []
  }

  const handleReconnect = () => {
    // 断线期间可能错过终态事件，重连后清空内存活跃计数以防标题长期滞留运行态。
    clearTrackedTasks()
  }

  const startSubscribing = () => {
    if (unsubscribers.length > 0) return

    unsubscribers = [
      subscribeRealtime(
        'strm_sync_task_start',
        (data) => {
          addBoundedKey(activeSyncTasks, resolveTaskKey('sync', data))
          syncTitleCount()
        },
        handleReconnect,
      ),
      subscribeRealtime('strm_sync_task_complete', (data) => {
        activeSyncTasks.delete(resolveTaskKey('sync', data))
        syncTitleCount()
      }),
      subscribeRealtime('scraper_task_start', (data) => {
        addBoundedKey(activeScrapeTasks, resolveTaskKey('scrape', data))
        syncTitleCount()
      }),
      subscribeRealtime('scraper_task_complete', (data) => {
        activeScrapeTasks.delete(resolveTaskKey('scrape', data))
        syncTitleCount()
      }),
      subscribeRealtime('directory_operation_changed', (data) => {
        const key = resolveDirectoryOpKey(data)
        if (!key) return
        if (data.status === 'pending' || data.status === 'running') {
          addBoundedKey(activeDirectoryOps, key)
          syncTitleCount()
        } else if (data.status === 'completed' || data.status === 'failed') {
          activeDirectoryOps.delete(key)
          syncTitleCount()
        }
      }),
      subscribeRealtime('upload_queue_status_changed', (data) => {
        if (typeof data.running !== 'boolean') return
        uploadQueueRunning = data.running
        syncTitleCount()
      }),
      subscribeRealtime('download_queue_status_changed', (data) => {
        if (typeof data.running !== 'boolean') return
        downloadQueueRunning = data.running
        syncTitleCount()
      }),
    ]
  }

  const shouldTrack = () =>
    authStore.isAuthenticated &&
    !isAuthIsolatedRoute(route.name) &&
    taskToastPrefs.value.showTabTaskTitle

  watch(
    shouldTrack,
    (active) => {
      if (active) {
        startSubscribing()
      } else {
        unsubscribeAll()
        clearTrackedTasks()
      }
    },
    { immediate: true },
  )

  watch(realtimeConnectionState, (state) => {
    // 断连或重连期间（含后台标签页延迟触发 onReconnect 场景）立即清零，防止标签标题长期卡在运行态。
    if (state === 'disconnected' || state === 'reconnecting') {
      clearTrackedTasks()
    }
  })

  const unregisterAuthClear = registerGlobalTaskAuthClearHandler(() => {
    unsubscribeAll()
    clearTrackedTasks()
  })

  onBeforeUnmount(() => {
    unregisterAuthClear()
    unsubscribeAll()
    clearTrackedTasks()
  })

  return {
    reset: clearTrackedTasks,
  }
}
