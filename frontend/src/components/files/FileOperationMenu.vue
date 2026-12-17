<script setup lang="ts">
import {
  computed,
  nextTick,
  onBeforeUnmount,
  readonly,
  shallowRef,
  useTemplateRef,
  watch,
  type ComponentPublicInstance,
} from 'vue'
import type { DropdownInstance } from 'element-plus'
import MiddleTruncateText from '@/components/common/MiddleTruncateText.vue'
import type { FileOperationType, FileSystemItem } from '@/types/files'

const emit = defineEmits<{
  command: [operation: FileOperationType, row: FileSystemItem]
}>()

type MenuVirtualRef = HTMLElement | { getBoundingClientRect: () => DOMRect }

const dropdownRef = useTemplateRef<DropdownInstance>('dropdownRef')
const menuRef = useTemplateRef<ComponentPublicInstance>('menuRef')
const activeRow = shallowRef<FileSystemItem | null>(null)
const virtualRef = shallowRef<MenuVirtualRef | undefined>(undefined)
const isOpen = shallowRef(false)
const activeRowKey = computed<string | null>(() => {
  if (!isOpen.value || !activeRow.value) return null
  return String(activeRow.value.id || activeRow.value.path)
})
let closingTriggerEl: HTMLElement | null = null
let openSequence = 0

const createPointAnchor = (clientX: number, clientY: number): MenuVirtualRef => ({
  getBoundingClientRect: () =>
    ({
      x: clientX,
      y: clientY,
      width: 0,
      height: 0,
      top: clientY,
      right: clientX,
      bottom: clientY,
      left: clientX,
      toJSON: () => ({
        x: clientX,
        y: clientY,
        width: 0,
        height: 0,
        top: clientY,
        right: clientX,
        bottom: clientY,
        left: clientX,
      }),
    }) as DOMRect,
})

const getPopperElement = (): HTMLElement | null => {
  const menuEl = menuRef.value?.$el
  if (menuEl instanceof HTMLElement) {
    return menuEl.closest<HTMLElement>('.el-dropdown__popper') ?? menuEl
  }
  return null
}

const isEventInsideElement = (event: Event, el: HTMLElement | null | undefined): boolean => {
  if (!el) return false
  const path = typeof event.composedPath === 'function' ? event.composedPath() : []
  if (path.includes(el)) return true
  return event.target instanceof Node && el.contains(event.target)
}

const handleEscapeKeydown = (event: KeyboardEvent) => {
  if (event.key === 'Escape' && isOpen.value) {
    const triggerEl = virtualRef.value instanceof HTMLElement ? virtualRef.value : null
    close()
    triggerEl?.focus?.()
  }
}

const handleOutsidePointerDown = (event: PointerEvent) => {
  if (!isOpen.value) return
  const triggerEl = virtualRef.value instanceof HTMLElement ? virtualRef.value : null
  if (isEventInsideElement(event, triggerEl) || isEventInsideElement(event, getPopperElement())) {
    return
  }
  close()
}

const removeGlobalListeners = () => {
  document.removeEventListener('keydown', handleEscapeKeydown)
  document.removeEventListener('pointerdown', handleOutsidePointerDown, true)
}

watch(
  isOpen,
  (open) => {
    if (open) {
      document.addEventListener('keydown', handleEscapeKeydown)
      document.addEventListener('pointerdown', handleOutsidePointerDown, true)
    } else {
      removeGlobalListeners()
    }
  },
  { flush: 'sync' },
)

onBeforeUnmount(() => {
  removeGlobalListeners()
  closingTriggerEl = null
  isOpen.value = false
  activeRow.value = null
  virtualRef.value = undefined
})

const markTriggerPointerDown = (triggerEl: HTMLElement | null) => {
  closingTriggerEl = isOpen.value && virtualRef.value === triggerEl ? triggerEl : null
}

const close = () => {
  openSequence += 1
  closingTriggerEl = null
  isOpen.value = false
  activeRow.value = null
  dropdownRef.value?.handleClose()
}

