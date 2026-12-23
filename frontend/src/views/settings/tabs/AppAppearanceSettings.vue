<script setup lang="ts">
import { computed, ref, useTemplateRef, watch } from 'vue'
import { Check } from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert, {
  type SettingsFeedback,
} from '@/components/common/SettingsFeedbackAlert.vue'
import { useAppearance, useSafeThemeActions } from '@/composables/useAppearance'
import { useDeviceType } from '@/composables/useDeviceType'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import {
  formatCustomCssByteSize,
  getCustomCssByteLength,
  MAX_CUSTOM_CSS_BYTES,
  type ThemeTransitionOrigin,
} from '@/theme/appearance'
import {
  resolveContrastingInk,
  resolvePreviewBrandColor,
  type AccentDefinition,
  type AccentPreference,
  type BuiltinThemeId,
  type ThemeDefinition,
} from '@/theme/registry'
import { formatFileSize } from '@/utils/fileSizeUtils'
import { useTaskToastPrefs } from '@/utils/taskToastPrefs'

withDefaults(
  defineProps<{
    embedded?: boolean
  }>(),
  {
    embedded: false,
  },
)

const { isMobile: checkIsMobile } = useDeviceType()

const {
  themes,
  accents,
  themePreference,
  accentPreference,
  preferredLightTheme,
  preferredDarkTheme,
  resolvedTheme,
  isDark,
  customCss,
  customCssEnabled,
  setTheme,
  setAccent,
  applyCustomCss,
  setCustomCssEnabled,
  resetCustomCss,
  exportCustomCss,
  importCustomCss,
} = useAppearance()

const { safeModeActive, clearCustomCssAndExitSafeMode, exitSafeMode } = useSafeThemeActions()
const {
  prefs: taskToastPrefs,
  setOnFailure: setTaskToastOnFailure,
  setOnSuccess: setTaskToastOnSuccess,
  setShowTabTaskTitle: setTaskShowTabTitle,
} = useTaskToastPrefs()

const draftCss = ref(customCss.value)
const feedbackError = ref('')
const feedbackWarnings = ref<string[]>([])
const fileInputRef = useTemplateRef<HTMLInputElement>('fileInputRef')
const accentButtonsRef = useTemplateRef<HTMLButtonElement[]>('accentButtonsRef')
const {
  isDirty: hasUnsavedCss,
  markSaved: markCssSaved,
  discard: discardCss,
} = useSettingsDirty(draftCss)
markCssSaved(customCss.value)

watch(customCss, (next) => {
  if (draftCss.value !== next) {
    draftCss.value = next
  }
  markCssSaved(next)
})

const followSystem = computed({
  get: () => themePreference.value === 'system',
  set: (enabled: boolean) => {
    setTheme(enabled ? 'system' : resolvedTheme.value.id)
  },
})

const followSystemDescription = computed(
  () =>
    `自动随设备浅色或深色模式切换（浅色：${preferredLightTheme.value.label} · 深色：${preferredDarkTheme.value.label}）`,
)

const customCssSwitch = computed({
  get: () => customCssEnabled.value,
  set: (enabled: boolean) => {
    setCustomCssEnabled(enabled)
  },
})

const showTabTaskTitleSwitch = computed({
  get: () => taskToastPrefs.value.showTabTaskTitle,
  set: (enabled: boolean) => {
    setTaskShowTabTitle(enabled)
  },
})

const taskToastFailureSwitch = computed({
  get: () => taskToastPrefs.value.onFailure,
  set: (enabled: boolean) => {
    setTaskToastOnFailure(enabled)
  },
})

const taskToastSuccessSwitch = computed({
  get: () => taskToastPrefs.value.onSuccess,
  set: (enabled: boolean) => {
    setTaskToastOnSuccess(enabled)
  },
})

