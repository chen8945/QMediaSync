<script setup lang="ts">
import { computed, inject, onMounted, ref } from 'vue'
import { Bell, Check, Refresh } from '@element-plus/icons-vue'

import { SERVER_URL } from '@/const'
import { listAccounts, type CloudAccount } from '@/api/accounts'
import { fetchSyncRecords, type ApiSyncRecord, type SyncRecordsPage } from '@/api/syncRecords'
import { fetchSyncPaths } from '@/api/syncPaths'
import { fetchDownloadQueueStatus } from '@/api/downloadQueue'
import { fetchUploadQueueStatus } from '@/api/uploadQueue'
import { fetchLogSnapshot } from '@/api/logs'
import type { HourlyStatsData, QueueStats } from '@/api/dashboard'
import { unwrapResponse } from '@/api/response'
import type { APIResponse } from '@/api/types'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import { normalizeQueueStatusSnapshot, type QueueStatusSnapshot } from '@/utils/queueStatusUtils'
import { formatTime } from '@/utils/timeUtils'
import { consoleQueueStatsKey } from '@/components/console/context'
import ConsoleEmpty from '@/components/console/ConsoleEmpty.vue'
import ConsoleLogPreview from '@/components/console/ConsoleLogPreview.vue'
import ConsolePageHeader from '@/components/console/ConsolePageHeader.vue'
import ConsoleStats from '@/components/console/ConsoleStats.vue'
import ConsoleStatus from '@/components/console/ConsoleStatus.vue'
import type { ConsoleStatItem, ConsoleStatusType } from '@/components/console/types'
import {
  countMounts,
  countRunningTasks,
  countTodayCompleted,
  isStatsCapped,
} from '@/utils/consoleStats'

const http = useHttpClient()
const queueStats = inject(consoleQueueStatsKey, ref<QueueStats | null>(null))

const STAT_PAGE_SIZE = 100
const STAT_MAX_PAGES = 20

const accounts = ref<CloudAccount[]>([])
const localMountCount = ref(0)
const syncTotal = ref(0)
const syncRecords = ref<ApiSyncRecord[]>([])
const statsRecords = ref<ApiSyncRecord[]>([])
const statsCapped = ref(false)
const downloadStatus = ref<QueueStatusSnapshot>(normalizeQueueStatusSnapshot(false))
const uploadStatus = ref<QueueStatusSnapshot>(normalizeQueueStatusSnapshot(false))
const logs = ref<{ level: string; time: string; scope: string; message: string }[]>([])
const hourlyData = ref<HourlyStatsData | null>(null)
const chartRange = ref<'24h' | '7d'>('24h')

const numberFormat = new Intl.NumberFormat('zh-CN')
const startOfToday = () => {
  const now = new Date()
  return new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime() / 1000
}

const loadTrend = async () => {
  try {
    const params =
      chartRange.value === '7d'
        ? {
            start_date: formatDateOffset(-6),
            end_date: formatDateOffset(0),
          }
        : undefined
    const response = await http.get<APIResponse<HourlyStatsData | null>>(
      `${SERVER_URL}/115/stats/hourly`,
      { params },
    )
    hourlyData.value = unwrapResponse(response).data
  } catch (error) {
    const parsed = parseHttpError(error, { fallbackMessage: '加载请求趋势失败' })
    if (parsed.shouldNotify) console.error('加载请求趋势错误：', parsed.diagnostics)
  }
}

const formatDateOffset = (days: number) => {
  const date = new Date()
  date.setDate(date.getDate() + days)
  const month = `${date.getMonth() + 1}`.padStart(2, '0')
  const day = `${date.getDate()}`.padStart(2, '0')
  return `${date.getFullYear()}-${month}-${day}`
}

