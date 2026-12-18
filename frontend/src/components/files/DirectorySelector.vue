<template>
  <div class="directory-selector">
    <div class="selector-toolbar">
      <el-breadcrumb class="directory-breadcrumb" separator="›" aria-label="当前目录位置">
        <el-breadcrumb-item>
          <span :aria-current="breadcrumbNodes.length === 0 ? 'page' : undefined">{{
            rootPathLabel
          }}</span>
        </el-breadcrumb-item>
        <el-breadcrumb-item v-if="collapsedBreadcrumbNodes.length > 0">
          <el-dropdown trigger="click" @command="handleCollapsedBreadcrumbCommand">
            <button
              type="button"
              class="breadcrumb-button breadcrumb-ellipsis-btn"
              :disabled="loading || createLoading || interactionLocked"
              aria-label="展开折叠的上级目录"
            >
              …
            </button>
            <template #dropdown>
              <el-dropdown-menu>
                <el-dropdown-item
                  v-for="node in collapsedBreadcrumbNodes"
                  :key="node.id"
                  :command="node.id"
                >
                  {{ node.name }}
                </el-dropdown-item>
              </el-dropdown-menu>
            </template>
          </el-dropdown>
        </el-breadcrumb-item>
        <el-breadcrumb-item v-for="(node, idx) in visibleBreadcrumbNodes" :key="node.id">
          <span
            v-if="idx === visibleBreadcrumbNodes.length - 1"
            class="breadcrumb-current"
            aria-current="page"
            :data-testid="`directory-breadcrumb-${node.id}`"
          >
            {{ node.name }}
          </span>
          <button
            v-else
            type="button"
            class="breadcrumb-button"
            :disabled="loading || createLoading || interactionLocked"
            :data-testid="`directory-breadcrumb-${node.id}`"
            @click="handleBreadcrumbNavigate(node)"
          >
            {{ node.name }}
          </button>
        </el-breadcrumb-item>
      </el-breadcrumb>
      <div class="selector-toolbar-actions">
        <BrowseSortControl
          v-if="sortReady && sortCapabilities"
          :options="sortCapabilities"
          :model-value="sortSelection"
          :disabled="createLoading || interactionLocked"
          @change="handleSortChange"
        />
        <el-button
          plain
          size="small"
          :icon="Refresh"
          :loading="loading"
          :disabled="createLoading || interactionLocked"
          aria-label="刷新目录"
          @click="refreshDirectories"
        >
          刷新
        </el-button>
      </div>
    </div>

    <el-alert
      v-if="isFnOS && sourceType === 'local'"
      title="找不到目录或无法写入时，请到 fnOS 应用设置检查目录授权，授权后返回此处刷新，必要时重启应用"
      type="info"
      :closable="false"
      show-icon
    />

    <div
      v-loading="loading"
      data-testid="directory-loading-container"
      class="tree-loading-container"
    >
      <div ref="treeContainerRef" class="tree-container" role="tree" aria-label="目录列表">
        <div v-if="rootLoadFailed && treeData.length === 0" class="empty-state">
          <el-empty description="加载目录失败，请点击刷新重试" :image-size="60">
            <el-button
              size="small"
              :disabled="loading || createLoading || interactionLocked"
              @click="refreshDirectories"
            >
              重新加载
            </el-button>
          </el-empty>
        </div>
        <div v-else-if="!loading && treeData.length === 0" class="empty-state">
          <el-empty description="暂无子目录" :image-size="60" />
        </div>
        <div v-else-if="treeData.length > 0">
          <TreeNode
            v-for="node in treeData"
            :key="node.id"
            :node="node"
            :selected-id="selectedDir?.id"
            :focused-id="activeFocusedNodeId"
            :source-type="sourceType"
            :account-id="accountId"
            :disabled="loading || createLoading || interactionLocked"
            @select="handleNodeSelect"
            @toggle="handleToggle"
            @retry="retryNode"
            @focus-node="handleNodeFocus"
            @navigate="handleTreeNavigate"
          />
        </div>
      </div>
    </div>

    <div class="footer-buttons">
      <el-button
        :icon="FolderAdd"
        :disabled="!createParent || loading || createLoading || interactionLocked"
        @click="openCreateDialog"
        >新建文件夹</el-button
      >
      <div class="footer-actions-right">
        <el-button :disabled="createLoading || interactionLocked" @click="handleCancel"
          >取消</el-button
        >
        <el-button
          type="primary"
          :loading="submitting"
          :disabled="!selectedDir || loading || createLoading || interactionLocked"
          @click="handleButtonSelect"
          >选择</el-button
        >
      </div>
    </div>

    <el-dialog
      v-model="showCreateDialog"
      title="新建文件夹"
      width="var(--qms-dialog-width-sm)"
      destroy-on-close
      :close-on-click-modal="false"
      :close-on-press-escape="!createLoading"
      :show-close="!createLoading"
      :before-close="handleCreateDialogBeforeClose"
      append-to-body
      @closed="handleCreateDialogClosed"
    >
      <el-form
        ref="createFormRef"
        :model="createForm"
        :rules="createRules"
        label-position="top"
        @submit.prevent="handleCreateDirectory"
      >
        <el-form-item label="文件夹名称" prop="name">
          <el-input v-model="createForm.name" spellcheck="false" autocomplete="off" clearable />
        </el-form-item>
      </el-form>
      <template #footer>
        <span class="dialog-footer">
          <el-button :disabled="createLoading" @click="handleCreateDialogCancel">取消</el-button>
          <el-button
            type="primary"
            :loading="createLoading"
            :disabled="loading"
            @click="handleCreateDirectory"
          >
            创建
          </el-button>
        </span>
      </template>
    </el-dialog>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, shallowRef, useTemplateRef, watch } from 'vue'
