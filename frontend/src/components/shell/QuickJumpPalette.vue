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
          <span :id="titleId" class="sr-only">快速跳转</span>

          <div class="qms-quick-jump-search">
            <el-icon class="qms-quick-jump-search__icon" :size="16" aria-hidden="true">
              <Search />
            </el-icon>
            <input
              ref="inputRef"
              v-model="query"
              type="search"
              class="qms-quick-jump-input"
              placeholder="搜索页面标题、分组或路径..."
              autocomplete="off"
              autocapitalize="off"
              autocorrect="off"
              spellcheck="false"
              aria-label="搜索目标页面"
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
            aria-label="页面跳转候选"
          >
            <li
              v-for="(item, index) in filteredCandidates"
              :id="getOptionId(index)"
              :key="item.path"
              role="option"
              :aria-selected="index === activeIndex"
              class="qms-quick-jump-item"
              :class="{ 'is-active': index === activeIndex }"
              @mouseenter="activeIndex = index"
              @click="selectCandidate(item)"
            >
              <div class="qms-quick-jump-item__main">
                <span class="qms-quick-jump-item__title">{{ item.title }}</span>
                <span v-if="item.parentTitle" class="qms-quick-jump-item__group">
                  {{ item.parentTitle }}
                </span>
              </div>
              <span class="qms-quick-jump-item__path qms-mono">{{ item.path }}</span>
            </li>
          </ul>

          <div v-else class="qms-quick-jump-empty" role="status">
            未找到匹配「{{ query.trim() }}」的页面
          </div>

          <div class="qms-quick-jump-footer" aria-hidden="true">
            <span class="qms-quick-jump-hint"><kbd>↑</kbd><kbd>↓</kbd> 选择</span>
            <span class="qms-quick-jump-hint"><kbd>Enter</kbd> 跳转</span>
            <span class="qms-quick-jump-hint"><kbd>Esc</kbd> 关闭</span>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, useId, useTemplateRef, watch } from 'vue'
import { useRouter } from 'vue-router'
import { Search } from '@element-plus/icons-vue'
import { isQuickJumpShortcut } from '@/composables/useQuickJumpShortcut'
import {
  buildQuickJumpCandidates,
  filterQuickJumpCandidates,
  type QuickJumpCandidate,
} from '@/utils/quickJump'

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
let previousFocus: HTMLElement | null = null
let skipRestoreOnNextClose = false

const allCandidates = computed(() => buildQuickJumpCandidates(router.getRoutes()))
const filteredCandidates = computed(() =>
  filterQuickJumpCandidates(allCandidates.value, query.value),
)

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
  if (!props.open || event.isComposing) return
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
  skipRestoreOnNextClose = true
  emit('close')
  void router.push(item.path)
}

const handlePanelKeydown = (event: KeyboardEvent) => {
  if (event.isComposing) return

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
  z-index: 2100;
  display: flex;
  align-items: flex-start;
  justify-content: center;
  padding: max(10vh, env(safe-area-inset-top, 0px) + 16px)
    max(16px, env(safe-area-inset-right, 0px)) max(16px, env(safe-area-inset-bottom, 0px))
    max(16px, env(safe-area-inset-left, 0px));
  background: var(--qms-scrim, rgba(15, 23, 42, 0.45));
  overscroll-behavior: contain;
}

.qms-quick-jump-panel {
  width: var(--qms-dialog-width-md, min(520px, calc(100vw - 32px)));
  max-height: min(72vh, 520px);
  max-height: min(72dvh, 520px);
  display: flex;
  flex-direction: column;
  overflow: hidden;
  border-radius: var(--qms-radius-popover, 14px);
  border: 1px solid var(--qms-border-default, var(--el-border-color));
  background: var(--qms-bg-surface, var(--el-bg-color));
  box-shadow: var(--qms-shadow-pop, 0 18px 42px rgba(15, 23, 42, 0.22));
  color: var(--qms-text-primary, var(--el-text-color-primary));
}

