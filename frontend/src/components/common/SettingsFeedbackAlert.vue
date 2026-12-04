<script setup lang="ts">
import { onBeforeUnmount, watch } from 'vue'
import { useFeedbackScroll } from '@/composables/useFeedbackScroll'

export interface SettingsFeedback {
  title: string
  type: 'success' | 'warning' | 'error' | 'info'
  description: string
  /** 是否自动滚动到反馈条；缺省 true，非保存/测试类反馈（如首次读取、后台加载）应传 false。 */
  reveal?: boolean
}

const props = withDefaults(
  defineProps<{
    status: SettingsFeedback | null
    closable?: boolean
    showIcon?: boolean
    role?: 'status' | 'alert'
    /** 成功/信息类反馈在指定毫秒后自动触发 close；0 表示不自动关闭，警告与错误反馈始终保留。 */
    autoCloseMs?: number
    /** 新反馈出现时若不在内容视口中，自动滚动到可见位置。 */
    autoReveal?: boolean
  }>(),
  {
    closable: true,
    showIcon: true,
    role: undefined,
    autoCloseMs: 0,
    autoReveal: true,
  },
)

const emit = defineEmits<{
  close: []
}>()

const { feedbackRef, revealFeedback } = useFeedbackScroll(() => props.status)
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
    if (props.autoReveal && current.reveal !== false) void revealFeedback()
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
    ref="feedbackRef"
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
