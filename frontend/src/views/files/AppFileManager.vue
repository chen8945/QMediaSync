<template>
  <div class="main-content-container file-manager-container" ref="pageContainerRef">
    <PageHeader />
    <section class="qms-card file-manager-shell">
      <!-- 左右布局 -->
      <div class="file-manager-layout">
        <!-- 左侧：网盘账号列表 -->
        <div class="account-sidebar">
          <div class="sidebar-header">
            <div class="sidebar-title-row">
              <h3>网盘账号</h3>
              <el-popover
                trigger="click"
                placement="bottom-start"
                :width="240"
                popper-class="file-manager-summary-popover"
              >
                <p class="file-manager-summary-popover-text">
                  浏览和管理媒体文件，支持 STRM 生成、移动、复制、重命名和删除操作
                </p>
                <template #reference>
                  <el-button
                    class="mobile-file-manager-info show-on-mobile"
                    link
                    :icon="InfoFilled"
                    aria-label="页面说明"
                  />
                </template>
              </el-popover>
            </div>
          </div>
          <div class="account-list">
            <div
              v-for="account in accountList"
              :key="account.id"
              :class="['account-item', { active: selectedAccountId === account.id }]"
              @click="selectAccount(account)"
            >
              <div class="account-info">
                <el-icon class="account-icon">
                  <component :is="getAccountIcon()" />
                </el-icon>
                <div class="account-details">
                  <div class="account-name">
                    {{ account.username }}
                    <span v-if="account.source_type === '115'">({{ account.user_id }})</span>
                  </div>
                  <div class="account-type">{{ getAccountTypeName(account.source_type) }}</div>
                </div>
              </div>
            </div>
          </div>
        </div>

        <!-- 右侧：文件列表 -->
        <div class="file-content">
          <!-- 未选择账号时的提示 -->
          <div v-if="!selectedAccountId" class="no-account-selected">
            <el-empty description="选择一个网盘账号" />
          </div>

          <!-- 文件列表内容 -->
          <template v-else>
            <!-- 面包屑导航 -->
            <div class="file-manager-toolbar">
              <el-breadcrumb separator="/">
                <el-breadcrumb-item @click="navigateToPath(-1)" style="cursor: pointer"
                  >根目录</el-breadcrumb-item
                >
                <el-breadcrumb-item
                  v-for="(item, index) in pathItems"
                  :key="item.id"
                  @click="navigateToPath(index)"
                  style="cursor: pointer"
                >
                  {{ item.name }}
                </el-breadcrumb-item>
              </el-breadcrumb>
              <div class="file-manager-toolbar-actions">
                <el-checkbox
                  v-model="batchMode"
                  class="file-manager-batch-toggle"
                  :disabled="!selectedAccountId"
                >
                  批量操作
                </el-checkbox>
                <BrowseSortControl
                  v-if="sortReady && sortCapabilities"
                  :options="sortCapabilities"
                  :model-value="sortSelection"
                  @change="handleSortChange"
                />
                <el-button
                  :icon="Refresh"
                  size="small"
                  :loading="isRefreshing"
                  :disabled="!selectedAccountId"
                  @click="handleRefreshFileList"
                >
                  刷新
                </el-button>
                <el-button
                  type="primary"
                  :icon="FolderAdd"
                  size="small"
                  @click="openCreateDialog"
                  :disabled="!selectedAccountId"
                >
                  新建文件夹
                </el-button>
              </div>
            </div>

            <!-- 批量操作栏 -->
            <div v-if="batchMode" class="file-manager-batch-bar">
              <span class="file-manager-batch-summary">已选 {{ selectedFileItems.length }} 项</span>
              <div class="file-manager-batch-actions">
                <el-button
                  size="small"
                  :disabled="batchOperateLoading"
                  @click="toggleSelectAllFiles"
                >
                  全选
                </el-button>
                <el-button
                  size="small"
                  type="primary"
                  :disabled="selectedFileItems.length === 0 || batchOperateLoading"
                  @click="openBatchTargetDialog('move')"
                >
                  移动
                </el-button>
                <el-button
                  size="small"
                  :disabled="selectedFileItems.length === 0 || batchOperateLoading"
                  @click="openBatchTargetDialog('copy')"
                >
                  复制
                </el-button>
                <el-button
                  size="small"
                  :disabled="selectedFileItems.length === 0 || batchOperateLoading"
                  @click="openBatchStrmDialog"
                >
                  STRM 生成
                </el-button>
                <el-button
                  size="small"
                  type="danger"
                  :disabled="selectedFileItems.length === 0 || batchOperateLoading"
                  @click="handleBatchDelete"
                >
                  删除
                </el-button>
                <el-button size="small" :disabled="batchOperateLoading" @click="exitBatchMode">
                  退出批量
                </el-button>
              </div>
            </div>

            <button
              v-if="pathItems.length > 0"
              type="button"
              class="file-manager-parent-directory"
              :disabled="initialLoading || isRefreshing"
              @click="navigateToPath(pathItems.length - 2)"
            >
              <el-icon :size="18" aria-hidden="true"><Back /></el-icon>
              返回上级目录
            </button>

            <!-- 桌面端表格 -->
            <el-table
              v-if="!isMobile"
              ref="fileTableRef"
              v-loading="initialLoading"
              :class="{ 'batch-selection-hidden': !batchMode }"
              :data="fileList"
              :row-key="(row: FileSystemItem) => String(row.id || row.path)"
              style="width: 100%"
              @row-dblclick="handleRowDoubleClick"
              @selection-change="handleFileSelectionChange"
            >
              <!-- 选择列常驻，避免插入列时重建整页单元格；0 会触发 Element Plus 默认宽度。 -->
              <el-table-column type="selection" :width="batchMode ? 42 : 1" reserve-selection />
              <el-table-column label="名称" min-width="300">
                <template #default="{ row }">
                  <div style="display: flex; align-items: center; gap: 8px">
                    <el-icon
                      :size="18"
                      class="file-item-icon"
                      :class="{ 'is-directory': row.is_directory }"
                      role="img"
                      :aria-label="row.is_directory ? '文件夹' : '文件'"
                    >
                      <component :is="getFileIconByName(row.name, row.is_directory)" />
                    </el-icon>
                    <span>{{ row.name }}</span>
                  </div>
                </template>
              </el-table-column>
              <el-table-column label="大小" width="120" align="right">
                <template #default="{ row }">
                  <span v-if="!row.is_directory" class="qms-tabular">{{
                    formatFileSize(row.size)
                  }}</span>
                  <span v-else class="file-meta-muted">--</span>
                </template>
              </el-table-column>
              <el-table-column label="修改时间" width="180">
                <template #default="{ row }">
                  <span class="qms-tabular file-meta-secondary">{{
                    formatDateTime(row.modified_time)
                  }}</span>
                </template>
              </el-table-column>
              <el-table-column label="操作" width="120" align="center">
                <template #default="{ row }">
                  <el-button
                    type="primary"
                    size="small"
                    class="file-operation-trigger"
                    :aria-label="`操作 ${row.name}`"
                    @pointerdown="handleOperationTriggerPointerDown"
                    @click.stop="openRowOperationMenu(row, $event)"
                  >
                    操作 <el-icon class="el-icon--right"><ArrowDown /></el-icon>
                  </el-button>
                </template>
              </el-table-column>
            </el-table>

            <!-- 移动端表格 -->
            <el-table
              v-else
              ref="fileTableRef"
              v-loading="initialLoading"
              :class="{ 'batch-selection-hidden': !batchMode }"
              :data="fileList"
              :row-key="(row: FileSystemItem) => String(row.id || row.path)"
              :expand-row-keys="pageState.expandedRowKeys"
              @expand-change="handleExpandChange"
              style="width: 100%"
              @row-dblclick="handleRowDoubleClick"
              @selection-change="handleFileSelectionChange"
            >
              <!-- 选择列常驻，避免插入列时重建整页单元格；0 会触发 Element Plus 默认宽度。 -->
              <el-table-column type="selection" :width="batchMode ? 42 : 1" reserve-selection />
              <el-table-column type="expand" width="30">
                <template #default="{ row }">
                  <div class="qms-detail-card file-manager-mobile-detail">
                    <p class="file-manager-mobile-detail-row">
                      <span class="qms-detail-label">大小</span>
                      <span class="qms-detail-val qms-tabular">{{
                        row.is_directory ? '--' : formatFileSize(row.size)
                      }}</span>
                    </p>
                    <p class="file-manager-mobile-detail-row">
                      <span class="qms-detail-label">修改时间</span>
                      <span class="qms-detail-val qms-tabular">{{
                        formatDateTime(row.modified_time)
                      }}</span>
                    </p>
                    <div class="file-manager-row-actions">
                      <el-button
                        size="small"
                        type="primary"
                        @click="handleSingleOperation('STRM_GENERATE', row)"
                      >
                        STRM 生成
                      </el-button>
                      <!--
                        刮削整理与生成 ED2K 尚未实装，暂时隐藏入口；功能实装后恢复以下按钮，
                        处理分支保留在 handleSingleOperation 中，勿直接删除。
                      -->
                      <!-- <el-button
                        size="small"
                        type="success"
                        @click="handleSingleOperation('SCRAPE_ORGANIZE', row)"
                      >
                        刮削整理
                      </el-button> -->
                      <!-- <el-button
                        v-if="
                          !row.is_directory &&
                          (getFileType(row.name) === 'video' || getFileType(row.name) === 'image')
                        "
                        size="small"
                        type="warning"
                        @click="handleSingleOperation('GENERATE_ED2K', row)"
                      >
                        生成 ED2K
                      </el-button> -->
                      <el-button size="small" @click="handleSingleOperation('MOVE', row)">
                        移动
                      </el-button>
                      <el-button size="small" @click="handleSingleOperation('COPY', row)">
                        复制
                      </el-button>
                      <el-button size="small" @click="handleSingleOperation('RENAME', row)">
                        重命名
                      </el-button>
                      <el-button
                        size="small"
                        type="danger"
                        @click="handleSingleOperation('DELETE', row)"
                      >
                        删除
                      </el-button>
                    </div>
                  </div>
                </template>
              </el-table-column>
              <el-table-column label="文件">
                <template #default="{ row }">
                  <div style="display: flex; align-items: center; gap: 8px">
                    <el-icon
                      :size="18"
                      class="file-item-icon"
                      :class="{ 'is-directory': row.is_directory }"
                      role="img"
                      :aria-label="row.is_directory ? '文件夹' : '文件'"
                    >
                      <component :is="getFileIconByName(row.name, row.is_directory)" />
                    </el-icon>
                    <span>{{ row.name }}</span>
                  </div>
                </template>
              </el-table-column>
            </el-table>

            <!-- 空状态 -->
            <el-empty v-if="!initialLoading && fileList.length === 0" description="当前目录为空" />

            <FileOperationMenu
              v-if="!isMobile"
              ref="fileOperationMenuRef"
              @command="handleSingleOperation"
            />

            <!-- 分页器 -->
            <ResponsivePagination
              v-model:current-page="currentPage"
              v-model:page-size="pageSize"
              :page-sizes="[50, 100, 200, 500]"
              :total="total"
              :is-mobile="isMobile"
              @size-change="handlePageSizeChange"
              @current-change="handlePageChange"
            />
          </template>
        </div>
      </div>
    </section>

    <el-dialog
      v-model="showCreateDialog"
      title="新建文件夹"
      width="400px"
      :close-on-click-modal="false"
      @closed="resetCreateDirectoryDialog"
    >
      <el-form ref="createFormRef" :model="createForm" :rules="createRules" label-width="80px">
        <el-form-item label="文件夹名称" prop="name">
          <el-input v-model="createForm.name" placeholder="请输入文件夹名称" clearable />
        </el-form-item>
      </el-form>
      <template #footer>
        <span class="dialog-footer">
          <el-button @click="resetCreateDirectoryDialog">取消</el-button>
          <el-button type="primary" @click="handleCreateDirectory" :loading="createLoading">
            确定
          </el-button>
        </span>
      </template>
    </el-dialog>

    <el-dialog
      v-model="showStrmTargetDialog"
      destroy-on-close
      :title="strmTargetDialogTitle"
      width="600px"
      :close-on-click-modal="false"
      @closed="resetStrmTargetDialog"
    >
      <div class="strm-target-dialog-content">
        <p class="dialog-tip">请选择 STRM 文件的目标存放目录：</p>
        <div v-if="strmSourceItems.length > 0" class="strm-source-info">
          <span class="source-label">{{ strmSourceInfoLabel }}：</span>
          <span class="source-name">{{ strmSourceInfoText }}</span>
        </div>
        <div class="dir-selector-container">
          <DirectorySelector
            v-model="strmTargetDir"
            source-type="local"
            :reset-on-select="false"
            @cancel="resetStrmTargetDialog"
            @select="confirmStrmGenerate"
          />
        </div>
        <div v-if="strmStorePath" class="strm-store-path">
          <span class="store-label">STRM 存放路径：</span>
          <code class="store-path qms-mono">{{ strmStorePath }}</code>
        </div>
      </div>
    </el-dialog>

    <el-dialog
      v-model="showFileTargetDialog"
      :title="fileTargetDialogTitle"
      width="min(600px, calc(100vw - 32px))"
      destroy-on-close
      :close-on-click-modal="false"
      :before-close="handleFileTargetDialogClose"
      @closed="resetFileTargetDialog"
    >
      <div class="file-target-dialog-content">
        <p class="dialog-tip">{{ fileTargetDialogTip }}</p>
        <el-button
          :loading="batchOperateLoading"
          :disabled="!isFileTargetOperationContextCurrent(fileTargetOperationContext)"
          @click="confirmFileRootTargetOperation"
        >
          {{ fileTargetOperation === 'copy' ? '复制到根目录' : '移动到根目录' }}
        </el-button>
        <div class="dir-selector-container">
          <DirectorySelector
            v-model="fileTargetDir"
            :source-type="fileTargetSourceType"
            :account-id="fileTargetAccountId"
            :reset-on-select="false"
            @cancel="handleFileTargetDialogClose"
            @select="confirmFileTargetOperation"
          />
        </div>
      </div>
    </el-dialog>
  </div>
