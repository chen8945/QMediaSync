<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { fetchStrmResults, strmResultStatus, type StrmResult } from '@/api/strmResults'
import { fetchStrmSettings, type StrmSettings } from '@/api/systemSettings'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import ConsoleEmpty from '@/components/console/ConsoleEmpty.vue'

const http = useHttpClient()
const results = ref<StrmResult[]>([])
const total = ref(0)
const settings = ref<StrmSettings | null>(null)

const load = async () => {
  const [resultData, settingsData] = await Promise.allSettled([
    fetchStrmResults(http, { page: 1, page_size: 20 }),
    fetchStrmSettings(http),
  ])
  if (resultData.status === 'fulfilled') {
    results.value = resultData.value?.items ?? []
    total.value = resultData.value?.total ?? 0
  } else console.error('加载 STRM 结果失败：', parseHttpError(resultData.reason).diagnostics)
  if (settingsData.status === 'fulfilled') settings.value = settingsData.value
}

onMounted(() => void load())

const statusOf = (status: string) => {
  if (status === 'completed') return { label: '已完成', cls: 'done' }
  if (status === 'running' || status === 'finalizing') return { label: '运行中', cls: 'running' }
  if (status === 'pending' || status === 'waiting_children')
    return { label: '排队中', cls: 'queued' }
  if (status === 'failed') return { label: '失败', cls: 'failed' }
  return { label: '空闲', cls: 'idle' }
}
const completedCount = computed(
  () => results.value.filter((item) => item.status === 'completed').length,
)
const failedCount = computed(() => results.value.filter((item) => item.status === 'failed').length)
const pendingCount = computed(
  () => results.value.filter((item) => statusOf(item.status).cls === 'queued').length,
)
</script>

<template>
  <div class="console-page-head">
    <div class="console-page-title">
      <h1>STRM 管理</h1>
      <p>管理 STRM 生成结果、直链状态与后处理配置</p>
    </div>
    <div class="console-actions">
      <button class="console-btn" type="button" @click="load">刷新</button
      ><RouterLink class="console-btn primary" to="/sync-directories">批量生成</RouterLink>
    </div>
  </div>

  <section class="console-stats">
    <div class="console-card console-stat">
      <div class="console-stat-k">STRM 任务</div>
      <div class="console-stat-v">{{ total }}</div>
      <div class="console-stat-s">结果记录总数</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">已完成</div>
      <div class="console-stat-v">{{ completedCount }}</div>
      <div class="console-stat-s">当前页统计</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">排队中</div>
      <div class="console-stat-v">{{ pendingCount }}</div>
      <div class="console-stat-s">等待处理</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">失败</div>
      <div class="console-stat-v">{{ failedCount }}</div>
      <div class="console-stat-s">当前页统计</div>
    </div>
  </section>

  <section class="console-mid-grid console-mid-grid--resource">
    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">STRM 文件</div>
          <div class="console-panel-sub">生成结果与处理状态</div>
        </div>
        <span class="console-link">共 {{ total }} 项</span>
      </div>
      <div class="console-table-head console-cols-5b">
        <span>文件路径</span><span>状态</span><span>来源</span><span>条目</span
        ><span style="text-align: right">操作</span>
      </div>
      <ConsoleEmpty v-if="!results.length" text="暂无 STRM 结果" />
      <div v-for="item in results" :key="item.id" class="console-table-row console-cols-5b">
        <div>
          <div class="console-cell-main">{{ item.file_name || '未命名文件' }}</div>
          <div class="console-cell-sub">{{ item.directory_path || '—' }}</div>
        </div>
        <span class="console-status" :class="statusOf(item.status).cls">{{
          statusOf(item.status).label
        }}</span>
        <span class="console-mono">{{ item.source || '—' }}</span>
        <span class="console-mono">{{ item.accepted_items ?? item.total_items ?? '—' }}</span>
        <RouterLink class="console-cell-action" to="/sync-records">详情</RouterLink>
      </div>
    </div>

    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">生成配置</div>
          <div class="console-panel-sub">来自 STRM 设置接口</div>
        </div>
        <RouterLink class="console-link" to="/settings/strm">编辑 ›</RouterLink>
      </div>
      <div class="console-setting-row">
        <div>
          <div class="console-setting-label">STRM 地址</div>
          <div class="console-setting-desc">直连 Base URL</div>
        </div>
        <div class="console-field">{{ settings?.strm_base_url || '未配置' }}</div>
        <div class="console-switch" />
      </div>
      <div class="console-setting-row">
        <div>
          <div class="console-setting-label">预加载</div>
          <div class="console-setting-desc">提前准备播放链接</div>
        </div>
        <div class="console-field">{{ settings?.strm_preload_enabled ? '启用' : '关闭' }}</div>
        <div class="console-switch" :class="{ off: !settings?.strm_preload_enabled }" />
      </div>
      <div class="console-setting-row">
        <div>
          <div class="console-setting-label">多端播放</div>
          <div class="console-setting-desc">生成播放副本</div>
        </div>
        <div class="console-field">{{ settings?.multi_playback_enabled ? '启用' : '关闭' }}</div>
        <div class="console-switch" :class="{ off: !settings?.multi_playback_enabled }" />
      </div>
      <div class="console-setting-row">
        <div>
          <div class="console-setting-label">元数据上传</div>
          <div class="console-setting-desc">随 STRM 生成</div>
        </div>
        <div class="console-field">{{ settings?.upload_meta ?? '—' }}</div>
        <div class="console-switch" :class="{ off: !settings?.upload_meta }" />
      </div>
    </div>
  </section>

  <section class="console-card console-panel console-log-panel">
    <div class="console-panel-head">
      <div>
        <div class="console-panel-title">跳过结果</div>
        <div class="console-panel-sub">当前页带跳过原因的结果</div>
      </div>
    </div>
    <ConsoleEmpty v-if="!results.some((item) => item.skip_reason)" text="当前页没有跳过记录" />
    <div
      v-for="item in results.filter((result) => result.skip_reason).slice(0, 5)"
      :key="`skip-${item.id}`"
      class="console-log-line"
      style="padding: 6px 20px"
    >
      <span class="console-log-time">#{{ item.id }}</span
      ><span class="console-log-level warn">WARN</span
      ><span class="console-log-scope">strm.skip</span
      ><span class="console-log-msg"
        >{{ item.skip_reason }} · {{ strmResultStatus(item.status) }}</span
      >
    </div>
  </section>
</template>