const maxCustomCssSizeLabel = formatFileSize(MAX_CUSTOM_CSS_BYTES, { decimals: 0 })
const draftBytes = computed(() => getCustomCssByteLength(draftCss.value))
const isOverSizeLimit = computed(() => draftBytes.value > MAX_CUSTOM_CSS_BYTES)
const hasCopyableCss = computed(() => draftCss.value.trim().length > 0)
const hasExportableCss = computed(() => customCss.value.trim().length > 0)
const errorFeedback = computed<SettingsFeedback | null>(() =>
  feedbackError.value ? { title: feedbackError.value, type: 'error', description: '' } : null,
)
const warningFeedback = computed<SettingsFeedback | null>(() =>
  feedbackWarnings.value.length > 0
    ? {
        title: '自定义样式已应用，存在提示',
        type: 'warning',
        description: feedbackWarnings.value.join('；'),
      }
    : null,
)

const isThemeCardSelected = (themeId: BuiltinThemeId): boolean => resolvedTheme.value.id === themeId

const getThemeCardBadge = (themeId: BuiltinThemeId, fallbackBadge: string): string => {
  if (!isThemeCardSelected(themeId)) return fallbackBadge
  return followSystem.value ? '跟随系统' : '使用中'
}

const getThemePreviewBrand = (theme: ThemeDefinition): string =>
  resolvePreviewBrandColor(theme, accentPreference.value)

const getAccentSwatchColor = (accent: AccentDefinition): string => {
  if (accent.id === 'theme') {
    return resolvedTheme.value.preview.brand
  }
  return isDark.value ? accent.darkColor : accent.lightColor
}

const getAccentCheckColor = (accent: AccentDefinition): string =>
  resolveContrastingInk(getAccentSwatchColor(accent))

const handleSelectAccent = (accentId: AccentPreference) => {
  setAccent(accentId)
}

const handleAccentKeydown = (event: KeyboardEvent, index: number) => {
  const total = accents.length
  let nextIndex = -1
  if (event.key === 'ArrowRight' || event.key === 'ArrowDown') {
    nextIndex = (index + 1) % total
  } else if (event.key === 'ArrowLeft' || event.key === 'ArrowUp') {
    nextIndex = (index - 1 + total) % total
  } else if (event.key === 'Home') {
    nextIndex = 0
  } else if (event.key === 'End') {
    nextIndex = total - 1
  }
  if (nextIndex < 0) return
  event.preventDefault()
  const targetAccent = accents[nextIndex]
  if (!targetAccent) return
  setAccent(targetAccent.id)
  accentButtonsRef.value?.[nextIndex]?.focus()
}

const resolveClickOrigin = (event?: MouseEvent): ThemeTransitionOrigin | undefined => {
  if (!event) return undefined
  if (event.clientX || event.clientY) {
    return { x: event.clientX, y: event.clientY }
  }
  const el = event.currentTarget instanceof HTMLElement ? event.currentTarget : null
  if (el) {
    const rect = el.getBoundingClientRect()
    return { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 }
  }
  return undefined
}

const handleSelectTheme = (themeId: BuiltinThemeId, event?: MouseEvent) => {
  const wasFollowSystem = followSystem.value
  setTheme(themeId, resolveClickOrigin(event))
  if (wasFollowSystem) {
    const label = themes.find((item) => item.id === themeId)?.label ?? themeId
    ElMessage.info(`已关闭跟随系统，固定为「${label}」`)
  }
}

const handleApplyCss = () => {
  const result = applyCustomCss(draftCss.value)
  feedbackError.value = result.ok ? '' : (result.error ?? '自定义样式校验未通过')
  feedbackWarnings.value = result.warnings

  if (!result.ok) {
    return
  }

  markCssSaved(draftCss.value)
  if (result.warnings.length > 0) {
    return
  }
  if (draftCss.value.trim()) {
    ElMessage.success('自定义样式已应用')
  } else {
    ElMessage.success('已清空自定义样式')
  }
}

const handleDiscardCss = () => {
  discardCss()
  feedbackError.value = ''
  feedbackWarnings.value = []
}