</template>

<script setup lang="ts">
import {
  ref,
  computed,
  onMounted,
  onActivated,
  onDeactivated,
  onUnmounted,
  useTemplateRef,
  watch,
} from 'vue'
import {
  ElMessage,
  ElMessageBox,
  type FormInstance,
  type FormRules,
  type TableInstance,
} from 'element-plus'
import { ArrowDown, Back, Files, FolderAdd, InfoFilled, Refresh } from '@element-plus/icons-vue'
import type { CloudAccount } from '@/types/account'
import type { FileSystemItem, FileOperationType, DirInfo } from '@/types/files'
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useBackgroundRefresh } from '@/composables/useBackgroundRefresh'
import { browseSortQuery, useBrowseSort } from '@/composables/useBrowseSort'
import { useDeviceType } from '@/composables/useDeviceType'
import { useHttpClient } from '@/http/client'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { accountPublicMessages, listAccounts } from '@/api/accounts'
import { usePageScrollRestore } from '@/composables/usePageScrollRestore'
import { mergeStableList, retainExistingKeys } from '@/composables/useStableList'
import { usePageStateStore, type FileManagerBreadcrumbItem } from '@/stores/pageState'
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'
import { getFileType, getFileIconByName } from '@/utils/fileIconUtils'
import { formatFileSize } from '@/utils/fileSizeUtils'
import { formatDateTime } from '@/utils/timeUtils'
import {
  copyFiles,
  createDirectory,
  deleteFile,
  deleteFiles,
  fetchFiles,
  filePublicMessages,
  generateManualStrm,
  moveFiles,
  renameFile,
  type NetFileListCacheMeta,
  type NetFileListPayload,
  type NetFileListQuery,
  type NetFileSortBy,
  type NetFileSortOrder,
  type BrowseSortValue,
} from '@/api/files'
import type { SettingsSaveResult } from '@/api/types'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import DirectorySelector from '@/components/files/DirectorySelector.vue'
import BrowseSortControl from '@/components/files/BrowseSortControl.vue'
import FileOperationMenu from '@/components/files/FileOperationMenu.vue'

