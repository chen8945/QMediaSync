<template>
  <Teleport to="body">
    <Transition name="qms-quick-jump-fade">
      <div v-if="open" class="qms-quick-jump-backdrop" @click.self="handleDismiss">
        <div
          class="qms-quick-jump-panel"
          role="dialog"
          aria-modal="true"
          :aria-labelledby="titleId"
          @keydown="handlePanelKeydown"
        >
          <span :id="titleId" class="sr-only">快速跳转与设置搜索</span>

          <div class="qms-quick-jump-search">
            <el-icon class="qms-quick-jump-search__icon" :size="18" aria-hidden="true">
              <Search />
            </el-icon>
            <input
              ref="inputRef"
              v-model="query"
              type="search"
              class="qms-quick-jump-input"
              placeholder="搜索页面或设置项（如 代理、STRM、Emby、密码）…"
              autocomplete="off"
              autocapitalize="off"
              autocorrect="off"
              spellcheck="false"
              aria-label="搜索目标页面或设置项"
              aria-autocomplete="list"
              :aria-controls="listboxId"
              :aria-activedescendant="activeOptionId"
            />
            <kbd class="qms-quick-jump-kbd" aria-hidden="true">Esc</kbd>
          </div>

          <ul
            v-if="filteredCandidates.length > 0"
            :id="listboxId"
            ref="listRef"
            class="qms-quick-jump-list"
            role="listbox"
            aria-label="页面与设置跳转候选"
          >
            <li
              v-for="(item, index) in filteredCandidates"
              :id="getOptionId(index)"
              :key="item.id"
              role="option"
              :aria-selected="index === activeIndex"
              class="qms-quick-jump-item"
              :class="{ 'is-active': index === activeIndex, 'is-setting': item.kind === 'setting' }"
              :data-kind="item.kind"
              @mouseenter="activeIndex = index"
              @click="selectCandidate(item)"
            >
              <div class="qms-quick-jump-item__main">
                <span
                  class="qms-quick-jump-item__icon"
                  :class="{ 'is-setting': item.kind === 'setting' }"
                  aria-hidden="true"
                >
                  <el-icon :size="15">
                    <Setting v-if="item.kind === 'setting'" />
                    <component :is="getIconComponent(item.iconName)" v-else />
                  </el-icon>
                </span>
                <div class="qms-quick-jump-item__text">
                  <span class="qms-quick-jump-item__title">
                    <template
                      v-for="(seg, segIndex) in splitHighlightSegments(item.title, query)"
                      :key="segIndex"
                    >
                      <mark v-if="seg.matched" class="qms-quick-jump-mark">{{ seg.text }}</mark>
                      <template v-else>{{ seg.text }}</template>
                    </template>
                  </span>
                  <span v-if="item.parentTitle" class="qms-quick-jump-item__group">
                    {{ item.parentTitle }}
                  </span>
                </div>
              </div>
              <span
                v-if="index === activeIndex"
                class="qms-quick-jump-item__enter"
                aria-hidden="true"
              >
                ↵
              </span>
            </li>
          </ul>

          <div v-else class="qms-quick-jump-empty" role="status">
            未找到匹配「{{ query.trim() }}」的页面或设置项
          </div>

          <div class="qms-quick-jump-footer" aria-hidden="true">
            <span class="qms-quick-jump-hint"><kbd>↑</kbd><kbd>↓</kbd> 选择</span>
            <span class="qms-quick-jump-hint"><kbd>↵</kbd> 跳转</span>
            <span class="qms-quick-jump-hint">
              <kbd>{{ shortcutModifier }}</kbd><kbd>K</kbd> 或 <kbd>Esc</kbd> 关闭
            </span>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, useId, useTemplateRef, watch } from 'vue'
import { useRouter } from 'vue-router'
import { Search, Setting } from '@element-plus/icons-vue'
import { getIconComponent } from '@/components/common/iconRegistry'
import { isQuickJumpShortcut } from '@/composables/useQuickJumpShortcut'
import { isMacPlatform } from '@/composables/useQuickJumpTrigger'
import { openRuntimeLogDialog } from '@/composables/useRuntimeLogDialog'
import {
  buildQuickJumpCandidates,
  buildQuickJumpSettingCandidates,
  filterQuickJumpCandidates,
  QUICK_JUMP_ACTIONS,
  splitHighlightSegments,
  type QuickJumpCandidate,
} from '@/utils/quickJump'
import { QUICK_JUMP_SETTINGS } from '@/utils/quickJumpSettings'

