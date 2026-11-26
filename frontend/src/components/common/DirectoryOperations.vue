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
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { useHttpClient } from '@/http/client'
import { realtimeConnectionState, useRealtimeEvent } from '@/composables/useRealtimeEvents'
import {
  fetchDirectoryOperation,
  fetchDirectoryOperations,
  type DirectoryOperation,
} from '@/api/directoryOperations'
import { parseHttpError } from '@/http/errors'

const http = useHttpClient()
// 暂时隐藏入口和结果反馈，后台跟踪及目录刷新继续运行。
const showResults = false
const operations = ref<DirectoryOperation[]>([])
const error = ref('')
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
let timer: ReturnType<typeof setTimeout> | undefined
let request: AbortController | undefined
let stopped = false
let refreshAgain = false
const submissions = new Set<number>()
const submitted = (event: Event) => {
  submissions.add((event as CustomEvent<number>).detail)
  void refresh()
}

async function refresh() {
  if (stopped) return
  clearTimeout(timer)
  if (request) {
    refreshAgain = true
    return
  }
  request = new AbortController()
  const signal = request.signal
  let retry = true
  try {
    const next = await fetchDirectoryOperations(http, signal)
    if (stopped) return
    const tracked = new Set([
      ...submissions,
      ...operations.value
        .filter((operation) => !isTerminal(operation))
        .map((operation) => operation.id),
    ])
    const returned = new Set(next.map((operation) => operation.id))
    const missing = [...tracked].filter((id) => !returned.has(id))
    if (missing.length) {
      next.push(
        ...(await Promise.all(missing.map((id) => fetchDirectoryOperation(http, id, signal)))),
      )
    }
    if (stopped) return
    const previous = new Map(operations.value.map((operation) => [operation.id, operation.status]))
    let changed = false
    for (const operation of next) {
      const old = previous.get(operation.id)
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
    error.value = ''
    if (changed) window.dispatchEvent(new Event('directory-operation-completed'))
  } catch (failure) {
    const parsed = parseHttpError(failure, { fallbackMessage: '无法刷新目录操作，请重试' })
    if (parsed.shouldNotify && !stopped) error.value = parsed.message
    if (parsed.response?.status === 401 || parsed.response?.status === 403) retry = false
  } finally {
    request = undefined
    const again = refreshAgain
    refreshAgain = false
    if (!stopped && retry && (again || realtimeConnectionState.value !== 'connected')) {
      const delay = again ? 0 : pendingCount.value ? 2000 : 30000
      timer = setTimeout(() => void refresh(), delay)
    }
  }
}

useRealtimeEvent('directory_operation_changed', () => void refresh())
watch(realtimeConnectionState, () => void refresh())

onMounted(() => {
  window.addEventListener('directory-operation-submitted', submitted)
  void refresh()
})
onUnmounted(() => {
  stopped = true
  clearTimeout(timer)
  request?.abort()
  window.removeEventListener('directory-operation-submitted', submitted)
})
</script>

<style scoped>
.directory-operations {
  margin-bottom: 16px;
  padding: 12px;
  border: 1px solid var(--el-border-color);
  border-radius: 6px;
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