interface LoadFileListOptions {
  refresh?: boolean
}

const netFileSortFields = ['default', 'name', 'time', 'size', 'type'] as const
const netFileSortOrders = ['asc', 'desc'] as const
const fileManagerPageSizes = [50, 100, 200, 500] as const
function isNetFileSortBy(value: unknown): value is NetFileSortBy {
  return typeof value === 'string' && netFileSortFields.includes(value as NetFileSortBy)
}

function isNetFileSortOrder(value: unknown): value is NetFileSortOrder {
  return typeof value === 'string' && netFileSortOrders.includes(value as NetFileSortOrder)
}

function isNetFileListCacheMeta(value: unknown): value is NetFileListCacheMeta {
  if (typeof value !== 'object' || value === null) {
    return false
  }
  const meta = value as Record<string, unknown>
  return (
    ['hit', 'miss', 'partial_hit', 'refresh'].includes(String(meta.status)) &&
    typeof meta.batch_start === 'number' &&
    typeof meta.batch_size === 'number' &&
    typeof meta.cached_at === 'number' &&
    typeof meta.expires_at === 'number'
  )
}

function normalizeNetFileListPayload(
  data: unknown,
  fallback: {
    page: number
    pageSize: number
    sortBy: NetFileSortBy
    sortOrder: NetFileSortOrder
  },
): NetFileListPayload {
  if (Array.isArray(data)) {
    return {
      list: data as FileSystemItem[],
      total: data.length,
      total_exact: true,
      has_more: false,
      page: fallback.page,
      page_size: fallback.pageSize,
      sort_by: fallback.sortBy,
      sort_order: fallback.sortOrder,
    }
  }

  if (typeof data !== 'object' || data === null) {
    return {
      list: [],
      total: 0,
      total_exact: true,
      has_more: false,
      page: fallback.page,
      page_size: fallback.pageSize,
      sort_by: fallback.sortBy,
      sort_order: fallback.sortOrder,
    }
  }

  const payload = data as Record<string, unknown>
  const list = Array.isArray(payload.list) ? (payload.list as FileSystemItem[]) : []
  const total = typeof payload.total === 'number' ? payload.total : list.length

  return {
    list,
    total: Math.max(total, list.length),
    total_exact: typeof payload.total_exact === 'boolean' ? payload.total_exact : true,
    has_more: typeof payload.has_more === 'boolean' ? payload.has_more : total > list.length,
    page: typeof payload.page === 'number' ? payload.page : fallback.page,
    page_size: typeof payload.page_size === 'number' ? payload.page_size : fallback.pageSize,
    sort_by: isNetFileSortBy(payload.sort_by) ? payload.sort_by : fallback.sortBy,
    sort_order: isNetFileSortOrder(payload.sort_order) ? payload.sort_order : fallback.sortOrder,
    cache: isNetFileListCacheMeta(payload.cache) ? payload.cache : undefined,
  }
}

// 响应式数据
const pageStateStore = usePageStateStore()
const pageState = pageStateStore.getPageState('file-manager', {
  currentPage: 1,
  pageSize: 50,
  filters: {
    currentPath: '',
    pathItems: '[]',
    selectedAccountId: null,
  },
  fileManager: {
    selectedAccountId: null,
    pathItems: [],
  },
})
// 排序偏好由 useBrowseSort 按用户、账号与场景维护，不再写入会话页面状态。
delete pageState.filters.sortBy
delete pageState.filters.sortOrder
if (!fileManagerPageSizes.includes(pageState.pageSize as (typeof fileManagerPageSizes)[number])) {
  pageStateStore.setPagination('file-manager', pageState.currentPage, 50)
}
const { initialLoading, isRefreshing, runRefresh } = useBackgroundRefresh()
const pageContainerRef = useTemplateRef<HTMLElement>('pageContainerRef')
const fileOperationMenuRef =
  useTemplateRef<InstanceType<typeof FileOperationMenu>>('fileOperationMenuRef')

const resolveOperationTriggerElement = (event: Event): HTMLElement | null => {
  if (event.currentTarget instanceof HTMLElement) {
    return event.currentTarget
  }
  if (event.target instanceof Element) {
    return event.target.closest<HTMLElement>('button')
  }
  return null
}

const handleOperationTriggerPointerDown = (event: PointerEvent) => {
  fileOperationMenuRef.value?.markTriggerPointerDown?.(resolveOperationTriggerElement(event))
}

const openRowOperationMenu = (row: FileSystemItem, event: MouseEvent) => {
  const triggerEl = resolveOperationTriggerElement(event)
  if (!triggerEl) return
  void fileOperationMenuRef.value?.open?.(row, triggerEl)
}

const closeOperationMenu = () => {
  fileOperationMenuRef.value?.close?.()
}
const getPageScrollContainer = () =>
  pageContainerRef.value?.closest<HTMLElement>('.main-content') ?? pageContainerRef.value
const currentPath = computed({
  get: () => String(pageState.filters.currentPath ?? ''),
  set: (value) => pageStateStore.setFilter('file-manager', 'currentPath', value),
})
const currentPage = computed({
  get: () => pageState.currentPage,
  set: (value) => pageStateStore.setPagination('file-manager', value, pageState.pageSize),
})
const pageSize = computed({
  get: () => pageState.pageSize,
  set: (value) => pageStateStore.setPagination('file-manager', pageState.currentPage, value),
})
const total = ref(0)
const fileList = ref<FileSystemItem[]>([])
const { isMobile } = useDeviceType()

const http = useHttpClient()
const accountList = ref<CloudAccount[]>([])
function toBreadcrumbItems(items: FileSystemItem[]): FileManagerBreadcrumbItem[] {
  return items.map((item) => ({
    id: item.id,
    name: item.name,
    path: item.path,
    is_directory: item.is_directory,
  }))
}

function toFileSystemPathItems(items: FileManagerBreadcrumbItem[]): FileSystemItem[] {
  return items.map((item) => ({
    id: item.id,
    name: item.name,
    path: item.path || item.name,
    type: item.is_directory === false ? getFileType(item.name) : 'directory',
    size: 0,
    modified_time: 0,
    is_directory: item.is_directory !== false,
  }))
}

function parseStoredPathItems(): FileSystemItem[] {
  if (pageState.fileManager !== undefined) {
    return toFileSystemPathItems(pageState.fileManager.pathItems)
  }

  const value = pageState.filters.pathItems
  if (typeof value !== 'string' || !value) {
    return []
  }

  try {
    const items = JSON.parse(value)
    if (!Array.isArray(items)) {
      return []
    }

    return items
      .filter((item): item is Record<string, unknown> => typeof item === 'object' && item !== null)
      .filter((item) => typeof item.name === 'string')
      .map((item) => ({
        id: typeof item.id === 'string' ? item.id : String(item.id ?? ''),
        name: item.name as string,
        path: typeof item.path === 'string' ? item.path : (item.name as string),
        type: item.type === 'directory' ? 'directory' : getFileType(item.name as string),
        size: typeof item.size === 'number' ? item.size : 0,
        modified_time: typeof item.modified_time === 'number' ? item.modified_time : 0,
        is_directory: item.is_directory === true,
      }))
  } catch {
    return []
  }
}

function getPersistedSelectedAccountId(): number | null {
  const contextAccountId = pageState.fileManager?.selectedAccountId
  if (
    typeof contextAccountId === 'number' &&
    Number.isFinite(contextAccountId) &&
    contextAccountId > 0
  ) {
    return contextAccountId
  }
  if (pageState.fileManager === undefined) {
    const legacyAccountId = pageState.filters.selectedAccountId
    if (
      typeof legacyAccountId === 'number' &&
      Number.isFinite(legacyAccountId) &&
      legacyAccountId > 0
    ) {
      return legacyAccountId
    }
  }
  return null
}