const loadSyncStats = async (firstPage: SyncRecordsPage) => {
  statsRecords.value = firstPage.records ?? []
  statsCapped.value = false

  const total = firstPage.total ?? 0
  const maxPages = Math.min(STAT_MAX_PAGES, Math.ceil(total / STAT_PAGE_SIZE))
  for (let page = 2; page <= maxPages; page += 1) {
    const response = await fetchSyncRecords(http, { page, page_size: STAT_PAGE_SIZE })
    statsRecords.value = [...statsRecords.value, ...(response.records ?? [])]
  }
  statsCapped.value = isStatsCapped(maxPages, STAT_MAX_PAGES) && total > statsRecords.value.length
}

const loadOverview = async () => {
  statsCapped.value = false
  const results = await Promise.allSettled([
    listAccounts(http),
    fetchSyncPaths(http, { page: 1, page_size: 1, source_type: 'local' }),
    fetchSyncRecords(http, { page: 1, page_size: STAT_PAGE_SIZE }),
    fetchDownloadQueueStatus(http),
    fetchUploadQueueStatus(http),
    fetchLogSnapshot('app.log', -1, 8),
    loadTrend(),
  ])

  const [accountsResult, pathsResult, recordsResult, downloadResult, uploadResult, logResult] =
    results
  if (accountsResult.status === 'fulfilled') accounts.value = accountsResult.value
  if (pathsResult.status === 'fulfilled') localMountCount.value = pathsResult.value.total
  if (recordsResult.status === 'fulfilled' && recordsResult.value) {
    syncTotal.value = recordsResult.value.total ?? 0
    syncRecords.value = recordsResult.value.records ?? []
    try {
      await loadSyncStats(recordsResult.value)
    } catch {
      // 翻页失败时保留已读取的记录，并明确标记为下限，避免把部分数据当成精确值。
      statsCapped.value = true
    }
  }
  if (downloadResult.status === 'fulfilled') {
    downloadStatus.value = normalizeQueueStatusSnapshot(downloadResult.value)
  }
  if (uploadResult.status === 'fulfilled') {
    uploadStatus.value = normalizeQueueStatusSnapshot(uploadResult.value)
  }
  if (logResult.status === 'fulfilled') {
    logs.value = logResult.value.entries.slice(-3).map((entry) => {
      const match = entry.message.match(/^\[([^\]]+)\]\s*([^:]+):\s*(.*)$/)
      return {
        level: entry.level,
        time: entry.timestamp.slice(11, 23) || entry.timestamp,
        scope: match?.[2] || 'app',
        message: match?.[3] || entry.message,
      }
    })
  }
}

onMounted(() => {
  void loadOverview()
})

const mountsCount = computed(() => countMounts(accounts.value.length, localMountCount.value))
const runningCount = computed(() =>
  countRunningTasks(
    statsRecords.value,
    downloadStatus.value.processing,
    uploadStatus.value.processing,
  ),
)
const queuedCount = computed(() => downloadStatus.value.pending + uploadStatus.value.pending)
const failedCount = computed(() => downloadStatus.value.failed + uploadStatus.value.failed)
const todayCompleted = computed(() => countTodayCompleted(statsRecords.value, startOfToday()))

const statsItems = computed<ConsoleStatItem[]>(() => [
  {
    label: '挂载源',
    value: numberFormat.format(mountsCount.value),
    hint: '云账号 + 本地目录 · API 实时',
    trend: true,
  },
  {
    label: '同步任务',
    value: numberFormat.format(syncTotal.value),
    hint: `已记录同步 · ${queuedCount.value} 个排队`,
  },
  {
    label: '运行中',
    value: numberFormat.format(runningCount.value),
    hint: '同步 + 下载/上传处理中',
  },
  {
    label: '今日完成',
    value: numberFormat.format(todayCompleted.value),
    prefix: statsCapped.value ? '≥' : '',
    hint: statsCapped.value ? '翻页上限内 · 可能偏低' : '今日记录',
  },
])