import { FolderAdd, Refresh } from '@element-plus/icons-vue'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
import { useHttpClient } from '@/http/client'
import type { DirInfo } from '@/types/files'
import TreeNode from './TreeNode.vue'
import {
  createDirectory,
  fetchDirectories,
  filePublicMessages,
  type BrowseSortValue,
} from '@/api/files'
import { browseSortQuery, sortLocalDirectories, useBrowseSort } from '@/composables/useBrowseSort'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'
import BrowseSortControl from './BrowseSortControl.vue'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { showOperationResult } from '@/utils/operationFeedback'
import { fetchIsFnOS } from '@/api/update'

interface Props {
  modelValue?: DirInfo | null
  rootId?: string
  rootPath?: string
  sourceType: string
  accountId?: number
  resetOnSelect?: boolean
  submitting?: boolean
  /** 仅锁定交互但不让“选择”按钮转圈（例如同弹窗其他提交按钮正在提交）。 */
  disabled?: boolean
}

type DirectoryLoadState = 'unloaded' | 'loading' | 'loaded' | 'error'
type TreeNavigationKey = 'ArrowDown' | 'ArrowUp' | 'ArrowRight' | 'ArrowLeft' | 'Home' | 'End'

interface TreeNodeData extends DirInfo {
  expanded: boolean
  loadState: DirectoryLoadState
  latestChildLoadId: number
  children: TreeNodeData[]
  isLeaf: boolean
}

interface VisibleTreeEntry {
  node: TreeNodeData
  parent: TreeNodeData | null
}

interface LoadNodeOptions {
  force?: boolean
  notify?: boolean
  refresh?: boolean
}

const props = withDefaults(defineProps<Props>(), {
  modelValue: null,
  rootId: '',
  rootPath: '',
  accountId: 0,
  resetOnSelect: true,
  submitting: false,
  disabled: false,
})

const interactionLocked = computed(() => props.submitting || props.disabled)

const emit = defineEmits<{
  'update:modelValue': [value: DirInfo | null]
  cancel: []
  select: []
  reset: []
}>()

const http = useHttpClient()
const {
  capabilities: sortCapabilities,
  selection: sortSelection,
  ready: sortReady,
  contextKey: sortContextKey,
  prepare: prepareSort,
  choose: chooseSort,
  commit: commitSort,
  rollback: rollbackSort,
} = useBrowseSort(
  http,
  () => props.sourceType,
  () => props.accountId,
  'directories',
)
const requests = new Set<AbortController>()
let disposed = false
const isFnOS = shallowRef(false)

