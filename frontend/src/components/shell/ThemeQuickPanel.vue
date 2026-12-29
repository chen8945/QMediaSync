<script setup lang="ts">
import { computed, nextTick, onUnmounted, ref, useId, useTemplateRef, watch } from 'vue'
import { useRouter } from 'vue-router'
import { Check, Close } from '@element-plus/icons-vue'
import { useAppearance } from '@/composables/useAppearance'
import { resolveThemeTransitionOrigin } from '@/theme/appearance'
import {
  resolveContrastingInk,
  resolvePreviewBrandColor,
  type AccentDefinition,
  type BuiltinThemeId,
} from '@/theme/registry'

const props = defineProps<{
  open: boolean
  isMobile: boolean
  anchorEl: HTMLElement | null
}>()

const emit = defineEmits<{
  close: [restoreFocus: boolean]
}>()

const router = useRouter()
const {
  themes,
  accents,
  themePreference,
  accentPreference,
  lightThemeId,
  darkThemeId,
  resolvedTheme,
  isDark,
  setTheme,
  setAccent,
} = useAppearance()

const panelRef = useTemplateRef<HTMLElement>('panelRef')
const firstFocusRef = useTemplateRef<HTMLButtonElement>('firstFocusRef')
const accentButtonsRef = useTemplateRef<HTMLButtonElement[]>('accentButtonsRef')
const panelUid = useId()
const titleId = `qms-theme-panel-title-${panelUid}`

const isFollowSystem = computed(() => themePreference.value === 'system')
const activeModeIndex = computed(() => (isFollowSystem.value ? 2 : isDark.value ? 1 : 0))
const desktopPos = ref<{ top: number; left: number }>({ top: 56, left: 16 })

const desktopPanelStyle = computed(() =>
  props.isMobile
    ? undefined
    : {
        top: `${desktopPos.value.top}px`,
        left: `${desktopPos.value.left}px`,
      },
)

const updateDesktopPosition = () => {
  if (props.isMobile || typeof window === 'undefined') return
  const panelWidth = 324
  const gutter = 12
  const rect = props.anchorEl?.getBoundingClientRect()
  if (!rect) {
    desktopPos.value = { top: 56, left: gutter }
    return
  }
  const preferredLeft = rect.right + 10
  const maxLeft = Math.max(gutter, window.innerWidth - panelWidth - gutter)
  const left = Math.min(Math.max(gutter, preferredLeft), maxLeft)
  const top = Math.max(gutter, Math.min(rect.top, window.innerHeight - 360))
  desktopPos.value = { top, left }
}

const getAccentSwatchColor = (accent: AccentDefinition): string => {
  if (accent.id === 'theme') {
    return resolvedTheme.value.preview.brand
  }
  return isDark.value ? accent.darkColor : accent.lightColor
}

const getAccentCheckColor = (accent: AccentDefinition): string =>
  resolveContrastingInk(getAccentSwatchColor(accent))

const handleQuickMode = (mode: 'light' | 'dark' | 'system', event?: MouseEvent) => {
  const origin = resolveThemeTransitionOrigin(event)
  if (mode === 'system') {
    setTheme('system', origin)
    return
  }
  setTheme(mode === 'dark' ? darkThemeId.value : lightThemeId.value, origin)
}