const initialPathItems = parseStoredPathItems()
const pathItems = ref<FileSystemItem[]>(initialPathItems)
const restoredPath = initialPathItems.map((item) => item.name).join('/')
if (String(pageState.filters.currentPath ?? '') !== restoredPath) {
  pageStateStore.setFilter('file-manager', 'currentPath', restoredPath)
}

function syncFileManagerContext(accountId: number | null, items: FileSystemItem[]) {
  pageStateStore.setFileManagerContext('file-manager', {
    selectedAccountId: accountId,
    pathItems: toBreadcrumbItems(items),
  })
}

const selectedAccountId = computed<number | null>({
  get: () => getPersistedSelectedAccountId(),
  set: (value) => {
    pageStateStore.setFilter('file-manager', 'selectedAccountId', value)
    syncFileManagerContext(value, pathItems.value)
  },
})
const selectedAccount = computed(() =>
  accountList.value.find((account) => account.id === selectedAccountId.value),
)
const {
  capabilities: sortCapabilities,
  selection: sortSelection,
  ready: sortReady,
  prepare: prepareSort,
  choose: chooseSort,
  commit: commitSort,
  rollback: rollbackSort,
} = useBrowseSort(http, () => selectedAccount.value?.source_type || '', selectedAccountId, 'files')
let fileListAbortController: AbortController | null = null
const pendingFileListRefresh = ref<LoadFileListOptions | null>(null)
let isPageActive = false
const accountListRequestGate = createActiveRequestGate(() => isPageActive)
const fileListRequestGate = createActiveRequestGate(() => isPageActive)

const showCreateDialog = ref(false)
const createLoading = ref(false)
const createFormRef = useTemplateRef<FormInstance>('createFormRef')
const createForm = ref({ name: '' })
const createRules = ref<FormRules>({
  name: [
    { required: true, message: '请输入文件夹名称', trigger: 'blur' },
    { min: 1, max: 255, message: '文件夹名称长度在 1 到 255 个字符', trigger: 'blur' },
  ],
})

const showStrmTargetDialog = ref(false)
const strmTargetDir = ref<DirInfo | null>(null)
// 提交目标在打开弹窗时快照；单项为单个生成，多项为批量逐项提交。
const strmSourceItems = ref<FileSystemItem[]>([])
const strmOperationContext = ref<FileOperationContextSnapshot | null>(null)
const createDirectoryOperationContext = ref<FileOperationContextSnapshot | null>(null)
const strmGenerateLoading = ref(false)
const isBatchStrmOperation = ref(false)
const contextVersion = ref(0)

type BatchFileTargetOperation = 'move' | 'copy'

const fileTableRef = useTemplateRef<TableInstance>('fileTableRef')
const batchMode = ref(false)
const selectedFileItems = ref<FileSystemItem[]>([])
const batchOperateLoading = ref(false)
let batchDeleteConfirmationPending = false
const showFileTargetDialog = ref(false)
const fileTargetOperation = ref<BatchFileTargetOperation | null>(null)
const fileTargetDir = ref<DirInfo | null>(null)
const fileTargetOperationContext = ref<FileOperationContextSnapshot | null>(null)
const singleTargetItem = ref<FileSystemItem | null>(null)
// 目录选择器的来源信息在打开弹窗时快照，关闭弹窗后保持不变：
// DirectorySelector 监听 sourceType/accountId 变化会重新加载目录，
// 若随弹窗关闭一起重置会以空 source_type 发出无效请求并误报“未知的同步源类型”。
const fileTargetSourceType = ref('')
const fileTargetAccountId = ref(0)

const fileTargetDialogTitle = computed(() => {
  const action = fileTargetOperation.value === 'copy' ? '复制' : '移动'
  return singleTargetItem.value ? `${action}到` : `批量${action}`
})
const fileTargetDialogTip = computed(() => {
  const action = fileTargetOperation.value === 'copy' ? '复制' : '移动'
  if (singleTargetItem.value) {
    return `请选择“${singleTargetItem.value.name}”的${action}目标目录：`
  }
  return `请选择${action} ${selectedFileItems.value.length} 项的目标目录：`
})

const strmTargetDialogTitle = computed(() =>
  strmSourceItems.value.length > 1 ? '批量 STRM 生成' : '选择 STRM 目标目录',
)
const strmSourceInfoLabel = computed(() => (strmSourceItems.value.length > 1 ? '已选' : '源文件'))
const strmSourceInfoText = computed(() => {
  if (strmSourceItems.value.length === 1) {
    return strmSourceItems.value[0].name
  }
  return `${strmSourceItems.value.length} 项`
})

interface FileOperationContextSnapshot {
  accountId: number | null
  parentId: string
  parentPath: string
  sourceType: CloudAccount['source_type'] | null
  contextVersion: number
}

function setPathItems(items: FileSystemItem[]) {
  pathItems.value = items
  currentPath.value = items.map((item) => item.name).join('/')
  pageStateStore.setFilter('file-manager', 'pathItems', JSON.stringify(toBreadcrumbItems(items)))
  syncFileManagerContext(selectedAccountId.value, items)
}

function getCurrentParentId() {
  return pathItems.value.length > 0 ? pathItems.value[pathItems.value.length - 1].id : ''
}

function getCurrentParentPath() {
  return pathItems.value.length > 0 ? pathItems.value[pathItems.value.length - 1].path : ''
}

function getSelectedAccount() {
  return selectedAccount.value
}

function createFileOperationContextSnapshot(): FileOperationContextSnapshot {
  const account = getSelectedAccount()

  return {
    accountId: selectedAccountId.value,
    parentId: getCurrentParentId(),
    parentPath: getCurrentParentPath(),
    sourceType: account?.source_type ?? null,
    contextVersion: contextVersion.value,
  }
}

function isFileOperationContextCurrent(
  snapshot: FileOperationContextSnapshot | null,
): snapshot is FileOperationContextSnapshot {
  return (
    isPageActive &&
    !!snapshot &&
    snapshot.accountId === selectedAccountId.value &&
    snapshot.parentId === getCurrentParentId() &&
    snapshot.contextVersion === contextVersion.value
  )
}

function isStrmOperationContextCurrent(
  snapshot: FileOperationContextSnapshot | null,
): snapshot is FileOperationContextSnapshot {
  return strmOperationContext.value === snapshot && isFileOperationContextCurrent(snapshot)
}

function isCreateDirectoryOperationContextCurrent(
  snapshot: FileOperationContextSnapshot | null,
): snapshot is FileOperationContextSnapshot {
  return (
    createDirectoryOperationContext.value === snapshot && isFileOperationContextCurrent(snapshot)
  )
}

function isFileTargetOperationContextCurrent(
  snapshot: FileOperationContextSnapshot | null,
): snapshot is FileOperationContextSnapshot {
  return fileTargetOperationContext.value === snapshot && isFileOperationContextCurrent(snapshot)
}

function resetStrmTargetDialog() {
  showStrmTargetDialog.value = false
  strmSourceItems.value = []
  strmTargetDir.value = null
  strmOperationContext.value = null
  strmGenerateLoading.value = false
  isBatchStrmOperation.value = false
}

function resetCreateDirectoryDialog() {
  showCreateDialog.value = false
  createForm.value.name = ''
  createDirectoryOperationContext.value = null
  createLoading.value = false
}

function resetFileTargetDialog() {
  showFileTargetDialog.value = false
  fileTargetOperation.value = null
  fileTargetDir.value = null
  fileTargetOperationContext.value = null
  singleTargetItem.value = null
}

function handleFileTargetDialogClose(done?: () => void) {
  if (batchOperateLoading.value) return
  done?.()
  resetFileTargetDialog()
}

function invalidateFileOperationContext() {
  closeOperationMenu()
  contextVersion.value += 1
  resetStrmTargetDialog()
  resetCreateDirectoryDialog()
  resetFileTargetDialog()
}

function clearFileSelection() {
  selectedFileItems.value = []
  fileTableRef.value?.clearSelection?.()
}

