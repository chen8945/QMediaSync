<script setup lang="ts">
import { computed, ref } from 'vue'
import { fetchSyncRecords, type ApiSyncRecord } from '@/api/syncRecords'
import { fetchDownloadQueueStatus } from '@/api/downloadQueue'
import { fetchUploadQueueStatus } from '@/api/uploadQueue'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import { useRealtimeEvent } from '@/composables/useRealtimeEvents'
import { normalizeQueueStatusSnapshot, type QueueStatusSnapshot } from '@/utils/queueStatusUtils'
import { getSyncTaskStatusTagType, getSyncTaskStatusText } from '@/utils/syncTaskStatusUtils'
import { formatTime } from '@/utils/timeUtils'
import ConsoleEmpty from '@/components/console/ConsoleEmpty.vue'
import {
  fetchDirectoryUploadRuntimeStatuses,
  type DirectoryUploadRuntimeStatus,
} from '@/api/consoleOperations'

const http = useHttpClient()
const records = ref<ApiSyncRecord[]>([])
const total = ref(0)
const download = ref<QueueStatusSnapshot>(normalizeQueueStatusSnapshot(false))
const upload = ref<QueueStatusSnapshot>(normalizeQueueStatusSnapshot(false))
const monitorStatuses = ref<DirectoryUploadRuntimeStatus[]>([])
const loadError = ref('')
const loading = ref(false)
let loadGeneration = 0
let inFlight = false
let pendingLoad = false

const load = async () => {
  if (inFlight) {
    pendingLoad = true
    return
  }
  inFlight = true
  loading.value = true
  const generation = ++loadGeneration
  const failures: string[] = []
  try {
    const [recordsResult, downloadResult, uploadResult, monitorResult] = await Promise.allSettled([
      fetchSyncRecords(http, { page: 1, page_size: 20 }),
      fetchDownloadQueueStatus(http),
      fetchUploadQueueStatus(http),
      fetchDirectoryUploadRuntimeStatuses(http),
    ])
    if (generation !== loadGeneration) return
    if (recordsResult.status === 'fulfilled') {
      records.value = recordsResult.value?.records ?? []
      total.value = recordsResult.value?.total ?? 0
    } else {
      failures.push('同步记录')
      console.error('加载同步记录失败：', parseHttpError(recordsResult.reason).diagnostics)
    }
    if (downloadResult.status === 'fulfilled')
      download.value = normalizeQueueStatusSnapshot(downloadResult.value)
    else failures.push('下载队列')
    if (uploadResult.status === 'fulfilled')
      upload.value = normalizeQueueStatusSnapshot(uploadResult.value)
    else failures.push('上传队列')
    if (monitorResult.status === 'fulfilled') monitorStatuses.value = monitorResult.value
    else {
      failures.push('目录监控状态')
      console.error('加载目录监控状态失败：', parseHttpError(monitorResult.reason).diagnostics)
    }
    loadError.value = failures.length ? `${failures.join('、')}加载失败，请重试` : ''
  } finally {
    inFlight = false
    if (generation === loadGeneration) loading.value = false
    if (pendingLoad) {
      pendingLoad = false
      void load()
    }
  }
}

// 概览页订阅全局实时事件；重连后补一次快照，活动任务持续收敛。
const refresh = () => void load()
useRealtimeEvent('sync_task_created', refresh, refresh)
useRealtimeEvent('sync_task_updated', refresh)
useRealtimeEvent('sync_task_deleted', refresh)
useRealtimeEvent('strm_sync_task_start', refresh)
useRealtimeEvent('strm_sync_task_complete', refresh)
useRealtimeEvent('upload_queue_changed', refresh)
useRealtimeEvent('download_queue_changed', refresh)

void load()

const running = computed(() => download.value.processing + upload.value.processing)
const queued = computed(() => download.value.pending + upload.value.pending)
const failed = computed(() => download.value.failed + upload.value.failed)
// 状态文案与语义色统一取权威映射，避免概览页与同步记录页口径不一致。
const statusClassOfTag: Record<string, string> = {
  primary: 'running',
  success: 'done',
  danger: 'failed',
  warning: 'queued',
  info: 'idle',
}
const statusOf = (status: number) => ({
  label: getSyncTaskStatusText(status),
  cls: statusClassOfTag[getSyncTaskStatusTagType(status)] ?? 'idle',
})
</script>

