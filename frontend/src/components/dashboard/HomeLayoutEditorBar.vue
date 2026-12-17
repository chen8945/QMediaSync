<script setup lang="ts">
import { computed } from 'vue'
import { Check, Hide, RefreshLeft, View } from '@element-plus/icons-vue'
import { DEFAULT_HOME_CARD_ORDER, HOME_CARD_META, type HomeCardId } from '@/utils/homeLayoutPrefs'

const props = defineProps<{
  hidden: readonly HomeCardId[]
  onboardingActive: boolean
  isDefault: boolean
}>()

const emit = defineEmits<{
  toggleCard: [id: HomeCardId]
  toggleOnboarding: []
  reset: []
  done: []
}>()

const hiddenSet = computed(() => new Set<HomeCardId>(props.hidden))

const cardOptions = computed(() =>
  DEFAULT_HOME_CARD_ORDER.map((id) => ({
    id,
    label: HOME_CARD_META[id].label,
    visible: !hiddenSet.value.has(id),
  })),
)
</script>

<template>
  <section class="qms-card-sm home-layout-editor-bar" aria-label="自定义首页布局">
    <div class="editor-bar-top">
      <div class="editor-bar-copy">
        <h2 class="editor-bar-title">自定义首页布局</h2>
        <span class="editor-bar-hint">
          拖动手柄自由调整位置，点卡片列宽切换宽窄，点击开关显示或隐藏模块；隐藏后不会发起后台请求
        </span>
      </div>
      <div class="editor-bar-actions">
        <el-button size="small" :icon="RefreshLeft" :disabled="isDefault" @click="emit('reset')">
          恢复默认
        </el-button>
        <el-button size="small" type="primary" :icon="Check" @click="emit('done')">
          完成
        </el-button>
      </div>
    </div>

    <div class="editor-card-chips" role="group" aria-label="首页模块显示开关">
      <button
        type="button"
        class="editor-card-chip"
        :class="{ 'is-visible': onboardingActive, 'is-hidden': !onboardingActive }"
        :aria-pressed="onboardingActive"
        @click="emit('toggleOnboarding')"
      >
        <el-icon class="chip-icon" aria-hidden="true">
          <View v-if="onboardingActive" />
          <Hide v-else />
        </el-icon>
        <span>快速上手</span>
      </button>
      <button
        v-for="item in cardOptions"
        :key="item.id"
        type="button"
        class="editor-card-chip"
        :class="{ 'is-visible': item.visible, 'is-hidden': !item.visible }"
        :aria-pressed="item.visible"
        @click="emit('toggleCard', item.id)"
      >
        <el-icon class="chip-icon" aria-hidden="true">
          <View v-if="item.visible" />
          <Hide v-else />
        </el-icon>
        <span>{{ item.label }}</span>
      </button>
    </div>
  </section>
</template>

<style scoped>
.home-layout-editor-bar {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px 16px;
  border-color: var(--qms-brand-border, var(--el-color-primary-light-5));
  background: var(--qms-bg-surface, var(--el-bg-color));
  animation: editor-bar-in var(--qms-duration-fast, 160ms) var(--qms-ease-out, ease-out) both;
}

@keyframes editor-bar-in {
  from {
    opacity: 0;
    transform: scale(0.985);
  }
}

.editor-bar-top {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 14px;
}

.editor-bar-copy {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 4px 10px;
  min-width: 0;
}

.editor-bar-title {
  margin: 0;
  font-size: var(--qms-font-size-body, 14px);
  font-weight: 600;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  white-space: nowrap;
  text-wrap: balance;
}

.editor-bar-hint {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  line-height: 1.4;
}

.editor-bar-actions {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}

.editor-bar-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.editor-card-chips {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.editor-card-chip {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  min-height: 32px;
  padding: 0 12px;
  border-radius: var(--qms-radius-pill, 999px);
  border: 1px solid var(--qms-border-default, var(--el-border-color));
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font: inherit;
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 500;
  cursor: pointer;
  user-select: none;
  touch-action: manipulation;
  transition:
    border-color var(--qms-duration-fast) var(--qms-ease-out),
    background-color var(--qms-duration-fast) var(--qms-ease-out),
    color var(--qms-duration-fast) var(--qms-ease-out);
}

@media (hover: hover) {
  .editor-card-chip:hover {
    border-color: var(--qms-brand-border, var(--el-color-primary-light-5));
  }
}

@media (max-width: 768px) {
  .editor-card-chip {
    min-height: 44px;
  }
}

.editor-card-chip.is-visible {
  border-color: var(--qms-brand-border, var(--el-color-primary-light-5));
  background: var(--qms-brand-soft, var(--el-color-primary-light-9));
  color: var(--qms-brand, var(--el-color-primary));
}

.editor-card-chip.is-hidden {
  border-style: dashed;
  opacity: 0.78;
}

.editor-card-chip:focus-visible {
  outline: 2px solid var(--qms-brand, var(--el-color-primary));
  outline-offset: 2px;
}

.chip-icon {
  font-size: 13px;
}

@media (max-width: 768px) {
  .home-layout-editor-bar {
    padding: 12px 14px;
  }

  .editor-bar-actions {
    width: 100%;
    justify-content: flex-end;
  }
}

@media (prefers-reduced-motion: reduce) {
  .home-layout-editor-bar {
    animation: none;
  }
}
</style>