function handleFileSelectionChange(rows: FileSystemItem[]) {
  // 原生全选有延迟，退出批量后到达的事件不能恢复隐藏选择。
  if (!batchMode.value && rows.length > 0) {
    clearFileSelection()
    return
  }
  selectedFileItems.value = rows
}

function toggleSelectAllFiles() {
  fileTableRef.value?.toggleAllSelection?.()
}

function exitBatchMode() {
  batchMode.value = false
}

watch(batchMode, (enabled) => {
  if (!enabled) {
    clearFileSelection()
  }
})

watch(isMobile, () => {
  closeOperationMenu()
  clearFileSelection()
  if (batchDeleteConfirmationPending) {
    batchDeleteConfirmationPending = false
    ElMessageBox.close()
  }
  if (!batchOperateLoading.value && !singleTargetItem.value) {
    resetFileTargetDialog()
  }
  if (!strmGenerateLoading.value && isBatchStrmOperation.value) {
    resetStrmTargetDialog()
  }
})

function clearFileListForContextSwitch() {
  invalidateFileOperationContext()
  fileListRequestGate.invalidate()
  fileListAbortController?.abort()
  fileList.value = []
  total.value = 0
  clearFileSelection()
  pageStateStore.setExpandedRowKeys('file-manager', [])
}

function clearFileListForPageChange() {
  closeOperationMenu()
  fileListRequestGate.invalidate()
  fileListAbortController?.abort()
  fileList.value = []
  clearFileSelection()
  pageStateStore.setExpandedRowKeys('file-manager', [])
}

// 计算属性
// 存放路径预览只在单个生成时展示；批量提交逐项解析路径，预览没有意义。
const strmStorePath = computed(() => {
  if (!strmTargetDir.value || strmSourceItems.value.length !== 1) return ''
  const sourceName = strmSourceItems.value[0].name
  const currentPathStr = pathItems.value.map((p) => p.name).join('/')
  const itemPath = currentPathStr ? `${currentPathStr}/${sourceName}` : sourceName
  return `${strmTargetDir.value.path}/${itemPath}`
})

// const isMobileDevice = computed(() => isMobile())

// 加载网盘账号列表
async function loadAccountList() {
  const requestId = accountListRequestGate.next()

  if (!accountListRequestGate.isCurrent(requestId)) {
    return
  }

  try {
    const data = await listAccounts(http)

    if (!accountListRequestGate.isCurrent(requestId)) {
      return
    }

    accountList.value = data.map((item) => ({
      id: item.id,
      name: item.name,
      username: item.username,
      user_id: item.user_id,
      source_type: item.source_type,
      authorized: item.authorized,
      created_at: item.created_at,
      base_url: item.base_url,
      password: item.password,
      app_id_name: item.app_id_name,
      app_id: item.app_id,
      token_failed_reason: item.token_failed_reason || '',
    }))

    if (
      selectedAccountId.value &&
      !accountList.value.some((account) => account.id === selectedAccountId.value)
    ) {
      selectedAccountId.value = null
      setPathItems([])
      pageStateStore.setPagination('file-manager', 1, pageState.pageSize)
      clearFileListForContextSwitch()
    } else if (!selectedAccountId.value && pathItems.value.length > 0) {
      setPathItems([])
      pageStateStore.setPagination('file-manager', 1, pageState.pageSize)
    }
  } catch (error) {
    if (!accountListRequestGate.isCurrent(requestId)) {
      return
    }
    notifyHttpError(error, '加载账号列表失败：', {
      publicMessages: accountPublicMessages,
      fallbackMessage: '加载账号列表失败',
    })
    accountList.value = []
  }
}

// 选择账号
function selectAccount(account: CloudAccount) {
  selectedAccountId.value = account.id
  setPathItems([])
  pageStateStore.setPagination('file-manager', 1, pageState.pageSize)
  loadFileListForContextSwitch()
}

// 获取账号图标
function getAccountIcon() {
  return Files
}

// 获取账号类型名称
function getAccountTypeName(sourceType: string): string {
  switch (sourceType) {
    case '115':
      return '115 网盘'
    case 'openlist':
      return 'OpenList'
    case 'baidupan':
      return '百度网盘'
    default:
      return '其他'
  }
}

function reportFileError(error: unknown, fallbackMessage: string, isRead = false) {
  notifyHttpError(error, fallbackMessage, {
    fallbackMessage,
    publicMessages: filePublicMessages,
    messagePrefix: isRead ? fallbackMessage : undefined,
  })
}

// 加载文件列表
async function loadFileList(options: LoadFileListOptions = {}) {
  if (!isPageActive) {
    return
  }

  const requestId = fileListRequestGate.next()
  fileListAbortController?.abort()

  if (isRefreshing.value) {
    pendingFileListRefresh.value = {
      refresh: pendingFileListRefresh.value?.refresh === true || options.refresh === true,
    }
    return
  }

  if (!selectedAccountId.value) {
    fileList.value = []
    total.value = 0
    pageStateStore.setExpandedRowKeys('file-manager', [])
    return
  }

  try {
    await runRefresh(async () => {
      if (!(await prepareSort()) || !fileListRequestGate.isCurrent(requestId)) return
      const requestedSort = { ...sortSelection.value }
      const accountId = selectedAccountId.value
      if (!accountId) {
        return
      }

      const currentItemId =
        pathItems.value.length > 0 ? pathItems.value[pathItems.value.length - 1].id : ''

      const requestParams: NetFileListQuery = {
        account_id: accountId,
        path: currentItemId,
        page: currentPage.value,
        page_size: pageSize.value,
        refresh: options.refresh ? 1 : 0,
        ...browseSortQuery(requestedSort),
      }
      fileListAbortController = new AbortController()
      const data = await fetchFiles(http, requestParams, fileListAbortController.signal)

      if (!fileListRequestGate.isCurrent(requestId)) {
        return
      }

      const { list: items, total: responseTotal } = normalizeNetFileListPayload(data, {
        page: currentPage.value,
        pageSize: pageSize.value,
        sortBy: requestedSort.sort_by,
        sortOrder: requestedSort.sort_order,
      })

      const pageStart = (currentPage.value - 1) * pageSize.value
      if (responseTotal > 0 && pageStart >= responseTotal) {
        clearFileSelection()
        pageStateStore.setPagination('file-manager', 1, pageSize.value)
        await loadFileList({ refresh: options.refresh })
        return
      }

      const rows = items.map((item: FileSystemItem) => ({
        id: item.id,
        name: item.name,
        path: currentPath.value ? `${currentPath.value}/${item.name}` : item.name,
        type: item.is_directory ? 'directory' : getFileType(item.name),
        size: item.size,
        modified_time: item.modified_time,
        is_directory: item.is_directory,
      }))

      fileList.value = mergeStableList(fileList.value, rows, (row) => row.id || row.path)
      const existingIds = new Set(fileList.value.map((row) => row.id || row.path))
      for (const selected of selectedFileItems.value) {
        if (!existingIds.has(selected.id || selected.path)) {
          fileTableRef.value?.toggleRowSelection(selected, false)
        }
      }
      pageStateStore.setExpandedRowKeys(
        'file-manager',
        retainExistingKeys(pageState.expandedRowKeys, fileList.value, (row) => row.id || row.path),
      )
      total.value = responseTotal
      commitSort(requestedSort)
    })
  } catch (error) {
    if (!fileListRequestGate.isCurrent(requestId)) {
      return
    }
    rollbackSort()
    reportFileError(error, '加载文件列表失败', true)
  } finally {
    if (pendingFileListRefresh.value && isPageActive) {
      const pendingOptions = pendingFileListRefresh.value
      pendingFileListRefresh.value = null
      await loadFileList(pendingOptions)
    }
  }
}

function loadFileListForContextSwitch() {
  clearFileListForContextSwitch()
  loadFileList()
}

function loadFileListForPageChange() {
  clearFileListForPageChange()
  loadFileList()
}

async function handleRefreshFileList() {
  closeOperationMenu()
  clearFileSelection()
  await loadFileList({ refresh: true })
}