const statusOf = (status: number): { label: string; cls: ConsoleStatusType } => {
  if (status === 1) return { label: '运行中', cls: 'running' }
  if (status === 2) return { label: '已完成', cls: 'done' }
  if (status === 3 || status === 4) return { label: '失败', cls: 'failed' }
  if (status === 0) return { label: '排队中', cls: 'queued' }
  return { label: '空闲', cls: 'idle' }
}

const recentTasks = computed(() => syncRecords.value.slice(0, 4))

const chartPoints = computed(() => {
  const list = hourlyData.value?.hourly_stats ?? []
  if (!list.length) return []
  const values = list.map((item) => Math.max(0, Number(item.total_requests) || 0))
  const durations = list.map((item) => Math.max(0, Math.round(parseFloat(item.avg_duration) || 0)))
  const maxRequests = Math.max(1, ...values)
  const maxDuration = Math.max(1, ...durations)
  const step = 800 / Math.max(1, list.length - 1)
  return list.map((item, index) => ({
    time: formatTime(item.hour_ts).slice(-5),
    requests: values[index] ?? 0,
    throttled: Math.max(0, Number(item.throttled_requests) || 0),
    duration: durations[index] ?? 0,
    x: index * step,
    y: 82 - ((values[index] ?? 0) / maxRequests) * 60,
    durationY: 86 - ((durations[index] ?? 0) / maxDuration) * 12,
  }))
})

const linePath = computed(() =>
  chartPoints.value.map((point, index) => `${index ? 'L' : 'M'}${point.x},${point.y}`).join(' '),
)
const areaPath = computed(() =>
  chartPoints.value.length ? `${linePath.value} L800,100 L0,100 Z` : '',
)
const durationPath = computed(() =>
  chartPoints.value
    .map((point, index) => `${index ? 'L' : 'M'}${point.x},${point.durationY}`)
    .join(' '),
)
const peakPoint = computed(() => {
  if (!chartPoints.value.length) return null
  return chartPoints.value.reduce((best, point) => (point.requests > best.requests ? point : best))
})
const totalRequests = computed(() => hourlyData.value?.total_requests ?? 0)
const totalThrottled = computed(() => hourlyData.value?.total_throttled ?? 0)

const setChartRange = (range: '24h' | '7d') => {
  if (chartRange.value === range) return
  chartRange.value = range
  void loadTrend()
}
</script>

