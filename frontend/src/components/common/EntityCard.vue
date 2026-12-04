<script setup lang="ts">
export type EntityCardStatusTone = 'running' | 'waiting' | 'idle' | 'danger' | 'none'

withDefaults(
  defineProps<{
    statusTone?: EntityCardStatusTone
    ariaLabel?: string
  }>(),
  {
    statusTone: 'idle',
    ariaLabel: undefined,
  },
)

defineSlots<{
  header?: () => unknown
  default?: () => unknown
  footer?: () => unknown
}>()
</script>

<template>
  <article
    class="qms-card qms-entity-card"
    :class="`qms-entity-card--${statusTone}`"
    :aria-label="ariaLabel"
  >
    <div
      v-if="statusTone !== 'none'"
      class="qms-card-status-bar"
      :class="`qms-card-status-bar--${statusTone}`"
      aria-hidden="true"
    />

    <header v-if="$slots.header" class="qms-entity-card__header">
      <slot name="header" />
    </header>

    <div class="qms-entity-card__body">
      <slot />
    </div>

    <footer v-if="$slots.footer" class="qms-entity-card__footer">
      <slot name="footer" />
    </footer>
  </article>
</template>

<style scoped>
.qms-entity-card {
  display: flex;
  flex-direction: column;
  min-width: 0;
  overflow: hidden;
  background: var(--qms-bg-surface, var(--el-bg-color));
  border: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
  border-radius: var(--qms-radius-card, 18px);
  box-shadow: var(--qms-shadow-sm, 0 1px 2px rgba(0, 0, 0, 0.04));
  transition: border-color 0.15s ease;
}

.qms-entity-card:hover {
  border-color: var(--qms-border-strong, var(--el-border-color));
}

.qms-card-status-bar {
  width: 100%;
  height: 3px;
  flex-shrink: 0;
}

.qms-card-status-bar--running {
  background: var(--qms-status-running, var(--el-color-success));
}

.qms-card-status-bar--waiting {
  background: var(--qms-status-waiting, var(--el-color-warning));
}

.qms-card-status-bar--danger {
  background: var(--qms-status-danger, var(--el-color-danger));
}

.qms-card-status-bar--idle {
  background: var(--qms-status-idle, var(--el-border-color));
}

.qms-entity-card__header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  padding: 16px 20px;
  border-bottom: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
}

.qms-entity-card__body {
  flex: 1 1 auto;
  min-width: 0;
  padding: 16px 20px;
}

.qms-entity-card__footer {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  padding: 12px 20px;
  background: var(--qms-bg-subtle, var(--el-fill-color-lighter));
  border-top: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
}

.qms-entity-card__footer :deep(.el-button + .el-button) {
  margin-left: 0;
}

@media (max-width: 768px) {
  .qms-entity-card__header,
  .qms-entity-card__body {
    padding: 14px 16px;
  }

  .qms-entity-card__footer {
    padding: 10px 16px;
  }
}

@media (prefers-reduced-motion: reduce) {
  .qms-entity-card {
    transition: none;
  }
}
</style>
