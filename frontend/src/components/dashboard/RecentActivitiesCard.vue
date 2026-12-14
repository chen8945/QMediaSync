<script setup lang="ts">
import { computed, ref } from 'vue'
import { ArrowDown, ArrowUp, Clock } from '@element-plus/icons-vue'
import type {
  DashboardRecentActivitiesSummary,
  DashboardRecentActivityItem,
  DashboardRecentActivityKind,
} from '@/api/dashboard'
import { useRelativeTimeNow } from '@/composables/useRelativeTimeNow'
import { formatDateTime, formatRelativeTime } from '@/utils/timeUtils'

const DEFAULT_VISIBLE_COUNT = 5

const props = withDefaults(
  defineProps<{
    activities: DashboardRecentActivitiesSummary | null
    loading?: boolean
  }>(),
  {
    loading: false,
  },
)

const emit = defineEmits<{
  navigate: [path: string]
}>()

const relativeNowMs = useRelativeTimeNow()
const expanded = ref(false)

const items = computed<DashboardRecentActivityItem[]>(() => {
  if (!props.activities?.available) return []
  return (props.activities.items ?? []).slice(0, 10)
})

const hasMore = computed(() => items.value.length > DEFAULT_VISIBLE_COUNT)

const visibleItems = computed<DashboardRecentActivityItem[]>(() =>
  expanded.value ? items.value : items.value.slice(0, DEFAULT_VISIBLE_COUNT),
)

const getKindLabel = (kind: DashboardRecentActivityKind): string => {
  switch (kind) {
    case 'sync':
      return '同步'
    case 'scrape':
      return '刮削'
    case 'upload':
      return '上传'
    case 'backup':
      return '备份'
    default:
      return '任务'
  }
}

const getDefaultRoute = (kind: DashboardRecentActivityKind): string => {
  switch (kind) {
    case 'sync':
      return '/sync-records'
    case 'scrape':
      return '/scrape-records'
    case 'upload':
      return '/upload-queue'
    case 'backup':
      return '/database/backup/records'
    default:
      return '/'
  }
}

const resolveActivityRoute = (item: DashboardRecentActivityItem): string => {
  const path = item.route_path?.trim()
  if (path && path.startsWith('/')) {
    return path
  }
  return getDefaultRoute(item.kind)
}

const getStatusTagType = (
  status: string,
): 'success' | 'danger' | 'warning' | 'info' | 'primary' => {
  const normalized = status.trim().toLowerCase()
  if (
    normalized === 'completed' ||
    normalized === 'success' ||
    normalized === 'renamed' ||
    normalized === 'scraped'
  ) {
    return 'success'
  }
  if (
    normalized === 'failed' ||
    normalized === 'error' ||
    normalized === 'scrape_failed' ||
    normalized === 'rename_failed' ||
    normalized === 'timeout'
  ) {
    return 'danger'
  }
  if (
    normalized === 'warning' ||
    normalized === 'partial' ||
    normalized === 'partial_failed' ||
    normalized === 'incomplete' ||
    normalized === 'unconfirmed'
  ) {
    return 'warning'
  }
  return 'info'
}

const getStatusLabel = (status: string): string => {
  const normalized = status.trim().toLowerCase()
  switch (normalized) {
    case 'completed':
    case 'success':
      return '已完成'
    case 'renamed':
      return '已整理'
    case 'scraped':
      return '已刮削'
    case 'failed':
    case 'error':
      return '失败'
    case 'scrape_failed':
      return '刮削失败'
    case 'rename_failed':
      return '整理失败'
    case 'timeout':
      return '已超时'
    case 'cancelled':
      return '已取消'
    case 'incomplete':
      return '未完成'
    case 'unconfirmed':
      return '待确认'
    case 'warning':
    case 'partial':
    case 'partial_failed':
      return '部分完成'
    default:
      return status || '已结束'
  }
}
</script>