watch(
  () => props.sourceType,
  async (sourceType, _previous, onCleanup) => {
    isFnOS.value = false
    if (sourceType !== 'local') return

    let active = true
    onCleanup(() => {
      active = false
    })
    try {
      const nativeFnOS = await fetchIsFnOS(http)
      if (active && !disposed) isFnOS.value = nativeFnOS === true
    } catch {
      // 环境识别只决定补充说明，失败时仍按原流程浏览目录。
    }
  },
  { immediate: true },
)

function invalidateRequests() {
  latestRootLoadId += 1
  for (const request of requests) request.abort()
  requests.clear()
  const invalidateChildren = (nodes: TreeNodeData[]) => {
    for (const node of nodes) {
      node.latestChildLoadId += 1
      if (node.loadState === 'loading') node.loadState = 'unloaded'
      invalidateChildren(node.children)
    }
  }
  invalidateChildren(treeData.value)
}

const showCreateDialog = ref(false)
const createLoading = ref(false)
let createToken = 0
const createFormRef = useTemplateRef<FormInstance>('createFormRef')
const createForm = ref({ name: '' })
const createRules = ref<FormRules>({
  name: [
    { required: true, message: '请输入文件夹名称', trigger: 'blur' },
    { min: 1, max: 255, message: '文件夹名称长度在 1 到 255 个字符', trigger: 'blur' },
  ],
})

const treeContainerRef = useTemplateRef<HTMLElement>('treeContainerRef')
const treeData = ref<TreeNodeData[]>([])
const selectedDir = ref<DirInfo | null>(null)
const focusedNodeId = ref<string | null>(null)
const loading = ref(false)
const rootLoadFailed = ref(false)
let latestRootLoadId = 0

const collectVisibleNodes = (
  nodes: TreeNodeData[],
  parent: TreeNodeData | null = null,
  result: VisibleTreeEntry[] = [],
): VisibleTreeEntry[] => {
  for (const node of nodes) {
    result.push({ node, parent })
    if (node.expanded && node.children.length > 0) {
      collectVisibleNodes(node.children, node, result)
    }
  }
  return result
}

const visibleTreeEntries = computed(() => collectVisibleNodes(treeData.value))

// 保持目录树单一可聚焦入口（roving tabindex）：优先聚焦节点，其次已选节点，最后首个可见节点。
const activeFocusedNodeId = computed<string | undefined>(() => {
  const entries = visibleTreeEntries.value
  if (entries.length === 0) return undefined
  if (focusedNodeId.value && entries.some((entry) => entry.node.id === focusedNodeId.value)) {
    return focusedNodeId.value
  }
  if (selectedDir.value && entries.some((entry) => entry.node.id === selectedDir.value?.id)) {
    return selectedDir.value.id
  }
  return entries[0]!.node.id
})

const focusTreeNode = (id: string) => {
  focusedNodeId.value = id
  void nextTick(() => {
    const items = treeContainerRef.value?.querySelectorAll<HTMLElement>('[role="treeitem"]')
    if (!items) return
    for (const item of items) {
      if (item.dataset.treeNodeId === id) {
        item.focus()
        break
      }
    }
  })
}

const rootPathLabel = computed(() => props.rootPath || '根目录')
const breadcrumbNodes = computed(() => {
  if (!selectedDir.value) return []
  return findNodeAncestors(treeData.value, selectedDir.value.id) || []
})
const collapsedBreadcrumbNodes = computed(() =>
  breadcrumbNodes.value.length > 4 ? breadcrumbNodes.value.slice(0, -3) : [],
)
const visibleBreadcrumbNodes = computed(() =>
  breadcrumbNodes.value.length > 4 ? breadcrumbNodes.value.slice(-3) : breadcrumbNodes.value,
)
const handleCollapsedBreadcrumbCommand = (nodeId: string) => {
  const target = collapsedBreadcrumbNodes.value.find((item) => item.id === nodeId)
  if (target) {
    handleBreadcrumbNavigate(target)
  }
}
const createParent = computed<DirInfo | null>(() => {
  if (selectedDir.value) return selectedDir.value
  if (rootLoadFailed.value || !props.rootId) return null

  return {
    id: props.rootId,
    name: rootPathLabel.value,
    path: props.rootPath,
  }
})

const createNode = (directory: DirInfo): TreeNodeData => ({
  ...directory,
  expanded: false,
  loadState: 'unloaded',
  latestChildLoadId: 0,
  children: [],
  isLeaf: false,
})

