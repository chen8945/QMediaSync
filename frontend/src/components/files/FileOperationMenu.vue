<script setup lang="ts">
import {
  nextTick,
  onBeforeUnmount,
  shallowRef,
  useTemplateRef,
  watch,
  type ComponentPublicInstance,
} from 'vue'
import type { DropdownInstance } from 'element-plus'
import type { FileOperationType, FileSystemItem } from '@/types/files'

const emit = defineEmits<{
  command: [operation: FileOperationType, row: FileSystemItem]
}>()

const dropdownRef = useTemplateRef<DropdownInstance>('dropdownRef')
const menuRef = useTemplateRef<ComponentPublicInstance>('menuRef')
const activeRow = shallowRef<FileSystemItem | null>(null)
const virtualRef = shallowRef<HTMLElement | undefined>(undefined)
const isOpen = shallowRef(false)
let closingTriggerEl: HTMLElement | null = null
let openSequence = 0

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
    close()
  }
}

const handleOutsidePointerDown = (event: PointerEvent) => {
  if (!isOpen.value) return
  if (
    isEventInsideElement(event, virtualRef.value) ||
    isEventInsideElement(event, getPopperElement())
  ) {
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
  close,
  markTriggerPointerDown,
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
    :popper-options="{ strategy: 'fixed' }"
    @command="handleCommand"
    @visible-change="handleVisibleChange"
  >
    <template #dropdown>
      <el-dropdown-menu ref="menuRef">
        <el-dropdown-item command="STRM_GENERATE">STRM 生成</el-dropdown-item>
        <!-- 刮削整理与生成 ED2K 尚未实装，入口保持隐藏；处理分支留在父组件。 -->
        <el-dropdown-item command="MOVE">移动</el-dropdown-item>
        <el-dropdown-item command="COPY">复制</el-dropdown-item>
        <el-dropdown-item command="RENAME">重命名</el-dropdown-item>
        <el-dropdown-item command="DELETE" divided>删除</el-dropdown-item>
      </el-dropdown-menu>
    </template>
  </el-dropdown>
</template>
