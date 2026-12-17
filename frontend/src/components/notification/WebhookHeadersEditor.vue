<script setup lang="ts">
import { Delete, Plus } from '@element-plus/icons-vue'

import type { WebhookHeaderRow } from '@/utils/notificationUtils'

const headers = defineModel<WebhookHeaderRow[]>({ default: () => [] })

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
          class="webhook-header-name qms-mono"
          :model-value="row.key"
          :aria-label="`Header ${index + 1} 名称`"
          placeholder="Header 名称"
          spellcheck="false"
          autocomplete="off"
          autocapitalize="off"
          @update:model-value="updateHeader(row.id, 'key', $event)"
        />
        <el-input
          class="webhook-header-value qms-mono"
          :model-value="row.value"
          :aria-label="`Header ${index + 1} 值`"
          placeholder="Header 值"
          spellcheck="false"
          autocomplete="off"
          autocapitalize="off"
          @update:model-value="updateHeader(row.id, 'value', $event)"
        />
        <el-button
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
  grid-template-areas: 'name value remove';
  gap: 8px;
  align-items: center;
}

.webhook-header-name {
  grid-area: name;
  min-width: 0;
}

.webhook-header-value {
  grid-area: value;
  min-width: 0;
}

.webhook-header-remove {
  grid-area: remove;
  justify-self: center;
}

.add-header-button {
  align-self: flex-start;
}

@media (max-width: 768px) {
  .webhook-header-row {
    grid-template-columns: minmax(0, 1fr) 44px;
    grid-template-areas:
      'name remove'
      'value value';
    padding: 8px;
    border: 1px solid var(--qms-border-subtle);
    border-radius: var(--qms-radius-inner);
    background: var(--qms-bg-grouped);
  }

  .webhook-header-remove {
    width: 44px;
    height: 44px;
  }
}
</style>