function handleSortChange(value: BrowseSortValue) {
  chooseSort(value)
  pageStateStore.setPagination('file-manager', 1, pageState.pageSize)
  loadFileListForContextSwitch()
}

// 导航到指定路径
function navigateToPath(index: number) {
  setPathItems(pathItems.value.slice(0, index + 1))
  pageStateStore.setPagination('file-manager', 1, pageState.pageSize)
  loadFileListForContextSwitch()
}

// 处理行双击事件（进入目录）
function handleRowDoubleClick(row: FileSystemItem) {
  if (row.is_directory) {
    setPathItems([...pathItems.value, row])
    pageStateStore.setPagination('file-manager', 1, pageState.pageSize)
    loadFileListForContextSwitch()
  }
}

const handleExpandChange = (row: FileSystemItem, expandedRows: FileSystemItem[]) => {
  pageStateStore.setExpandedRowKeys(
    'file-manager',
    expandedRows.map((item) => String(item.id || item.path)),
  )
}

// 处理分页大小变化
function handlePageSizeChange(newSize: number) {
  pageStateStore.setPagination('file-manager', 1, newSize)
  loadFileListForPageChange()
}

// 处理页码变化
function handlePageChange(newPage: number) {
  pageStateStore.setPagination('file-manager', newPage, pageState.pageSize)
  loadFileListForPageChange()
}

// 处理单个操作
async function handleSingleOperation(operation: FileOperationType, item: FileSystemItem) {
  if (operation === 'DELETE') {
    await handleDeleteItem(item)
    return
  }

  if (operation === 'RENAME') {
    await handleRenameItem(item)
    return
  }

  if (operation === 'MOVE' || operation === 'COPY') {
    openSingleTargetDialog(operation === 'COPY' ? 'copy' : 'move', item)
    return
  }

  if (operation === 'STRM_GENERATE') {
    openStrmTargetDialog([item])
    return
  }

  try {
    const operationMap = {
      STRM_GENERATE: 'STRM 生成',
      SCRAPE_ORGANIZE: '刮削整理',
      GENERATE_ED2K: '生成 ED2K',
    }

    await ElMessageBox.confirm(
      `确认对文件“${item.name}”执行 ${operationMap[operation]} 操作吗？`,
      '确认操作',
      {
        confirmButtonText: '确定',
        cancelButtonText: '取消',
        type: 'warning',
      },
    )

    ElMessage.info(`${operationMap[operation]} 功能开发中…`)
  } catch {}
}

const showFileResult = (
  result: SettingsSaveResult,
  fallback: string,
  type: 'success' | 'info' = 'success',
) => {
  const message = result.message?.trim() || fallback
  if (result.warnings.length) ElMessage.warning([message, ...result.warnings].join('；'))
  else if (type === 'info') ElMessage.info(message)
  else ElMessage.success(message)
}

async function handleDeleteItem(item: FileSystemItem) {
  const operationContext = createFileOperationContextSnapshot()

  try {
    await ElMessageBox.confirm(
      `确认删除“${item.name}”吗？${item.is_directory ? '文件夹内的所有内容也将被删除。' : ''}`,
      '确认删除',
      {
        confirmButtonText: '确定',
        cancelButtonText: '取消',
        type: 'warning',
      },
    )

    if (!isFileOperationContextCurrent(operationContext)) {
      return
    }

    if (!operationContext.accountId) {
      ElMessage.warning('请先选择网盘账号')
      return
    }

    const result = await deleteFile(http, {
      parent_id: operationContext.parentId,
      file_id: item.id,
      account_id: operationContext.accountId,
    })

    if (!isFileOperationContextCurrent(operationContext)) {
      return
    }

    showFileResult(result, '删除成功')
    await loadFileList({ refresh: true })
  } catch (error) {
    if (!isFileOperationContextCurrent(operationContext)) {
      return
    }

    if (!isMessageBoxCancelError(error)) {
      reportFileError(error, '删除失败')
    }
  }
}

async function handleRenameItem(item: FileSystemItem) {
  const operationContext = createFileOperationContextSnapshot()
  let result: SettingsSaveResult | undefined

  try {
    await ElMessageBox.prompt(`将“${item.name}”重命名为：`, '重命名', {
      confirmButtonText: '确定',
      cancelButtonText: '取消',
      inputValue: item.name,
      inputPattern: /\S+/,
      inputErrorMessage: '请输入新名称',
      beforeClose: async (action, instance, done) => {
        if (instance.confirmButtonLoading) return
        if (action !== 'confirm' || !isFileOperationContextCurrent(operationContext)) {
          done()
          return
        }
        if (!operationContext.accountId) {
          ElMessage.warning('请先选择网盘账号')
          return
        }

        instance.confirmButtonLoading = true
        try {
          result = await renameFile(http, {
            parent_id: operationContext.parentId,
            file_id: item.id,
            new_name: instance.inputValue.trim(),
            account_id: operationContext.accountId,
          })
          // 提交期间被拦截的取消动作不能把已完成的写入变成取消结果。
          instance.action = 'confirm'
          done()
        } catch (error) {
          if (isFileOperationContextCurrent(operationContext)) {
            reportFileError(error, '重命名失败')
          } else {
            done()
          }
        } finally {
          instance.confirmButtonLoading = false
        }
      },
    })

    if (!result || !isFileOperationContextCurrent(operationContext)) {
      return
    }

    showFileResult(result, '重命名成功')
    await loadFileList({ refresh: true })
  } catch (error) {
    if (!isFileOperationContextCurrent(operationContext)) {
      return
    }

    if (!isMessageBoxCancelError(error)) {
      reportFileError(error, '重命名失败')
    }
  }
}

async function handleBatchDelete() {
  const items = selectedFileItems.value
  if (items.length === 0) {
    return
  }

  const operationContext = createFileOperationContextSnapshot()
  const folderCount = items.filter((item) => item.is_directory).length
  let submitted = false

  try {
    batchDeleteConfirmationPending = true
    await ElMessageBox.confirm(
      `确认删除选中的 ${items.length} 项吗？${folderCount > 0 ? '所选文件夹内的所有内容也将被删除。' : ''}`,
      '确认批量删除',
      {
        confirmButtonText: '确定',
        cancelButtonText: '取消',
        type: 'warning',
      },
    )
    batchDeleteConfirmationPending = false

    if (items !== selectedFileItems.value || !isFileOperationContextCurrent(operationContext)) {
      return
    }

    if (!operationContext.accountId) {
      ElMessage.warning('请先选择网盘账号')
      return
    }

    batchOperateLoading.value = true

    submitted = true
    const result = await deleteFiles(http, {
      parent_id: operationContext.parentId,
      file_ids: items.map((item) => item.id),
      account_id: operationContext.accountId,
    })

    if (!isFileOperationContextCurrent(operationContext)) {
      return
    }

    showFileResult(result, `已删除 ${items.length} 项`)
    clearFileSelection()
    await loadFileList({ refresh: true })
  } catch (error) {
    if (!isFileOperationContextCurrent(operationContext)) {
      return
    }

    if (!isMessageBoxCancelError(error)) {
      reportFileError(error, '批量删除失败')
      if (submitted) {
        clearFileSelection()
        await loadFileList({ refresh: true })
      }
    }
  } finally {
    batchDeleteConfirmationPending = false
    batchOperateLoading.value = false
  }
}

// 单个和批量 STRM 生成共用目标目录弹窗；提交列表在打开时快照，
// 弹窗打开期间的选择变化不影响本次提交范围。
function openStrmTargetDialog(items: FileSystemItem[], isBatch = false) {
  const operationContext = createFileOperationContextSnapshot()
  if (!operationContext.accountId) {
    ElMessage.warning('请先选择网盘账号')
    return
  }

  strmSourceItems.value = items
  isBatchStrmOperation.value = isBatch
  strmTargetDir.value = null
  strmOperationContext.value = operationContext
  showStrmTargetDialog.value = true
}

function openBatchStrmDialog() {
  if (selectedFileItems.value.length === 0) {
    return
  }

  openStrmTargetDialog([...selectedFileItems.value], true)
}

