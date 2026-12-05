<script setup lang="ts">
import { onBeforeUnmount, watch } from 'vue'
import type { SettingsFeedback } from '@/utils/settingsFeedback'

export type { SettingsFeedback }

const props = withDefaults(
  defineProps<{
    status: SettingsFeedback | null
    closable?: boolean
    showIcon?: boolean
    role?: 'status' | 'alert'
    /** 成功/信息类反馈在指定毫秒后自动触发 close；0 表示不自动关闭，警告与错误反馈始终保留。 */
    autoCloseMs?: number
  }>(),
  {
    closable: true,
    showIcon: true,
    role: undefined,
    autoCloseMs: 0,
  },
)

const emit = defineEmits<{
  close: []
}>()

let autoCloseTimer: ReturnType<typeof setTimeout> | undefined

const clearAutoCloseTimer = () => {
  clearTimeout(autoCloseTimer)
  autoCloseTimer = undefined
}

watch(
  () => props.status,
  (current) => {
    clearAutoCloseTimer()
    if (!current) return
    if (props.autoCloseMs > 0 && current.type !== 'error' && current.type !== 'warning') {
      autoCloseTimer = setTimeout(() => {
        autoCloseTimer = undefined
        if (props.status === current) emit('close')
      }, props.autoCloseMs)
    }
  },
  { immediate: true },
)

onBeforeUnmount(clearAutoCloseTimer)

const handleClose = () => {
  clearAutoCloseTimer()
  emit('close')
}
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
    @close="handleClose"
  />
</template>

<style scoped>
.qms-settings-feedback-alert {
  border-radius: var(--qms-radius-inner, 12px);
}
</style>
