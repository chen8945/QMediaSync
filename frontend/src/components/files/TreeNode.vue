<template>
  <div
    class="tree-node"
    role="treeitem"
    :tabindex="disabled ? -1 : 0"
    :aria-selected="nodeId === selectedId"
    :aria-expanded="isLeaf ? undefined : node.expanded"
    :aria-busy="loadState === 'loading'"
    :aria-disabled="disabled ? 'true' : undefined"
    @click="handleActivate"
    @keydown="handleKeydown"
  >
    <div
      class="node-content"
      :class="{ 'is-selected': nodeId === selectedId, 'is-disabled': disabled }"
    >
      <span v-if="isLeaf" class="expand-placeholder" aria-hidden="true"></span>
      <button
        v-else
        class="expand-button"
        type="button"
        :aria-label="node.expanded ? '收起目录' : '展开目录'"
        :aria-expanded="node.expanded"
        :disabled="disabled || loadState === 'loading'"
        @click.stop="handleToggle"
        @keydown.stop
      >
        <el-icon>
          <ArrowRight v-if="!node.expanded" />
          <ArrowDown v-else />
        </el-icon>
      </button>
      <span class="folder-badge" aria-hidden="true">
        <el-icon class="folder-icon" :size="14">
          <Folder />
        </el-icon>
      </span>
      <span class="node-label">{{ node.name }}</span>
      <el-icon v-if="loadState === 'loading'" class="is-loading loading-icon" aria-hidden="true">
        <Loading />
      </el-icon>
      <button
        v-if="loadState === 'error'"
        class="retry-button"
        type="button"
        aria-label="重试加载目录"
        :disabled="disabled"
        @click.stop="handleRetry"
        @keydown.stop
      >
        重试
      </button>
      <el-icon v-if="nodeId === selectedId" class="selected-check" aria-hidden="true">
        <Check />
      </el-icon>
    </div>
    <div
      v-if="node.expanded && node.children && node.children.length > 0"
      class="node-children"
      role="group"
      @click.stop
    >
      <TreeNode
        v-for="child in node.children"
        :key="child.id"
        :node="child"
        :selected-id="selectedId"
        :source-type="sourceType"
        :account-id="accountId"
        :disabled="disabled"
        @select="$emit('select', $event)"
        @toggle="$emit('toggle', $event)"
        @retry="$emit('retry', $event)"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { ArrowDown, ArrowRight, Check, Folder, Loading } from '@element-plus/icons-vue'

interface TreeNodeData {
  id: string
  name: string
  path: string
  expanded: boolean
  loadState: 'unloaded' | 'loading' | 'loaded' | 'error'
  latestChildLoadId: number
  children: TreeNodeData[]
  isLeaf: boolean
}

interface Props {
  node: TreeNodeData
  selectedId?: string
  sourceType: string
  accountId?: number
  disabled?: boolean
}

const props = withDefaults(defineProps<Props>(), {
  disabled: false,
})

const emit = defineEmits<{
  select: [node: TreeNodeData]
  toggle: [node: TreeNodeData]
  retry: [node: TreeNodeData]
}>()

const nodeId = computed(() => props.node.id)
const loadState = computed(() => props.node.loadState)
const isLeaf = computed(() => props.node.isLeaf === true)

const handleActivate = () => {
  if (props.disabled) return
  emit('select', props.node)
  emit('toggle', props.node)
}

const handleToggle = () => {
  if (props.disabled) return
  emit('toggle', props.node)
}

const handleRetry = () => {
  if (props.disabled) return
  emit('retry', props.node)
}

const handleKeydown = (event: KeyboardEvent) => {
  if (props.disabled) return
  if (event.key !== 'Enter' && event.key !== ' ') return
  event.preventDefault()
  event.stopPropagation()
  handleActivate()
}
</script>

<style scoped>
.tree-node {
  user-select: none;
}

.node-content {
  display: flex;
  align-items: center;
  gap: 6px;
  min-height: 34px;
  padding: 4px 8px;
  color: var(--qms-text-primary);
  cursor: pointer;
  border-radius: calc(var(--qms-radius-control, 10px) - 2px);
  transition:
    background-color 100ms ease,
    color 100ms ease;
}

.node-content:hover:not(.is-disabled) {
  background: var(--qms-bg-hover);
}

.node-content.is-disabled {
  cursor: not-allowed;
}

.node-content.is-selected {
  background: var(--qms-bg-active);
  color: var(--qms-brand);
  font-weight: 600;
}

.tree-node:focus-visible {
  outline: none;
}

.tree-node:focus-visible > .node-content {
  outline: 2px solid var(--qms-brand);
  outline-offset: 1px;
}

.expand-button,
.expand-placeholder {
  flex: 0 0 24px;
  width: 24px;
  height: 24px;
  display: flex;
  align-items: center;
  justify-content: center;
}

.expand-button {
  padding: 0;
  color: var(--qms-text-secondary);
  cursor: pointer;
  background: transparent;
  border: 0;
  border-radius: 6px;
  transition:
    color 100ms ease,
    background-color 100ms ease;
}

.expand-button:hover:not(:disabled) {
  color: var(--qms-brand);
  background: var(--qms-brand-soft);
}

.node-content.is-selected .expand-button {
  color: var(--qms-brand);
}

.expand-button:focus-visible,
.retry-button:focus-visible {
  outline: 2px solid var(--qms-brand);
  outline-offset: 1px;
}

.expand-button:disabled {
  cursor: wait;
}

.folder-badge {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  flex-shrink: 0;
  border-radius: 7px;
  background: var(--qms-warning-soft);
  color: var(--qms-warning);
}

.node-content.is-selected .folder-badge {
  background: var(--qms-brand-solid, var(--qms-brand));
  color: var(--qms-on-brand);
}

.folder-icon {
  color: inherit;
}

.node-label {
  flex: 1;
  min-width: 0;
  font-size: var(--qms-font-size-body, 13.5px);
  color: inherit;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.loading-icon {
  flex-shrink: 0;
  font-size: 14px;
  color: var(--qms-brand);
}

.selected-check {
  flex-shrink: 0;
  font-size: 14px;
  color: var(--qms-brand);
}

.retry-button {
  flex-shrink: 0;
  padding: 2px 6px;
  font-size: 12px;
  color: var(--qms-danger);
  cursor: pointer;
  background: transparent;
  border: 0;
  border-radius: 6px;
}

.retry-button:hover:not(:disabled) {
  background: var(--qms-danger-soft);
}

.retry-button:disabled {
  opacity: 0.6;
  cursor: not-allowed;
}

.node-children {
  padding-left: 20px;
}

@media (max-width: 768px) {
  .node-label {
    font-size: var(--qms-font-size-sub, 12.5px);
  }

  .node-children {
    padding-left: 12px;
  }
}
</style>