const handleQuickSelectTheme = (themeId: BuiltinThemeId, event?: MouseEvent) => {
  setTheme(themeId, resolveThemeTransitionOrigin(event))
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

const openAppearanceSettings = () => {
  emit('close', false)
  void router.push({ path: '/settings/operations', hash: '#appearance' })
}

const handleKeydown = (event: KeyboardEvent) => {
  if (!props.open) return
  if (event.key === 'Escape') {
    event.preventDefault()
    event.stopPropagation()
    emit('close', true)
    return
  }
  if (event.key === 'Tab' && panelRef.value) {
    const focusables = Array.from(
      panelRef.value.querySelectorAll<HTMLElement>(
        'button:not([disabled]):not([tabindex="-1"]), [href], [tabindex]:not([tabindex="-1"])',
      ),
    )
    if (focusables.length === 0) return
    const first = focusables[0]!
    const last = focusables[focusables.length - 1]!
    const activeEl = document.activeElement as HTMLElement | null
    if (event.shiftKey) {
      if (!activeEl || activeEl === first || !panelRef.value.contains(activeEl)) {
        event.preventDefault()
        last.focus({ preventScroll: true })
      }
    } else if (!activeEl || activeEl === last || !panelRef.value.contains(activeEl)) {
      event.preventDefault()
      first.focus({ preventScroll: true })
    }
  }
}

const handlePointerDown = (event: PointerEvent) => {
  // 移动端底抽屉由全屏遮罩 @click.self 负责外部关闭，避免 View Transitions 期间命中 html 误关面板。
  if (!props.open || props.isMobile) return
  const target = event.target as Node | null
  if (target && (panelRef.value?.contains(target) || props.anchorEl?.contains(target))) {
    return
  }
  if (
    (target === document || target === document.documentElement) &&
    document.documentElement.classList.contains('qms-theme-switching')
  ) {
    return
  }
  if (panelRef.value && (event.clientX || event.clientY)) {
    const rect = panelRef.value.getBoundingClientRect()
    if (
      event.clientX >= rect.left &&
      event.clientX <= rect.right &&
      event.clientY >= rect.top &&
      event.clientY <= rect.bottom
    ) {
      return
    }
  }
  emit('close', false)
}

const detachListeners = () => {
  document.removeEventListener('keydown', handleKeydown, true)
  document.removeEventListener('pointerdown', handlePointerDown, true)
  window.removeEventListener('resize', updateDesktopPosition)
}

watch(
  () => props.open,
  async (isOpen) => {
    if (isOpen) {
      updateDesktopPosition()
      document.addEventListener('keydown', handleKeydown, true)
      document.addEventListener('pointerdown', handlePointerDown, true)
      window.addEventListener('resize', updateDesktopPosition)
      await nextTick()
      if (props.open) {
        firstFocusRef.value?.focus({ preventScroll: true })
      }
    } else {
      detachListeners()
    }
  },
  { immediate: true },
)

watch(
  () => [props.anchorEl, props.isMobile] as const,
  () => {
    if (props.open) {
      updateDesktopPosition()
    }
  },
)

onUnmounted(detachListeners)
</script>

<template>
  <Teleport to="body">
    <Transition name="qms-fade">
      <div
        v-if="open && isMobile"
        class="qms-theme-panel-scrim"
        aria-hidden="true"
        @click.self="emit('close', true)"
      />
    </Transition>

    <Transition :name="isMobile ? 'qms-sheet-up' : 'qms-pop'">
      <div
        v-if="open"
        ref="panelRef"
        class="qms-theme-panel"
        :class="{ 'is-mobile-sheet': isMobile }"
        :style="desktopPanelStyle"
        role="dialog"
        :aria-modal="isMobile ? 'true' : 'false'"
        :aria-labelledby="titleId"
      >
        <div class="qms-theme-panel__header">
          <div :id="titleId" class="qms-theme-panel__title">外观主题</div>
          <button
            v-if="isMobile"
            type="button"
            class="qms-theme-panel__close"
            aria-label="关闭外观面板"
            @click="emit('close', true)"
          >
            <el-icon :size="16" aria-hidden="true"><Close /></el-icon>
          </button>
        </div>

        <div
          class="qms-theme-panel__modes"
          :style="{ '--qms-mode-index': String(activeModeIndex) }"
          role="group"
          aria-label="外观模式"
        >
          <span class="qms-theme-panel__modes-thumb" aria-hidden="true" />
          <button
            ref="firstFocusRef"
            type="button"
            class="qms-theme-mode-btn"
            :class="{ 'is-active': !isFollowSystem && !isDark }"
            :aria-pressed="!isFollowSystem && !isDark"
            data-quick-mode="light"
            @click="handleQuickMode('light', $event)"
          >
            浅色
          </button>
          <button
            type="button"
            class="qms-theme-mode-btn"
            :class="{ 'is-active': !isFollowSystem && isDark }"
            :aria-pressed="!isFollowSystem && isDark"
            data-quick-mode="dark"
            @click="handleQuickMode('dark', $event)"
          >
            深色
          </button>
          <button
            type="button"
            class="qms-theme-mode-btn"
            :class="{ 'is-active': isFollowSystem }"
            :aria-pressed="isFollowSystem"
            data-quick-mode="system"
            @click="handleQuickMode('system', $event)"
          >
            跟随系统
          </button>
        </div>

        <div class="qms-theme-panel__grid">
          <button
            v-for="theme in themes"
            :key="theme.id"
            type="button"
            class="qms-theme-chip"
            :class="{ 'is-selected': resolvedTheme.id === theme.id }"
            :aria-pressed="resolvedTheme.id === theme.id"
            :data-quick-theme="theme.id"
            @click="handleQuickSelectTheme(theme.id, $event)"
          >
            <span
              class="qms-theme-chip__dot"
              :style="{ background: theme.preview.canvas, borderColor: theme.preview.border }"
              aria-hidden="true"
            >
              <span
                class="qms-theme-chip__brand"
                :style="{ background: resolvePreviewBrandColor(theme, accentPreference) }"
              />
            </span>
            <span class="qms-theme-chip__label">{{ theme.label }}</span>
          </button>
        </div>

        <div class="qms-theme-panel__accent-section">
          <div class="qms-theme-panel__label">强调色</div>
          <div class="qms-theme-panel__accents" role="radiogroup" aria-label="快捷强调色">
            <button
              v-for="(accent, index) in accents"
              :key="accent.id"
              ref="accentButtonsRef"
              type="button"
              role="radio"
              class="qms-accent-option"
              :class="{
                'is-selected': accentPreference === accent.id,
                'is-theme-auto': accent.id === 'theme',
              }"
              :aria-checked="accentPreference === accent.id"
              :aria-label="accent.label"
              :title="accent.label"
              :tabindex="accentPreference === accent.id ? 0 : -1"
              :data-quick-accent="accent.id"
              @click="setAccent(accent.id)"
              @keydown="handleAccentKeydown($event, index)"
            >
              <span
                class="qms-accent-option__swatch"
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
              <span v-if="accent.id === 'theme'" class="qms-accent-option__text">
                {{ accent.label }}
              </span>
            </button>
          </div>
        </div>

        <div class="qms-theme-panel__footer">
          <button type="button" class="qms-theme-panel__more" @click="openAppearanceSettings">
            更多外观设置
          </button>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.qms-theme-panel-scrim {
  position: fixed;
  inset: 0;
  z-index: calc(var(--qms-z-sidebar-popover) + 10);
  background: var(--qms-scrim, rgba(0, 0, 0, 0.45));
  touch-action: none;
}

