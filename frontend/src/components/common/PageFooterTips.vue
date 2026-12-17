<script setup lang="ts">
import type { Component } from 'vue'
import { InfoFilled } from '@element-plus/icons-vue'

withDefaults(
  defineProps<{
    title?: string
    icon?: Component
  }>(),
  {
    title: '使用说明',
    icon: () => InfoFilled,
  },
)

defineSlots<{
  header?: () => unknown
  default?: () => unknown
}>()
</script>

<template>
  <aside class="qms-card-sm qms-footer-tips" :aria-label="title">
    <div class="qms-footer-tips__header">
      <span class="qms-footer-tips__icon" aria-hidden="true">
        <el-icon><component :is="icon" /></el-icon>
      </span>
      <h2 class="qms-footer-tips__title">{{ title }}</h2>
      <div v-if="$slots.header" class="qms-footer-tips__extra">
        <slot name="header" />
      </div>
    </div>

    <div class="qms-footer-tips__body">
      <slot />
    </div>
  </aside>
</template>

<style scoped>
.qms-footer-tips {
  margin-top: 20px;
  padding: 16px 20px;
  background: var(--qms-bg-subtle, var(--el-fill-color-lighter));
  border: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
  border-radius: var(--qms-radius-inner, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: 13px;
  line-height: 1.65;
}

.qms-footer-tips__header {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 10px;
}

.qms-footer-tips__icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
  color: var(--qms-brand, var(--el-color-primary));
  font-size: 16px;
}

.qms-footer-tips__title {
  margin: 0;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font-size: 14px;
  font-weight: 600;
  line-height: 1.4;
}

.qms-footer-tips__extra {
  margin-left: auto;
}

.qms-footer-tips__body {
  min-width: 0;
}

.qms-footer-tips__body :deep(.qms-footer-tips__groups) {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 18px;
  padding-top: 6px;
}

.qms-footer-tips__body :deep(.qms-footer-tips__group) {
  min-width: 0;
  padding-right: 18px;
  border-right: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
}

.qms-footer-tips__body :deep(.qms-footer-tips__group:last-child) {
  padding-right: 0;
  border-right: none;
}

.qms-footer-tips__body :deep(.qms-footer-tips__group-title) {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-bottom: 10px;
  padding-bottom: 8px;
  border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  font-size: 13.5px;
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.qms-footer-tips__body :deep(.qms-footer-tips__group-title .el-icon) {
  color: var(--qms-warning, var(--el-color-warning));
  font-size: 15px;
}

.qms-footer-tips__body :deep(.qms-footer-tips__list) {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.qms-footer-tips__body :deep(.qms-footer-tips__item) {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  font-size: 13px;
  color: var(--qms-text-regular, var(--el-text-color-regular));
  line-height: 1.6;
  overflow-wrap: anywhere;
}

.qms-footer-tips__body :deep(.qms-footer-tips__item strong) {
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font-weight: 600;
}

.qms-footer-tips__body :deep(.qms-footer-tips__item a) {
  color: var(--qms-brand, var(--el-color-primary));
  text-decoration: none;
}

.qms-footer-tips__body :deep(.qms-footer-tips__item a:hover) {
  text-decoration: underline;
}

.qms-footer-tips__body :deep(.qms-footer-tips__bullet) {
  flex-shrink: 0;
  width: 14px;
  color: var(--qms-text-muted, var(--el-text-color-secondary));
  text-align: center;
}

.qms-footer-tips__body :deep(.qms-footer-tips__item--highlight) {
  background: var(--qms-warning-soft, var(--el-color-warning-light-9));
  padding: 8px 10px;
  border-radius: var(--qms-radius-control, 10px);
  border: 1px solid var(--qms-warning-border, var(--el-color-warning-light-7));
}

.qms-footer-tips__body :deep(.qms-footer-tips__item--highlight .qms-footer-tips__bullet) {
  color: var(--qms-warning, var(--el-color-warning));
}

.qms-footer-tips__body :deep(.qms-footer-tips__item--highlight span:last-child) {
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

@media (max-width: 768px) {
  .qms-footer-tips {
    margin-top: 16px;
    padding: 14px 16px;
  }

  .qms-footer-tips__body :deep(.qms-footer-tips__groups) {
    grid-template-columns: 1fr;
    gap: 14px;
  }

  .qms-footer-tips__body :deep(.qms-footer-tips__group) {
    padding-right: 0;
    padding-bottom: 14px;
    border-right: none;
    border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  }

  .qms-footer-tips__body :deep(.qms-footer-tips__group:last-child) {
    padding-bottom: 0;
    border-bottom: none;
  }

  .qms-footer-tips__body :deep(.qms-footer-tips__item) {
    font-size: 12.5px;
  }
}
</style>
