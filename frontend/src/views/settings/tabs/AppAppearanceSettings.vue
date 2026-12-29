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
import ThemeSceneArtwork from '@/components/common/ThemeSceneArtwork.vue'
import { useAppearance, useSafeThemeActions } from '@/composables/useAppearance'
import { useDeviceType } from '@/composables/useDeviceType'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import {
  formatCustomCssByteSize,
  getCustomCssByteLength,
  MAX_CUSTOM_CSS_BYTES,
  resolveThemeTransitionOrigin,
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

const getSampleFontFamily = (sampleFont: ThemeDefinition['sampleFont']): string => {
  if (sampleFont === 'serif') return 'var(--qms-font-serif)'
  if (sampleFont === 'mono') return 'var(--qms-font-mono)'
  return 'var(--qms-font-sans)'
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

const handleSelectTheme = (themeId: BuiltinThemeId, event?: MouseEvent) => {
  const wasFollowSystem = followSystem.value
  setTheme(themeId, resolveThemeTransitionOrigin(event))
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

        <div class="theme-grid" :class="{ 'is-mobile-gallery': checkIsMobile }">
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
              :data-stage-theme="theme.id"
              :style="{ borderRadius: theme.bannerShape }"
              aria-hidden="true"
            >
              <div class="theme-preview__art">
                <ThemeSceneArtwork
                  :theme-id="theme.id"
                  :layout="checkIsMobile ? 'stage' : 'banner'"
                />
              </div>
              <span v-if="isThemeCardSelected(theme.id)" class="theme-card-check">
                <el-icon :size="12"><Check /></el-icon>
              </span>
              <div
                class="theme-preview__sample"
                :style="{
                  background: theme.preview.surface,
                  color: theme.preview.ink,
                  borderColor: theme.preview.border,
                  borderRadius: theme.bannerShape,
                }"
              >
                <span class="theme-preview__sample-label">同步目录</span>
                <span
                  class="theme-preview__sample-num qms-tabular"
                  :style="{ fontFamily: getSampleFontFamily(theme.sampleFont) }"
                >
                  4,820
                </span>
                <span
                  class="theme-preview__sample-bar"
                  :style="{ background: getThemePreviewBrand(theme) }"
                />
              </div>
            </div>

            <div class="theme-card-head">
              <span class="theme-card-label">{{ theme.label }}</span>
              <div class="theme-card-meta-right">
                <span class="theme-card-swatches" aria-hidden="true">
                  <i
                    v-for="(swatch, idx) in theme.swatches"
                    :key="`${theme.id}-sw-${idx}`"
                    :style="{
                      background: idx === 2 ? getThemePreviewBrand(theme) : swatch,
                    }"
                  />
                </span>
                <el-tag
                  size="small"
                  round
                  :type="isThemeCardSelected(theme.id) ? 'primary' : 'info'"
                  effect="light"
                >
                  {{ getThemeCardBadge(theme.id, theme.badge) }}
                </el-tag>
              </div>
            </div>

            <div class="theme-card-traits">{{ theme.traits }}</div>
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
              <span class="token-hint-label">圆角与形状</span>
              <span class="token-hint-value qms-mono">
                --qms-radius-card · --qms-card-shape · --qms-tile-shape · --qms-sidebar-width
              </span>
            </div>
            <div class="qms-grouped-row">
              <span class="token-hint-label">字族与材质</span>
              <span class="token-hint-value qms-mono">
                --qms-font-display · --qms-font-metric · --qms-canvas-art · --qms-nav-active-bg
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
  grid-template-columns: repeat(3, minmax(0, 1fr));
  grid-template-rows: repeat(2, auto);
  grid-auto-flow: column;
  gap: 14px;
}

.theme-card {
  display: flex;
  flex-direction: column;
  width: 100%;
  min-width: 0;
  padding: 12px;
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
    transform: translateY(-2px);
  }
}

.theme-card.is-selected {
  border-color: var(--qms-brand);
  background: color-mix(in srgb, var(--qms-brand-soft) 55%, var(--qms-bg-surface));
}

.theme-preview {
  position: relative;
  display: flex;
  align-items: center;
  width: 100%;
  min-height: 88px;
  aspect-ratio: 5 / 2;
  padding: 10px 12px;
  border: 1px solid var(--qms-border-subtle);
  background: var(--preview-stage-bg);
  overflow: hidden;
  margin-bottom: 10px;
}

