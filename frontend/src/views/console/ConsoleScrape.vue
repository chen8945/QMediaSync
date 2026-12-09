<script setup lang="ts">
import { computed, ref } from 'vue'
import { fetchScrapeRecords, type ScrapeRecord } from '@/api/scrapeRecords'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import { useRealtimeEvent } from '@/composables/useRealtimeEvents'
import { formatTime } from '@/utils/timeUtils'
import ConsoleEmpty from '@/components/console/ConsoleEmpty.vue'

const http = useHttpClient()
const records = ref<ScrapeRecord[]>([])
const total = ref(0)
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
  try {
    const data = await fetchScrapeRecords(http, { page: 1, pageSize: 20 })
    if (generation !== loadGeneration) return
    records.value = data?.list ?? []
    total.value = data?.total ?? 0
    loadError.value = ''
  } catch (error) {
    if (generation !== loadGeneration) return
    console.error('加载刮削记录失败：', parseHttpError(error).diagnostics)
    loadError.value = '刮削记录加载失败，请重试'
  } finally {
    inFlight = false
    if (generation === loadGeneration) loading.value = false
    if (pendingLoad) {
      pendingLoad = false
      void load()
    }
  }
}

const refresh = () => void load()
useRealtimeEvent('scraper_task_start', refresh, refresh)
useRealtimeEvent('scraper_task_complete', refresh)
useRealtimeEvent('scraper_item_complete', refresh)

void load()

const statusOf = (status: ScrapeRecord['status']) => {
  if (status === 'scraping' || status === 'renaming') return { label: '运行中', cls: 'running' }
  if (status === 'scraped' || status === 'renamed') return { label: '已完成', cls: 'done' }
  if (status === 'scrape_failed' || status === 'rename_failed')
    return { label: '失败', cls: 'failed' }
  if (status === 'scanned') return { label: '排队中', cls: 'queued' }
  return { label: '空闲', cls: 'idle' }
}
const runningCount = computed(
  () => records.value.filter((item) => statusOf(item.status).cls === 'running').length,
)
const doneCount = computed(
  () => records.value.filter((item) => statusOf(item.status).cls === 'done').length,
)
const failedCount = computed(
  () => records.value.filter((item) => statusOf(item.status).cls === 'failed').length,
)
const typeCounts = computed(() => {
  const counts = { movie: 0, tvshow: 0, other: 0 }
  records.value.forEach((item) => {
    if (item.type in counts) counts[item.type] += 1
  })
  return counts
})
const maxType = computed(() => Math.max(1, ...Object.values(typeCounts.value)))
</script>

