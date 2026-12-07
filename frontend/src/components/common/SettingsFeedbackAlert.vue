<script setup lang="ts">
import type { SettingsFeedback } from '@/utils/settingsFeedback'

export type { SettingsFeedback }

withDefaults(
  defineProps<{
    status: SettingsFeedback | null
    closable?: boolean
    showIcon?: boolean
    role?: 'status' | 'alert'
  }>(),
  {
    closable: true,
    showIcon: true,
    role: undefined,
  },
)

const emit = defineEmits<{
  close: []
}>()
</script>

<template>
  <el-alert
    v-if="status"
    class="qms-settings-feedback-alert"
    :title="status.title"
    :type="status.type"
    :description="status.description"
    :closable="closable"
    :show-icon="showIcon"
    :role="role ?? (status.type === 'error' ? 'alert' : 'status')"
    @close="emit('close')"
  />
</template>

<style scoped>
.qms-settings-feedback-alert {
  border-radius: var(--qms-radius-inner, 12px);
}

.qms-settings-feedback-alert.save-status {
  margin-top: 16px;
}
</style>