const props = defineProps<{
  open: boolean
}>()

const emit = defineEmits<{
  close: []
}>()

const router = useRouter()
const uid = useId()
const titleId = `qms-quick-jump-title-${uid}`
const listboxId = `qms-quick-jump-list-${uid}`
const inputRef = useTemplateRef<HTMLInputElement>('inputRef')
const listRef = useTemplateRef<HTMLUListElement>('listRef')

const query = ref('')
const activeIndex = ref(0)
const shortcutModifier = isMacPlatform() ? '⌘' : 'Ctrl'
let previousFocus: HTMLElement | null = null
let skipRestoreOnNextClose = false

const pageCandidates = computed(() => buildQuickJumpCandidates(router.getRoutes()))
const settingCandidates = buildQuickJumpSettingCandidates(QUICK_JUMP_SETTINGS)
const allCandidates = computed(() => [
  ...QUICK_JUMP_ACTIONS,
  ...pageCandidates.value,
  ...settingCandidates,
])

const filteredCandidates = computed(() => {
  if (!query.value.trim()) {
    return pageCandidates.value
  }
  return filterQuickJumpCandidates(allCandidates.value, query.value)
})

const getOptionId = (index: number) => `${listboxId}-option-${index}`

const activeOptionId = computed(() =>
  filteredCandidates.value.length > 0 ? getOptionId(activeIndex.value) : undefined,
)

const restorePreviousFocus = () => {
  const target = previousFocus
  previousFocus = null
  if (target && target.isConnected) {
    target.focus()
  }
}

const scrollActiveItemIntoView = () => {
  const listEl = listRef.value
  if (!listEl) return
  const optionEl = listEl.children.item(activeIndex.value) as HTMLElement | null
  optionEl?.scrollIntoView?.({ block: 'nearest' })
}

const detachWindowKeydown = () => {
  if (typeof window !== 'undefined') {
    window.removeEventListener('keydown', handleWindowKeydown)
  }
}

const attachWindowKeydown = () => {
  if (typeof window !== 'undefined') {
    window.addEventListener('keydown', handleWindowKeydown)
  }
}

function handleWindowKeydown(event: KeyboardEvent) {
  if (!props.open || event.isComposing || event.keyCode === 229) return
  if (event.key === 'Escape' || isQuickJumpShortcut(event)) {
    event.preventDefault()
    event.stopPropagation()
    handleDismiss()
  }
}

watch(
  () => props.open,
  async (isOpen, wasOpen) => {
    if (isOpen) {
      skipRestoreOnNextClose = false
      previousFocus =
        typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
          ? document.activeElement
          : null
      query.value = ''
      activeIndex.value = 0
      attachWindowKeydown()
      await nextTick()
      if (props.open) {
        inputRef.value?.focus()
      }
      return
    }

    detachWindowKeydown()
    if (wasOpen) {
      const shouldRestore = !skipRestoreOnNextClose
      skipRestoreOnNextClose = false
      if (shouldRestore) {
        await nextTick()
        restorePreviousFocus()
      } else {
        previousFocus = null
      }
    }
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  detachWindowKeydown()
})

watch(filteredCandidates, (items) => {
  if (items.length === 0) {
    activeIndex.value = 0
    return
  }
  if (activeIndex.value >= items.length) {
    activeIndex.value = 0
  }
})

const handleDismiss = () => {
  skipRestoreOnNextClose = false
  emit('close')
}

const selectCandidate = (item: QuickJumpCandidate) => {
  const handoffFocus = previousFocus
  skipRestoreOnNextClose = true
  emit('close')
  if (item.kind === 'action') {
    if (item.actionId === 'open-runtime-log') {
      openRuntimeLogDialog(handoffFocus)
    }
    return
  }
  if (item.kind === 'setting') {
    void router.push({
      path: item.path,
      hash: item.hash ? `#${item.hash}` : undefined,
      query: item.settingLabel ? { setting: item.settingLabel } : undefined,
    })
    return
  }
  void router.push(item.path)
}