.theme-preview[data-stage-theme='light'] {
  --preview-stage-bg: linear-gradient(155deg, #e7f1ff 0%, #dceafc 52%, #edf3fa 100%);
}

.theme-preview[data-stage-theme='dark'] {
  --preview-stage-bg: linear-gradient(155deg, #0d1322 0%, #111829 55%, #0c0e14 100%);
}

.theme-preview[data-stage-theme='starlight'] {
  --preview-stage-bg: linear-gradient(150deg, #ede5d6 0%, #f5efe3 52%, #e4ece6 100%);
}

.theme-preview[data-stage-theme='obsidian-emerald'] {
  --preview-stage-bg: linear-gradient(155deg, #071511 0%, #0d231c 56%, #08120f 100%);
}

.theme-preview[data-stage-theme='studio-paper'] {
  --preview-stage-bg: #ebeae6;
}

.theme-preview[data-stage-theme='cinema-amber'] {
  --preview-stage-bg: linear-gradient(155deg, #1b130d 0%, #26190f 48%, #100c09 100%);
}

.theme-preview__art {
  position: absolute;
  inset: 0;
  pointer-events: none;
}

.theme-preview__sample {
  position: relative;
  z-index: 1;
  width: 56%;
  padding: 7px 9px;
  border: 1px solid transparent;
  display: flex;
  flex-direction: column;
  gap: 3px;
  box-shadow: var(--qms-shadow-sm);
}

.theme-preview__sample-label {
  font-size: 10px;
  line-height: 1.2;
  opacity: 0.65;
}

.theme-preview__sample-num {
  font-size: 17px;
  font-weight: 700;
  line-height: 1.1;
}

.theme-preview__sample-bar {
  display: block;
  height: 4px;
  width: 72%;
  border-radius: var(--qms-radius-pill);
}

.theme-card-check {
  position: absolute;
  top: 7px;
  right: 7px;
  z-index: 2;
  width: 22px;
  height: 22px;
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

.theme-card-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 4px 8px;
}

.theme-card-meta-right {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}

.theme-card-swatches {
  display: inline-flex;
  align-items: center;
  gap: 3px;
}

.theme-card-swatches i {
  display: block;
  width: 8px;
  height: 8px;
  border-radius: 50%;
  border: 1px solid rgba(128, 128, 128, 0.3);
}

.theme-card-label {
  font-size: var(--qms-font-size-body, 14px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.theme-card.is-selected .theme-card-label {
  color: var(--qms-brand);
}

.theme-card-traits {
  margin-top: 5px;
  font-size: 11.5px;
  font-weight: 500;
  line-height: 1.4;
  color: var(--qms-brand);
}

.theme-card-desc {
  margin: 4px 0 0;
  font-size: var(--qms-font-size-caption, 12.5px);
  line-height: 1.45;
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

.theme-grid.is-mobile-gallery .theme-preview {
  min-height: 0;
  aspect-ratio: 2 / 1;
  padding: 4px 8px;
  margin-bottom: 8px;
}

.theme-grid.is-mobile-gallery .theme-preview[data-stage-theme='obsidian-emerald'] {
  --preview-stage-bg:
    radial-gradient(rgba(167, 243, 208, 0.14) 1px, transparent 1px) 0 0 / 16px 16px,
    linear-gradient(155deg, #071511 0%, #0d231c 56%, #08120f 100%);
}

.theme-grid.is-mobile-gallery .theme-preview[data-stage-theme='studio-paper'] {
  --preview-stage-bg:
    linear-gradient(to right, rgba(24, 24, 27, 0.065) 1px, transparent 1px) 0 0 / 20px 20px,
    linear-gradient(to bottom, rgba(24, 24, 27, 0.065) 1px, transparent 1px) 0 0 / 20px 20px,
    #ebeae6;
}

.theme-grid.is-mobile-gallery .theme-preview__sample,
.theme-grid.is-mobile-gallery .theme-card-swatches,
.theme-grid.is-mobile-gallery .theme-card-traits {
  display: none;
}

@media (max-width: 1024px) {
  .theme-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    grid-template-rows: auto;
    grid-auto-flow: row;
  }
}

@media (max-width: 768px) {
  .appearance-content {
    gap: 16px;
  }

  .theme-grid {
    gap: 10px;
  }

  .theme-card {
    padding: 9px;
  }

  .theme-card-check {
    top: 6px;
    right: 6px;
    width: 20px;
    height: 20px;
  }

  .theme-card-head {
    gap: 4px 6px;
  }

  .theme-card-label {
    font-size: 13.5px;
  }

  .theme-card-desc {
    margin-top: 4px;
    font-size: 12px;
    line-height: 1.45;
  }

  .accent-option {
    min-width: 44px;
    min-height: 44px;
  }

  .accent-option.is-theme-auto {
    padding: 6px 14px 6px 10px;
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

  .accent-option.is-theme-auto {
    padding: 6px 14px 6px 10px;
  }
}

@media (max-width: 480px) {
  .theme-grid {
    gap: 8px;
  }

  .theme-card-label {
    font-size: 13px;
  }

  .theme-card-desc {
    font-size: 11.5px;
  }

  .accent-picker {
    display: grid;
    grid-template-columns: repeat(5, 44px);
    row-gap: 10px;
    column-gap: clamp(4px, 2.5vw, 10px);
  }

  .accent-option.is-theme-auto {
    grid-column: 1 / -1;
    justify-self: start;
  }
}
</style>
