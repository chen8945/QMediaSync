<script setup lang="ts">
import { Check } from '@element-plus/icons-vue'

withDefaults(
  defineProps<{
    dirty: boolean
    saving?: boolean
    saveDisabled?: boolean
    message?: string
    saveLabel?: string
    discardLabel?: string
    showDiscard?: boolean
  }>(),
  {
    saving: false,
    saveDisabled: false,
    message: '当前有未保存的更改',
    saveLabel: '保存设置',
    discardLabel: '放弃更改',
    showDiscard: true,
  },
)

const emit = defineEmits<{
  save: []
  discard: []
}>()
</script>

<template>
  <Transition name="qms-dirty-bar">
    <div v-if="dirty" class="qms-dirty-bar" role="region" aria-live="polite" :aria-label="message">
      <div class="qms-dirty-bar__info">
        <span class="qms-dirty-bar__dot" aria-hidden="true" />
        <span class="qms-dirty-bar__message">{{ message }}</span>
      </div>
      <div class="qms-dirty-bar__actions">
        <el-button v-if="showDiscard" :disabled="saving" @click="emit('discard')">
          {{ discardLabel }}
        </el-button>
        <el-button
          type="primary"
          :icon="Check"
          :loading="saving"
          :disabled="saving || saveDisabled"
          @click="emit('save')"
        >
          {{ saveLabel }}
        </el-button>
      </div>
    </div>
  </Transition>
</template>

<style scoped>
.qms-dirty-bar {
  position: sticky;
  bottom: 12px;
  z-index: var(--qms-z-sticky, 9);
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 12px 16px;
  margin-top: 20px;
  padding: 12px 18px;
  background: var(--qms-bg-surface, var(--el-bg-color));
  border: 1px solid var(--qms-brand-border, var(--el-color-primary-light-7));
  border-radius: var(--qms-radius-inner, 12px);
  box-shadow: var(--qms-shadow-pop, 0 14px 40px -4px rgba(0, 0, 0, 0.16));
}

.qms-dirty-bar-enter-active {
  transition:
    opacity var(--qms-duration-base, 180ms) var(--qms-ease-out, ease-out),
    transform var(--qms-duration-base, 180ms) var(--qms-ease-out, ease-out);
}

.qms-dirty-bar-leave-active {
  transition:
    opacity var(--qms-duration-fast, 120ms) var(--qms-ease-in, ease-in),
    transform var(--qms-duration-fast, 120ms) var(--qms-ease-in, ease-in);
}

.qms-dirty-bar-enter-from,
.qms-dirty-bar-leave-to {
  opacity: 0;
  transform: translateY(8px);
}

.qms-dirty-bar__info {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.qms-dirty-bar__dot {
  width: 8px;
  height: 8px;
  flex-shrink: 0;
  border-radius: var(--qms-radius-pill, 999px);
  background: var(--qms-status-waiting, var(--el-color-warning));
}

.qms-dirty-bar__message {
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 500;
  line-height: 1.4;
}

.qms-dirty-bar__actions {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-left: auto;
}

.qms-dirty-bar__actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

@media (max-width: 768px) {
  .qms-dirty-bar {
    bottom: calc(8px + env(safe-area-inset-bottom, 0px));
    margin-top: 12px;
    padding: 8px 12px;
    gap: 8px 10px;
  }

  .qms-dirty-bar__info {
    flex: 1 1 auto;
  }

  .qms-dirty-bar__message {
    font-size: var(--qms-font-size-caption, 12px);
    line-height: 1.35;
  }

  .qms-dirty-bar__actions {
    flex: 1 0 auto;
    gap: 8px;
    justify-content: flex-end;
  }

  .qms-dirty-bar__actions :deep(.el-button) {
    min-height: 44px;
    height: auto;
    padding: 8px 14px;
    font-size: var(--qms-font-size-control-sm, 12px);
  }
}

@media (max-width: 768px) and (pointer: coarse) {
  .qms-dirty-bar__actions :deep(.el-button) {
    min-height: 44px;
  }
}

@media (max-width: 360px) {
  .qms-dirty-bar__actions {
    width: 100%;
  }
}
</style>