const toDirInfo = (node: TreeNodeData): DirInfo => ({
  ...(node.root_path_parts
    ? { root_path_parts: node.root_path_parts, local_relative_path: node.local_relative_path }
    : {}),
  id: node.id,
  name: node.name,
  path: node.path,
})

const requestDirectories = async (
  parentID: string,
  parentPath: string,
  refresh = false,
): Promise<DirInfo[]> => {
  const sourceType = props.sourceType
  const sort = { ...sortSelection.value }
  const controller = new AbortController()
  requests.add(controller)
  try {
    const directories =
      (await fetchDirectories(
        http,
        {
          parent_id: parentID,
          parent_path: parentPath,
          source_type: sourceType,
          account_id: props.accountId || 0,
          ...browseSortQuery(sort),
          refresh: refresh ? 1 : 0,
        },
        controller.signal,
      )) || []
    return sourceType === 'local' ? sortLocalDirectories(directories, sort) : directories
  } finally {
    requests.delete(controller)
  }
}

const reportDirectoryError = (error: unknown, fallbackMessage: string, includeContext = false) => {
  notifyHttpError(error, fallbackMessage, {
    fallbackMessage,
    publicMessages: filePublicMessages,
    messagePrefix: includeContext ? fallbackMessage : undefined,
  })
}

const loadNodeChildren = async (
  node: TreeNodeData,
  { force = false, notify = true, refresh = false }: LoadNodeOptions = {},
): Promise<boolean> => {
  if (!force && node.loadState === 'loaded') return true
  if (!force && node.loadState === 'loading') return false
  const rootLoadId = latestRootLoadId

  const childLoadId = ++node.latestChildLoadId
  node.loadState = 'loading'
  try {
    const directories = await requestDirectories(node.id, node.path, refresh)
    if (disposed || rootLoadId !== latestRootLoadId || childLoadId !== node.latestChildLoadId)
      return false

    node.children = directories.map(createNode)
    node.isLeaf = node.children.length === 0
    node.loadState = 'loaded'
    return true
  } catch (error) {
    if (disposed || rootLoadId !== latestRootLoadId || childLoadId !== node.latestChildLoadId)
      return false

    node.loadState = 'error'
    node.isLeaf = false
    if (notify) {
      reportDirectoryError(error, '加载子目录失败')
    } else {
      throw error
    }
    return false
  }
}

const findNode = (nodes: TreeNodeData[], id: string): TreeNodeData | null => {
  for (const node of nodes) {
    if (node.id === id) return node
    const child = findNode(node.children, id)
    if (child) return child
  }
  return null
}

const findNodeAncestors = (
  nodes: TreeNodeData[],
  id: string,
  ancestors: DirInfo[] = [],
): DirInfo[] | null => {
  for (const node of nodes) {
    const currentAncestors = [...ancestors, toDirInfo(node)]
    if (node.id === id) return currentAncestors
    const result = findNodeAncestors(node.children, id, currentAncestors)
    if (result) return result
  }
  return null
}

const restoreSelection = async (
  ancestors: DirInfo[],
  rootNodes: TreeNodeData[],
  refresh: boolean,
): Promise<TreeNodeData | null> => {
  let nodes = rootNodes
  let lastExisting: TreeNodeData | null = null

  for (const ancestor of ancestors) {
    const node = nodes.find(({ id }) => id === ancestor.id)
    if (!node) return lastExisting

    lastExisting = node
    const loaded = await loadNodeChildren(node, { notify: false, refresh })
    if (!loaded) {
      throw new Error('加载目录失败')
    }
    node.expanded = !node.isLeaf
    nodes = node.children
  }

  return lastExisting
}

const selectDirectory = (node: TreeNodeData) => {
  const directory = toDirInfo(node)
  selectedDir.value = directory
  focusedNodeId.value = node.id
  emit('update:modelValue', directory)
}