const handlePanelKeydown = (event: KeyboardEvent) => {
  if (event.isComposing || event.keyCode === 229) return

  if (event.key === 'Escape' || isQuickJumpShortcut(event)) {
    event.preventDefault()
    event.stopPropagation()
    handleDismiss()
    return
  }

  if (event.key === 'Tab') {
    event.preventDefault()
    inputRef.value?.focus()
    return
  }

  const total = filteredCandidates.value.length
  if (total === 0) return

  if (event.key === 'ArrowDown') {
    event.preventDefault()
    activeIndex.value = (activeIndex.value + 1) % total
    void nextTick(scrollActiveItemIntoView)
    return
  }

  if (event.key === 'ArrowUp') {
    event.preventDefault()
    activeIndex.value = (activeIndex.value - 1 + total) % total
    void nextTick(scrollActiveItemIntoView)
    return
  }

  if (event.key === 'Enter') {
    event.preventDefault()
    const target = filteredCandidates.value[activeIndex.value]
    if (target) {
      selectCandidate(target)
    }
  }
}
</script>

<style scoped>
.sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip: rect(0, 0, 0, 0);
  white-space: nowrap;
  border: 0;
}

.qms-quick-jump-backdrop {
  position: fixed;
  inset: 0;
  z-index: var(--qms-z-quick-jump, 2100);
  display: flex;
  align-items: flex-start;
  justify-content: center;
  padding: max(12vh, env(safe-area-inset-top, 0px) + 20px)
    max(16px, env(safe-area-inset-right, 0px)) max(16px, env(safe-area-inset-bottom, 0px))
    max(16px, env(safe-area-inset-left, 0px));
  padding-top: max(12svh, env(safe-area-inset-top, 0px) + 20px);
  background: var(--qms-scrim, rgba(15, 23, 42, 0.45));
  overscroll-behavior: contain;
}

.qms-quick-jump-panel {
  width: min(580px, calc(100vw - 32px));
  max-height: min(72vh, 560px);
  max-height: min(72dvh, 560px);
  display: flex;
  flex-direction: column;
  overflow: hidden;
  border-radius: var(--qms-radius-popover, 14px);
  border: 0;
  background: var(--qms-bg-elevated, var(--qms-bg-surface, var(--el-bg-color)));
  box-shadow: var(--qms-shadow-pop, 0 18px 42px rgba(15, 23, 42, 0.22));
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.qms-quick-jump-search {
  position: relative;
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 16px 20px;
  border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  transition: border-color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out);
}

.qms-quick-jump-search:focus-within {
  border-bottom-color: var(--qms-brand-border, var(--el-color-primary-light-5));
}

.qms-quick-jump-search__icon {
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  flex-shrink: 0;
  transition: color var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out);
}

.qms-quick-jump-search:focus-within .qms-quick-jump-search__icon {
  color: var(--qms-brand, var(--el-color-primary));
}

.qms-quick-jump-input {
  flex: 1 1 auto;
  min-width: 0;
  border: 0;
  outline: none;
  background: transparent;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font: inherit;
  font-size: 15px;
  line-height: 1.5;
}

.qms-quick-jump-input::-webkit-search-cancel-button {
  -webkit-appearance: none;
  appearance: none;
}

.qms-quick-jump-input::placeholder {
  color: var(--qms-text-muted, var(--el-text-color-placeholder));
}

.qms-quick-jump-kbd,
.qms-quick-jump-footer kbd {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 22px;
  height: 21px;
  padding: 0 6px;
  border-radius: var(--qms-radius-xs, 5px);
  border: 1px solid var(--qms-border-default, var(--el-border-color));
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-family: var(--qms-font-sans, inherit);
  font-size: 11px;
  font-weight: 500;
  line-height: 1;
}

.qms-quick-jump-list {
  flex: 1 1 auto;
  min-height: 0;
  margin: 0;
  padding: 10px 12px;
  display: flex;
  flex-direction: column;
  gap: 2px;
  list-style: none;
  overflow-y: auto;
  overscroll-behavior: contain;
  scrollbar-gutter: stable;
}

.qms-quick-jump-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 11px 14px;
  border-radius: var(--qms-radius-control, 10px);
  cursor: pointer;
  touch-action: manipulation;
  user-select: none;
  transition: background-color var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease-out);
}

.qms-quick-jump-item.is-active {
  background: var(--qms-brand-soft, rgba(64, 158, 255, 0.12));
}

.qms-quick-jump-item__main {
  display: flex;
  align-items: center;
  gap: 11px;
  min-width: 0;
  flex: 1 1 auto;
}

.qms-quick-jump-item__icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex: 0 0 auto;
  width: 28px;
  height: 28px;
  border-radius: 8px;
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  transition:
    background-color var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease-out),
    color var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease-out);
}