<template>
  <ConsolePageHeader title="仪表盘" description="实时掌握媒体同步、115 接口状态与刮削任务运行情况">
    <template #actions>
      <button class="console-btn" type="button" @click="loadOverview">
        <component :is="Refresh" />刷新
      </button>
      <RouterLink class="console-btn primary" to="/sync-directories">
        <component :is="Refresh" />同步任务
      </RouterLink>
    </template>
  </ConsolePageHeader>

  <ConsoleStats :items="statsItems" />

  <div class="console-monitor-grid">
    <section class="console-card console-monitor-card">
      <div class="console-mini-head">
        <div class="console-mini-title">
          115 接口监控
          <ConsoleStatus
            :type="queueStats?.is_throttled ? 'queued' : 'running'"
            :label="queueStats?.is_throttled ? '限流中' : '正常'"
          />
        </div>
        <span class="console-note">统计可能有延迟</span>
      </div>
      <div class="console-monitor-body">
        <div class="console-metrics">
          <div>
            <div class="console-metric-k">QPS</div>
            <div class="console-metric-v">{{ queueStats?.qps_count ?? '—' }}</div>
          </div>
          <div>
            <div class="console-metric-k">QPM</div>
            <div class="console-metric-v">{{ queueStats?.qpm_count ?? '—' }}</div>
          </div>
          <div>
            <div class="console-metric-k">QPH</div>
            <div class="console-metric-v">
              {{ numberFormat.format(queueStats?.qph_count ?? 0) }}
            </div>
          </div>
          <div>
            <div class="console-metric-k">平均响应</div>
            <div class="console-metric-v">
              {{ queueStats?.avg_response_time_ms ?? '—' }}<small>ms</small>
            </div>
          </div>
          <div>
            <div class="console-metric-k">限流次数</div>
            <div class="console-metric-v">{{ queueStats?.throttled_count ?? '—' }}</div>
          </div>
          <div>
            <div class="console-metric-k">累计请求</div>
            <div class="console-metric-v">
              {{ numberFormat.format(queueStats?.total_requests ?? 0) }}
            </div>
          </div>
        </div>
      </div>
    </section>

    <section class="console-card console-trend-card">
      <div class="console-mini-head">
        <div class="console-mini-title">请求趋势</div>
        <div class="console-chart-tabs">
          <button
            type="button"
            class="console-chart-tab"
            :class="{ active: chartRange === '24h' }"
            @click="setChartRange('24h')"
          >
            24 小时
          </button>
          <button
            type="button"
            class="console-chart-tab"
            :class="{ active: chartRange === '7d' }"
            @click="setChartRange('7d')"
          >
            7 天
          </button>
        </div>
      </div>
      <div class="console-trend-body">
        <div class="console-legend">
          <span><i class="req" />请求数</span>
          <span><i class="thr" />限流次数</span>
          <span><i class="dur" />平均响应</span>
        </div>
        <div class="console-chart-wrap">
          <svg
            v-if="chartPoints.length"
            viewBox="0 0 800 100"
            preserveAspectRatio="none"
            aria-label="115 接口请求趋势"
          >
            <defs>
              <linearGradient id="consoleAreaGradient" x1="0" y1="0" x2="0" y2="1">
                <stop offset="0%" stop-color="var(--c-accent)" stop-opacity="0.3" />
                <stop offset="100%" stop-color="var(--c-accent)" stop-opacity="0" />
              </linearGradient>
            </defs>
            <line class="console-chart-grid" x1="0" y1="22" x2="800" y2="22" />
            <line class="console-chart-grid" x1="0" y1="52" x2="800" y2="52" />
            <line class="console-chart-grid" x1="0" y1="82" x2="800" y2="82" />
            <path class="console-chart-area" :d="areaPath" />
            <path class="console-chart-line" :d="linePath" />
            <path class="console-chart-duration" :d="durationPath" />
            <g
              v-for="point in chartPoints.filter((item) => item.throttled > 0)"
              :key="`thr-${point.time}`"
            >
              <rect
                class="console-chart-bar"
                :x="Math.max(0, point.x - 4)"
                y="92"
                width="8"
                height="8"
                rx="2"
              />
            </g>
            <g v-if="peakPoint">
              <circle :cx="peakPoint.x" :cy="peakPoint.y" r="3" fill="var(--c-accent)" />
              <text class="console-chart-peak" x="8" y="12">
                峰值 {{ numberFormat.format(peakPoint.requests) }}/h · {{ peakPoint.time }}
              </text>
            </g>
            <text class="console-chart-axis" x="0" y="99">00:00</text>
            <text class="console-chart-axis" x="392" y="99">12:00</text>
            <text class="console-chart-axis" x="752" y="99">24:00</text>
          </svg>
          <div v-else class="console-note" style="padding-top: 30px">暂无请求趋势数据</div>
        </div>
        <div class="console-chart-foot">
          <span
            >总请求 <b>{{ numberFormat.format(totalRequests) }}</b></span
          >
          <span
            >限流 <b>{{ numberFormat.format(totalThrottled) }} 次</b></span
          >
          <span
            >队列 <b>{{ queuedCount }} 个等待</b></span
          >
        </div>
      </div>
    </section>
  </div>

  <section class="console-mid-grid console-mid-grid--dashboard">
    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">正在执行的任务</div>
          <div class="console-panel-sub">同步记录与队列状态</div>
        </div>
        <RouterLink class="console-link" to="/sync-records">查看全部任务 ›</RouterLink>
      </div>
      <div class="console-task-list">
        <ConsoleEmpty v-if="!recentTasks.length" text="暂无同步记录" />
        <div v-for="record in recentTasks" :key="record.id" class="console-task-row">
          <div>
            <div class="console-task-name">
              {{ record.local_path || record.remote_path || `同步记录 #${record.id}` }}
            </div>
            <div class="console-task-path">
              {{ record.remote_path || '本地目录' }} · 新增
              {{ record.new_strm + record.new_meta + record.new_upload }} 项
            </div>
          </div>
          <ConsoleStatus
            :type="statusOf(record.status).cls"
            :label="statusOf(record.status).label"
          />
          <div>
            <div class="console-progress-track">
              <div
                class="console-progress-fill"
                :class="
                  statusOf(record.status).cls === 'failed'
                    ? 'red'
                    : statusOf(record.status).cls === 'done'
                      ? 'green'
                      : ''
                "
                :style="{
                  width:
                    record.status === 2
                      ? '100%'
                      : record.status === 3 || record.status === 4
                        ? '31%'
                        : '12%',
                }"
              />
            </div>
            <div class="console-progress-meta">
              <b>{{
                record.status === 2
                  ? '100%'
                  : record.status === 3 || record.status === 4
                    ? '31%'
                    : '12%'
              }}</b>
              <span>{{ numberFormat.format(record.total) }} 个文件</span>
            </div>
          </div>
          <div class="console-task-speed">
            <strong>{{ record.status === 2 ? '已完成' : statusOf(record.status).label }}</strong>
            {{ record.finish_at ? formatTime(record.finish_at) : '进行中' }}
          </div>
        </div>
      </div>
      <div class="console-task-footer">
        <span class="console-footer-label">状态标识</span>
        <ConsoleStatus type="running" />
        <ConsoleStatus type="queued" />
        <ConsoleStatus type="failed" />
        <ConsoleStatus type="idle" />
        <ConsoleStatus type="done" />
        <span class="console-footer-divider">队列</span>
        <span class="console-queue-metric"
          ><i class="g" />运行中<b>{{ runningCount }}</b></span
        >
        <span class="console-queue-metric"
          ><i class="y" />排队中<b>{{ queuedCount }}</b></span
        >
        <span class="console-queue-metric"
          ><i class="r" />失败<b>{{ failedCount }}</b></span
        >
      </div>
    </div>

    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">最近活动</div>
          <div class="console-panel-sub">同步记录与操作事件</div>
        </div>
        <RouterLink class="console-link" to="/sync-records">全部 ›</RouterLink>
      </div>
      <div class="console-activity">
        <ConsoleEmpty v-if="!syncRecords.length" text="暂无活动记录" />
        <div
          v-for="record in syncRecords.slice(0, 5)"
          :key="`act-${record.id}`"
          class="console-activity-item"
        >
          <div
            class="console-activity-icon"
            :class="
              statusOf(record.status).cls === 'failed'
                ? 'red'
                : statusOf(record.status).cls === 'done'
                  ? 'green'
                  : 'cyan'
            "
          >
            <component
              :is="
                statusOf(record.status).cls === 'failed'
                  ? Bell
                  : statusOf(record.status).cls === 'done'
                    ? Check
                    : Refresh
              "
            />
          </div>
          <div>
            <div class="console-activity-text">
              <b>{{ statusOf(record.status).label }}</b> · {{ record.local_path || '同步任务' }}
            </div>
            <div class="console-activity-time">
              {{ formatTime(record.created_at) }} · 新增 {{ record.new_strm }} 个 STRM
            </div>
          </div>
        </div>
      </div>
    </div>
  </section>

  <ConsoleLogPreview title="实时日志预览" :entries="logs">
    <template #actions>
      <div class="console-filter-chips">
        <span class="console-filter-chip active">全部</span>
        <span class="console-filter-chip">信息</span>
        <span class="console-filter-chip">警告</span>
        <span class="console-filter-chip">错误</span>
      </div>
    </template>
  </ConsoleLogPreview>
</template>
