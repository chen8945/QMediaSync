<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  ArrowDown,
  ArrowUp,
  CircleCheckFilled,
  Refresh,
  WarningFilled,
} from '@element-plus/icons-vue'
import type { DashboardSummary } from '@/api/dashboard'
import type { RealtimeConnectionState } from '@/composables/useRealtimeEvents'

const props = withDefaults(
  defineProps<{
    summary: DashboardSummary | null
    loading?: boolean
    realtimeState?: RealtimeConnectionState
    editing?: boolean
  }>(),
  {
    loading: false,
    realtimeState: 'idle',
    editing: false,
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
  shortLabel: string
  actionLabel: string
  routePath?: string
  actionKind: 'navigate' | 'refresh'
}

const expanded = ref(false)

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
      shortLabel: `未授权账号 ${data.accounts.unauthorized}`,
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
      shortLabel: `同步失败 ${data.sync.failed_24h}`,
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
      shortLabel: `刮削失败 ${data.scrape.failed_total}`,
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
      shortLabel: `上传失败 ${data.queues.upload_failed}`,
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
      shortLabel: `下载失败 ${data.queues.download_failed}`,
      actionLabel: '查看队列',
      routePath: '/download-queue?status=failed',
      actionKind: 'navigate',
    })
  }

  if (data?.media_library.available) {
    const failedServers: string[] = []
    if (
      data.media_library.emby_configured &&
      data.media_library.emby_sync_enabled &&
      isMediaSyncFailed(data.media_library.emby_last_status)
    ) {
      failedServers.push('Emby')
    }
    if (
      data.media_library.jellyfin_configured &&
      data.media_library.jellyfin_sync_enabled &&
      isMediaSyncFailed(data.media_library.jellyfin_last_status)
    ) {
      failedServers.push('Jellyfin')
    }
    if (failedServers.length > 0) {
      items.push({
        key: 'media-library-failed',
        severity: 'warning',
        title: `${failedServers.join('、')} 媒体库最近一次同步失败`,
        shortLabel: `${failedServers.join('/')} 同步失败`,
        actionLabel: '查看设置',
        routePath: '/settings/media-library',
        actionKind: 'navigate',
      })
    }
  }

  if (data?.backup.available && data.backup.cron_enabled && data.backup.is_overdue) {
    const days = data.backup.overdue_days_threshold > 0 ? data.backup.overdue_days_threshold : 7
    items.push({
      key: 'backup-overdue',
      severity: 'warning',
      title: `数据库备份已超过 ${days} 天未成功完成`,
      shortLabel: '备份逾期',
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
      shortLabel: '实时连接断开',
      actionLabel: '刷新总览',
      actionKind: 'refresh',
    })
  }

  return items
})

const singleItem = computed<AttentionItem | null>(() =>
  attentionItems.value.length === 1 ? (attentionItems.value[0] ?? null) : null,
)

const isUnavailable = computed(() => !props.summary && !props.loading)

const shouldRender = computed(
  () => attentionItems.value.length > 0 || props.editing || isUnavailable.value,
)

const hasDanger = computed(() => attentionItems.value.some((item) => item.severity === 'danger'))

watch(
  () => attentionItems.value.length,
  (count) => {
    if (count <= 1) {
      expanded.value = false
    }
  },
)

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
    v-if="shouldRender"
    class="qms-card-sm action-required-card"
    :class="{
      'has-attention': attentionItems.length > 0,
      'is-danger': hasDanger,
      'is-edit-placeholder': editing && attentionItems.length === 0 && !isUnavailable,
    }"
    aria-label="需要处理"
  >
    <div v-if="singleItem" class="attention-single-strip">
      <div class="attention-single-main">
        <span
          class="attention-icon"
          :class="
            singleItem.severity === 'danger' ? 'attention-icon--danger' : 'attention-icon--warning'
          "
          aria-hidden="true"
        >
          <el-icon><WarningFilled /></el-icon>
        </span>
        <h2 class="attention-heading">需要处理</h2>
        <span class="attention-sep" aria-hidden="true">·</span>
        <span class="attention-text">{{ singleItem.title }}</span>
      </div>
      <el-button
        link
        :type="singleItem.severity === 'danger' ? 'danger' : 'primary'"
        size="small"
        class="attention-action"
        @click="handleItemAction(singleItem)"
      >
        {{ singleItem.actionLabel }}
      </el-button>
    </div>

    <template v-else-if="attentionItems.length > 1">
      <div class="attention-summary-strip">
        <div class="attention-summary-title">
          <span
            class="attention-icon"
            :class="hasDanger ? 'attention-icon--danger' : 'attention-icon--warning'"
            aria-hidden="true"
          >
            <el-icon><WarningFilled /></el-icon>
          </span>
          <h2 class="attention-heading">需要处理</h2>
          <el-tag
            :type="hasDanger ? 'danger' : 'warning'"
            size="small"
            effect="light"
            class="qms-tabular"
          >
            {{ attentionItems.length }} 项
          </el-tag>
        </div>
        <div v-if="!expanded" class="attention-pills">
          <el-tooltip
            v-for="item in attentionItems"
            :key="item.key"
            :content="item.title"
            placement="top"
            popper-class="qms-contained-tooltip"
            :popper-options="{ strategy: 'fixed' }"
          >
            <button
              type="button"
              class="attention-pill qms-tabular"
              :class="`is-${item.severity}`"
              @click="handleItemAction(item)"
            >
              <span class="attention-dot" :class="`is-${item.severity}`" aria-hidden="true" />
              <span>{{ item.shortLabel }}</span>
            </button>
          </el-tooltip>
        </div>
        <el-button
          link
          type="primary"
          size="small"
          class="attention-toggle"
          :icon="expanded ? ArrowUp : ArrowDown"
          :aria-label="expanded ? '收起' : '展开详情'"
          :title="expanded ? '收起' : '展开详情'"
          :aria-expanded="expanded"
          @click="expanded = !expanded"
        >
          <span class="attention-toggle-label">{{ expanded ? '收起' : '展开详情' }}</span>
        </el-button>
      </div>

      <div v-if="expanded" class="qms-grouped-list attention-list">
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

    <div v-else-if="isUnavailable" class="unavailable-row">
      <span class="placeholder-subtitle">暂无法获取系统状态摘要</span>
      <el-button link type="primary" size="small" :icon="Refresh" @click="emit('refresh')">
        重试
      </el-button>
    </div>

    <div v-else class="edit-placeholder-row">
      <span class="attention-icon attention-icon--success" aria-hidden="true">
        <el-icon><CircleCheckFilled /></el-icon>
      </span>
      <span class="placeholder-subtitle">需要处理（当前一切正常，有异常时自动出现）</span>
    </div>
  </section>