<template>
  <section
    v-loading="loading && !activities"
    class="qms-card activities-card"
    aria-label="最近活动"
  >
    <header class="activities-header">
      <div class="activities-title-wrap">
        <span class="activities-icon" aria-hidden="true">
          <el-icon><Clock /></el-icon>
        </span>
        <h2 class="activities-title">最近活动</h2>
      </div>
      <span v-if="items.length > 0" class="activities-count qms-tabular">
        共 {{ items.length }} 条
      </span>
    </header>

    <div v-if="activities && !activities.available" class="activities-unavailable">
      最近活动暂不可用
    </div>

    <template v-else-if="items.length > 0">
      <div class="qms-grouped-list activities-list">
        <button
          v-for="item in visibleItems"
          :key="`${item.kind}-${item.id}`"
          type="button"
          class="qms-grouped-row activity-row"
          @click="emit('navigate', resolveActivityRoute(item))"
        >
          <div class="activity-main">
            <span class="activity-kind" :class="`kind-${item.kind}`">{{
              getKindLabel(item.kind)
            }}</span>
            <span class="activity-title" :title="item.title">{{ item.title }}</span>
          </div>
          <div class="activity-meta">
            <el-tag :type="getStatusTagType(item.status)" size="small" effect="light">
              {{ getStatusLabel(item.status) }}
            </el-tag>
            <time
              v-if="item.finished_at > 0"
              class="activity-time qms-tabular"
              :title="formatDateTime(item.finished_at)"
            >
              {{ formatRelativeTime(item.finished_at, relativeNowMs) }}
            </time>
          </div>
        </button>
      </div>

      <div v-if="hasMore" class="activities-footer">
        <el-button
          link
          type="primary"
          size="small"
          class="activities-toggle-btn"
          :icon="expanded ? ArrowUp : ArrowDown"
          :aria-expanded="expanded"
          @click="expanded = !expanded"
        >
          {{ expanded ? '收起' : `展开更多（共 ${items.length} 条）` }}
        </el-button>
      </div>
    </template>

    <div v-else-if="!loading" class="activities-empty">
      <el-empty description="暂无最近活动" :image-size="40" />
    </div>
  </section>
</template>

<style scoped>
.activities-card {
  padding: 16px 18px;
  display: flex;
  flex-direction: column;
  min-width: 0;
  height: 100%;
}

.activities-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  margin-bottom: 10px;
}

.activities-title-wrap {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.activities-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
  font-size: 15px;
  flex-shrink: 0;
}

.activities-title {
  margin: 0;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  line-height: 1.3;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.activities-count {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  white-space: nowrap;
}

.activities-list {
  display: flex;
  flex-direction: column;
}

.activity-row {
  width: 100%;
  border: 0;
  background: transparent;
  font: inherit;
  color: inherit;
  text-align: left;
  cursor: pointer;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 7px 12px;
  transition: background-color var(--qms-duration-fast) var(--qms-ease-out);
}

.activity-row:hover {
  background: var(--qms-bg-track, var(--el-fill-color));
}

.activity-row:focus-visible {
  outline: 2px solid var(--qms-brand, var(--el-color-primary));
  outline-offset: -2px;
}

.activity-main {
  display: flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
  flex: 1 1 auto;
}

.activity-kind {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  padding: 1px 6px;
  border-radius: var(--qms-radius-xs, 4px);
  font-size: 11px;
  font-weight: 600;
  flex-shrink: 0;
  background: var(--qms-bg-surface, var(--el-bg-color));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.activity-kind.kind-sync {
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
}

.activity-kind.kind-scrape {
  background: var(--qms-teal-soft, var(--el-color-success-light-9));
  color: var(--qms-teal, var(--el-color-success));
}

.activity-kind.kind-upload {
  background: var(--qms-warning-soft, var(--el-color-warning-light-9));
  color: var(--qms-warning, var(--el-color-warning));
}

.activity-kind.kind-backup {
  background: var(--qms-success-soft, var(--el-color-success-light-9));
  color: var(--qms-success, var(--el-color-success));
}

.activity-title {
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-primary, var(--el-text-color-primary));
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
}

.activity-meta {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}

.activity-time {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  white-space: nowrap;
}

.activities-footer {
  display: flex;
  justify-content: center;
  margin-top: 8px;
}

.activities-toggle-btn {
  font-weight: 500;
}

.activities-empty,
.activities-unavailable {
  padding: 14px 12px;
  text-align: center;
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

@media (max-width: 768px) {
  .activities-card {
    padding: 14px 16px;
  }

  .activity-row {
    flex-direction: column;
    align-items: flex-start;
    gap: 5px;
    padding: 8px 10px;
  }

  .activity-main {
    width: 100%;
  }

  .activity-meta {
    width: 100%;
    justify-content: space-between;
  }
}
</style>
