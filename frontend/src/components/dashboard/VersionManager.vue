<script setup lang="ts">
import { computed, inject } from 'vue'
import { routerKey } from 'vue-router'
import { ArrowRight, Setting } from '@element-plus/icons-vue'
import DashboardCard from './DashboardCard.vue'
import { useUpdateBadgeState } from '@/composables/useUpdateBadge'
import { useVersion } from '@/composables/useVersion'
import { formatMaybeUnixDateTime } from '@/utils/timeUtils'

const router = inject(routerKey, null)
const { versionInfo, versionLoading } = useVersion()
const { updateStatus, hasUpdateBadge } = useUpdateBadgeState()

const formatBuildTime = () => {
  if (!versionInfo.value) {
    return '-'
  }

  return formatMaybeUnixDateTime(versionInfo.value.build_time || versionInfo.value.date)
}

const versionStatusLabel = computed(() => {
  if (hasUpdateBadge.value && updateStatus.value?.latest_version) {
    return `发现新版本 ${updateStatus.value.latest_version}`
  }
  if (updateStatus.value && updateStatus.value.checked_at > 0) {
    return '已是最新版本'
  }
  return '前往版本更新'
})

const goToUpdatePage = () => {
  void router?.push('/update')
}
</script>

<template>
  <DashboardCard
    class="system-info"
    title="系统信息"
    :icon="Setting"
    icon-tone="neutral"
    :loading="versionLoading && !versionInfo"
  >
    <template #skeleton>
      <div class="system-info-skeleton" aria-hidden="true">
        <el-skeleton animated :rows="3" />
      </div>
    </template>
    <div v-if="versionInfo" class="qms-grouped-list system-info-list">
      <div class="qms-grouped-row info-row">
        <span class="info-label">当前版本</span>
        <span class="version-tag qms-mono qms-tabular">{{ versionInfo.version }}</span>
      </div>
      <div class="qms-grouped-row info-row">
        <span class="info-label">构建时间</span>
        <span class="info-value qms-mono qms-tabular">{{ formatBuildTime() }}</span>
      </div>
      <button
        type="button"
        class="qms-grouped-row info-row info-row--action"
        @click="goToUpdatePage"
      >
        <span class="info-label">版本状态</span>
        <span class="info-action-value qms-tabular" :class="{ 'is-has-update': hasUpdateBadge }">
          <span>{{ versionStatusLabel }}</span>
          <el-icon class="info-action-arrow" aria-hidden="true"><ArrowRight /></el-icon>
        </span>
      </button>
    </div>
    <div v-else-if="!versionLoading" class="compact-empty-row">
      <span class="compact-empty-text">暂无法读取版本信息</span>
      <el-button link type="primary" size="small" @click="goToUpdatePage">前往版本更新</el-button>
    </div>
  </DashboardCard>
</template>

<style scoped>
.system-info {
  container-type: inline-size;
  container-name: system-info;
  min-height: 120px;
}

.system-info-skeleton {
  padding: 6px 2px;
}

.compact-empty-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 10px 12px;
  border-radius: var(--qms-radius-inner);
  background: var(--qms-bg-grouped);
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary);
}

.info-label {
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  flex-shrink: 0;
}

.info-value {
  font-size: var(--qms-font-size-caption, 12.5px);
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font-weight: 500;
}

.version-tag {
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
  padding: 2px 10px;
  border-radius: var(--qms-radius-pill, 999px);
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 600;
}

.info-row--action {
  width: 100%;
  border: none;
  background: transparent;
  font: inherit;
  text-align: left;
  cursor: pointer;
  transition: background-color var(--qms-duration-fast) var(--qms-ease-out);
}

@media (hover: hover) {
  .info-row--action:hover {
    background: var(--qms-bg-surface-hover, var(--el-fill-color));
  }
}

.info-row--action:focus-visible {
  outline: 2px solid var(--qms-brand, var(--el-color-primary));
  outline-offset: -2px;
}

.info-action-value {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: var(--qms-font-size-caption, 12.5px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-weight: 500;
}

.info-action-value.is-has-update {
  color: var(--qms-success, var(--el-color-success));
  font-weight: 600;
}

.info-action-arrow {
  font-size: 12px;
}

.empty-state-small {
  padding: 16px;
  text-align: center;
}

/* 独占宽行时将三条信息横向排布，避免大屏单列中间出现大段留白。 */
@container system-info (min-width: 720px) {
  .system-info-list {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }

  .system-info-list .info-row {
    justify-content: flex-start;
    gap: 12px;
    padding: 12px 16px;
    min-width: 0;
  }

  .system-info-list .info-row + .info-row::before {
    top: 10px;
    bottom: 10px;
    left: 0;
    right: auto;
    width: 1px;
    height: auto;
  }
}

@media (max-width: 360px) {
  .info-row {
    flex-wrap: wrap;
    gap: 4px 8px;
  }
}
</style>
