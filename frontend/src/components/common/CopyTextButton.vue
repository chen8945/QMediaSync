<script setup lang="ts">
import { computed, onUnmounted, ref } from 'vue'
import { Check, CopyDocument } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { copyText } from '@/utils/clipboard'

type ButtonType = '' | 'default' | 'primary' | 'success' | 'warning' | 'danger' | 'info'
type ButtonSize = 'small' | 'default' | 'large'

const props = withDefaults(
  defineProps<{
    text: string
    label?: string
    copiedLabel?: string
    successMessage?: string
    errorMessage?: string
    size?: ButtonSize
    type?: ButtonType
    link?: boolean
    textButton?: boolean
    iconOnly?: boolean
    disabled?: boolean
    ariaLabel?: string
  }>(),
  {
    label: '复制',
    copiedLabel: '已复制',
    successMessage: '已复制到剪贴板',
    errorMessage: '复制失败，请手动复制',
    size: 'small',
    type: 'primary',
    link: true,
    textButton: false,
    iconOnly: false,
    disabled: false,
    ariaLabel: undefined,
  },
)

const emit = defineEmits<{
  copied: [text: string]
  failed: []
}>()

const copied = ref(false)
let resetTimer: ReturnType<typeof setTimeout> | null = null
let isUnmounted = false

const clearResetTimer = () => {
  if (resetTimer !== null) {
    clearTimeout(resetTimer)
    resetTimer = null
  }
}

const resolvedAriaLabel = computed(() => {
  if (props.ariaLabel) return props.ariaLabel
  return copied.value ? props.copiedLabel : props.label
})

const handleCopy = async () => {
  if (props.disabled || !props.text) return

  const textToCopy = props.text
  const ok = await copyText(textToCopy)
  if (isUnmounted) return

  if (ok) {
    copied.value = true
    clearResetTimer()
    resetTimer = setTimeout(() => {
      copied.value = false
      resetTimer = null
    }, 1500)
    if (props.successMessage) {
      ElMessage.success(props.successMessage)
    }
    emit('copied', textToCopy)
    return
  }

  if (props.errorMessage) {
    ElMessage.error(props.errorMessage)
  }
  emit('failed')
}

onUnmounted(() => {
  isUnmounted = true
  clearResetTimer()
})
</script>

<template>
  <el-button
    class="qms-copy-button"
    :class="{ 'is-icon-only': iconOnly, 'is-copied': copied }"
    :type="copied ? 'success' : type"
    :size="size"
    :link="link"
    :text="textButton"
    :icon="copied ? Check : CopyDocument"
    :disabled="disabled || !text"
    :title="resolvedAriaLabel"
    :aria-label="resolvedAriaLabel"
    @click="handleCopy"
  >
    <span
      v-if="!iconOnly"
      class="qms-copy-button__label"
      :data-label="label"
      :data-copied-label="copiedLabel"
    >
      <span class="qms-copy-button__text">{{ copied ? copiedLabel : label }}</span>
    </span>
  </el-button>
</template>

<style scoped>
.qms-copy-button {
  position: relative;
  flex-shrink: 0;
  touch-action: manipulation;
  user-select: none;
}

.qms-copy-button.is-icon-only::after {
  content: '';
  position: absolute;
  inset: -6px;
}

@media (pointer: coarse) {
  .qms-copy-button.is-icon-only::after {
    inset: -10px;
  }
}

.qms-copy-button__label {
  display: inline-grid;
  align-items: center;
  justify-items: center;
}

.qms-copy-button__label::before,
.qms-copy-button__label::after {
  grid-area: 1 / 1;
  height: 0;
  overflow: hidden;
  visibility: hidden;
  pointer-events: none;
  user-select: none;
}

.qms-copy-button__label::before {
  content: attr(data-label);
}

.qms-copy-button__label::after {
  content: attr(data-copied-label);
}

.qms-copy-button__text {
  grid-area: 1 / 1;
}

.qms-copy-button.is-copied :deep(.el-icon) {
  animation: qms-copy-check-pop var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out) both;
}

@keyframes qms-copy-check-pop {
  from {
    transform: scale(0.6);
    opacity: 0.5;
  }
}

.qms-copy-button.is-icon-only:not(.is-copied) {
  --el-button-text-color: var(--qms-text-muted, var(--el-text-color-placeholder));
  --el-button-hover-link-text-color: var(--qms-brand, var(--el-color-primary));
  --el-button-hover-text-color: var(--qms-brand, var(--el-color-primary));
  --el-button-active-color: var(--qms-brand-active, var(--qms-brand, var(--el-color-primary)));
}

@media (hover: hover) {
  .qms-copy-button.is-icon-only:not(.is-copied):not(.is-disabled):hover {
    color: var(--qms-brand, var(--el-color-primary));
  }
}

.qms-copy-button.is-icon-only:not(.is-copied):not(.is-disabled):focus-visible {
  color: var(--qms-brand, var(--el-color-primary));
}
</style>
