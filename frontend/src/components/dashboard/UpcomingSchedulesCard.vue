<script setup lang="ts">
import { computed, ref } from 'vue'
import { ArrowDown, ArrowUp, Calendar } from '@element-plus/icons-vue'
import DashboardCard from './DashboardCard.vue'
import type {
  DashboardUpcomingTaskItem,
  DashboardUpcomingTaskKind,
  DashboardUpcomingTasksSummary,
} from '@/api/dashboard'
import { useRelativeTimeNow } from '@/composables/useRelativeTimeNow'
import { formatDateTime, formatUpcomingTime } from '@/utils/timeUtils'

const DEFAULT_VISIBLE_COUNT = 5

const props = withDefaults(
  defineProps<{
    schedules: DashboardUpcomingTasksSummary | null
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

const items = computed<DashboardUpcomingTaskItem[]>(() => {
  if (!props.schedules?.available) return []
  return props.schedules.items ?? []
})

const hasMore = computed(() => items.value.length > DEFAULT_VISIBLE_COUNT)

const visibleItems = computed<DashboardUpcomingTaskItem[]>(() =>
  expanded.value ? items.value : items.value.slice(0, DEFAULT_VISIBLE_COUNT),
)

const getKindLabel = (kind: DashboardUpcomingTaskKind): string => {
  switch (kind) {
    case 'sync':
      return '同步'
    case 'scrape':
      return '刮削'
    case 'media_library':
      return '媒体库'
    case 'backup':
      return '备份'
    case 'update':
      return '更新'
    case 'maintenance':
      return '维护'
    default:
      return '定时'
  }
}

const resolveScheduleRoute = (item: DashboardUpcomingTaskItem): string => {
  const path = item.route_path?.trim()
  if (path && path.startsWith('/')) {
    return path
  }
  return '/'
}
</script>

<template>
  <DashboardCard
    class="schedules-card"
    title="即将运行"
    :icon="Calendar"
    :loading="loading && !schedules"
  >
    <template v-if="items.length > 0" #header-extra>
      <span class="schedules-count qms-tabular">共 {{ items.length }} 项</span>
    </template>

    <template #skeleton>
      <div class="schedules-skeleton" aria-hidden="true">
        <el-skeleton animated :rows="3" />
      </div>
    </template>

    <div v-if="schedules && !schedules.available" class="schedules-unavailable">
      定时计划暂不可用
    </div>

    <template v-else-if="items.length > 0">
      <div class="qms-grouped-list schedules-list">
        <button
          v-for="item in visibleItems"
          :key="item.id"
          type="button"
          class="qms-grouped-row schedule-row"
          @click="emit('navigate', resolveScheduleRoute(item))"
        >
          <div class="schedule-main">
            <span class="schedule-kind" :class="`kind-${item.kind}`">{{
              getKindLabel(item.kind)
            }}</span>
            <el-tooltip
              :content="item.title"
              placement="top"
              popper-class="qms-contained-tooltip"
              :popper-options="{ strategy: 'fixed' }"
            >
              <span class="schedule-title">{{ item.title }}</span>
            </el-tooltip>
          </div>
          <div class="schedule-meta">
            <code v-if="item.cron_expression" class="schedule-cron qms-mono">{{
              item.cron_expression
            }}</code>
            <el-tooltip
              v-if="item.next_run_at > 0"
              :content="formatDateTime(item.next_run_at)"
              placement="top"
              popper-class="qms-contained-tooltip"
              :popper-options="{ strategy: 'fixed' }"
            >
              <time class="schedule-time qms-tabular">
                {{ formatUpcomingTime(item.next_run_at, relativeNowMs) }}
              </time>
            </el-tooltip>
          </div>
        </button>
      </div>

      <div v-if="hasMore" class="schedules-footer">
        <el-button
          link
          type="primary"
          size="small"
          class="schedules-toggle-btn"
          :icon="expanded ? ArrowUp : ArrowDown"
          :aria-expanded="expanded"
          @click="expanded = !expanded"
        >
          {{ expanded ? '收起' : `展开更多（共 ${items.length} 项）` }}
        </el-button>
      </div>
    </template>

    <div v-else-if="!loading" class="schedules-empty compact-empty-row">
      <span class="compact-empty-text">暂未启用定时任务</span>
      <div class="schedules-empty-actions">
        <el-button size="small" plain @click="emit('navigate', '/sync-directories')">
          配置同步定时
        </el-button>
        <el-button size="small" plain @click="emit('navigate', '/database/backup/settings')">
          配置自动备份
        </el-button>
      </div>
    </div>
  </DashboardCard>
</template>

<style scoped>
.schedules-card {
  container-type: inline-size;
}

.schedules-count {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  flex-shrink: 0;
}

.schedules-unavailable {
  padding: 20px 12px;
  text-align: center;
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.schedules-list {
  display: flex;
  flex-direction: column;
}

.schedule-row {
  width: 100%;
  border: none;
  background: transparent;
  font: inherit;
  text-align: left;
  cursor: pointer;
  gap: 8px;
  padding: 8px 12px;
  transition: background-color var(--qms-duration-fast) var(--qms-ease-out);
}

@media (hover: hover) {
  .schedule-row:hover {
    background: var(--qms-bg-surface-hover, var(--el-fill-color));
  }
}

.schedule-row:focus-visible {
  outline: 2px solid var(--qms-brand, var(--el-color-primary));
  outline-offset: -2px;
}

.schedule-main {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  flex: 1 1 auto;
}

.schedule-kind {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 48px;
  padding: 1px 7px;
  border-radius: var(--qms-radius-xs, 6px);
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 500;
  flex-shrink: 0;
}

.schedule-kind.kind-sync {
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
}

.schedule-kind.kind-scrape {
  background: var(--qms-info-soft, var(--el-color-info-light-9));
  color: var(--qms-info, var(--el-color-info));
}

.schedule-kind.kind-media_library {
  background: var(--qms-accent-soft, var(--el-color-info-light-9));
  color: var(--qms-accent, var(--el-color-info));
}

.schedule-kind.kind-backup {
  background: var(--qms-teal-soft, var(--el-color-info-light-9));
  color: var(--qms-teal, var(--el-color-info));
}

.schedule-kind.kind-update {
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
}

.schedules-skeleton {
  padding: 6px 2px;
}

.compact-empty-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 10px;
  padding: 10px 12px;
  border-radius: var(--qms-radius-inner);
  background: var(--qms-bg-grouped);
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary);
}

.schedule-kind.kind-maintenance {
  background: var(--qms-bg-track, var(--el-fill-color));
  color: var(--qms-text-regular, var(--el-text-color-regular));
}

.schedule-title {
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-primary, var(--el-text-color-primary));
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
}