<template>
  <div class="console-page-head">
    <div class="console-page-title">
      <h1>同步任务</h1>
      <p>查看同步记录、队列状态与执行进度</p>
    </div>
    <div class="console-actions">
      <button class="console-btn" type="button" :disabled="loading" @click="load">刷新</button
      ><RouterLink class="console-btn primary" to="/sync-directories">新建同步任务</RouterLink>
    </div>
  </div>

  <div v-if="loadError" class="console-alert-gap" role="alert">
    <el-alert :title="loadError" type="warning" :closable="false" show-icon />
  </div>

  <section class="console-stats">
    <div class="console-card console-stat">
      <div class="console-stat-k">同步任务</div>
      <div class="console-stat-v">{{ total }}</div>
      <div class="console-stat-s">已记录任务</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">运行中</div>
      <div class="console-stat-v">{{ running }}</div>
      <div class="console-stat-s">下载与上传队列</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">排队中</div>
      <div class="console-stat-v">{{ queued }}</div>
      <div class="console-stat-s">等待调度</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">失败</div>
      <div class="console-stat-v">{{ failed }}</div>
      <div class="console-stat-s">队列失败任务</div>
    </div>
  </section>

  <section class="console-mid-grid console-mid-grid--resource">
    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">任务队列</div>
          <div class="console-panel-sub">同步记录与实时状态</div>
        </div>
        <RouterLink class="console-link" to="/sync-records">查看全部 ›</RouterLink>
      </div>
      <div class="console-table-head console-cols-5b">
        <span>任务名称</span><span>状态</span><span>路径</span><span>时间</span
        ><span style="text-align: right">操作</span>
      </div>
      <ConsoleEmpty v-if="!records.length" text="暂无同步记录" />
      <div v-for="record in records" :key="record.id" class="console-table-row console-cols-5b">
        <div>
          <div class="console-cell-main">同步记录 #{{ record.id }}</div>
          <div class="console-cell-sub">
            新增 STRM {{ record.new_strm }} · 元数据 {{ record.new_meta }}
          </div>
        </div>
        <span class="console-status" :class="statusOf(record.status).cls">{{
          statusOf(record.status).label
        }}</span>
        <span class="console-mono">{{ record.local_path || record.remote_path || '—' }}</span>
        <span class="console-mono">{{
          record.finish_at ? formatTime(record.finish_at) : formatTime(record.created_at)
        }}</span>
        <RouterLink class="console-cell-action" :to="`/sync-records/${record.id}`">详情</RouterLink>
      </div>
    </div>

    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">队列概览</div>
          <div class="console-panel-sub">本地队列状态</div>
        </div>
      </div>
      <div class="console-side-block">
        <div class="console-mini-stat">
          <span>下载队列运行</span><b>{{ download.running ? '是' : '否' }}</b>
        </div>
        <div class="console-mini-stat">
          <span>下载处理中</span><b>{{ download.processing }}</b>
        </div>
        <div class="console-mini-stat">
          <span>下载等待</span><b>{{ download.pending }}</b>
        </div>
        <div class="console-mini-stat">
          <span>上传队列运行</span><b>{{ upload.running ? '是' : '否' }}</b>
        </div>
        <div class="console-mini-stat">
          <span>上传处理中</span><b>{{ upload.processing }}</b>
        </div>
        <div class="console-mini-stat">
          <span>上传等待</span><b>{{ upload.pending }}</b>
        </div>
      </div>
      <div class="console-side-block">
        <div class="console-side-title">
          <span>目录监控运行状态</span><b>{{ monitorStatuses.length }} 条</b>
        </div>
        <ConsoleEmpty v-if="!monitorStatuses.length" text="暂无运行中的目录监控" />
        <div v-for="item in monitorStatuses" :key="item.rule_id" class="console-mini-stat">
          <span>规则 #{{ item.rule_id }} · {{ item.actual_mode || item.configured_mode }}</span>
          <b>
            {{ item.last_scan_at ? formatTime(item.last_scan_at) : '未扫描' }}
            · 待处理 {{ item.pending_count }}
          </b>
        </div>
      </div>
      <div class="console-side-block">
        <RouterLink class="console-btn" to="/sync-directories">管理同步目录</RouterLink>
        <RouterLink class="console-btn" to="/settings/strm">STRM 设置</RouterLink>
      </div>
    </div>
  </section>

  <section class="console-card console-panel console-log-panel">
    <div class="console-panel-head">
      <div>
        <div class="console-panel-title">同步说明</div>
        <div class="console-panel-sub">当前控制台直接读取现有 API</div>
      </div>
    </div>
    <div class="console-empty">同步记录最多保留 7 天；队列状态来自本地服务实时快照。</div>
  </section>
</template>

<style scoped>
.console-side-block:has(.console-btn) {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}
</style>
