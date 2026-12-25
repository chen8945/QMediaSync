<script setup lang="ts">
export type EntityCardStatusTone = 'running' | 'waiting' | 'idle' | 'danger' | 'none'

withDefaults(
  defineProps<{
    statusTone?: EntityCardStatusTone
    ariaLabel?: string
    footerSinglePrimary?: boolean
  }>(),
  {
    statusTone: 'idle',
    ariaLabel: undefined,
    footerSinglePrimary: false,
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

    <footer
      v-if="$slots.footer"
      class="qms-entity-card__footer"
      :class="{
        'qms-entity-card__footer--single-primary': footerSinglePrimary,
      }"
    >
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
}

.qms-card-status-bar {
  flex-shrink: 0;
}

.qms-card-status-bar--running {
  background: var(--qms-status-running-bar, var(--qms-status-running, var(--el-color-success)));
}

.qms-card-status-bar--waiting {
  background: var(--qms-status-waiting-bar, var(--qms-status-waiting, var(--el-color-warning)));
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
  min-width: 0;
  padding: 18px 20px 12px;
}

.qms-entity-card__body {
  flex: 1 1 auto;
  min-width: 0;
  padding: 16px 20px;
}

.qms-entity-card__header + .qms-entity-card__body {
  padding-top: 0;
}

/* 使用 :where(...) 压低默认底栏权重，确保 components.css 的网格布局及用户自定义 CSS 无需依赖加载顺序即可稳定生效。 */
:where(.qms-entity-card__footer) {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  padding: 12px 20px;
  background: transparent;
  border-top: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
}

.qms-entity-card__footer :deep(.el-button + .el-button) {
  margin-left: 0;
}

@media (max-width: 768px) {
  .qms-entity-card__header {
    padding: 14px 16px 10px;
  }

  .qms-entity-card__body {
    padding: 14px 16px;
  }

  .qms-entity-card__header + .qms-entity-card__body {
    padding-top: 0;
  }

  :where(.qms-entity-card__footer) {
    padding: 10px 16px;
  }
}
</style>