const handleResetCss = () => {
  resetCustomCss()
  draftCss.value = ''
  markCssSaved('')
  feedbackError.value = ''
  feedbackWarnings.value = []
  ElMessage.success('已恢复默认样式')
}

const triggerImportCss = () => {
  fileInputRef.value?.click()
}

const handleImportFile = async (event: Event) => {
  const input = event.target as HTMLInputElement | null
  const file = input?.files?.[0]
  if (!file) return

  try {
    if (file.size > MAX_CUSTOM_CSS_BYTES * 2) {
      feedbackError.value = `所选样式文件过大，请控制在 ${maxCustomCssSizeLabel} 以内`
      feedbackWarnings.value = []
      return
    }
    const content = await file.text()
    const result = importCustomCss(content)
    feedbackError.value = result.ok ? '' : (result.error ?? '导入样式校验未通过')
    feedbackWarnings.value = result.warnings

    if (!result.ok) {
      return
    }

    draftCss.value = content
    if (result.warnings.length === 0) {
      ElMessage.success('样式文件已导入并应用')
    }
  } catch {
    feedbackError.value = '读取样式文件失败，请确认文件可正常读取。'
    feedbackWarnings.value = []
  } finally {
    if (input) input.value = ''
  }
}

const handleExportCss = () => {
  if (!exportCustomCss()) {
    ElMessage.info('当前没有可导出的已应用样式')
    return
  }
  ElMessage.success('已导出样式文件')
}

const handleClearAndExitSafeMode = () => {
  clearCustomCssAndExitSafeMode()
  draftCss.value = ''
  feedbackError.value = ''
  feedbackWarnings.value = []
  ElMessage.success('已清空自定义样式并退出安全模式')
}

const handleExitSafeMode = () => {
  exitSafeMode()
  ElMessage.success('已退出安全模式')
}
</script>