function openBatchTargetDialog(operation: BatchFileTargetOperation) {
  if (selectedFileItems.value.length === 0) {
    return
  }

  const operationContext = createFileOperationContextSnapshot()
  if (!operationContext.accountId || !operationContext.sourceType) {
    ElMessage.warning('请先选择网盘账号')
    return
  }

  fileTargetOperation.value = operation
  fileTargetDir.value = null
  fileTargetOperationContext.value = operationContext
  singleTargetItem.value = null
  fileTargetSourceType.value = operationContext.sourceType ?? ''
  fileTargetAccountId.value = operationContext.accountId ?? 0
  showFileTargetDialog.value = true
}

function openSingleTargetDialog(operation: BatchFileTargetOperation, item: FileSystemItem) {
  const operationContext = createFileOperationContextSnapshot()
  if (!operationContext.accountId || !operationContext.sourceType) {
    ElMessage.warning('请先选择网盘账号')
    return
  }

  fileTargetOperation.value = operation
  fileTargetDir.value = null
  fileTargetOperationContext.value = operationContext
  singleTargetItem.value = item
  fileTargetSourceType.value = operationContext.sourceType
  fileTargetAccountId.value = operationContext.accountId
  showFileTargetDialog.value = true
}

async function confirmFileRootTargetOperation() {
  if (
    batchOperateLoading.value ||
    !isFileTargetOperationContextCurrent(fileTargetOperationContext.value)
  ) {
    return
  }

  fileTargetDir.value = {
    id: fileTargetSourceType.value === '115' ? '0' : '/',
    name: '根目录',
    path: '/',
  }
  await confirmFileTargetOperation()
}

async function confirmFileTargetOperation() {
  if (batchOperateLoading.value) {
    return
  }

  const operation = fileTargetOperation.value
  const targetDir = fileTargetDir.value
  if (!operation || !targetDir) {
    ElMessage.warning('请选择目标目录')
    return
  }

  const operationContext = fileTargetOperationContext.value
  if (!isFileTargetOperationContextCurrent(operationContext)) {
    resetFileTargetDialog()
    return
  }

  if (!operationContext.accountId) {
    ElMessage.warning('请先选择网盘账号')
    return
  }

  const isSingleOperation = singleTargetItem.value !== null
  const items = isSingleOperation ? [singleTargetItem.value!] : selectedFileItems.value
  try {
    batchOperateLoading.value = true

    const payload = {
      parent_id: operationContext.parentId,
      file_ids: items.map((item) => item.id),
      target_parent_id: targetDir.id,
      account_id: operationContext.accountId,
    }
    const result =
      operation === 'move' ? await moveFiles(http, payload) : await copyFiles(http, payload)

    if (!isFileTargetOperationContextCurrent(operationContext)) {
      return
    }

    if (result.data?.status === 'submitted') {
      showFileResult(
        {
          ...result,
          message: result.message?.trim()
            ? `${result.message.trim()}，请查看任务结果，完成后点击刷新更新文件列表`
            : undefined,
        },
        '已提交到 OpenList，请查看任务结果，完成后点击刷新更新文件列表',
        'info',
      )
    } else {
      showFileResult(result, operation === 'move' ? '移动成功' : '复制成功')
    }
    resetFileTargetDialog()
    if (!isSingleOperation) {
      clearFileSelection()
    }
    await loadFileList({ refresh: true })
  } catch (error) {
    if (!isFileTargetOperationContextCurrent(operationContext)) {
      return
    }

    reportFileError(error, operation === 'move' ? '移动失败' : '复制失败')
    resetFileTargetDialog()
    clearFileSelection()
    await loadFileList({ refresh: true })
  } finally {
    // 成功路径会先 resetFileTargetDialog 清掉上下文，这里必须无条件复位，
    // 否则 batchOperateLoading 卡在 true 导致批量操作栏按钮全部禁用。
    batchOperateLoading.value = false
  }
}

function openCreateDialog() {
  const operationContext = createFileOperationContextSnapshot()

  if (!operationContext.accountId || !operationContext.sourceType) {
    ElMessage.warning('请先选择网盘账号')
    return
  }

  createForm.value.name = ''
  createDirectoryOperationContext.value = operationContext
  showCreateDialog.value = true
}

async function handleCreateDirectory() {
  if (!createFormRef.value) return

  const operationContext = createDirectoryOperationContext.value
  if (!isCreateDirectoryOperationContextCurrent(operationContext)) {
    resetCreateDirectoryDialog()
    return
  }

  if (!operationContext.accountId || !operationContext.sourceType) {
    ElMessage.warning('请先选择网盘账号')
    return
  }

  try {
    await createFormRef.value.validate()

    if (!isCreateDirectoryOperationContextCurrent(operationContext)) {
      return
    }

    createLoading.value = true

    const result = await createDirectory(http, {
      parent_id: operationContext.parentId,
      parent_path: operationContext.parentPath,
      name: createForm.value.name.trim(),
      source_type: operationContext.sourceType,
      account_id: operationContext.accountId,
    })

    if (!isCreateDirectoryOperationContextCurrent(operationContext)) {
      return
    }

    showFileResult(result, '创建文件夹成功')
    resetCreateDirectoryDialog()
    await loadFileList({ refresh: true })
  } catch (error) {
    if (!isCreateDirectoryOperationContextCurrent(operationContext)) {
      return
    }

    reportFileError(error, '创建文件夹失败')
  } finally {
    if (createDirectoryOperationContext.value === operationContext) {
      createLoading.value = false
    }
  }
}

async function confirmStrmGenerate() {
  if (strmGenerateLoading.value) return

  const items = strmSourceItems.value
  if (!strmTargetDir.value || items.length === 0) {
    ElMessage.warning('请选择目标目录')
    return
  }

  const operationContext = strmOperationContext.value
  if (!isStrmOperationContextCurrent(operationContext)) {
    resetStrmTargetDialog()
    return
  }

  if (!operationContext.accountId) {
    ElMessage.warning('请先选择网盘账号')
    return
  }

  const targetPath = strmTargetDir.value.path

  try {
    strmGenerateLoading.value = true

    const results: SettingsSaveResult[] = []
    let firstError: unknown = null
    for (const item of items) {
      // 提交期间目录或账号被切换时中止剩余提交，避免向新上下文误发任务
      if (!isStrmOperationContextCurrent(operationContext)) {
        return
      }

      try {
        const result = await generateManualStrm(http, {
          path_id: item.id,
          target_path: targetPath,
          account_id: operationContext.accountId,
        })
        results.push(result)
      } catch (error) {
        if (!isStrmOperationContextCurrent(operationContext)) {
          return
        }
        firstError ??= error
      }
    }

    if (!isStrmOperationContextCurrent(operationContext)) {
      return
    }

    const succeededCount = results.length
    const messages = [...new Set(results.map((result) => result.message?.trim()).filter(Boolean))]
    const warnings = results.flatMap((result) => result.warnings)
    if (succeededCount === items.length) {
      const summary =
        items.length > 1 ? `已提交 ${items.length} 项 STRM 生成任务` : 'STRM 生成任务已提交'
      showFileResult(
        { message: (items.length > 1 ? [summary, ...messages] : messages).join('；'), warnings },
        summary,
      )
      resetStrmTargetDialog()
      return
    }

    if (succeededCount > 0) {
      // 部分成功时已入队任务无法撤回，关闭弹窗并汇总结果；
      // 失败项可重新选择后再次提交，队列会拒绝重复任务。
      ElMessage.warning(
        [
          `STRM 生成任务提交：成功 ${succeededCount} 项，失败 ${items.length - succeededCount} 项`,
          ...messages,
          ...warnings,
        ].join('；'),
      )
      resetStrmTargetDialog()
      return
    }

    // 全部失败时保留弹窗和已选目标目录，便于修正后重试，与单个提交一致
    reportFileError(firstError, items.length > 1 ? '批量 STRM 生成失败' : 'STRM 生成失败')
  } finally {
    if (strmOperationContext.value === operationContext) {
      strmGenerateLoading.value = false
    }
  }
}

