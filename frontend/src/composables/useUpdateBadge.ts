import { computed, onBeforeUnmount, readonly, shallowRef, watch } from 'vue'
import { useRoute } from 'vue-router'
import {
  fetchUpdateStatus,
  isValidUpdateStatusSummary,
  type UpdateStatusSummary,
} from '@/api/update'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { on as subscribeRealtime } from '@/composables/useRealtimeEvents'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import { useAuthStore } from '@/stores/auth'
import { isAuthIsolatedRoute } from '@/utils/documentTitle'
import { registerGlobalTaskAuthClearHandler } from '@/utils/taskToastPrefs'

/** 浏览器从后台切回前台时允许发起一次轻量状态摘要检查的最小间隔（1 小时）。 */
export const UPDATE_BADGE_RESUME_CHECK_INTERVAL_MS = 60 * 60 * 1000

const updateStatusState = shallowRef<UpdateStatusSummary | null>(null)
let lastCheckAttemptAtMs = 0
let inFlightFetch: Promise<UpdateStatusSummary | null> | null = null
let fetchGeneration = 0

/** 捕获当前共享更新状态的代次，用于独立 HTTP 请求返回时校验是否已被更新的 SSE/外部状态超越。 */
export function captureUpdateStatusGeneration(): number {
  return fetchGeneration
}

/** 外部（如版本更新页完成手动检查后）同步最新更新状态摘要，保持菜单角标与页面一致。 */
export function syncUpdateStatusFromExternal(
  summary: UpdateStatusSummary | null,
  expectedGeneration?: number,
): boolean {
  if (expectedGeneration !== undefined && expectedGeneration !== fetchGeneration) {
    return false
  }
  if (summary) {
    // 推进请求代次，使更早发出但尚未返回的 /update/status HTTP 响应不再回写覆盖最新状态。
    fetchGeneration += 1
    lastCheckAttemptAtMs = Math.max(lastCheckAttemptAtMs, Date.now())
  }
  updateStatusState.value = summary
  return true
}

/** 清空共享更新状态摘要（登出或测试隔离时调用）。 */
export function resetUpdateBadgeState(): void {
  fetchGeneration += 1
  inFlightFetch = null
  lastCheckAttemptAtMs = 0
  updateStatusState.value = null
}

/** 只读消费当前全局版本更新摘要与菜单角标状态。 */
export function useUpdateBadgeState() {
  const hasUpdateBadge = computed(() => Boolean(updateStatusState.value?.has_update))
  return {
    updateStatus: readonly(updateStatusState),
    hasUpdateBadge,
    captureUpdateStatusGeneration,
    syncUpdateStatusFromExternal,
    resetUpdateBadgeState,
  }
}

/**
 * 在应用根壳层订阅版本更新状态：
 * 1. 已认证且非隔离路由时拉取一次轻量状态摘要；
 * 2. 订阅 SSE `update_status_changed` 实时更新角标；
 * 3. 在开启自动检查时，切回前台且距上次请求 >= 1 小时时低频补查一次，不启用前端轮询定时器。
 */
export function useUpdateBadge() {
  const route = useRoute()
  const authStore = useAuthStore()
  const http = useHttpClient()
  const gate = useActiveRequestGate()

  let unsubscribeSSE: (() => void) | null = null
  let listeningVisibility = false

  const isActiveContext = (): boolean =>
    authStore.isAuthenticated && !isAuthIsolatedRoute(route.name)

  const refreshUpdateStatus = (): Promise<UpdateStatusSummary | null> => {
    if (!gate.isActive() || !isActiveContext() || typeof http?.get !== 'function') {
      return Promise.resolve(null)
    }
    if (inFlightFetch) {
      return inFlightFetch
    }

    const requestGen = fetchGeneration
    const requestId = gate.next()
    lastCheckAttemptAtMs = Date.now()

    const pending = fetchUpdateStatus(http)
      .then((summary) => {
        if (requestGen !== fetchGeneration || !gate.isCurrent(requestId) || !isActiveContext()) {
          return null
        }
        updateStatusState.value = summary
        return summary
      })
      .catch((error: unknown) => {
        if (requestGen !== fetchGeneration || !gate.isCurrent(requestId) || !isActiveContext()) {
          return null
        }
        const parsed = parseHttpError(error, { fallbackMessage: '获取版本更新状态失败' })
        if (parsed.shouldNotify) {
          console.error('获取版本更新状态失败', parsed.diagnostics)
        }
        return null
      })
      .finally(() => {
        if (inFlightFetch === pending) {
          inFlightFetch = null
        }
      })

    inFlightFetch = pending
    return pending
  }

  const handleVisibilityChange = () => {
    if (typeof document === 'undefined' || document.visibilityState !== 'visible') {
      return
    }
    if (!gate.isActive() || !isActiveContext()) {
      return
    }
    if (updateStatusState.value?.auto_check_enabled === false) {
      return
    }
    if (
      lastCheckAttemptAtMs > 0 &&
      Date.now() - lastCheckAttemptAtMs < UPDATE_BADGE_RESUME_CHECK_INTERVAL_MS
    ) {
      return
    }
    void refreshUpdateStatus()
  }

  const startTracking = () => {
    if (!unsubscribeSSE) {
      unsubscribeSSE = subscribeRealtime(
        'update_status_changed',
        (data) => {
          if (!isActiveContext()) return
          if (isValidUpdateStatusSummary(data)) {
            syncUpdateStatusFromExternal(data)
          }
        },
        () => {
          if (gate.isActive() && isActiveContext()) {
            void refreshUpdateStatus()
          }
        },
      )
    }
    if (!listeningVisibility && typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', handleVisibilityChange)
      listeningVisibility = true
    }
    void refreshUpdateStatus()
  }

  const stopTracking = (clearState: boolean) => {
    if (unsubscribeSSE) {
      unsubscribeSSE()
      unsubscribeSSE = null
    }
    if (listeningVisibility && typeof document !== 'undefined') {
      document.removeEventListener('visibilitychange', handleVisibilityChange)
      listeningVisibility = false
    }
    gate.invalidate()
    if (clearState) {
      resetUpdateBadgeState()
    }
  }

  watch(
    isActiveContext,
    (active) => {
      if (active) {
        startTracking()
      } else {
        stopTracking(true)
      }
    },
    { immediate: true },
  )

  const unregisterAuthClear = registerGlobalTaskAuthClearHandler(() => {
    stopTracking(true)
  })

  onBeforeUnmount(() => {
    unregisterAuthClear()
    stopTracking(false)
  })

  return {
    ...useUpdateBadgeState(),
    refreshUpdateStatus,
  }
}