.qms-theme-panel {
  position: fixed;
  z-index: calc(var(--qms-z-sidebar-popover) + 11);
  width: 324px;
  max-width: calc(100vw - 24px);
  max-height: calc(100vh - 24px);
  max-height: calc(100dvh - 24px);
  overflow-y: auto;
  overscroll-behavior: contain;
  padding: 14px;
  border-radius: var(--qms-radius-popover, 14px);
  background: var(--qms-bg-elevated, var(--qms-bg-surface));
  box-shadow: var(--qms-shadow-pop);
  transform-origin: top left;
  display: flex;
  flex-direction: column;
  gap: 12px;
  box-sizing: border-box;
}

.qms-theme-panel.is-mobile-sheet {
  left: 0;
  right: 0;
  bottom: 0;
  top: auto;
  width: 100%;
  max-width: 100%;
  max-height: 82dvh;
  transform-origin: bottom center;
  padding: 16px max(16px, env(safe-area-inset-right, 0px))
    calc(16px + env(safe-area-inset-bottom, 0px)) max(16px, env(safe-area-inset-left, 0px));
  border-radius: var(--qms-radius-card, 18px) var(--qms-radius-card, 18px) 0 0;
}

.qms-theme-panel__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.qms-theme-panel__title {
  font-size: 13px;
  font-weight: 600;
  color: var(--qms-text-primary);
}

.qms-theme-panel__close {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 36px;
  height: 36px;
  padding: 0;
  border: 0;
  border-radius: 50%;
  background: var(--qms-bg-grouped);
  color: var(--qms-text-regular);
  cursor: pointer;
}

.qms-theme-panel__modes {
  position: relative;
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  padding: 3px;
  border-radius: var(--qms-radius-control, 10px);
  background: var(--qms-bg-track);
}

.qms-theme-panel__modes-thumb {
  position: absolute;
  top: 3px;
  bottom: 3px;
  left: 3px;
  width: calc((100% - 6px) / 3);
  border-radius: 7.5px;
  background: var(--qms-segmented-thumb, var(--qms-bg-surface));
  box-shadow: var(--qms-segmented-thumb-shadow);
  pointer-events: none;
  transform: translateX(calc(var(--qms-mode-index, 0) * 100%));
  transition: transform var(--qms-duration-base, 220ms)
    var(--qms-ease-out, cubic-bezier(0.22, 1, 0.36, 1));
}

.qms-theme-mode-btn {
  position: relative;
  z-index: 1;
  min-height: 32px;
  padding: 0 8px;
  border: 0;
  border-radius: 7.5px;
  background: transparent;
  color: var(--qms-text-regular);
  font: inherit;
  font-size: 12.5px;
  font-weight: 500;
  cursor: pointer;
  white-space: nowrap;
  transition:
    color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    transform var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease);
}

.qms-theme-mode-btn.is-active {
  color: var(--qms-text-primary);
  font-weight: 600;
}

.qms-theme-panel__grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px;
}