<template>
  <div class="appearance-settings-page">
    <PageHeader v-if="!embedded" />

    <div class="appearance-content">
      <section v-if="safeModeActive" class="qms-card safe-mode-card" role="status">
        <div class="safe-mode-copy">
          <div class="safe-mode-title">当前处于安全模式（?safe_theme=1）</div>
          <p class="safe-mode-desc">
            已暂时跳过全部自定义样式，你可以清空样式后恢复正常，或直接退出安全模式。
          </p>
        </div>
        <div class="safe-mode-actions">
          <el-button type="danger" size="small" @click="handleClearAndExitSafeMode">
            清空并恢复
          </el-button>
          <el-button size="small" @click="handleExitSafeMode">退出安全模式</el-button>
        </div>
      </section>

      <section class="appearance-section">
        <h2 class="qms-setting-group__title">主题配色</h2>

        <div class="theme-grid">
          <button
            v-for="theme in themes"
            :key="theme.id"
            type="button"
            class="qms-card qms-card-interactive theme-card"
            :class="{ 'is-selected': isThemeCardSelected(theme.id) }"
            :aria-pressed="isThemeCardSelected(theme.id)"
            :data-theme-option="theme.id"
            @click="handleSelectTheme(theme.id, $event)"
          >
            <div
              class="theme-preview"
              :style="{ background: theme.preview.canvas, borderColor: theme.preview.border }"
              aria-hidden="true"
            >
              <span v-if="isThemeCardSelected(theme.id)" class="theme-card-check">
                <el-icon :size="12"><Check /></el-icon>
              </span>
              <div
                class="theme-preview-sidebar"
                :style="{
                  background: theme.preview.sidebar,
                  borderRightColor: theme.preview.border,
                }"
              >
                <span
                  class="preview-bar is-accent"
                  :style="{ background: getThemePreviewBrand(theme) }"
                />
                <span class="preview-bar is-line" :style="{ background: theme.preview.ink }" />
                <span class="preview-bar is-short" :style="{ background: theme.preview.ink }" />
              </div>
              <div class="theme-preview-main">
                <div
                  class="preview-mini-card"
                  :style="{
                    background: theme.preview.surface,
                    borderColor: theme.preview.border,
                  }"
                >
                  <span
                    class="preview-bar is-brand-line"
                    :style="{ background: getThemePreviewBrand(theme) }"
                  />
                  <span class="preview-bar is-muted" :style="{ background: theme.preview.ink }" />
                </div>
                <div
                  class="preview-mini-card is-elevated"
                  :style="{
                    background: theme.preview.elevated,
                    borderColor: theme.preview.border,
                  }"
                >
                  <span class="preview-bar is-mid" :style="{ background: theme.preview.ink }" />
                  <span
                    class="preview-mini-chip"
                    :style="{ background: getThemePreviewBrand(theme) }"
                  />
                </div>
              </div>
            </div>

            <div class="theme-card-head">
              <span class="theme-card-label">{{ theme.label }}</span>
              <el-tag
                size="small"
                round
                :type="isThemeCardSelected(theme.id) ? 'primary' : 'info'"
                effect="light"
              >
                {{ getThemeCardBadge(theme.id, theme.badge) }}
              </el-tag>
            </div>

            <p class="theme-card-desc">{{ theme.description }}</p>
          </button>
        </div>

        <div class="qms-card follow-system-card">
          <SettingRow label="强调色" description="独立调整主按钮与导航激活色，也可跟随当前主题原配">
            <div class="accent-picker" role="radiogroup" aria-label="强调色">
              <button
                v-for="(accent, index) in accents"
                :key="accent.id"
                ref="accentButtonsRef"
                type="button"
                role="radio"
                class="accent-option"
                :class="{
                  'is-selected': accentPreference === accent.id,
                  'is-theme-auto': accent.id === 'theme',
                }"
                :aria-checked="accentPreference === accent.id"
                :aria-label="accent.label"
                :title="accent.label"
                :tabindex="accentPreference === accent.id ? 0 : -1"
                :data-accent-option="accent.id"
                @click="handleSelectAccent(accent.id)"
                @keydown="handleAccentKeydown($event, index)"
              >
                <span
                  class="accent-swatch"
                  :style="{ background: getAccentSwatchColor(accent) }"
                  aria-hidden="true"
                >
                  <el-icon
                    v-if="accentPreference === accent.id"
                    :size="11"
                    :style="{ color: getAccentCheckColor(accent) }"
                  >
                    <Check />
                  </el-icon>
                </span>
                <span v-if="accent.id === 'theme'" class="accent-option__text">
                  {{ accent.label }}
                </span>
              </button>
            </div>
          </SettingRow>
          <SettingRow label="跟随系统外观" :description="followSystemDescription">
            <el-switch v-model="followSystem" aria-label="跟随系统外观" />
          </SettingRow>
        </div>
      </section>

      <SettingSection title="浏览器任务提示">
        <SettingRow
          label="标签页显示运行中任务（默认关）"
          description="有后台同步、刮削、目录操作或传输任务运行时，在浏览器标签页标题显示活跃任务数与状态摘要"
        >
          <el-switch v-model="showTabTaskTitleSwitch" aria-label="标签页显示运行中任务（默认关）" />
        </SettingRow>
        <SettingRow
          label="失败提示（默认关）"
          description="后台同步、刮削、目录操作或传输任务失败时在右上角提示，同类结果 3 秒内自动合并"
        >
          <el-switch v-model="taskToastFailureSwitch" aria-label="失败提示（默认关）" />
        </SettingRow>
        <SettingRow
          label="成功提示（默认关）"
          description="后台任务完成时也在右上角提示，同类结果 3 秒内自动合并"
        >
          <el-switch v-model="taskToastSuccessSwitch" aria-label="成功提示（默认关）" />
        </SettingRow>
      </SettingSection>

      <SettingSection title="自定义样式 (CSS)">
        <SettingRow
          label="启用自定义样式"
          description="启用或暂停已应用的自定义样式，方便随时对比效果"
        >
          <el-switch v-model="customCssSwitch" aria-label="启用自定义样式" />
        </SettingRow>

        <div class="qms-settings-section-body custom-css-body">
          <p class="custom-css-hint">
            点击「应用样式」后才会生效。若误写样式导致页面异常，在网址末尾加上
            <code class="qms-mono">?safe_theme=1</code> 即可临时跳过并恢复默认（登录页不受影响）。
          </p>

          <textarea
            v-model="draftCss"
            class="custom-css-editor qms-mono"
            rows="7"
            spellcheck="false"
            autocapitalize="off"
            autocorrect="off"
            autocomplete="off"
            aria-label="自定义 CSS 样式内容"
            placeholder="html[data-theme] {
  --qms-brand: #0f685c;
  --qms-radius-card: 14px;
}"
          />

          <div class="editor-meta">
            <span class="editor-bytes qms-tabular" :class="{ 'is-over-limit': isOverSizeLimit }">
              已用 {{ formatCustomCssByteSize(draftBytes) }} / {{ maxCustomCssSizeLabel }}
            </span>
            <span v-if="hasUnsavedCss" class="editor-dirty">内容已修改，点击「应用样式」生效</span>
          </div>

          <SettingsFeedbackAlert :status="errorFeedback" :closable="false" />

          <SettingsFeedbackAlert :status="warningFeedback" :closable="false" />

          <ResponsiveActionBar :is-mobile="checkIsMobile" embedded class="custom-css-actions">
            <template #actions>
              <el-button type="primary" size="large" @click="handleApplyCss">应用样式</el-button>
              <InlineConfirmPopover
                title="确认恢复默认样式吗？"
                description="将清空当前自定义 CSS 并恢复默认外观，此操作无法撤销"
                confirm-text="恢复默认"
                confirm-type="danger"
                placement="top"
                @confirm="handleResetCss"
              >
                <template #reference>
                  <el-button size="large">恢复默认</el-button>
                </template>
              </InlineConfirmPopover>
              <CopyTextButton
                :text="draftCss"
                label="复制样式"
                copied-label="已复制"
                success-message="自定义样式已复制到剪贴板"
                aria-label="复制自定义 CSS 样式"
                size="large"
                type="default"
                :link="false"
                :disabled="!hasCopyableCss"
              />
              <el-button size="large" @click="triggerImportCss">导入样式</el-button>
              <el-button size="large" :disabled="!hasExportableCss" @click="handleExportCss">
                导出样式
              </el-button>
            </template>
          </ResponsiveActionBar>
          <input
            ref="fileInputRef"
            type="file"
            accept=".css,text/css"
            class="sr-only-input"
            @change="handleImportFile"
          />

          <div class="qms-grouped-list token-hints">
            <div class="qms-grouped-row">
              <span class="token-hint-label">常用配色变量</span>
              <span class="token-hint-value qms-mono">
                --qms-brand · --qms-bg-canvas · --qms-bg-surface
              </span>
            </div>
            <div class="qms-grouped-row">
              <span class="token-hint-label">圆角与布局</span>
              <span class="token-hint-value qms-mono">
                --qms-radius-card · --qms-radius-inner · --qms-sidebar-width
              </span>
            </div>
            <div class="qms-grouped-row">
              <span class="token-hint-label">按页面定制</span>
              <span class="token-hint-value qms-mono">
                [data-qms-page="home"] .qms-card { ... }
              </span>
            </div>
          </div>
        </div>
      </SettingSection>
    </div>

    <SettingsDirtyBar
      :dirty="hasUnsavedCss"
      message="自定义样式有未应用的更改"
      save-label="应用样式"
      @save="handleApplyCss"
      @discard="handleDiscardCss"
    />
  </div>