.schedule-meta {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}

.schedule-cron {
  min-width: 74px;
  padding: 1px 6px;
  border-radius: var(--qms-radius-xs, 6px);
  background: var(--qms-code-bg, var(--el-fill-color-light));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: 11px;
  line-height: 1.4;
  text-align: center;
  white-space: nowrap;
}

.schedule-time {
  min-width: 60px;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  text-align: right;
  white-space: nowrap;
}

.schedules-footer {
  display: flex;
  justify-content: center;
  margin-top: 8px;
}

.schedules-toggle-btn {
  font-size: var(--qms-font-size-micro, 12px);
}

.schedules-empty {
  padding: 12px 0;
}

.schedules-empty-actions {
  display: inline-flex;
  flex-wrap: wrap;
  justify-content: center;
  gap: 8px;
}

.schedules-empty-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

@container (max-width: 340px) {
  .schedule-row {
    flex-direction: column;
    align-items: flex-start;
    gap: 5px;
    padding: 8px 10px;
  }

  .schedule-main {
    width: 100%;
  }

  .schedule-meta {
    width: 100%;
    justify-content: space-between;
  }
}

@media (max-width: 768px) {
  .schedule-row {
    flex-direction: column;
    align-items: flex-start;
    gap: 5px;
    padding: 8px 10px;
  }

  .schedule-main {
    width: 100%;
  }

  .schedule-meta {
    width: 100%;
    justify-content: space-between;
  }
}
</style>