.qms-theme-chip {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  min-height: 38px;
  padding: 6px 10px;
  border-radius: var(--qms-radius-control, 10px);
  border: 1px solid var(--qms-border-subtle);
  background: var(--qms-bg-surface);
  color: var(--qms-text-regular);
  font: inherit;
  font-size: 13px;
  font-weight: 500;
  text-align: left;
  cursor: pointer;
  transition:
    background-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    transform var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease);
}

@media (hover: hover) {
  .qms-theme-chip:hover:not(.is-selected) {
    background: var(--qms-bg-hover);
    color: var(--qms-text-primary);
  }
}

.qms-theme-chip.is-selected {
  border-color: var(--qms-brand);
  background: var(--qms-brand-soft);
  color: var(--qms-text-primary);
  font-weight: 600;
}

.qms-theme-chip__dot {
  position: relative;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 18px;
  height: 18px;
  border-radius: 50%;
  border: 1px solid transparent;
  flex-shrink: 0;
}

.qms-theme-chip__brand {
  width: 8px;
  height: 8px;
  border-radius: 50%;
}

.qms-theme-chip__label {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.qms-theme-panel__accent-section {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.qms-theme-panel__label {
  font-size: 12px;
  font-weight: 500;
  color: var(--qms-text-secondary);
}

.qms-theme-panel__accents {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.qms-accent-option {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  min-width: 32px;
  min-height: 32px;
  padding: 4px;
  border-radius: var(--qms-radius-pill, 999px);
  border: 1px solid var(--qms-border-subtle);
  background: var(--qms-bg-grouped);
  color: var(--qms-text-regular);
  font: inherit;
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition:
    background-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    border-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    transform var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease);
}

.qms-accent-option.is-theme-auto {
  padding: 4px 10px 4px 6px;
}

@media (hover: hover) {
  .qms-accent-option:hover:not(.is-selected) {
    border-color: var(--qms-border-strong);
    color: var(--qms-text-primary);
  }
}

.qms-accent-option.is-selected {
  border-color: var(--qms-brand);
  background: var(--qms-brand-soft);
  color: var(--qms-text-primary);
}

.qms-accent-option__swatch {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 20px;
  height: 20px;
  border-radius: 50%;
  box-shadow: inset 0 0 0 1px rgba(128, 128, 128, 0.28);
  flex-shrink: 0;
}

.qms-accent-option__text {
  line-height: 1;
  white-space: nowrap;
}

.qms-theme-panel__footer {
  padding-top: 8px;
  border-top: 1px solid var(--qms-hairline);
  display: flex;
  justify-content: flex-end;
}

.qms-theme-panel__more {
  min-height: 32px;
  padding: 4px 8px;
  border: 0;
  border-radius: var(--qms-radius-sm, 6px);
  background: transparent;
  color: var(--qms-brand);
  font: inherit;
  font-size: 12.5px;
  font-weight: 500;
  cursor: pointer;
  transition:
    background-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease);
}

@media (hover: hover) {
  .qms-theme-panel__more:hover {
    background: var(--qms-brand-soft);
  }
}

.qms-sheet-up-enter-active {
  transition:
    transform var(--qms-duration-base, 180ms) var(--qms-ease-out, ease),
    opacity var(--qms-duration-base, 180ms) var(--qms-ease-out, ease);
}

.qms-sheet-up-leave-active {
  pointer-events: none;
  transition:
    transform var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease),
    opacity var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease);
}

.qms-sheet-up-enter-from,
.qms-sheet-up-leave-to {
  opacity: 0;
  transform: translateY(16px);
}

.qms-theme-panel.is-mobile-sheet .qms-theme-mode-btn,
.qms-theme-panel.is-mobile-sheet .qms-theme-chip,
.qms-theme-panel.is-mobile-sheet .qms-accent-option,
.qms-theme-panel.is-mobile-sheet .qms-theme-panel__more,
.qms-theme-panel.is-mobile-sheet .qms-theme-panel__close {
  min-height: 44px;
}

.qms-theme-panel.is-mobile-sheet .qms-accent-option:not(.is-theme-auto),
.qms-theme-panel.is-mobile-sheet .qms-theme-panel__close {
  min-width: 44px;
}

.qms-theme-panel.is-mobile-sheet .qms-accent-option.is-theme-auto {
  padding: 6px 14px 6px 10px;
}

@media (pointer: coarse) {
  .qms-accent-option {
    min-width: 44px;
    min-height: 44px;
  }

  .qms-theme-chip,
  .qms-theme-mode-btn {
    min-height: 44px;
  }
}

@media (prefers-reduced-motion: reduce) {
  .qms-sheet-up-enter-active,
  .qms-sheet-up-leave-active {
    transition: none;
  }
}
</style>