</template>

<style scoped>
.appearance-settings-page {
  width: 100%;
}

.appearance-content {
  width: 100%;
  display: flex;
  flex-direction: column;
  gap: 24px;
}

.appearance-section {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.safe-mode-card {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 14px 18px;
  border-color: var(--qms-warning-border);
  background: var(--qms-warning-soft);
}

.safe-mode-title {
  font-size: var(--qms-font-size-body, 13.5px);
  font-weight: 600;
  color: var(--qms-warning);
}

.safe-mode-desc {
  margin: 4px 0 0;
  font-size: var(--qms-font-size-caption, 12.5px);
  color: var(--qms-text-regular);
}

.safe-mode-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.theme-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 14px;
}

.theme-card {
  display: flex;
  flex-direction: column;
  width: 100%;
  padding: 14px;
  text-align: left;
  cursor: pointer;
  border-width: 2px;
  border-color: var(--qms-border-subtle);
  color: inherit;
  font: inherit;
  /* 主题切换会同时变更 CSS 变量与 .is-selected，跳过 border-color 过渡避免旧选中卡视觉滞留 */
  transition: transform var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease-out);
}

@media (hover: hover) {
  .theme-card:hover:not(:active) {
    transform: translateY(-1px);
  }
}

.theme-card.is-selected {
  border-color: var(--qms-brand);
}