const open = async (row: FileSystemItem, triggerEl: HTMLElement) => {
  if (closingTriggerEl === triggerEl) {
    close()
    return
  }
  closingTriggerEl = null

  const sameTrigger = virtualRef.value === triggerEl
  if (isOpen.value && sameTrigger) {
    close()
    return
  }

  const seq = ++openSequence
  activeRow.value = row
  virtualRef.value = triggerEl
  await nextTick()
  if (seq !== openSequence) return
  isOpen.value = true
  dropdownRef.value?.handleOpen()
}

const openAtPoint = async (row: FileSystemItem, clientX: number, clientY: number) => {
  closingTriggerEl = null
  const seq = ++openSequence
  activeRow.value = row
  virtualRef.value = createPointAnchor(clientX, clientY)
  await nextTick()
  if (seq !== openSequence) return
  isOpen.value = true
  dropdownRef.value?.handleOpen()
}

const handleVisibleChange = (visible: boolean) => {
  isOpen.value = visible
  if (!visible) {
    closingTriggerEl = null
    const seq = openSequence
    // Element Plus 点击菜单项时会先触发 visible-change(false) 再触发 command，
    // 延后到微任务清理，避免吞掉当前点击指令且不滞留旧行引用。
    queueMicrotask(() => {
      if (!isOpen.value && seq === openSequence) {
        activeRow.value = null
      }
    })
  }
}

const handleCommand = (command: FileOperationType) => {
  const row = activeRow.value
  if (!row) return
  closingTriggerEl = null
  activeRow.value = null
  isOpen.value = false
  dropdownRef.value?.handleClose()
  emit('command', command, row)
}

defineExpose({
  open,
  openAtPoint,
  close,
  markTriggerPointerDown,
  activeRowKey: readonly(activeRowKey),
  isOpen: readonly(isOpen),
})
</script>

<template>
  <!-- 页面级单例虚拟触发菜单，所有文件行共用 1 个 Popper 实例。 -->
  <el-dropdown
    ref="dropdownRef"
    virtual-triggering
    :virtual-ref="virtualRef"
    :trigger="[]"
    :trigger-keys="[]"
    :persistent="false"
    popper-class="file-operation-dropdown-popper"
    :popper-options="{ strategy: 'fixed' }"
    @command="handleCommand"
    @visible-change="handleVisibleChange"
  >
    <template #dropdown>
      <el-dropdown-menu ref="menuRef">
        <li v-if="activeRow" class="file-operation-menu-header" role="presentation">
          <MiddleTruncateText class="file-operation-menu-name" :text="activeRow.name" />
        </li>
        <el-dropdown-item command="STRM_GENERATE">STRM 生成</el-dropdown-item>
        <!-- 刮削整理与生成 ED2K 尚未实装，入口保持隐藏；处理分支留在父组件。 -->
        <el-dropdown-item command="MOVE">移动</el-dropdown-item>
        <el-dropdown-item command="COPY">复制</el-dropdown-item>
        <el-dropdown-item command="RENAME">重命名</el-dropdown-item>
        <el-dropdown-item command="DELETE" divided class="file-operation-item-danger">
          删除
        </el-dropdown-item>
      </el-dropdown-menu>
    </template>
  </el-dropdown>
</template>

<style scoped>
.file-operation-menu-header {
  max-width: 220px;
  padding: 6px 12px 7px;
  margin-bottom: 4px;
  border-bottom: 1px solid var(--qms-hairline);
  list-style: none;
  pointer-events: none;
  user-select: none;
}

.file-operation-menu-name {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 500;
  line-height: 1.4;
  color: var(--qms-text-secondary);
}

:global(.file-operation-dropdown-popper.el-popper) {
  border-radius: var(--qms-radius-popover, 12px);
}

:global(.file-operation-dropdown-popper .el-dropdown-menu) {
  border-radius: calc(var(--qms-radius-popover, 12px) - 2px);
}

:global(.file-operation-dropdown-popper .file-operation-item-danger) {
  color: var(--qms-danger);
}

@media (hover: hover) {
  :global(.file-operation-dropdown-popper .file-operation-item-danger:hover) {
    background-color: var(--qms-danger-soft);
    color: var(--qms-danger);
  }
}

:global(.file-operation-dropdown-popper .file-operation-item-danger:focus-visible) {
  background-color: var(--qms-danger-soft);
  color: var(--qms-danger);
}
</style>
