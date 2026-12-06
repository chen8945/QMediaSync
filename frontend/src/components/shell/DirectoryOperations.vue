<template>
  <details v-if="operations.length || error" :hidden="!showResults" class="directory-operations">
    <summary>
      目录操作<span v-if="pendingCount">（处理中 {{ pendingCount }} 项）</span>
      <span v-if="failedCount">（失败 {{ failedCount }} 项）</span>
    </summary>
    <p v-if="error" role="alert">{{ error }} <el-button link @click="refresh">重试</el-button></p>
    <p v-if="pendingCount">已提交的操作会在后台继续处理，关闭页面不会取消。</p>
    <ul>
      <li v-for="operation in operations" :key="operation.id">
        <strong>{{ titles[operation.kind] || '目录操作' }}</strong>
        <span v-if="operation.target_id"> #{{ operation.target_id }}</span>
        <span> · {{ statuses[operation.status] }}</span>
        <p v-if="isTerminal(operation)">{{ operation.result.message }}</p>
        <p v-for="warning in operation.result.warnings" :key="warning">{{ warning }}</p>
        <p v-for="(field, index) in operation.result.field_errors" :key="index">
          {{ field.message }}
        </p>
      </li>
    </ul>
  </details>
</template>

<script setup lang="ts">
import { computed, inject, onMounted, onUnmounted, ref, watch } from 'vue'
import { routeLocationKey } from 'vue-router'
import { ElMessage } from 'element-plus'
import { useHttpClient } from '@/http/client'
import { on as subscribeRealtime, realtimeConnectionState } from '@/composables/useRealtimeEvents'
import {
  emitDirectoryOperationCompleted,
  onDirectoryOperationSubmitted,
} from '@/composables/useDirectoryOperationsBus'
import {
  fetchDirectoryOperation,
  fetchDirectoryOperations,
  type DirectoryOperation,
} from '@/api/directoryOperations'
import { parseHttpError } from '@/http/errors'

const DIRECTORY_ROUTE_NAMES = new Set([
  'sync-directories',
  'sync-directory-add',
  'sync-directory-edit',
  'scrape-pathes',
  'scrape-path-add',
  'scrape-path-edit',
])

const http = useHttpClient()
const route = inject(routeLocationKey, null)
// 暂时隐藏入口和结果反馈，后台跟踪及目录刷新继续运行。
const showResults = false
const operations = ref<DirectoryOperation[]>([])
const error = ref('')
const trackedSubmissionCount = ref(0)
const titles: Record<string, string> = {
  sync_save: '保存同步目录',
  sync_delete: '删除同步目录',
  directory_scan: '目录监控扫描',
  scrape_save: '保存刮削目录',
  scrape_delete: '删除刮削目录',
  sync_toggle: '更新同步定时开关',
  scrape_toggle: '更新刮削定时开关',
}
const statuses = {
  pending: '等待处理',
  running: '正在处理',
  completed: '已完成',
  failed: '处理失败',
}
const isTerminal = (operation: DirectoryOperation) =>
  operation.status === 'completed' || operation.status === 'failed'
const pendingCount = computed(
  () => operations.value.filter((operation) => !isTerminal(operation)).length,
)
const failedCount = computed(
  () => operations.value.filter((operation) => operation.status === 'failed').length,
)
const isDirectoryRoute = computed(() => {
  const routeName = route?.name
  return typeof routeName === 'string' && DIRECTORY_ROUTE_NAMES.has(routeName)
})
const hasTrackedWork = computed(() => pendingCount.value > 0 || trackedSubmissionCount.value > 0)
const shouldTrack = computed(() => isDirectoryRoute.value || hasTrackedWork.value)

let timer: ReturnType<typeof setTimeout> | undefined
let request: AbortController | undefined
let stopped = false
let refreshAgain = false
let trackingActive = false
let unsubscribeRealtime: (() => void) | null = null
let unsubscribeSubmitted: (() => void) | null = null
const submissions = new Set<number>()

const isDocumentHidden = () => typeof document !== 'undefined' && document.hidden

function clearTimer() {
  clearTimeout(timer)
  timer = undefined
}

function handleRealtimeEvent() {
  if (stopped || !shouldTrack.value || isDocumentHidden()) return
  void refresh()
}

function startTracking(triggerRefresh = true) {
  if (stopped || trackingActive) return
  trackingActive = true
  // 仅在目录相关路由或存在未终态/刚提交操作时订阅全局 SSE，避免静态设置页无谓常驻连接。
  unsubscribeRealtime = subscribeRealtime('directory_operation_changed', handleRealtimeEvent)
  if (triggerRefresh && !isDocumentHidden()) {
    void refresh()
  }
}

function stopTracking() {
  if (!trackingActive) return
  trackingActive = false
  clearTimer()
  refreshAgain = false
  request?.abort()
  request = undefined
  error.value = ''
  unsubscribeRealtime?.()
  unsubscribeRealtime = null
}

const submitted = (operationId: number) => {
  if (stopped) return
  submissions.add(operationId)
  trackedSubmissionCount.value = submissions.size
  if (!trackingActive) {
    startTracking(false)
  }
  if (!isDocumentHidden()) {
    void refresh()
  }
}