async function activateFileManagerPage() {
  if (isPageActive) {
    return
  }
  isPageActive = true
  await loadAccountList()
  if (selectedAccountId.value) {
    await loadFileList()
  }
}

function deactivateFileManagerPage() {
  isPageActive = false
  pendingFileListRefresh.value = null
  accountListRequestGate.invalidate()
  fileListRequestGate.invalidate()
  fileListAbortController?.abort()
  clearFileSelection()
  invalidateFileOperationContext()
}

// 页面生命周期
onMounted(activateFileManagerPage)

onActivated(activateFileManagerPage)

usePageScrollRestore({
  pageKey: 'file-manager',
  getScrollContainer: getPageScrollContainer,
})

onDeactivated(deactivateFileManagerPage)

onUnmounted(() => {
  deactivateFileManagerPage()
  accountListRequestGate.invalidate()
  fileListRequestGate.invalidate()
  fileListAbortController?.abort()
})
</script>

<style scoped>
.file-item-icon {
  width: 18px;
  flex-shrink: 0;
  color: var(--qms-brand);
}

.file-item-icon.is-directory {
  color: var(--qms-warning);
}

.file-meta-secondary {
  color: var(--qms-text-secondary);
}

.file-meta-muted {
  color: var(--qms-text-muted);
}

.file-manager-container {
  padding: 0;
}

.file-manager-shell {
  overflow: hidden;
}

.file-manager-layout {
  display: flex;
  width: 100%;
  min-height: calc(100vh - 240px);
}

.account-sidebar {
  width: 248px;
  flex-shrink: 0;
  display: flex;
  flex-direction: column;
  background: var(--qms-bg-grouped);
  border-right: 1px solid var(--qms-hairline);
  overflow: hidden;
}

.file-content {
  flex: 1;
  min-width: 0;
  background: var(--qms-bg-surface);
  padding: 16px 20px 20px;
}

.file-manager-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding-bottom: 12px;
  margin-bottom: 12px;
  border-bottom: 1px solid var(--qms-hairline);
}

.file-manager-toolbar-actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  flex-wrap: wrap;
  gap: 8px;
}

.file-manager-parent-directory {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  min-height: 42px;
  padding: 8px 12px;
  border: 0;
  border-bottom: 1px solid var(--qms-hairline);
  background: var(--qms-bg-subtle);
  color: var(--qms-brand);
  font: inherit;
  font-size: 13px;
  font-weight: 500;
  text-align: left;
  cursor: pointer;
}

.file-manager-parent-directory:hover:not(:disabled) {
  background: var(--qms-bg-hover);
}

.file-manager-parent-directory:focus-visible {
  outline: 2px solid var(--qms-brand);
  outline-offset: -2px;
}

.file-manager-parent-directory:disabled {
  color: var(--qms-text-muted);
  cursor: not-allowed;
}

/* 隐藏内部控件而非单元格，保持 colgroup 对齐并移除键盘 / 辅助技术入口。 */
.batch-selection-hidden :deep(.el-table-column--selection) {
  padding: 0;
}

.batch-selection-hidden :deep(.el-table-column--selection .cell) {
  display: none;
}

.file-manager-batch-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  margin-bottom: 12px;
  padding: 10px 14px;
  background: var(--qms-brand-soft);
  border: 1px solid var(--qms-brand-border);
  border-radius: var(--qms-radius-inner);
}

.file-manager-batch-summary {
  color: var(--qms-brand);
  font-size: 13px;
  font-weight: 600;
}

.file-manager-batch-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.file-manager-mobile-detail {
  margin: 4px 6px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.file-manager-mobile-detail-row {
  margin: 0;
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 12px;
}

.file-manager-row-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 6px;
}

.file-manager-row-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.sidebar-header {
  padding: 14px 16px 10px;
  background: transparent;
  border-bottom: 1px solid var(--qms-hairline);
}

.sidebar-title-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.sidebar-header h3 {
  margin: 0;
  font-size: 13px;
  font-weight: 600;
  color: var(--qms-text-secondary);
}

.mobile-file-manager-info {
  width: 24px;
  height: 24px;
  padding: 0;
  color: var(--qms-text-secondary);
}

:global(.file-manager-summary-popover) {
  max-width: calc(100vw - 32px);
}

:global(.file-manager-summary-popover-text) {
  margin: 0;
  color: var(--qms-text-regular);
  font-size: 12px;
  line-height: 1.45;
}

.account-list {
  padding: 8px;
  display: flex;
  flex-direction: column;
  gap: 4px;
  max-height: calc(100vh - 320px);
  overflow-y: auto;
}

.account-item {
  padding: 10px 12px;
  background: transparent;
  border-radius: var(--qms-radius-control);
  cursor: pointer;
  transition: background-color 100ms ease;
}

.account-item:hover {
  background: var(--qms-bg-hover);
}

.account-item.active {
  background: var(--qms-bg-active);
}

.account-info {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.account-icon {
  font-size: 20px;
  color: var(--qms-text-secondary);
  flex-shrink: 0;
}

.account-item.active .account-icon {
  color: var(--qms-brand);
}

.account-details {
  flex: 1;
  min-width: 0;
}

.account-name {
  font-size: 13.5px;
  font-weight: 500;
  color: var(--qms-text-primary);
  margin-bottom: 2px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.account-item.active .account-name {
  color: var(--qms-brand);
  font-weight: 600;
}

.account-type {
  font-size: 12px;
  color: var(--qms-text-secondary);
}

.no-account-selected {
  display: flex;
  align-items: center;
  justify-content: center;
  height: 100%;
  min-height: 360px;
}

@media (max-width: 768px) {
  .file-manager-layout {
    flex-direction: column;
    min-height: auto;
  }

  .account-sidebar {
    width: 100%;
    max-height: 148px;
    border-right: 0;
    border-bottom: 1px solid var(--qms-hairline);
  }

  .sidebar-header {
    padding: 8px 12px;
  }

  .account-list {
    padding: 6px 8px;
    max-height: 98px;
  }

  .account-item {
    padding: 7px 10px;
  }

  .account-info {
    gap: 8px;
  }

  .account-icon {
    font-size: 18px;
  }

  .file-content {
    padding: 10px 12px 14px;
    min-height: 55vh;
  }

  .file-manager-toolbar {
    align-items: flex-start;
    flex-direction: column;
    gap: 8px;
    padding-bottom: 10px;
    margin-bottom: 10px;
  }

  .file-manager-toolbar-actions {
    justify-content: flex-start;
    width: 100%;
  }

  .file-manager-batch-bar {
    align-items: flex-start;
    flex-direction: column;
    gap: 8px;
    margin-bottom: 10px;
  }

  .file-manager-batch-actions {
    justify-content: flex-start;
    width: 100%;
  }
}

.strm-target-dialog-content,
.file-target-dialog-content {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.strm-target-dialog-content .dialog-tip,
.file-target-dialog-content .dialog-tip {
  margin: 0;
  color: var(--qms-text-regular);
  font-size: 14px;
}

.strm-source-info {
  padding: 12px 14px;
  background: var(--qms-bg-grouped);
  border-radius: var(--qms-radius-inner);
  font-size: 13.5px;
}

.strm-source-info .source-label {
  color: var(--qms-text-secondary);
  margin-right: 8px;
}

.strm-source-info .source-name {
  color: var(--qms-text-primary);
  font-weight: 500;
}

.strm-store-path {
  padding: 12px 14px;
  background: var(--qms-success-soft);
  border-radius: var(--qms-radius-inner);
  font-size: 13.5px;
  border: 1px solid var(--qms-success-border);
}

.strm-store-path .store-label {
  color: var(--qms-success);
  margin-right: 8px;
  font-weight: 500;
}

.strm-store-path .store-path {
  color: var(--qms-text-primary);
  background: var(--qms-code-bg);
  padding: 2px 6px;
  border-radius: 6px;
  border: 1px solid var(--qms-border-subtle);
  word-break: break-all;
}

.dir-selector-container {
  height: 400px;
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-inner);
  padding: 12px;
}
</style>