.theme-preview {
  position: relative;
  display: flex;
  height: 78px;
  border-radius: var(--qms-radius-inner);
  border: 1px solid var(--qms-border-subtle);
  overflow: hidden;
  margin-bottom: 12px;
}

.theme-card-check {
  position: absolute;
  top: 6px;
  right: 6px;
  width: 20px;
  height: 20px;
  border-radius: var(--qms-radius-pill);
  background: var(--qms-brand-solid, var(--qms-brand));
  color: var(--qms-on-brand, #ffffff);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  box-shadow: var(--qms-shadow-sm);
  animation: qms-theme-check-pop var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out) both;
}

@keyframes qms-theme-check-pop {
  from {
    opacity: 0;
    transform: scale(0.6);
  }
}

.theme-preview-sidebar {
  width: 56px;
  padding: 8px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  border-right: 1px solid var(--qms-hairline);
  flex-shrink: 0;
}

.theme-preview-main {
  flex: 1;
  padding: 10px;
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px;
}

.preview-mini-card {
  border-radius: 8px;
  padding: 7px;
  border: 1px solid transparent;
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  gap: 6px;
  box-shadow: var(--qms-shadow-sm);
}

.preview-mini-card.is-elevated {
  box-shadow: 0 3px 10px rgba(0, 0, 0, 0.14);
}

.preview-bar {
  display: block;
  max-width: 100%;
  border-radius: var(--qms-radius-pill);
}

.preview-bar.is-accent {
  height: 8px;
  width: 28px;
}

.preview-bar.is-line {
  height: 5px;
  width: 32px;
  opacity: 0.34;
}

.preview-bar.is-short {
  height: 5px;
  width: 22px;
  opacity: 0.22;
}

.preview-bar.is-brand-line {
  height: 6px;
  width: 42px;
  opacity: 0.9;
}

.preview-bar.is-mid {
  height: 6px;
  width: 34px;
  opacity: 0.36;
}

.preview-bar.is-muted {
  height: 5px;
  width: 52px;
  opacity: 0.22;
}

.preview-mini-chip {
  display: block;
  height: 10px;
  width: 24px;
  border-radius: var(--qms-radius-pill);
  opacity: 0.88;
}

.theme-card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.theme-card-label {
  font-size: var(--qms-font-size-body, 14px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.theme-card.is-selected .theme-card-label {
  color: var(--qms-brand);
}

.theme-card-desc {
  margin: 5px 0 0;
  font-size: var(--qms-font-size-caption, 12.5px);
  line-height: 1.5;
  color: var(--qms-text-secondary);
}

.follow-system-card {
  overflow: hidden;
}

.accent-picker {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.accent-option {
  position: relative;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  min-width: 32px;
  min-height: 32px;
  padding: 4px;
  border-radius: var(--qms-radius-pill);
  border: 1px solid var(--qms-border-subtle);
  background: var(--qms-bg-grouped);
  color: var(--qms-text-regular);
  font: inherit;
  font-size: var(--qms-font-size-control-sm, 12.5px);
  font-weight: 500;
  cursor: pointer;
  transition:
    background-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out),
    border-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out),
    color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out),
    transform var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease-out);
}

