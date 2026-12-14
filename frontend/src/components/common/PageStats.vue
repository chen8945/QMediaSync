<script setup lang="ts">
import type { Component } from 'vue'

interface PageStatItem {
  icon: Component
  value: string | number
  label: string
  tone: string
}

defineProps<{
  items: readonly PageStatItem[]
}>()
</script>

<template>
  <div class="qms-page-stats">
    <div v-for="item in items" :key="item.label" class="qms-page-stats__item">
      <div class="qms-page-stats__icon" :class="`qms-page-stats__icon--${item.tone}`">
        <el-icon aria-hidden="true">
          <component :is="item.icon" />
        </el-icon>
      </div>
      <div class="qms-page-stats__info">
        <span :key="String(item.value)" class="qms-page-stats__value qms-value-in">{{
          item.value
        }}</span>
        <span class="qms-page-stats__label">{{ item.label }}</span>
      </div>
    </div>
  </div>
</template>

<style scoped>
.qms-page-stats {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 196px));
  gap: 12px;
  width: 100%;
  max-width: 820px;
}

.qms-page-stats__item {
  display: flex;
  min-width: 0;
  align-items: center;
  gap: 12px;
  padding: 12px 16px;
  border: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
  border-radius: var(--qms-radius-inner, 12px);
  background: var(--qms-bg-surface, var(--el-bg-color));
  box-shadow: var(--qms-shadow-sm, 0 1px 2px rgba(0, 0, 0, 0.04)), var(--qms-card-bevel, none);
}

.qms-page-stats__icon {
  display: flex;
  flex: 0 0 38px;
  width: 38px;
  height: 38px;
  align-items: center;
  justify-content: center;
  border-radius: var(--qms-radius-control, 10px);
  font-size: 18px;
}

.qms-page-stats__icon--total {
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
}

.qms-page-stats__icon--authorized,
.qms-page-stats__icon--running {
  background: var(--qms-success-soft, var(--el-color-success-light-9));
  color: var(--qms-success, var(--el-color-success));
}

.qms-page-stats__icon--unauthorized,
.qms-page-stats__icon--waiting {
  background: var(--qms-warning-soft, var(--el-color-warning-light-9));
  color: var(--qms-warning, var(--el-color-warning));
}

.qms-page-stats__icon--failed {
  background: var(--qms-danger-soft, var(--el-color-danger-light-9));
  color: var(--qms-danger, var(--el-color-danger));
}

.qms-page-stats__icon--cron {
  background: var(--qms-accent-soft, var(--el-color-info-light-9));
  color: var(--qms-accent, var(--el-text-color-secondary));
}

.qms-page-stats__info {
  display: flex;
  min-width: 0;
  flex-direction: column;
}

.qms-page-stats__value {
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font-size: 20px;
  font-weight: 700;
  font-variant-numeric: tabular-nums;
  letter-spacing: -0.02em;
  line-height: 1.2;
}

.qms-page-stats__label {
  overflow: hidden;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: var(--qms-font-size-caption, 12.5px);
  text-overflow: ellipsis;
  white-space: nowrap;
}

@media (max-width: 1024px) {
  .qms-page-stats {
    grid-template-columns: repeat(2, minmax(0, 240px));
    max-width: 492px;
  }

  .qms-page-stats__item:last-child:nth-child(odd) {
    grid-column: 1 / -1;
  }
}

@media (max-width: 768px) {
  .qms-page-stats {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    max-width: 100%;
    gap: 8px;
  }

  .qms-page-stats__item {
    min-width: 0;
    gap: 8px;
    padding: 10px 12px;
    border-radius: var(--qms-radius-control, 10px);
  }

  .qms-page-stats__icon {
    flex-basis: 32px;
    width: 32px;
    height: 32px;
    border-radius: 8px;
    font-size: 16px;
  }

  .qms-page-stats__value {
    font-size: 16px;
  }
}

@media (max-width: 480px) {
  .qms-page-stats__item {
    padding: 8px 10px;
  }

  .qms-page-stats__icon {
    flex-basis: 28px;
    width: 28px;
    height: 28px;
    font-size: 14px;
  }

  .qms-page-stats__value {
    font-size: 15px;
  }
}

@media (max-width: 360px) {
  .qms-page-stats {
    gap: 6px;
  }

  .qms-page-stats__item {
    gap: 6px;
    padding: 8px;
  }

  .qms-page-stats__label {
    font-size: var(--qms-font-size-micro, 11.5px);
    line-height: 1.3;
    white-space: normal;
    overflow: visible;
    text-overflow: clip;
  }
}
</style>
