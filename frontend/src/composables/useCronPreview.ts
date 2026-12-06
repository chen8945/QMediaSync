import type { AxiosInstance } from 'axios'
import {
  onBeforeUnmount,
  onDeactivated,
  ref,
  toValue,
  unref,
  watch,
  type MaybeRef,
  type MaybeRefOrGetter,
  type Ref,
} from 'vue'
import { fetchCronTimes, systemSettingsPublicMessages } from '@/api/systemSettings'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { parseHttpError, type ParsedHttpError } from '@/http/errors'

export interface UseCronPreviewOptions {
  /** HTTP 客户端实例；仅接受普通值或 Ref，避免把可调用实例误当 getter 执行。 */
  http: MaybeRef<AxiosInstance>
  /** 待预览的 Cron 表达式来源。 */
  expression: MaybeRefOrGetter<string>
  /**
   * 是否允许查询 Cron 预览（例如首次配置加载完成前或定时开关关闭时为 `false`）。
   * 变为 `false` 时立即失效在途请求、清理防抖定时器并重置状态；默认为 `true`。
   */
  enabled?: MaybeRefOrGetter<boolean>
  /**
   * 表达式或启用状态变化时的防抖延迟（毫秒）。
   * 大于 0 时自动防抖查询；未传或 <= 0 时仅同步清空旧结果，由调用方在失焦等时机显式调用 `refresh()`。
   */
  debounceMs?: number
  /** 请求 `fetchCronTimes` 前是否裁剪表达式首尾空白，默认 `true`。 */
  trim?: boolean
  /** 请求失败解析时的默认回退提示文案，默认 `'获取 Cron 执行时间失败'`。 */
  fallbackMessage?: string
  /** 请求失败解析时的公共消息改写表，默认 `systemSettingsPublicMessages`。 */
  publicMessages?: Readonly<Record<string, string>>
  /**
   * 自定义错误处理回调（例如调用 `notifyHttpError` 弹出消息提示）；
   * 未提供时，在 `parsed.shouldNotify` 为真时记录 `console.error` 并写入 `cronError`。
   */
  onError?: (error: unknown, parsed: ParsedHttpError) => void
}

export interface UseCronPreviewReturn {
  cronTimes: Ref<(string | number)[]>
  cronTimesLoading: Ref<boolean>
  cronError: Ref<string>
  refresh: () => Promise<void>
  reset: () => void
}

const DEFAULT_CRON_ERROR_FALLBACK = '获取 Cron 执行时间失败'

/**
 * 管理 Cron 下次执行时间预览的防抖、请求代次隔离、错误解析与生命周期清理。
 */
export function useCronPreview(options: UseCronPreviewOptions): UseCronPreviewReturn {
  const gate = useActiveRequestGate()
  const cronTimes = ref<(string | number)[]>([])
  const cronTimesLoading = ref(false)
  const cronError = ref('')

  const debounceMs = options.debounceMs ?? 0
  const shouldTrim = options.trim ?? true
  const fallbackMessage = options.fallbackMessage ?? DEFAULT_CRON_ERROR_FALLBACK
  const publicMessages = options.publicMessages ?? systemSettingsPublicMessages

  let debounceTimer: ReturnType<typeof setTimeout> | undefined

  const readExpression = (): string => toValue(options.expression) ?? ''
  const readEnabled = (): boolean =>
    options.enabled === undefined ? true : Boolean(toValue(options.enabled))

  const clearDebounceTimer = () => {
    if (debounceTimer !== undefined) {
      clearTimeout(debounceTimer)
      debounceTimer = undefined
    }
  }

  const reset = () => {
    clearDebounceTimer()
    gate.invalidate()
    cronTimes.value = []
    cronError.value = ''
    cronTimesLoading.value = false
  }

  const refresh = async () => {
    clearDebounceTimer()
    if (!gate.isActive()) return

    const rawExpression = readExpression()
    const trimmedExpression = rawExpression.trim()
    if (!readEnabled() || !trimmedExpression) {
      gate.invalidate()
      cronTimes.value = []
      cronError.value = ''
      cronTimesLoading.value = false
      return
    }

    const requestId = gate.next()
    cronError.value = ''
    cronTimesLoading.value = true

    try {
      const param = shouldTrim ? trimmedExpression : rawExpression
      const times = await fetchCronTimes(unref(options.http), param)
      if (!gate.isCurrent(requestId)) return
      cronTimes.value = times
    } catch (error) {
      if (!gate.isCurrent(requestId)) return
      cronTimes.value = []
      const parsed = parseHttpError(error, {
        fallbackMessage,
        publicMessages,
      })
      if (options.onError) {
        options.onError(error, parsed)
      } else if (parsed.shouldNotify) {
        console.error(fallbackMessage, parsed.diagnostics)
        cronError.value = parsed.message
      }
    } finally {
      if (gate.isCurrent(requestId)) {
        cronTimesLoading.value = false
      }
    }
  }

  const scheduleDebounce = () => {
    clearDebounceTimer()
    if (!gate.isActive() || !readEnabled() || debounceMs <= 0 || !readExpression().trim()) return
    debounceTimer = setTimeout(() => {
      debounceTimer = undefined
      void refresh()
    }, debounceMs)
  }

  watch(
    readExpression,
    (next) => {
      reset()
      if (gate.isActive() && readEnabled() && debounceMs > 0 && next.trim()) {
        scheduleDebounce()
      }
    },
    { flush: 'sync' },
  )

  if (options.enabled !== undefined) {
    watch(
      readEnabled,
      (next) => {
        if (!next) {
          reset()
          return
        }
        if (gate.isActive() && debounceMs > 0 && readExpression().trim()) {
          scheduleDebounce()
        }
      },
      { flush: 'sync' },
    )
  }

  onDeactivated(() => {
    clearDebounceTimer()
    cronTimesLoading.value = false
  })

  onBeforeUnmount(() => {
    clearDebounceTimer()
    cronTimesLoading.value = false
  })

  return {
    cronTimes,
    cronTimesLoading,
    cronError,
    refresh,
    reset,
  }
}
