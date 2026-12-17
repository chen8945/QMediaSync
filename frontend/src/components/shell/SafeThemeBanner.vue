<template>
  <!-- 安全模式逃生条（?safe_theme=1）：使用高优先级内联样式，确保极端场景下依然可读可点 -->
  <div
    v-if="safeModeActive"
    class="safe-theme-banner"
    role="region"
    aria-label="外观安全模式"
    style="
      background: #fffbeb;
      color: #92400e;
      border-bottom: 1px solid #fcd34d;
      padding: 10px 18px;
      font-size: 13px;
      line-height: 1.4;
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 12px;
      flex-wrap: wrap;
      position: relative;
      z-index: 9999;
      flex: 0 0 auto;
    "
  >
    <span style="color: #92400e; font-weight: 500">
      安全模式（?safe_theme=1）：已跳过自定义 CSS，可一键清空或退出安全模式
    </span>
    <div style="display: flex; align-items: center; gap: 8px; flex-wrap: wrap">
      <button
        type="button"
        class="safe-theme-banner__btn"
        style="
          background: #ffffff;
          color: #92400e;
          border: 1px solid #f59e0b;
          border-radius: 8px;
          padding: 6px 12px;
          min-height: 32px;
          font-size: 12px;
          font-weight: 500;
          cursor: pointer;
          touch-action: manipulation;
          user-select: none;
        "
        @click="handleExitSafeMode"
      >
        退出安全模式
      </button>
      <button
        type="button"
        class="safe-theme-banner__btn"
        style="
          background: #b45309;
          color: #ffffff;
          border: 0;
          border-radius: 8px;
          padding: 6px 12px;
          min-height: 32px;
          font-size: 12px;
          font-weight: 500;
          cursor: pointer;
          touch-action: manipulation;
          user-select: none;
        "
        @click="handleClearAndExit"
      >
        清空并恢复
      </button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { useSafeThemeActions } from '@/composables/useAppearance'

// 逃生条刻意使用固定的高对比内联配色，不跟随主题 Token：自定义 CSS 或主题变量损坏时仍须可读可点。
const {
  safeModeActive,
  clearCustomCssAndExitSafeMode: handleClearAndExit,
  exitSafeMode: handleExitSafeMode,
} = useSafeThemeActions()
</script>

<style scoped>
@media (max-width: 768px) {
  .safe-theme-banner {
    padding: calc(8px + env(safe-area-inset-top, 0px)) max(12px, env(safe-area-inset-right, 0px))
      8px max(12px, env(safe-area-inset-left, 0px)) !important;
    font-size: 12px !important;
    gap: 8px !important;
  }

  .safe-theme-banner__btn {
    min-height: 36px !important;
    padding: 6px 12px !important;
  }
}
</style>
