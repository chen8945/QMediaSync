import { onBeforeUnmount, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { on as subscribeRealtime, type RealtimeEventType } from '@/composables/useRealtimeEvents'
import { useAuthStore } from '@/stores/auth'
import { isAuthIsolatedRoute } from '@/utils/documentTitle'
import type { TaskResultNotificationPayload } from '@/utils/taskResultNotifier'
import { registerGlobalTaskAuthClearHandler, useTaskToastPrefs } from '@/utils/taskToastPrefs'

export const TASK_TOAST_COALESCE_WINDOW_MS = 3000
export const TASK_TOAST_MAX_BUCKETS = 64
export const TASK_TOAST_MAX_DEDUP_KEYS_PER_BUCKET = 64

export type TaskToastKind = 'sync' | 'scrape' | 'directory_op' | 'upload' | 'download'
export type TaskToastOutcome = 'failure' | 'success'

export interface ClassifiedTaskResultEvent {
  kind: TaskToastKind
  outcome: TaskToastOutcome
  label: string
  route: string
  dedupKey?: string
}

export type TaskToastNotifier = (
  payload: TaskResultNotificationPayload,
) => unknown | Promise<unknown>

export type TaskResultNotifierModule = {
  showTaskResultNotification: TaskToastNotifier
}

export interface UseTaskResultToastsOptions {
  coalesceWindowMs?: number
  maxBuckets?: number
  notifier?: TaskToastNotifier
  loadNotifier?: () => Promise<TaskResultNotifierModule>
}

interface CoalesceBucket {
  kind: TaskToastKind
  outcome: TaskToastOutcome
  label: string
  route: string
  count: number
  seenKeys: Set<string>
  timer: ReturnType<typeof setTimeout>
}

const SYNC_STATUS_COMPLETED = 2
const SYNC_STATUS_FAILED = 3
const SYNC_STATUS_PARTIAL = 4
const SYNC_STATUS_INCOMPLETE = 5
const SYNC_STATUS_CANCELLED = 6

const TRANSFER_STATUS_COMPLETED = 2
const TRANSFER_STATUS_FAILED = 3

const toOptionalKey = (value: unknown): string | undefined => {
  if (typeof value === 'number' && Number.isFinite(value)) return String(value)
  if (typeof value === 'string' && value.trim()) return value.trim()
  return undefined
}

/**
 * 将后端全局 SSE 终态事件载荷规范化为可合并提示的任务结果描述；非终态或取消事件返回 null。
 */
export function classifyTerminalTaskEvent(
  eventType: RealtimeEventType,
  data: Record<string, unknown>,
): ClassifiedTaskResultEvent | null {
  if (eventType === 'strm_sync_task_complete') {
    const status = typeof data.status === 'number' ? data.status : undefined
    const success = typeof data.success === 'boolean' ? data.success : undefined
    const dedupId = toOptionalKey(data.sync_id) ?? toOptionalKey(data.task_id)
    const dedupKey = dedupId ? `sync:${dedupId}` : undefined

    if (status === SYNC_STATUS_CANCELLED) {
      return null
    }
    if (status === SYNC_STATUS_FAILED) {
      return {
        kind: 'sync',
        outcome: 'failure',
        label: '同步任务',
        route: '/sync-records?status=failed',
        dedupKey,
      }
    }
    if (status === SYNC_STATUS_PARTIAL || status === SYNC_STATUS_INCOMPLETE) {
      return {
        kind: 'sync',
        outcome: 'failure',
        label: '同步任务',
        route: '/sync-records?status=warning',
        dedupKey,
      }
    }
    if (success === false) {
      return {
        kind: 'sync',
        outcome: 'failure',
        label: '同步任务',
        route: '/sync-records?status=failed',
        dedupKey,
      }
    }
    if (status === SYNC_STATUS_COMPLETED || success === true) {
      return {
        kind: 'sync',
        outcome: 'success',
        label: '同步任务',
        route: '/sync-records?status=completed',
        dedupKey,
      }
    }
    return null
  }

  if (eventType === 'scraper_task_complete') {
    if (typeof data.success !== 'boolean') return null
    const dedupId = toOptionalKey(data.task_id)
    const dedupKey = dedupId ? `scrape:${dedupId}` : undefined
    if (!data.success) {
      return {
        kind: 'scrape',
        outcome: 'failure',
        label: '刮削任务',
        route: '/scrape-records?status=failed',
        dedupKey,
      }
    }
    return {
      kind: 'scrape',
      outcome: 'success',
      label: '刮削任务',
      route: '/scrape-records',
      dedupKey,
    }
  }

  if (eventType === 'directory_operation_changed') {
    const dedupId = toOptionalKey(data.id)
    const dedupKey = dedupId ? `dirop:${dedupId}` : undefined
    if (data.status === 'failed') {
      return {
        kind: 'directory_op',
        outcome: 'failure',
        label: '目录操作',
        route: '/sync-directories',
        dedupKey,
      }
    }
    if (data.status === 'completed') {
      return {
        kind: 'directory_op',
        outcome: 'success',
        label: '目录操作',
        route: '/sync-directories',
        dedupKey,
      }
    }
    return null
  }

  if (eventType === 'upload_queue_changed' || eventType === 'download_queue_changed') {
    if (data.reason !== 'status_changed') return null
    const taskId = toOptionalKey(data.task_id)
    if (!taskId || typeof data.status !== 'number') return null

    const isUpload = eventType === 'upload_queue_changed'
    const kind: TaskToastKind = isUpload ? 'upload' : 'download'
    const label = isUpload ? '上传任务' : '下载任务'
    const baseRoute = isUpload ? '/upload-queue' : '/download-queue'
    const dedupKey = `${kind}:${taskId}`

    if (data.status === TRANSFER_STATUS_FAILED) {
      return {
        kind,
        outcome: 'failure',
        label,
        route: `${baseRoute}?status=failed`,
        dedupKey,
      }
    }
    if (data.status === TRANSFER_STATUS_COMPLETED) {
      return {
        kind,
        outcome: 'success',
        label,
        route: `${baseRoute}?status=completed`,
        dedupKey,
      }
    }
    return null
  }

  return null
}

let lazyNotifierLoader: Promise<TaskResultNotifierModule> | null = null

const loadDefaultNotifier = (): Promise<TaskResultNotifierModule> => {
  if (!lazyNotifierLoader) {
    lazyNotifierLoader = import('@/utils/taskResultNotifier').catch((error: unknown) => {
      lazyNotifierLoader = null
      throw error
    })
  }
  return lazyNotifierLoader
}

const TERMINAL_EVENT_TYPES: readonly RealtimeEventType[] = [
  'strm_sync_task_complete',
  'scraper_task_complete',
  'directory_operation_changed',
  'upload_queue_changed',
  'download_queue_changed',
]

/**
 * 订阅全局后台任务终态事件，按 3 秒合并窗口在右上角展示轻提示并支持跳转到对应记录页。
 * 仅在已认证且非认证隔离路由时生效，严禁将任何事件历史写入 Web Storage。
 */
export function useTaskResultToasts(options: UseTaskResultToastsOptions = {}) {
  const route = useRoute()
  const router = useRouter()
  const authStore = useAuthStore()
  const { prefs } = useTaskToastPrefs()

  const coalesceWindowMs = options.coalesceWindowMs ?? TASK_TOAST_COALESCE_WINDOW_MS
  const maxBuckets = Math.max(1, options.maxBuckets ?? TASK_TOAST_MAX_BUCKETS)

  const buckets = new Map<string, CoalesceBucket>()
  let unsubscribers: Array<() => void> = []
  let disposed = false
  let sessionGeneration = 0

  const isEnabled = () => !disposed && authStore.isAuthenticated && !isAuthIsolatedRoute(route.name)

  const isOutcomeAllowed = (outcome: TaskToastOutcome) =>
    outcome === 'failure' ? prefs.value.onFailure : prefs.value.onSuccess

  const clearBuckets = () => {
    sessionGeneration += 1
    for (const bucket of buckets.values()) {
      clearTimeout(bucket.timer)
    }
    buckets.clear()
  }

  const unsubscribeAll = () => {
    for (const unsubscribe of unsubscribers) {
      unsubscribe()
    }
    unsubscribers = []
  }

  const dispatchNotification = async (
    payload: TaskResultNotificationPayload,
    outcome: TaskToastOutcome,
    generation: number,
  ) => {
    try {
      if (options.notifier) {
        await options.notifier(payload)
        return
      }
      const loader = options.loadNotifier ?? loadDefaultNotifier
      const mod = await loader()
      if (generation !== sessionGeneration || !isEnabled() || !isOutcomeAllowed(outcome)) {
        return
      }
      await mod.showTaskResultNotification(payload)
    } catch {
      // 通知分包懒加载或展示异常时静默吞错，防止触发未处理 Promise 拒绝。
    }
  }

  const flushBucket = (bucketKey: string) => {
    const bucket = buckets.get(bucketKey)
    if (!bucket) return
    clearTimeout(bucket.timer)
    buckets.delete(bucketKey)

    if (!isEnabled() || !isOutcomeAllowed(bucket.outcome)) return

    const outcomeText = bucket.outcome === 'failure' ? '失败' : '已完成'
    const title = bucket.outcome === 'failure' ? '后台任务异常' : '后台任务完成'
    const message =
      bucket.count > 1
        ? `${bucket.count} 个${bucket.label}${outcomeText}`
        : `${bucket.label}${outcomeText}`

    const generation = sessionGeneration
    void dispatchNotification(
      {
        title,
        message,
        outcome: bucket.outcome,
        actionLabel: '查看',
        onAction: () => {
          if (generation !== sessionGeneration || !isEnabled()) return
          void router.push(bucket.route)
        },
      },
      bucket.outcome,
      generation,
    )
  }

  const enqueueEvent = (eventType: RealtimeEventType, data: Record<string, unknown>) => {
    if (!isEnabled()) return

    const classified = classifyTerminalTaskEvent(eventType, data)
    if (!classified || !isOutcomeAllowed(classified.outcome)) return

    const bucketKey = `${classified.kind}:${classified.outcome}:${classified.route}`
    const existing = buckets.get(bucketKey)
    if (existing) {
      if (classified.dedupKey) {
        if (existing.seenKeys.has(classified.dedupKey)) return
        if (existing.seenKeys.size < TASK_TOAST_MAX_DEDUP_KEYS_PER_BUCKET) {
          existing.seenKeys.add(classified.dedupKey)
        }
      }
      existing.count += 1
      return
    }

    if (buckets.size >= maxBuckets) {
      const oldestKey = buckets.keys().next().value
      if (oldestKey !== undefined) {
        const oldest = buckets.get(oldestKey)
        if (oldest) clearTimeout(oldest.timer)
        buckets.delete(oldestKey)
      }
    }

    const seenKeys = new Set<string>()
    if (classified.dedupKey) {
      seenKeys.add(classified.dedupKey)
    }

    const timer = setTimeout(() => flushBucket(bucketKey), coalesceWindowMs)
    buckets.set(bucketKey, {
      kind: classified.kind,
      outcome: classified.outcome,
      label: classified.label,
      route: classified.route,
      count: 1,
      seenKeys,
      timer,
    })
  }

  const startSubscribing = () => {
    if (unsubscribers.length > 0) return
    unsubscribers = TERMINAL_EVENT_TYPES.map((eventType) =>
      subscribeRealtime(eventType, (data) => enqueueEvent(eventType, data)),
    )
  }

  watch(
    isEnabled,
    (active) => {
      if (active) {
        startSubscribing()
      } else {
        unsubscribeAll()
        clearBuckets()
      }
    },
    { immediate: true },
  )

  const unregisterAuthClear = registerGlobalTaskAuthClearHandler(() => {
    unsubscribeAll()
    clearBuckets()
  })

  onBeforeUnmount(() => {
    disposed = true
    unregisterAuthClear()
    unsubscribeAll()
    clearBuckets()
  })

  return {
    clearPending: clearBuckets,
    getPendingBucketCount: () => buckets.size,
  }
}