</template>

<style scoped>
.action-required-card {
  padding: 10px 18px;
}

.action-required-card.has-attention {
  border-color: var(--qms-warning-border, var(--el-color-warning-light-7));
}

.action-required-card.is-danger {
  border-color: var(--qms-danger-border, var(--el-color-danger-light-7));
}

.action-required-card.is-edit-placeholder {
  border-style: dashed;
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
}

.attention-single-strip,
.attention-summary-strip {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  min-height: 26px;
}

.attention-single-main {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px 8px;
  min-width: 0;
  flex: 1 1 auto;
}

.attention-summary-title {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  flex-shrink: 0;
}

.attention-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border-radius: var(--qms-radius-xs, 6px);
  font-size: 14px;
  flex-shrink: 0;
}

.attention-icon--warning {
  background: var(--qms-warning-soft, var(--el-color-warning-light-9));
  color: var(--qms-warning, var(--el-color-warning));
}

.attention-icon--danger {
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
  color: var(--qms-danger, var(--el-color-danger));
}

.attention-icon--success {
  background: var(--qms-success-soft, var(--el-color-success-light-9));
  color: var(--qms-success, var(--el-color-success));
}

.attention-heading {
  margin: 0;
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  white-space: nowrap;
}

.attention-sep {
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.attention-pills {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  flex: 1 1 auto;
  min-width: 0;
}

.attention-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  min-height: 32px;
  padding: 0 10px;
  border: 1px solid var(--qms-border-default, var(--el-border-color-lighter));
  border-radius: var(--qms-radius-pill, 999px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font: inherit;
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1;
  cursor: pointer;
  user-select: none;
  touch-action: manipulation;
  white-space: nowrap;
  transition:
    border-color var(--qms-duration-fast) var(--qms-ease-out),
    background-color var(--qms-duration-fast) var(--qms-ease-out);
}

.attention-pill.is-danger {
  border-color: var(--qms-danger-border, var(--el-color-danger-light-7));
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
  color: var(--qms-danger, var(--el-color-danger));
}

@media (hover: hover) {
  .attention-pill:hover {
    border-color: var(--qms-brand-border, var(--el-color-primary-light-5));
  }
}

.attention-toggle {
  margin-left: auto;
  flex-shrink: 0;
  font-weight: 500;
}

.attention-list {
  display: flex;
  flex-direction: column;
  margin-top: 8px;
}

.attention-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 7px 12px;
}

.attention-row-main {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.attention-dot {
  width: 6px;
  height: 6px;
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
  line-height: 1.4;
  overflow-wrap: anywhere;
}

.attention-action {
  flex-shrink: 0;
  font-weight: 500;
}

.unavailable-row,
.edit-placeholder-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  min-height: 24px;
}

.edit-placeholder-row {
  justify-content: flex-start;
}

.placeholder-subtitle {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

@media (max-width: 768px) {
  .action-required-card {
    padding: 9px 16px;
  }

  .attention-summary-strip {
    flex-wrap: wrap;
    gap: 8px;
  }

  .attention-summary-title {
    order: 1;
  }

  .attention-toggle {
    order: 2;
    width: 44px;
    height: 44px;
    padding: 0;
    justify-content: center;
  }

  .attention-pill {
    min-height: 44px;
    padding: 0 12px;
  }

  .attention-toggle :deep(.el-icon) {
    margin: 0;
    font-size: 15px;
  }

  .attention-toggle-label {
    display: none;
  }

  .attention-pills {
    order: 3;
    flex: 1 0 100%;
    width: 100%;
  }

  .attention-row {
    padding: 7px 10px;
  }
}
</style>