const reloadDirectories = async (preserveSelection = false, refresh = false): Promise<boolean> => {
  const ancestors =
    preserveSelection && selectedDir.value
      ? findNodeAncestors(treeData.value, selectedDir.value.id)
      : null
  invalidateRequests()
  const rootLoadId = latestRootLoadId
  loading.value = true
  rootLoadFailed.value = false
  try {
    if (!(await prepareSort()) || disposed || rootLoadId !== latestRootLoadId) return false
    const requestedSort = { ...sortSelection.value }
    const directories = await requestDirectories(props.rootId || '', props.rootPath || '', refresh)
    if (disposed || rootLoadId !== latestRootLoadId) return false
    const refreshedTree = directories.map(createNode)
    const restoredNode = ancestors?.length
      ? await restoreSelection(ancestors, refreshedTree, refresh)
      : null
    if (disposed || rootLoadId !== latestRootLoadId) return false
    treeData.value = refreshedTree
    rootLoadFailed.value = false
    commitSort(requestedSort)
    if (ancestors?.length) {
      if (restoredNode) {
        selectDirectory(restoredNode)
      } else {
        selectedDir.value = null
        emit('update:modelValue', null)
        ElMessage.warning('所选目录已不存在，已回到根目录，请重新选择')
      }
    }
    return true
  } catch (error) {
    if (!disposed && rootLoadId === latestRootLoadId) {
      if (treeData.value.length === 0) {
        rootLoadFailed.value = true
      }
      rollbackSort()
      reportDirectoryError(error, '加载目录失败')
    }
    return false
  } finally {
    if (rootLoadId === latestRootLoadId) loading.value = false
  }
}

const loadRootDirectories = () => reloadDirectories()
const refreshDirectories = () => {
  if (loading.value || createLoading.value || props.submitting || props.disabled) return
  return reloadDirectories(true, true)
}
const handleSortChange = (value: BrowseSortValue) => {
  if (createLoading.value || props.submitting || props.disabled) return
  chooseSort(value)
  void reloadDirectories(true)
}

const handleToggle = async (node: TreeNodeData) => {
  if (loading.value || createLoading.value || props.submitting || props.disabled || node.isLeaf)
    return

  if (node.expanded) {
    node.expanded = false
    if (
      focusedNodeId.value &&
      !visibleTreeEntries.value.some((entry) => entry.node.id === focusedNodeId.value)
    ) {
      focusedNodeId.value = node.id
    }
    return
  }

  node.expanded = true
  const loaded = await loadNodeChildren(node)
  if (loaded && node.isLeaf) {
    node.expanded = false
  }
}

const handleNodeFocus = (node: TreeNodeData) => {
  if (loading.value || createLoading.value || props.submitting || props.disabled) return
  focusedNodeId.value = node.id
}

const handleTreeNavigate = ({ node, key }: { node: TreeNodeData; key: TreeNavigationKey }) => {
  if (loading.value || createLoading.value || props.submitting || props.disabled) return

  const entries = visibleTreeEntries.value
  const index = entries.findIndex((entry) => entry.node.id === node.id)
  if (index === -1) return

  if (key === 'ArrowDown') {
    if (index + 1 < entries.length) {
      focusTreeNode(entries[index + 1]!.node.id)
    }
    return
  }

  if (key === 'ArrowUp') {
    if (index - 1 >= 0) {
      focusTreeNode(entries[index - 1]!.node.id)
    }
    return
  }

  if (key === 'Home') {
    focusTreeNode(entries[0]!.node.id)
    return
  }

  if (key === 'End') {
    focusTreeNode(entries[entries.length - 1]!.node.id)
    return
  }

  if (key === 'ArrowRight') {
    if (node.isLeaf) return
    if (!node.expanded) {
      void handleToggle(node)
      return
    }
    if (node.children.length > 0) {
      focusTreeNode(node.children[0]!.id)
    }
    return
  }

  if (key === 'ArrowLeft') {
    if (!node.isLeaf && node.expanded) {
      node.expanded = false
      focusedNodeId.value = node.id
      return
    }
    const parent = entries[index]!.parent
    if (parent) {
      focusTreeNode(parent.id)
    }
  }
}

const handleNodeSelect = (node: TreeNodeData) => {
  if (loading.value || createLoading.value || props.submitting || props.disabled) return
  selectDirectory(node)
}

const handleBreadcrumbNavigate = (directory: DirInfo) => {
  if (loading.value || createLoading.value || props.submitting || props.disabled) return
  const node = findNode(treeData.value, directory.id)
  if (!node) return

  node.expanded = !node.isLeaf
  selectDirectory(node)
}

const retryNode = async (node: TreeNodeData) => {
  if (loading.value || createLoading.value || props.submitting || props.disabled) return
  await loadNodeChildren(node, { force: true })
}