.qms-quick-jump-search {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 12px 14px;
  border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
}

.qms-quick-jump-search__icon {
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  flex-shrink: 0;
}

.qms-quick-jump-input {
  flex: 1 1 auto;
  min-width: 0;
  border: 0;
  outline: none;
  background: transparent;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font: inherit;
  font-size: var(--qms-font-size-body, 14px);
  line-height: 1.5;
}

.qms-quick-jump-input::placeholder {
  color: var(--qms-text-secondary, var(--el-text-color-placeholder));
}

.qms-quick-jump-kbd,
.qms-quick-jump-footer kbd {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 22px;
  height: 20px;
  padding: 0 5px;
  border-radius: var(--qms-radius-xs, 4px);
  border: 1px solid var(--qms-border-default, var(--el-border-color));
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-family: var(--qms-font-sans, inherit);
  font-size: 11px;
  line-height: 1;
}

.qms-quick-jump-list {
  flex: 1 1 auto;
  min-height: 0;
  margin: 0;
  padding: 6px;
  list-style: none;
  overflow-y: auto;
  overscroll-behavior: contain;
}

.qms-quick-jump-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 9px 12px;
  border-radius: var(--qms-radius-sm, 8px);
  cursor: pointer;
  transition: background-color var(--qms-duration-instant, 80ms) var(--qms-ease-out, ease-out);
}

.qms-quick-jump-item.is-active {
  background: var(--qms-brand-soft, rgba(64, 158, 255, 0.12));
}

.qms-quick-jump-item__main {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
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

.qms-quick-jump-item__group {
  flex-shrink: 0;
  padding: 1px 7px;
  border-radius: var(--qms-radius-pill, 999px);
  background: var(--qms-bg-grouped, var(--el-fill-color-light));
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: var(--qms-font-size-micro, 12px);
}

.qms-quick-jump-item__path {
  flex-shrink: 0;
  max-width: 45%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.qms-quick-jump-empty {
  padding: 28px 16px;
  text-align: center;
  font-size: var(--qms-font-size-caption, 13px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.qms-quick-jump-footer {
  display: flex;
  align-items: center;
  gap: 14px;
  padding: 8px 14px;
  border-top: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
  background: var(--qms-bg-grouped, var(--el-fill-color-lighter));
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
}

.qms-quick-jump-hint {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.qms-quick-jump-fade-enter-active,
.qms-quick-jump-fade-leave-active {
  transition: opacity var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out);
}

.qms-quick-jump-fade-enter-active .qms-quick-jump-panel,
.qms-quick-jump-fade-leave-active .qms-quick-jump-panel {
  transition:
    opacity var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out),
    transform var(--qms-duration-fast, 120ms) var(--qms-ease-out, ease-out);
}

.qms-quick-jump-fade-enter-from,
.qms-quick-jump-fade-leave-to {
  opacity: 0;
}

.qms-quick-jump-fade-enter-from .qms-quick-jump-panel,
.qms-quick-jump-fade-leave-to .qms-quick-jump-panel {
  opacity: 0;
  transform: translateY(-6px) scale(0.98);
}

@media (max-width: 768px) {
  .qms-quick-jump-backdrop {
    padding-top: max(6vh, env(safe-area-inset-top, 0px) + 12px);
  }

  .qms-quick-jump-item {
    min-height: 44px;
  }

  .qms-quick-jump-item__path {
    max-width: 38%;
  }

  .qms-quick-jump-footer {
    display: none;
  }
}

@media (prefers-reduced-motion: reduce) {
  .qms-quick-jump-fade-enter-active,
  .qms-quick-jump-fade-leave-active,
  .qms-quick-jump-fade-enter-active .qms-quick-jump-panel,
  .qms-quick-jump-fade-leave-active .qms-quick-jump-panel {
    transition: none;
  }
}
</style>
