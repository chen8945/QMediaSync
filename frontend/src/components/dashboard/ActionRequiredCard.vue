<script setup lang="ts">
import { computed } from 'vue'
import { CircleCheckFilled, Refresh, WarningFilled } from '@element-plus/icons-vue'
import type { DashboardSummary } from '@/api/dashboard'
import type { RealtimeConnectionState } from '@/composables/useRealtimeEvents'

const props = withDefaults(
  defineProps<{
    summary: DashboardSummary | null
    loading?: boolean
    realtimeState?: RealtimeConnectionState
  }>(),
  {
    loading: false,
    realtimeState: 'idle',
  },
)

const emit = defineEmits<{
  navigate: [path: string]
  refresh: []
}>()

interface AttentionItem {
  key: string
  severity: 'danger' | 'warning'
  title: string
  actionLabel: string
  routePath?: string
  actionKind: 'navigate' | 'refresh'
}

const isMediaSyncFailed = (status: string): boolean => {
  const normalized = status.trim().toLowerCase()
  return normalized === 'failed' || normalized === 'error' || normalized === 'partial_failed'
}

const attentionItems = computed<AttentionItem[]>(() => {
  const items: AttentionItem[] = []
  const data = props.summary

  if (data?.accounts.available && data.accounts.unauthorized > 0) {
    items.push({
      key: 'accounts-unauthorized',
      severity: 'danger',
      title: `有 ${data.accounts.unauthorized} 个网盘账号未授权或授权已失效`,
      actionLabel: '去处理',
      routePath: '/accounts?status=unauthorized',
      actionKind: 'navigate',
    })
  }

  if (data?.sync.available && data.sync.failed_24h > 0) {
    items.push({
      key: 'sync-failed-24h',
      severity: 'danger',
      title: `近 24 小时有 ${data.sync.failed_24h} 次 STRM 同步失败`,
      actionLabel: '查看记录',
      routePath: '/sync-records?status=failed',
      actionKind: 'navigate',
    })
  }

  if (data?.scrape.available && (data.scrape.failed_24h > 0 || data.scrape.failed_total > 0)) {
    const title =
      data.scrape.failed_24h > 0
        ? `近 24 小时有 ${data.scrape.failed_24h} 条刮削失败（累计 ${data.scrape.failed_total} 条）`
        : `当前有 ${data.scrape.failed_total} 条刮削失败记录待处理`
    items.push({
      key: 'scrape-failed',
      severity: 'warning',
      title,
      actionLabel: '查看记录',
      routePath: '/scrape-records?status=failed',
      actionKind: 'navigate',
    })
  }

  if (data?.queues.available && data.queues.upload_failed > 0) {
    items.push({
      key: 'upload-failed',
      severity: 'warning',
      title: `上传队列有 ${data.queues.upload_failed} 个失败任务`,
      actionLabel: '查看队列',
      routePath: '/upload-queue?status=failed',
      actionKind: 'navigate',
    })
  }

  if (data?.queues.available && data.queues.download_failed > 0) {
    items.push({
      key: 'download-failed',
      severity: 'warning',
      title: `下载队列有 ${data.queues.download_failed} 个失败任务`,
      actionLabel: '查看队列',
      routePath: '/download-queue?status=failed',
      actionKind: 'navigate',
    })
  }

  if (data?.media_library.available) {
    const failedServers: string[] = []
    if (
      data.media_library.emby_configured &&
      isMediaSyncFailed(data.media_library.emby_last_status)
    ) {
      failedServers.push('Emby')
    }
    if (
      data.media_library.jellyfin_configured &&
      isMediaSyncFailed(data.media_library.jellyfin_last_status)
    ) {
      failedServers.push('Jellyfin')
    }
    if (failedServers.length > 0) {
      items.push({
        key: 'media-library-failed',
        severity: 'warning',
        title: `${failedServers.join('、')} 媒体库最近一次同步失败`,
        actionLabel: '查看设置',
        routePath: '/settings/media-library',
        actionKind: 'navigate',
      })
    }
  }

  if (data?.backup.available && data.backup.is_overdue) {
    const days = data.backup.overdue_days_threshold > 0 ? data.backup.overdue_days_threshold : 7
    items.push({
      key: 'backup-overdue',
      severity: 'warning',
      title: `数据库备份已超过 ${days} 天未成功完成`,
      actionLabel: '查看备份',
      routePath: '/database/backup/records',
      actionKind: 'navigate',
    })
  }

  if (props.realtimeState === 'disconnected') {
    items.push({
      key: 'sse-disconnected',
      severity: 'warning',
      title: '实时事件连接已断开，页面状态可能存在延迟',
      actionLabel: '刷新总览',
      actionKind: 'refresh',
    })
  }

  return items
})