const handleCancel = () => {
  if (createLoading.value || props.submitting || props.disabled) return
  resetState({ reload: false })
  emit('cancel')
}

const handleButtonSelect = () => {
  if (
    loading.value ||
    createLoading.value ||
    props.submitting ||
    props.disabled ||
    !selectedDir.value
  )
    return

  emit('select')
  if (props.resetOnSelect) resetState()
}

const resetState = ({ reload = true }: { reload?: boolean } = {}) => {
  createToken += 1
  createLoading.value = false
  selectedDir.value = null
  emit('update:modelValue', null)
  if (reload) void loadRootDirectories()
  emit('reset')
}

watch(
  () => [sortContextKey.value, props.rootPath, props.rootId],
  (_value, previous) => {
    treeData.value = []
    focusedNodeId.value = null
    rootLoadFailed.value = false
    if (previous) {
      selectedDir.value = null
      emit('update:modelValue', null)
      showCreateDialog.value = false
      createToken += 1
      createLoading.value = false
    }
    void loadRootDirectories()
  },
  { immediate: true },
)

watch(
  () => props.modelValue,
  (newValue) => {
    selectedDir.value = newValue
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  disposed = true
  invalidateRequests()
})

const {
  handleBeforeClose: handleCreateDialogBeforeClose,
  createCancelHandler: createCreateDialogCancelHandler,
} = useDialogSubmitGuard(createLoading)

const handleCreateDialogCancel = createCreateDialogCancelHandler(() => {
  showCreateDialog.value = false
})

const handleCreateDialogClosed = () => {
  createFormRef.value?.clearValidate()
}

const openCreateDialog = () => {
  if (
    !createParent.value ||
    loading.value ||
    createLoading.value ||
    props.submitting ||
    props.disabled
  )
    return

  createForm.value.name = ''
  createFormRef.value?.clearValidate()
  showCreateDialog.value = true
  void nextTick(() => {
    createFormRef.value?.clearValidate()
  })
}

const handleCreateDirectory = async () => {
  const parent = createParent.value
  if (
    !createFormRef.value ||
    !parent ||
    loading.value ||
    createLoading.value ||
    props.submitting ||
    props.disabled
  )
    return

  let activeRootLoadId = latestRootLoadId
  const token = ++createToken
  try {
    createLoading.value = true
    // 表单校验失败由字段自身展示，避免把校验对象作为请求错误处理。
    if (!(await createFormRef.value.validate().catch(() => false))) return
    if (disposed || activeRootLoadId !== latestRootLoadId || token !== createToken) return

    const result = await createDirectory(http, {
      parent_id: parent.id,
      parent_path: parent.path,
      name: createForm.value.name.trim(),
      source_type: props.sourceType,
      account_id: props.accountId,
    })

    if (disposed || activeRootLoadId !== latestRootLoadId || token !== createToken) return
    const newDirectory = result.data
    showOperationResult(result, '创建文件夹成功')
    showCreateDialog.value = false
    createForm.value.name = ''

    // 创建成功后重新读取父目录，让新目录遵守当前排序，并废弃创建前的子目录请求。
    try {
      const parentNode = findNode(treeData.value, parent.id)
      if (parentNode) {
        const loaded = await loadNodeChildren(parentNode, {
          force: true,
          notify: false,
          refresh: true,
        })
        if (!loaded || disposed || activeRootLoadId !== latestRootLoadId || token !== createToken)
          return
        parentNode.expanded = !parentNode.isLeaf
      } else if (parent.id === props.rootId) {
        invalidateRequests()
        activeRootLoadId = latestRootLoadId
        const directories = await requestDirectories(props.rootId, props.rootPath, true)
        if (disposed || activeRootLoadId !== latestRootLoadId || token !== createToken) return
        treeData.value = directories.map(createNode)
      }
      const createdNode = findNode(treeData.value, newDirectory.id)
      if (createdNode) selectDirectory(createdNode)
    } catch (error) {
      if (!disposed && activeRootLoadId === latestRootLoadId && token === createToken) {
        reportDirectoryError(error, '文件夹已创建，但刷新目录失败，请点击刷新重试', true)
      }
    }
  } catch (error) {
    if (!disposed && activeRootLoadId === latestRootLoadId && token === createToken)
      reportDirectoryError(error, '创建文件夹失败')
  } finally {
    if (token === createToken) createLoading.value = false
  }
}

