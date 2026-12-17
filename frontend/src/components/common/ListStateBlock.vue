<script setup lang="ts">
import { Loading } from '@element-plus/icons-vue'

withDefaults(
  defineProps<{
    loading?: boolean
    empty?: boolean
    filteredEmpty?: boolean
    loadingText?: string
    emptyDescription?: string
    filteredEmptyDescription?: string
    imageSize?: number
    card?: boolean
  }>(),
  {
    loading: false,
    empty: false,
    filteredEmpty: false,
    loadingText: '加载中…',
    emptyDescription: '暂无数据',
    filteredEmptyDescription: '当前筛选条件下暂无数据',
    imageSize: 80,
    card: true,
  },
)

defineSlots<{
  default?: () => unknown
  skeleton?: () => unknown
  actions?: () => unknown
  'empty-actions'?: () => unknown
  'filtered-actions'?: () => unknown
}>()
</script>

<template>
  <div
    v-if="loading"
    :class="[
      'qms-list-state',
      $slots.skeleton ? 'qms-list-state--skeleton' : 'qms-list-state--loading',
      { 'qms-card': card },
    ]"
    role="status"
    aria-live="polite"
    aria-busy="true"
  >
    <slot name="skeleton">
      <el-icon class="qms-list-state__spinner qms-spin" :size="20" aria-hidden="true">
        <Loading />
      </el-icon>
      <span class="qms-list-state__text">{{ loadingText }}</span>
    </slot>
  </div>
  <div
    v-else-if="filteredEmpty"
    :class="['qms-list-state', 'qms-list-state--empty', { 'qms-card': card }]"
  >
    <el-empty :description="filteredEmptyDescription" :image-size="imageSize">
      <slot name="filtered-actions">
        <slot name="actions" />
      </slot>
    </el-empty>
  </div>
  <div v-else-if="empty" :class="['qms-list-state', 'qms-list-state--empty', { 'qms-card': card }]">
    <el-empty :description="emptyDescription" :image-size="imageSize">
      <slot name="empty-actions">
        <slot name="actions" />
      </slot>
    </el-empty>
  </div>
  <slot v-else />
</template>

<style scoped>
.qms-list-state {
  display: flex;
  align-items: center;
  justify-content: center;
  width: 100%;
  min-width: 0;
  box-sizing: border-box;
}

.qms-list-state--loading {
  gap: 8px;
  min-height: 160px;
  padding: 36px 20px;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: var(--qms-font-size-sub, 13px);
}

.qms-list-state__spinner {
  color: var(--qms-brand, var(--el-color-primary));
}

.qms-list-state--skeleton {
  display: block;
  padding: 16px;
}

.qms-list-state--empty {
  padding: 24px 16px;
}

@media (max-width: 768px) {
  .qms-list-state--loading {
    min-height: 120px;
    padding: 28px 16px;
  }

  .qms-list-state--skeleton {
    display: block;
    padding: 16px;
  }

  .qms-list-state--empty {
    padding: 16px 12px;
  }
}
</style>