.qms-quick-jump-item__icon.is-setting {
  background: var(--qms-accent-soft, rgba(88, 86, 214, 0.1));
  color: var(--qms-accent, var(--qms-brand, var(--el-color-primary)));
}

.qms-quick-jump-item.is-active .qms-quick-jump-item__icon {
  background: var(--qms-bg-surface, var(--el-bg-color));
  color: var(--qms-brand, var(--el-color-primary));
}

.qms-quick-jump-item__text {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  flex: 1 1 auto;
}

.qms-quick-jump-item__title {
  font-size: var(--qms-font-size-body, 14px);
  font-weight: 500;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.qms-quick-jump-item.is-active .qms-quick-jump-item__title {
  color: var(--qms-brand, var(--el-color-primary));
}

.qms-quick-jump-mark {
  padding: 0 2px;
  border-radius: 3px;
  background: var(--qms-brand-soft, rgba(0, 102, 204, 0.14));
  color: var(--qms-brand, var(--el-color-primary));
  font-weight: 600;
}

.qms-quick-jump-item.is-active .qms-quick-jump-mark {
  background: var(--qms-bg-surface, var(--el-bg-color));
}

.qms-quick-jump-item__group {
  flex-shrink: 0;
  max-width: 48%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  padding: 2px 8px;
  border-radius: var(--qms-radius-pill, 999px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1.35;
}

.qms-quick-jump-item.is-active .qms-quick-jump-item__group {
  background: var(--qms-bg-surface, var(--el-bg-color));
}

.qms-quick-jump-item__enter {
  flex-shrink: 0;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 22px;
  height: 22px;
  padding: 0 5px;
  border-radius: 6px;
  background: var(--qms-bg-surface, var(--el-bg-color));
  border: 1px solid var(--qms-brand-border, var(--el-color-primary-light-7));
  color: var(--qms-brand, var(--el-color-primary));
  font-size: 12px;
  font-weight: 600;
  line-height: 1;
}

.qms-quick-jump-empty {
  padding: 36px 20px;
  text-align: center;
  font-size: var(--qms-font-size-caption, 13px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.qms-quick-jump-footer {
  display: flex;
  align-items: center;
  gap: 16px;
  padding: 10px 20px;
  border-top: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  background: var(--qms-bg-grouped, var(--el-fill-color-lighter));
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.qms-quick-jump-hint {
  display: inline-flex;
  align-items: center;
  gap: 5px;
}

.qms-quick-jump-fade-enter-active {
  transition: none;
}

.qms-quick-jump-fade-leave-active {
  transition: opacity 100ms var(--qms-ease-out, ease-out);
  pointer-events: none;
}

.qms-quick-jump-fade-leave-active .qms-quick-jump-panel {
  transition:
    opacity 100ms var(--qms-ease-out, ease-out),
    transform 100ms var(--qms-ease-out, ease-out);
}

.qms-quick-jump-fade-leave-to {
  opacity: 0;
}

.qms-quick-jump-fade-leave-to .qms-quick-jump-panel {
  opacity: 0;
  transform: translateY(-4px) scale(0.98);
}

@media (max-width: 768px) {
  .qms-quick-jump-backdrop {
    padding-top: max(6vh, env(safe-area-inset-top, 0px) + 12px);
    padding-top: max(6svh, env(safe-area-inset-top, 0px) + 12px);
  }

  .qms-quick-jump-search {
    padding: 14px 16px;
  }

  .qms-quick-jump-list {
    padding: 8px 10px;
  }

  .qms-quick-jump-item {
    min-height: 46px;
    padding: 10px 12px;
  }

  .qms-quick-jump-item__text {
    flex-direction: column;
    align-items: flex-start;
    gap: 3px;
  }

  .qms-quick-jump-item__group {
    max-width: 100%;
  }

  .qms-quick-jump-footer {
    display: none;
  }
}

@media (prefers-reduced-motion: reduce) {
  .qms-quick-jump-search,
  .qms-quick-jump-search__icon,
  .qms-quick-jump-item,
  .qms-quick-jump-item__icon,
  .qms-quick-jump-fade-enter-active,
  .qms-quick-jump-fade-leave-active,
  .qms-quick-jump-fade-enter-active .qms-quick-jump-panel,
  .qms-quick-jump-fade-leave-active .qms-quick-jump-panel {
    transition: none;
  }
}
</style>