defineExpose({
  refresh: refreshDirectories,
})
</script>

<style scoped>
.directory-selector {
  display: flex;
  flex-direction: column;
  height: min(100%, calc(100vh - 32px));
  height: min(100%, calc(100dvh - 32px));
  gap: 12px;
}

.selector-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  flex-shrink: 0;
  gap: 12px;
}

.directory-selector > :deep(.el-alert) {
  flex-shrink: 0;
}

.selector-toolbar-actions {
  display: flex;
  align-items: flex-start;
  max-width: 100%;
  gap: 8px;
}

.selector-toolbar-actions :deep(.browse-sort-control),
.selector-toolbar-actions :deep(.browse-sort-follow) {
  flex: 1 1 auto;
  min-width: 0;
}

.selector-toolbar-actions > .el-button {
  flex-shrink: 0;
}

.directory-breadcrumb {
  flex: 1 1 auto;
  min-width: 0;
  white-space: normal;
  overflow-wrap: anywhere;
}

.directory-breadcrumb :deep(.el-breadcrumb__separator) {
  color: var(--qms-text-muted);
  margin: 0 6px;
}

.directory-breadcrumb :deep(.el-breadcrumb__item) {
  max-width: 100%;
  min-width: 0;
}

.directory-breadcrumb :deep(.el-breadcrumb__inner) {
  max-width: 100%;
  min-width: 0;
  white-space: normal;
  overflow-wrap: anywhere;
}

.breadcrumb-button {
  max-width: 100%;
  padding: 0;
  font: inherit;
  font-weight: 500;
  line-height: inherit;
  vertical-align: baseline;
  color: var(--qms-brand);
  text-align: left;
  white-space: normal;
  overflow-wrap: anywhere;
  cursor: pointer;
  background: transparent;
  border: 0;
  transition: color var(--qms-duration-fast) var(--qms-ease-out);
}

.breadcrumb-button:hover:not(:disabled) {
  color: var(--qms-brand-hover);
  text-decoration: underline;
}

.breadcrumb-button:disabled {
  opacity: 0.6;
  cursor: not-allowed;
}

.breadcrumb-button:focus-visible {
  outline: 2px solid var(--qms-brand);
  outline-offset: 1px;
  border-radius: 4px;
}

.tree-loading-container {
  flex: 1;
  min-height: 140px;
  position: relative;
  overflow: hidden;
}

.tree-container {
  height: 100%;
  overflow: auto;
  overscroll-behavior: contain;
  -webkit-overflow-scrolling: touch;
  background: var(--qms-bg-grouped);
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-inner, 12px);
  padding: 6px;
}

.empty-state {
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 40px 20px;
}

.footer-buttons {
  display: flex;
  flex-wrap: wrap;
  flex-shrink: 0;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding-top: 12px;
  border-top: 1px solid var(--qms-hairline);
}

.footer-actions-right {
  display: flex;
  align-items: center;
  gap: 10px;
}

.footer-actions-right :deep(.el-button + .el-button) {
  margin-left: 0;
}

@media (max-width: 768px) {
  .directory-selector {
    height: auto;
    min-height: 100%;
    gap: 8px;
  }

  .selector-toolbar {
    gap: 8px;
  }

  .directory-breadcrumb {
    flex-basis: 100%;
    font-size: var(--qms-font-size-sub, 12.5px);
  }

  .selector-toolbar-actions {
    width: 100%;
  }

  .tree-loading-container {
    flex: 0 1 auto;
    min-height: 120px;
    height: clamp(120px, 36vh, 260px);
    height: clamp(120px, 36dvh, 260px);
  }

  .footer-buttons {
    flex-direction: column;
    align-items: stretch;
    gap: 8px;
    padding-top: 8px;
  }

  .footer-buttons :deep(.el-button) {
    height: var(--qms-control-height, 32px);
    padding: 6px 12px;
    font-size: var(--qms-font-size-control, 13.5px);
  }

  .footer-actions-right {
    width: 100%;
    gap: 8px;
  }

  .footer-actions-right :deep(.el-button) {
    flex: 1 1 0;
    min-width: 0;
  }
}
</style>
