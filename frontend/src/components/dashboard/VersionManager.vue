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
    <div v-if="versionInfo" class="qms-grouped-list">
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
