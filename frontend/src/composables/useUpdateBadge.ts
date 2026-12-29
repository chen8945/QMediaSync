import type { AxiosInstance } from 'axios'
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

export interface RefreshUpdateStatusOptions {
  /** 为 true 时作废已有在途请求并发起新一轮拉取（用于手动检查更新或保存设置后）。 */
  force?: boolean
  /** 响应落库前校验调用方上下文是否仍然有效。 */
  isActive?: () => boolean
  /** 失败日志文案覆盖。 */
  fallbackMessage?: string
  /** 公共错误文案映射覆盖。 */
  publicMessages?: Readonly<Record<string, string>>
}

const updateStatusState = shallowRef<UpdateStatusSummary | null>(null)
let lastCheckAttemptAtMs = 0
let inFlightFetch: Promise<UpdateStatusSummary | null> | null = null
let inFlightChecks: Array<() => boolean> | null = null
let fetchGeneration = 0

function commitUpdateStatus(summary: UpdateStatusSummary | null): void {
  fetchGeneration += 1
  if (summary) {
    lastCheckAttemptAtMs = Math.max(lastCheckAttemptAtMs, Date.now())
  }
  updateStatusState.value = summary
}

/** 外部（如 SSE `update_status_changed` 推送）同步最新更新状态摘要，保持菜单角标与页面一致。 */
export function syncUpdateStatusFromExternal(summary: UpdateStatusSummary | null): boolean {
  commitUpdateStatus(summary)
  return true
}

/**
 * 唯一共享的 `/update/status` 刷新入口：
 * 统一管理单飞去重、请求代次与写入，防止根壳与版本更新页并发/乱序响应互相覆盖。
 */
export function refreshSharedUpdateStatus(
  http: AxiosInstance | null | undefined,
  options: RefreshUpdateStatusOptions = {},
): Promise<UpdateStatusSummary | null> {
  if (typeof http?.get !== 'function') {
    return Promise.resolve(null)
  }
  const callerActive = options.isActive ?? (() => true)
  if (!callerActive()) {
    return Promise.resolve(null)
  }
  if (!options.force && inFlightFetch) {
    inFlightChecks?.push(callerActive)
    return inFlightFetch
  }
  if (options.force) {
    fetchGeneration += 1
  }

  const requestGen = fetchGeneration
  const checks = [callerActive]
  lastCheckAttemptAtMs = Date.now()

  const pending = fetchUpdateStatus(http)
    .then((summary) => {
      if (requestGen !== fetchGeneration || !checks.some((check) => check())) {
        return null
      }
      commitUpdateStatus(summary)
      return summary
    })
    .catch((error: unknown) => {
      if (requestGen !== fetchGeneration || !checks.some((check) => check())) {
        return null
      }
      const parsed = parseHttpError(error, {
        fallbackMessage: options.fallbackMessage ?? '获取版本更新状态失败',
        publicMessages: options.publicMessages,
      })
      if (parsed.shouldNotify) {
        console.error(options.fallbackMessage ?? '获取版本更新状态失败', parsed.diagnostics)
      }
      return null
    })
    .finally(() => {
      if (inFlightFetch === pending) {
        inFlightFetch = null
        inFlightChecks = null
      }
    })

  inFlightFetch = pending
  inFlightChecks = checks
  return pending
}

/** 清空共享更新状态摘要（登出或测试隔离时调用）。 */
export function resetUpdateBadgeState(): void {
  fetchGeneration += 1
  inFlightFetch = null
  inFlightChecks = null
  lastCheckAttemptAtMs = 0
  updateStatusState.value = null
}

/** 只读消费当前全局版本更新摘要与菜单角标状态。 */
export function useUpdateBadgeState() {
  const hasUpdateBadge = computed(() => Boolean(updateStatusState.value?.has_update))
  return {
    updateStatus: readonly(updateStatusState),
    hasUpdateBadge,
    refreshUpdateStatus: refreshSharedUpdateStatus,
    syncUpdateStatusFromExternal,
    resetUpdateBadgeState,
  }
}

/**
 * 在应用根壳层订阅版本更新状态：
 * 1. 已认证且非隔离路由时拉取一次轻量状态摘要；
 * 2. 订阅 SSE `update_status_changed` 实时更新角标；
 * 3. 在支持在线更新且开启自动检查时，切回前台且距上次请求 >= 1 小时低频补查一次，不启用前端轮询定时器。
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
    if (!gate.isActive() || !isActiveContext()) {
      return Promise.resolve(null)
    }
    return refreshSharedUpdateStatus(http, {
      isActive: () => gate.isActive() && isActiveContext(),
    })
  }

  const handleVisibilityChange = () => {
    if (typeof document === 'undefined' || document.visibilityState !== 'visible') {
      return
    }
    if (!gate.isActive() || !isActiveContext()) {
      return
    }
    // 飞牛等不支持在线更新的环境或已关闭自动检查时，不再重复切回前台补查。
    if (
      updateStatusState.value?.online_update_supported === false ||
      updateStatusState.value?.auto_check_enabled === false
    ) {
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
          if (
            gate.isActive() &&
            isActiveContext() &&
            updateStatusState.value?.online_update_supported !== false
          ) {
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
