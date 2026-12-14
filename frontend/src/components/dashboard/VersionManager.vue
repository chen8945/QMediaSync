<script setup lang="ts">
import { Setting } from '@element-plus/icons-vue'
import { useVersion } from '@/composables/useVersion'
import { formatMaybeUnixDateTime } from '@/utils/timeUtils'

const { versionInfo, versionLoading } = useVersion()

const formatBuildTime = () => {
  if (!versionInfo.value) {
    return '-'
  }

  return formatMaybeUnixDateTime(versionInfo.value.build_time || versionInfo.value.date)
}
</script>

<template>
  <section v-loading="versionLoading" class="qms-card system-info" aria-label="系统信息">
    <div class="info-card-header">
      <span class="info-icon" aria-hidden="true">
        <el-icon><Setting /></el-icon>
      </span>
      <h2 class="info-card-title">系统信息</h2>
    </div>
    <div v-if="versionInfo" class="qms-grouped-list system-info-list">
      <div class="qms-grouped-row info-row">
        <span class="info-label">当前版本</span>
        <span class="version-tag qms-mono">{{ versionInfo.version }}</span>
      </div>
      <div class="qms-grouped-row info-row">
        <span class="info-label">构建时间</span>
        <span class="info-value qms-mono qms-tabular">{{ formatBuildTime() }}</span>
      </div>
    </div>
    <div v-else-if="!versionLoading" class="empty-state-small">
      <el-empty description="暂无信息" :image-size="40" />
    </div>
  </section>
</template>

<style scoped>
.system-info {
  container-type: inline-size;
  container-name: system-info;
  padding: 20px;
  min-height: 120px;
  display: flex;
  flex-direction: column;
}

.info-card-header {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-bottom: 14px;
}

.info-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 30px;
  height: 30px;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: 16px;
  flex-shrink: 0;
}

.info-card-title {
  margin: 0;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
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

.empty-state-small {
  padding: 16px;
  text-align: center;
}

/* 独占宽行时将两条信息横向排布，避免大屏单列中间出现大段留白。 */
@container system-info (min-width: 560px) {
  .system-info-list {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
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

@media (max-width: 768px) {
  .system-info {
    padding: 16px;
  }
}

@media (max-width: 360px) {
  .info-row {
    flex-wrap: wrap;
    gap: 4px 8px;
  }
}
</style>
