<script setup lang="ts">
import type { Component } from 'vue'
import { InfoFilled } from '@element-plus/icons-vue'

withDefaults(
  defineProps<{
    title?: string
    icon?: Component
    items?: readonly string[]
  }>(),
  {
    title: '使用说明',
    icon: () => InfoFilled,
    items: undefined,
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
      <ul v-if="items?.length" class="qms-footer-tips__list">
        <li v-for="(item, index) in items" :key="index" class="qms-footer-tips__item">
          {{ item }}
        </li>
      </ul>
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

.qms-footer-tips__list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin: 0;
  padding-left: 18px;
}

.qms-footer-tips__item {
  overflow-wrap: anywhere;
}

@media (max-width: 768px) {
  .qms-footer-tips {
    margin-top: 16px;
    padding: 14px 16px;
  }
}
</style>