.accent-option.is-theme-auto {
  padding: 4px 10px 4px 6px;
}

@media (hover: hover) {
  .accent-option:hover:not(.is-selected) {
    border-color: var(--qms-border-strong);
    color: var(--qms-text-primary);
  }
}

.accent-option.is-selected {
  border-color: var(--qms-brand);
  background: var(--qms-brand-soft);
  color: var(--qms-text-primary);
}

.accent-swatch {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 20px;
  height: 20px;
  border-radius: 50%;
  box-shadow: inset 0 0 0 1px rgba(128, 128, 128, 0.28);
  flex-shrink: 0;
}

.accent-option__text {
  line-height: 1;
  white-space: nowrap;
}

.custom-css-body {
  border-top: 1px solid var(--qms-hairline);
}

.custom-css-hint {
  margin: 0;
  font-size: var(--qms-font-size-caption, 12.5px);
  line-height: 1.6;
  color: var(--qms-text-secondary);
}

.custom-css-hint code {
  padding: 1px 6px;
  border-radius: var(--qms-radius-sm, 6px);
  background: var(--qms-code-bg);
  color: var(--qms-text-primary);
  font-size: var(--qms-font-size-micro, 12px);
}

.custom-css-editor {
  width: 100%;
  min-height: 148px;
  padding: 12px 14px;
  border-radius: var(--qms-radius-inner);
  border: 1px solid var(--qms-border-default);
  background: var(--qms-bg-grouped);
  color: var(--qms-text-primary);
  font-size: 12.5px;
  line-height: 1.6;
  resize: vertical;
  box-sizing: border-box;
}

.custom-css-editor:focus {
  border-color: var(--qms-brand);
  outline: none;
  box-shadow: 0 0 0 3px var(--qms-brand-soft);
}

.editor-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
}

.editor-bytes.is-over-limit {
  color: var(--qms-danger);
  font-weight: 600;
}

.editor-dirty {
  color: var(--qms-brand);
  font-weight: 500;
}

.custom-css-body .custom-css-actions.responsive-action-bar--embedded {
  padding: 4px 0 0;
  border-top: 0;
}

.sr-only-input {
  display: none;
}

.token-hints {
  margin-top: 4px;
}

.token-hint-label {
  color: var(--qms-text-secondary);
  flex-shrink: 0;
}

.token-hint-value {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-regular);
  text-align: right;
  word-break: break-word;
}

@media (max-width: 768px) {
  .appearance-content {
    gap: 16px;
  }

  .theme-grid {
    gap: 10px;
  }

  .theme-card {
    padding: 10px;
  }

  .theme-preview {
    height: 58px;
    margin-bottom: 8px;
  }

  .theme-preview-sidebar {
    width: 34px;
    padding: 6px;
    gap: 4px;
  }

  .theme-preview-main {
    padding: 6px;
    gap: 5px;
  }

  .preview-mini-card {
    padding: 5px;
    gap: 4px;
  }

  .accent-option {
    min-width: 38px;
    min-height: 38px;
  }

  .accent-option.is-theme-auto {
    padding: 6px 12px 6px 8px;
  }

  .token-hints .qms-grouped-row {
    flex-direction: column;
    align-items: flex-start;
    gap: 4px;
  }

  .token-hint-value {
    text-align: left;
  }
}

@media (pointer: coarse) {
  .accent-option {
    min-width: 44px;
    min-height: 44px;
  }
}

@media (max-width: 480px) {
  .theme-card-head {
    flex-wrap: wrap;
    gap: 4px;
  }

  .theme-card-label {
    font-size: 13px;
  }

  .theme-card-desc {
    font-size: 11.5px;
    line-height: 1.4;
  }
}
</style>
