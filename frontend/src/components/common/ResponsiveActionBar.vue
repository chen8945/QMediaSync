<script setup lang="ts">
withDefaults(
  defineProps<{
    isMobile?: boolean
    embedded?: boolean
  }>(),
  {
    isMobile: false,
    embedded: false,
  },
)
</script>

<template>
  <div
    class="qms-action-bar responsive-action-bar"
    :class="{
      'responsive-action-bar--mobile': isMobile,
      'responsive-action-bar--embedded': embedded,
    }"
  >
    <div class="responsive-action-bar__actions">
      <slot name="actions" />
    </div>
    <div v-if="$slots.help" class="responsive-action-bar__help">
      <slot name="help" />
    </div>
  </div>
</template>

<style scoped>
.responsive-action-bar {
  display: flex;
  flex-wrap: wrap;
  gap: 16px;
  padding: 16px 20px;
  background: var(--qms-bg-surface, var(--el-bg-color));
  border: 1px solid var(--qms-border-subtle, var(--el-border-color-lighter));
  border-radius: var(--qms-radius-card, 18px);
  box-shadow: var(--qms-shadow-sm, 0 1px 2px rgba(0, 0, 0, 0.04));
  align-items: center;
}

.responsive-action-bar__actions {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
}

.responsive-action-bar__actions :deep(.el-button + .el-button),
.responsive-action-bar__actions > :deep(* + .el-button) {
  margin-left: 0;
}

.responsive-action-bar__help {
  flex: 1;
  min-width: 200px;
}

.responsive-action-bar__help :deep(p) {
  margin: 0;
  font-size: var(--qms-font-size-caption, 12.5px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  line-height: 1.6;
}

.responsive-action-bar--mobile {
  flex-direction: column;
  align-items: stretch;
  padding: 12px 14px;
  gap: 10px;
  border-radius: var(--qms-radius-inner, 12px);
}

.responsive-action-bar--mobile .responsive-action-bar__actions {
  align-items: center;
  gap: 8px;
}

.responsive-action-bar--mobile .responsive-action-bar__actions > :deep(*) {
  flex: 1 1 130px;
  min-width: 0;
}

.responsive-action-bar--mobile .responsive-action-bar__actions > :deep(*:only-child) {
  flex: 0 1 auto;
  min-width: 140px;
}

.responsive-action-bar--mobile .responsive-action-bar__actions > :deep(.el-button) {
  justify-content: center;
}

.responsive-action-bar--mobile .responsive-action-bar__actions > :deep(:not(.el-button)) {
  display: inline-flex;
}

.responsive-action-bar--mobile
  .responsive-action-bar__actions
  > :deep(:not(.el-button) > .el-button) {
  width: 100%;
  justify-content: center;
}

.responsive-action-bar--mobile .responsive-action-bar__actions :deep(.el-button--large) {
  --el-button-size: var(--qms-control-height-cta, 40px);
  height: var(--qms-control-height-cta, 40px);
  min-height: 40px;
  padding: 8px 14px;
  font-size: var(--qms-font-size-control, 13.5px);
}

.responsive-action-bar--mobile .responsive-action-bar__help {
  min-width: 0;
}

.responsive-action-bar--embedded {
  margin: 0;
  padding: 16px 20px;
  background: transparent;
  border: 0;
  border-top: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  border-radius: 0;
  box-shadow: none;
}

.responsive-action-bar--embedded.responsive-action-bar--mobile {
  padding: 12px 14px;
  border-radius: 0;
}
</style>
