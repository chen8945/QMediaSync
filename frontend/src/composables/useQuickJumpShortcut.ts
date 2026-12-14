import { onBeforeUnmount, onMounted, toValue, type MaybeRefOrGetter } from 'vue'

const EDITABLE_TAG_NAMES = new Set(['INPUT', 'TEXTAREA', 'SELECT'])

/** 判断键盘事件目标是否处于可输入控件或富文本编辑区内，避免快捷键劫持用户输入。 */
export function isEditableTarget(target: EventTarget | null): boolean {
  if (!target || typeof HTMLElement === 'undefined' || !(target instanceof HTMLElement)) {
    return false
  }
  if (EDITABLE_TAG_NAMES.has(target.tagName)) {
    return true
  }
  if (target.isContentEditable) {
    return true
  }
  const editableAttr = target.getAttribute('contenteditable')
  if (editableAttr === '' || editableAttr === 'true' || editableAttr === 'plaintext-only') {
    return true
  }
  return Boolean(
    target.closest(
      '[contenteditable=""], [contenteditable="true"], [contenteditable="plaintext-only"]',
    ),
  )
}

/** 判断是否为 Ctrl+K 或 Cmd+K 组合键（排除按住连发、额外修饰键与输入法合成态）。 */
export function isQuickJumpShortcut(event: KeyboardEvent): boolean {
  if (event.isComposing || event.repeat) return false
  if (event.altKey || event.shiftKey) return false
  if (!(event.ctrlKey || event.metaKey)) return false
  return event.key.toLowerCase() === 'k'
}

export interface UseQuickJumpShortcutOptions {
  enabled: MaybeRefOrGetter<boolean>
  onTrigger: () => void
}

/** 注册全局 Ctrl+K / Cmd+K 快速跳转快捷键，自动按授权态与输入焦点守卫。 */
export function useQuickJumpShortcut(options: UseQuickJumpShortcutOptions) {
  const handleKeydown = (event: KeyboardEvent) => {
    if (!toValue(options.enabled)) return
    if (!isQuickJumpShortcut(event)) return
    if (isEditableTarget(event.target)) return
    event.preventDefault()
    options.onTrigger()
  }

  onMounted(() => {
    if (typeof window !== 'undefined') {
      window.addEventListener('keydown', handleKeydown)
    }
  })

  onBeforeUnmount(() => {
    if (typeof window !== 'undefined') {
      window.removeEventListener('keydown', handleKeydown)
    }
  })
}
