<script setup lang="ts">
import { Delete, Plus } from '@element-plus/icons-vue'

import { useDeviceType } from '@/composables/useDeviceType'
import type { WebhookHeaderRow } from '@/utils/notificationUtils'

const headers = defineModel<WebhookHeaderRow[]>({ default: () => [] })
const { isMobile } = useDeviceType()

const createHeaderRow = (): WebhookHeaderRow => {
  const maxID = headers.value.reduce((current, row) => Math.max(current, row.id), 0)
  return {
    id: maxID + 1,
    key: '',
    value: '',
  }
}

const addHeader = () => {
  headers.value = [...headers.value, createHeaderRow()]
}

const removeHeader = (id: number) => {
  headers.value = headers.value.filter((row) => row.id !== id)
}

const updateHeader = (id: number, field: 'key' | 'value', value: string) => {
  headers.value = headers.value.map((row) => (row.id === id ? { ...row, [field]: value } : row))
}
</script>

<template>
  <el-form-item label="额外 Headers">
    <div class="webhook-headers-editor">
      <div v-for="(row, index) in headers" :key="row.id" class="webhook-header-row">
        <el-input
          class="webhook-header-name"
          :model-value="row.key"
          :aria-label="`Header ${index + 1} 名称`"
          placeholder="Header 名称"
          @update:model-value="updateHeader(row.id, 'key', $event)"
        />
        <el-button
          v-if="isMobile"
          class="webhook-header-remove"
          :icon="Delete"
          circle
          text
          type="danger"
          :aria-label="`删除 Header ${index + 1}`"
          @click="removeHeader(row.id)"
        />
        <el-input
          class="webhook-header-value"
          :model-value="row.value"
          :aria-label="`Header ${index + 1} 值`"
          placeholder="Header 值"
          @update:model-value="updateHeader(row.id, 'value', $event)"
        />
        <el-button
          v-if="!isMobile"
          class="webhook-header-remove"
          :icon="Delete"
          circle
          text
          type="danger"
          :aria-label="`删除 Header ${index + 1}`"
          @click="removeHeader(row.id)"
        />
      </div>
      <el-button class="add-header-button" :icon="Plus" text type="primary" @click="addHeader">
        添加 Header
      </el-button>
    </div>
  </el-form-item>
</template>

<style scoped>
.webhook-headers-editor {
  display: flex;
  flex-direction: column;
  gap: 8px;
  width: 100%;
}

.webhook-header-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) 32px;
  gap: 8px;
  align-items: center;
}

.webhook-header-name,
.webhook-header-value {
  min-width: 0;
}

.add-header-button {
  align-self: flex-start;
}

@media (max-width: 768px) {
  .webhook-header-row {
    grid-template-columns: minmax(0, 1fr) 32px;
    padding: 8px;
    border: 1px solid var(--qms-border-subtle);
    border-radius: var(--qms-radius-control);
    background: var(--qms-bg-grouped);
  }

  .webhook-header-value {
    grid-column: 1 / -1;
  }
}
</style>
