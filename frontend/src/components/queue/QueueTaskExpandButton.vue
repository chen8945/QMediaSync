<script setup lang="ts">
import { ArrowRight } from '@element-plus/icons-vue'

defineProps<{
  expanded: boolean
  label: string
  controls?: string
}>()

const emit = defineEmits<{
  toggle: []
}>()
</script>

<template>
  <button
    type="button"
    class="queue-task-expand-button"
    :class="{ 'is-expanded': expanded }"
    :aria-label="label"
    :title="label"
    :aria-expanded="expanded"
    :aria-controls="controls"
    @click.stop="emit('toggle')"
  >
    <el-icon class="queue-task-expand-icon" aria-hidden="true">
      <ArrowRight />
    </el-icon>
  </button>
</template>

<style scoped>
.queue-task-expand-button {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  padding: 0;
  border: 0;
  border-radius: var(--qms-radius-pill, 999px);
  background: transparent;
  color: var(--qms-text-muted);
  cursor: pointer;
  transition:
    transform var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease),
    background-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease);
}

.queue-task-expand-button:hover {
  background: var(--qms-bg-hover);
  color: var(--qms-text-primary);
}

.queue-task-expand-button:focus-visible {
  outline: 2px solid var(--qms-brand);
  outline-offset: 1px;
}

.queue-task-expand-button.is-expanded {
  color: var(--qms-brand);
}

.queue-task-expand-button.is-expanded:hover {
  background: var(--qms-brand-soft);
  color: var(--qms-brand);
}

.queue-task-expand-icon {
  font-size: 13px;
  transition: transform var(--qms-duration-base, 180ms) var(--qms-ease-out, ease);
}

.queue-task-expand-button.is-expanded .queue-task-expand-icon {
  transform: rotate(90deg);
}

@media (prefers-reduced-motion: reduce) {
  .queue-task-expand-button,
  .queue-task-expand-icon {
    transition: none;
  }
}
</style>
