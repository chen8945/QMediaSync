<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { listAccounts, type CloudAccount } from '@/api/accounts'
import { fetchLogSnapshot } from '@/api/logs'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import { formatTime } from '@/utils/timeUtils'
import ConsoleLogPreview from '@/components/console/ConsoleLogPreview.vue'
import type { ConsoleLogEntry } from '@/components/console/types'
import ConsoleEmpty from '@/components/console/ConsoleEmpty.vue'

const http = useHttpClient()
const accounts = ref<CloudAccount[]>([])
const logs = ref<ConsoleLogEntry[]>([])

const sourceLabel = (source: string) =>
  ({ '115': '115 网盘', openlist: 'OpenList', baidupan: '百度网盘' })[source] ||
  source ||
  '未知来源'

const load = async () => {
  const [accountResult, logResult] = await Promise.allSettled([
    listAccounts(http),
    fetchLogSnapshot('app.log', -1, 8),
  ])
  if (accountResult.status === 'fulfilled') accounts.value = accountResult.value
  else console.error('加载挂载源失败：', parseHttpError(accountResult.reason).diagnostics)
  if (logResult.status === 'fulfilled') {
    logs.value = logResult.value.entries.slice(-3).map((entry) => ({
      level: entry.level,
      time: entry.timestamp.slice(11, 23) || entry.timestamp,
      message: entry.message,
    }))
  }
}

onMounted(() => void load())

const authorizedCount = computed(() => accounts.value.filter((item) => item.authorized).length)
const failedCount = computed(() => accounts.value.filter((item) => item.token_failed_reason).length)
const sourceCounts = computed(() => {
  const counts = { '115': 0, openlist: 0, baidupan: 0 }
  accounts.value.forEach((item) => {
    if (item.source_type in counts) counts[item.source_type] += 1
  })
  return counts
})
const maxSource = computed(() => Math.max(1, ...Object.values(sourceCounts.value)))
const statusOf = (account: CloudAccount) =>
  account.token_failed_reason
    ? { label: '失败', cls: 'failed' }
    : account.authorized
      ? { label: '已完成', cls: 'done' }
      : { label: '空闲', cls: 'idle' }
</script>

<template>
  <div class="console-page-head">
    <div class="console-page-title">
      <h1>挂载源</h1>
      <p>管理网盘授权、OpenList 与本地挂载目录</p>
    </div>
    <div class="console-actions">
      <button class="console-btn" type="button" @click="load">刷新</button>
      <RouterLink class="console-btn primary" to="/accounts">添加挂载源</RouterLink>
    </div>
  </div>

  <section class="console-stats">
    <div class="console-card console-stat">
      <div class="console-stat-k">挂载源</div>
      <div class="console-stat-v">{{ accounts.length }}</div>
      <div class="console-stat-s">来自账号列表接口</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">正常连接</div>
      <div class="console-stat-v">{{ authorizedCount }}</div>
      <div class="console-stat-s">授权有效</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">异常</div>
      <div class="console-stat-v">{{ failedCount }}</div>
      <div class="console-stat-s">需要重新授权</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">115 账号</div>
      <div class="console-stat-v">{{ sourceCounts['115'] }}</div>
      <div class="console-stat-s">开放平台账号</div>
    </div>
  </section>

  <section class="console-mid-grid console-mid-grid--resource">
    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">挂载源列表</div>
          <div class="console-panel-sub">账号与授权状态</div>
        </div>
        <span class="console-link">共 {{ accounts.length }} 项</span>
      </div>
      <div class="console-table-head console-cols-5">
        <span>名称 / 类型</span><span>状态</span><span>账号</span><span>创建时间</span
        ><span style="text-align: right">操作</span>
      </div>
      <ConsoleEmpty v-if="!accounts.length" text="暂无挂载源" />
      <div v-for="account in accounts" :key="account.id" class="console-table-row console-cols-5">
        <div>
          <div class="console-cell-main">
            {{ account.display_name || account.name || sourceLabel(account.source_type) }}
          </div>
          <div class="console-cell-sub">
            {{ sourceLabel(account.source_type) }} · ID {{ account.id }}
          </div>
        </div>
        <span class="console-status" :class="statusOf(account).cls">{{
          statusOf(account).label
        }}</span>
        <span class="console-mono">{{ account.username || account.user_id || '—' }}</span>
        <span class="console-mono">{{ formatTime(account.created_at) }}</span>
        <RouterLink class="console-cell-action" to="/accounts">配置</RouterLink>
      </div>
    </div>

    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">来源分布</div>
          <div class="console-panel-sub">按来源类型统计</div>
        </div>
      </div>
      <div class="console-side-block">
        <div class="console-dist-row" v-for="(count, source) in sourceCounts" :key="source">
          <span class="console-dist-name">{{ sourceLabel(String(source)) }}</span>
          <span class="console-dist-bar"
            ><i :style="{ width: `${(count / maxSource) * 100}%` }"
          /></span>
          <span class="console-dist-val">{{ count }}</span>
        </div>
      </div>
      <div class="console-side-block">
        <div class="console-side-title"><span>连接概览</span><b>实时</b></div>
        <div class="console-mini-stat">
          <span>授权有效</span><b>{{ authorizedCount }}</b>
        </div>
        <div class="console-mini-stat">
          <span>授权失效</span><b>{{ failedCount }}</b>
        </div>
        <div class="console-mini-stat">
          <span>未授权</span><b>{{ accounts.length - authorizedCount - failedCount }}</b>
        </div>
      </div>
    </div>
  </section>

  <ConsoleLogPreview title="连接日志预览" default-scope="account" :entries="logs" />
</template>