<template>
  <div class="console-page-head">
    <div class="console-page-title">
      <h1>刮削任务</h1>
      <p>管理影视元数据刮削、命名模板与匹配结果</p>
    </div>
    <div class="console-actions">
      <button class="console-btn" type="button" :disabled="loading" @click="load">刷新</button
      ><RouterLink class="console-btn primary" to="/scrape-pathes">新建刮削任务</RouterLink>
    </div>
  </div>

  <div v-if="loadError" class="console-alert-gap" role="alert">
    <el-alert :title="loadError" type="warning" :closable="false" show-icon />
  </div>

  <section class="console-stats">
    <div class="console-card console-stat">
      <div class="console-stat-k">刮削任务</div>
      <div class="console-stat-v">{{ total }}</div>
      <div class="console-stat-s">记录总数</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">正在刮削</div>
      <div class="console-stat-v">{{ runningCount }}</div>
      <div class="console-stat-s">当前页统计</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">已匹配</div>
      <div class="console-stat-v">{{ doneCount }}</div>
      <div class="console-stat-s">当前页统计</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">未匹配</div>
      <div class="console-stat-v">{{ failedCount }}</div>
      <div class="console-stat-s">需要人工确认</div>
    </div>
  </section>

  <section class="console-mid-grid console-mid-grid--resource">
    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">刮削队列</div>
          <div class="console-panel-sub">媒体项匹配状态</div>
        </div>
        <RouterLink class="console-link" to="/scrape-records">查看全部 ›</RouterLink>
      </div>
      <div class="console-table-head console-cols-5b">
        <span>媒体项</span><span>状态</span><span>类型</span><span>时间</span
        ><span style="text-align: right">操作</span>
      </div>
      <ConsoleEmpty v-if="!records.length" text="暂无刮削记录" />
      <div v-for="record in records" :key="record.id" class="console-table-row console-cols-5b">
        <div>
          <div class="console-cell-main">
            {{ record.media_name || record.original_name || record.file_name }}
          </div>
          <div class="console-cell-sub">
            {{ record.path }}{{ record.year ? ` · ${record.year}` : '' }}
          </div>
        </div>
        <span class="console-status" :class="statusOf(record.status).cls">{{
          statusOf(record.status).label
        }}</span>
        <span class="console-mono">{{ record.type }}</span>
        <span class="console-mono">{{ formatTime(record.updated_at || record.created_at) }}</span>
        <RouterLink
          class="console-cell-action"
          :to="{
            path: '/scrape-records',
            query: {
              name: record.media_name || record.original_name || record.file_name || '',
            },
          }"
          >定位</RouterLink
        >
      </div>
    </div>

    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">媒体类型分布</div>
          <div class="console-panel-sub">当前页统计</div>
        </div>
      </div>
      <div class="console-side-block">
        <div class="console-dist-row">
          <span class="console-dist-name">电影</span
          ><span class="console-dist-bar"
            ><i :style="{ width: `${(typeCounts.movie / maxType) * 100}%` }" /></span
          ><span class="console-dist-val">{{ typeCounts.movie }}</span>
        </div>
        <div class="console-dist-row">
          <span class="console-dist-name">剧集</span
          ><span class="console-dist-bar"
            ><i :style="{ width: `${(typeCounts.tvshow / maxType) * 100}%` }" /></span
          ><span class="console-dist-val">{{ typeCounts.tvshow }}</span>
        </div>
        <div class="console-dist-row">
          <span class="console-dist-name">其他</span
          ><span class="console-dist-bar"
            ><i :style="{ width: `${(typeCounts.other / maxType) * 100}%` }" /></span
          ><span class="console-dist-val">{{ typeCounts.other }}</span>
        </div>
      </div>
      <div class="console-side-block">
        <div class="console-mini-stat">
          <span>运行中</span><b>{{ runningCount }}</b>
        </div>
        <div class="console-mini-stat">
          <span>已完成</span><b>{{ doneCount }}</b>
        </div>
        <div class="console-mini-stat">
          <span>失败</span><b>{{ failedCount }}</b>
        </div>
        <div class="console-mini-stat">
          <span>排队中</span><b>{{ records.length - runningCount - doneCount - failedCount }}</b>
        </div>
      </div>
      <div class="console-side-block">
        <RouterLink class="console-btn" to="/settings/tmdb">数据源配置</RouterLink>
      </div>
    </div>
  </section>

  <section class="console-card console-panel console-log-panel">
    <div class="console-panel-head">
      <div>
        <div class="console-panel-title">失败原因</div>
        <div class="console-panel-sub">当前页失败记录</div>
      </div>
    </div>
    <ConsoleEmpty v-if="!failedCount" text="当前页没有失败记录" />
    <div
      v-for="record in records.filter((item) => statusOf(item.status).cls === 'failed').slice(0, 5)"
      :key="`fail-${record.id}`"
      class="console-log-line"
      style="padding: 6px 20px"
    >
      <span class="console-log-time">#{{ record.id }}</span
      ><span class="console-log-level error">ERROR</span
      ><span class="console-log-scope">scraper</span
      ><span class="console-log-msg"
        >{{ record.failed_reason || '未找到匹配条目' }} ·
        {{ record.media_name || record.file_name }}</span
      >
    </div>
  </section>
</template>