const handleItemAction = (item: AttentionItem) => {
  if (item.actionKind === 'refresh') {
    emit('refresh')
    return
  }
  if (item.routePath) {
    emit('navigate', item.routePath)
  }
}
</script>

<template>
  <section
    v-loading="loading && !summary"
    class="qms-card-sm action-required-card"
    :class="{
      'is-healthy': summary && attentionItems.length === 0,
      'has-attention': attentionItems.length > 0,
    }"
    aria-label="需要处理"
  >
    <template v-if="attentionItems.length > 0">
      <header class="attention-header">
        <div class="attention-title-wrap">
          <span class="attention-icon attention-icon--warning" aria-hidden="true">
            <el-icon><WarningFilled /></el-icon>
          </span>
          <h2 class="attention-title">需要处理</h2>
          <el-tag type="warning" size="small" effect="light" class="qms-tabular">
            {{ attentionItems.length }} 项
          </el-tag>
        </div>
      </header>

      <div class="qms-grouped-list attention-list">
        <div
          v-for="item in attentionItems"
          :key="item.key"
          class="qms-grouped-row attention-row"
          :class="`attention-row--${item.severity}`"
        >
          <div class="attention-row-main">
            <span class="attention-dot" :class="`is-${item.severity}`" aria-hidden="true" />
            <span class="attention-text">{{ item.title }}</span>
          </div>
          <el-button
            link
            :type="item.severity === 'danger' ? 'danger' : 'primary'"
            size="small"
            class="attention-action"
            @click="handleItemAction(item)"
          >
            {{ item.actionLabel }}
          </el-button>
        </div>
      </div>
    </template>

    <div v-else-if="summary" class="healthy-row">
      <div class="healthy-main">
        <span class="attention-icon attention-icon--success" aria-hidden="true">
          <el-icon><CircleCheckFilled /></el-icon>
        </span>
        <span class="healthy-title">一切正常</span>
        <span class="healthy-subtitle">未发现需要立即处理的异常事项</span>
      </div>
    </div>

    <div v-else-if="!loading" class="unavailable-row">
      <span class="healthy-subtitle">暂无法获取系统状态摘要</span>
      <el-button link type="primary" size="small" :icon="Refresh" @click="emit('refresh')">
        重试
      </el-button>
    </div>
  </section>
</template>

<style scoped>
.action-required-card {
  padding: 14px 18px;
}

.action-required-card.is-healthy {
  padding: 12px 18px;
}

.attention-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  margin-bottom: 10px;
}

.attention-title-wrap {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.attention-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  border-radius: var(--qms-radius-control, 10px);
  font-size: 16px;
  flex-shrink: 0;
}

.attention-icon--warning {
  background: var(--qms-warning-soft, var(--el-color-warning-light-9));
  color: var(--qms-warning, var(--el-color-warning));
}

.attention-icon--success {
  background: var(--qms-success-soft, var(--el-color-success-light-9));
  color: var(--qms-success, var(--el-color-success));
}

.attention-title {
  margin: 0;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.attention-list {
  display: flex;
  flex-direction: column;
}

.attention-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 14px;
}

.attention-row-main {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.attention-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  flex-shrink: 0;
}

.attention-dot.is-danger {
  background: var(--qms-danger, var(--el-color-danger));
}

.attention-dot.is-warning {
  background: var(--qms-warning, var(--el-color-warning));
}

.attention-text {
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-primary, var(--el-text-color-primary));
  line-height: 1.45;
  overflow-wrap: anywhere;
}

.attention-action {
  flex-shrink: 0;
  font-weight: 500;
}

.healthy-row,
.unavailable-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  min-height: 28px;
}

.healthy-main {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 10px;
  min-width: 0;
}

.healthy-title {
  font-size: var(--qms-font-size-body, 14px);
  font-weight: 600;
  color: var(--qms-success, var(--el-color-success));
}

.healthy-subtitle {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

@media (max-width: 768px) {
  .action-required-card {
    padding: 12px 14px;
  }

  .attention-row {
    padding: 9px 12px;
  }
}
</style>