async function refresh() {
  if (stopped || !shouldTrack.value) return
  clearTimer()
  if (request) {
    refreshAgain = true
    return
  }
  const controller = new AbortController()
  request = controller
  const signal = controller.signal
  let retry = true
  let hadTransientFailure = false
  try {
    const next = [...(await fetchDirectoryOperations(http, signal))]
    if (stopped || !trackingActive || request !== controller) return
    const previousOperations = new Map(
      operations.value.map((operation) => [operation.id, operation]),
    )
    const tracked = new Set([
      ...submissions,
      ...operations.value
        .filter((operation) => !isTerminal(operation))
        .map((operation) => operation.id),
    ])
    const returned = new Set(next.map((operation) => operation.id))
    const missing = [...tracked].filter((id) => !returned.has(id))
    let firstMissingFailure: ReturnType<typeof parseHttpError> | null = null
    if (missing.length) {
      const settled = await Promise.allSettled(
        missing.map((id) => fetchDirectoryOperation(http, id, signal)),
      )
      if (stopped || !trackingActive || request !== controller) return
      for (let index = 0; index < settled.length; index += 1) {
        const result = settled[index]!
        const id = missing[index]!
        if (result.status === 'fulfilled') {
          next.push(result.value)
          continue
        }
        const parsed = parseHttpError(result.reason, {
          fallbackMessage: '无法刷新目录操作，请重试',
        })
        // 后端清理记录或重建库后单条查询返回 404，剔除失效 ID 避免整批追踪永久卡死。
        if (parsed.kind === 'not-found' || parsed.response?.status === 404) {
          submissions.delete(id)
          continue
        }
        const existing = previousOperations.get(id)
        if (existing && !isTerminal(existing)) {
          next.push(existing)
        }
        if (parsed.response?.status === 401 || parsed.response?.status === 403) {
          retry = false
        } else if (parsed.shouldNotify) {
          hadTransientFailure = true
        }
        if (!firstMissingFailure && parsed.shouldNotify) {
          firstMissingFailure = parsed
        }
      }
    }
    if (stopped || !trackingActive || request !== controller) return
    let changed = false
    for (const operation of next) {
      const old = previousOperations.get(operation.id)?.status
      if (
        isTerminal(operation) &&
        ((old && old !== operation.status) || submissions.has(operation.id))
      ) {
        submissions.delete(operation.id)
        changed = true
        if (showResults) {
          const message = [operation.result.message, ...(operation.result.warnings ?? [])].join(
            '；',
          )
          if (operation.status === 'failed') ElMessage.error(message)
          else if (operation.result.warnings?.length) ElMessage.warning(message)
          else ElMessage.success(message)
        }
      }
    }
    operations.value = next
    trackedSubmissionCount.value = submissions.size
    error.value = firstMissingFailure ? firstMissingFailure.message : ''
    if (changed) emitDirectoryOperationCompleted()
  } catch (failure) {
    if (request !== controller) return
    const parsed = parseHttpError(failure, { fallbackMessage: '无法刷新目录操作，请重试' })
    if (parsed.shouldNotify && !stopped && trackingActive) error.value = parsed.message
    if (parsed.response?.status === 401 || parsed.response?.status === 403) {
      retry = false
    } else if (parsed.shouldNotify) {
      hadTransientFailure = true
    }
  } finally {
    if (request !== controller) return
    request = undefined
    const again = refreshAgain
    refreshAgain = false
    if (!stopped) {
      if (!shouldTrack.value) {
        stopTracking()
      } else if (
        retry &&
        !isDocumentHidden() &&
        (again ||
          realtimeConnectionState.value !== 'connected' ||
          (hasTrackedWork.value && hadTransientFailure))
      ) {
        const delay = again ? 0 : hasTrackedWork.value ? 2000 : 30000
        timer = setTimeout(() => void refresh(), delay)
      }
    }
  }
}

function handleVisibilityChange() {
  if (stopped) return
  if (isDocumentHidden()) {
    clearTimer()
    return
  }
  if (shouldTrack.value) {
    if (!trackingActive) {
      startTracking(true)
    } else {
      void refresh()
    }
  }
}

watch(shouldTrack, (active) => {
  if (stopped) return
  if (active) {
    startTracking(true)
  } else {
    stopTracking()
  }
})

watch(realtimeConnectionState, (next, prev) => {
  if (stopped || !trackingActive || !shouldTrack.value || isDocumentHidden()) return
  if (next === 'connected' && prev !== 'connected') {
    void refresh()
    return
  }
  if (prev === 'connected' && (next === 'reconnecting' || next === 'disconnected')) {
    void refresh()
    return
  }
  if (next === 'disconnected' && !request && !timer) {
    void refresh()
  }
})

onMounted(() => {
  unsubscribeSubmitted = onDirectoryOperationSubmitted(submitted)
  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', handleVisibilityChange)
  }
  if (shouldTrack.value) {
    startTracking(true)
  }
})
onUnmounted(() => {
  stopped = true
  stopTracking()
  unsubscribeSubmitted?.()
  unsubscribeSubmitted = null
  if (typeof document !== 'undefined') {
    document.removeEventListener('visibilitychange', handleVisibilityChange)
  }
})
</script>

<style scoped>
.directory-operations {
  margin-bottom: 16px;
  padding: 12px;
  border: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
  border-radius: var(--qms-radius-control, 10px);
}
summary {
  cursor: pointer;
}
ul {
  max-height: 280px;
  overflow-y: auto;
  padding-left: 24px;
}
li {
  margin: 12px 0;
}
p {
  margin: 6px 0;
  overflow-wrap: anywhere;
}
</style>
