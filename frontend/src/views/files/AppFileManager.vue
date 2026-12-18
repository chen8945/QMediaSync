<template>
  <div class="main-content-container file-manager-container" ref="pageContainerRef">
    <PageHeader />
    <section class="qms-card file-manager-shell">
      <!-- 左右布局 -->
      <div class="file-manager-layout">
        <!-- 左侧：网盘账号列表 -->
        <FileAccountSidebar
          :accounts="accountList"
          :selected-account-id="selectedAccountId"
          @select="selectAccount"
        />

        <!-- 右侧：文件列表 -->
        <div class="file-content">
          <!-- 未选择账号时的提示 -->
          <div v-if="!selectedAccountId" class="no-account-selected">
            <el-empty
              :description="accountList.length === 0 ? '暂无已授权的网盘账号' : '选择一个网盘账号'"
              :image-size="80"
            >
              <el-button
                v-if="accountList.length === 0 && router"
                type="primary"
                plain
                @click="router.push('/accounts')"
              >
                前往添加账号
              </el-button>
            </el-empty>
          </div>

          <!-- 文件列表内容 -->
          <template v-else>
            <!-- 面包屑导航 -->
            <div class="file-manager-toolbar">
              <el-breadcrumb
                class="file-manager-breadcrumb"
                separator="›"
                aria-label="当前目录位置"
              >
                <el-breadcrumb-item>
                  <span
                    v-if="pathItems.length === 0"
                    class="file-manager-breadcrumb-btn is-current"
                    aria-current="page"
                  >
                    根目录
                  </span>
                  <button
                    v-else
                    type="button"
                    class="file-manager-breadcrumb-btn"
                    @click="navigateToPath(-1)"
                  >
                    根目录
                  </button>
                </el-breadcrumb-item>
                <el-breadcrumb-item v-if="collapsedPathEntries.length > 0">
                  <el-dropdown trigger="click" @command="handleCollapsedPathCommand">
                    <button
                      type="button"
                      class="file-manager-breadcrumb-btn"
                      aria-label="展开折叠的上级目录"
                    >
                      …
                    </button>
                    <template #dropdown>
                      <el-dropdown-menu>
                        <el-dropdown-item
                          v-for="entry in collapsedPathEntries"
                          :key="entry.item.id"
                          :command="entry.index"
                        >
                          {{ entry.item.name }}
                        </el-dropdown-item>
                      </el-dropdown-menu>
                    </template>
                  </el-dropdown>
                </el-breadcrumb-item>
                <el-breadcrumb-item v-for="entry in visiblePathEntries" :key="entry.item.id">
                  <span
                    v-if="entry.index === pathItems.length - 1"
                    class="file-manager-breadcrumb-btn is-current"
                    aria-current="page"
                  >
                    {{ entry.item.name }}
                  </span>
                  <button
                    v-else
                    type="button"
                    class="file-manager-breadcrumb-btn"
                    @click="navigateToPath(entry.index)"
                  >
                    {{ entry.item.name }}
                  </button>
                </el-breadcrumb-item>
              </el-breadcrumb>
              <div class="file-manager-toolbar-actions">
                <div
                  v-if="!isMobile && sortReady && sortCapabilities"
                  class="file-manager-sort-slot"
                >
                  <BrowseSortControl
                    :options="sortCapabilities"
                    :model-value="sortSelection"
                    @change="handleSortChange"
                  />
                </div>
                <span
                  v-if="!isMobile && sortReady && sortCapabilities"
                  class="toolbar-divider"
                  aria-hidden="true"
                />
                <div class="file-manager-primary-actions">
                  <el-button
                    size="small"
                    class="file-manager-batch-toggle"
                    :type="batchMode ? 'primary' : undefined"
                    :plain="batchMode"
                    :disabled="!selectedAccountId"
                    @click="batchMode = !batchMode"
                  >
                    {{ batchMode ? '完成' : '批量选择' }}
                  </el-button>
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
                    class="file-manager-create-btn"
                    @click="openCreateDialog"
                    :disabled="!selectedAccountId"
                  >
                    新建文件夹
                  </el-button>
                </div>
                <div
                  v-if="isMobile && sortReady && sortCapabilities"
                  class="file-manager-sort-slot"
                >
                  <BrowseSortControl
                    :options="sortCapabilities"
                    :model-value="sortSelection"
                    @change="handleSortChange"
                  />
                </div>
              </div>
            </div>

            <!-- 批量操作栏 -->
            <Transition name="qms-batch-bar">
              <FileBatchBar
                v-if="batchMode"
                :selected-count="selectedFileItems.length"
                :all-selected="fileList.length > 0 && selectedFileItems.length === fileList.length"
                :loading="batchDeleteLoading || fileTargetLoading || isStaleListPending"
                @toggle-select-all="toggleSelectAllFiles"
                @move="openBatchTargetDialog('move')"
                @copy="openBatchTargetDialog('copy')"
                @generate-strm="openBatchStrmDialog"
                @delete="handleBatchDelete"
                @exit="exitBatchMode"
              />
            </Transition>

            <Transition name="qms-batch-bar">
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
            </Transition>

            <div class="file-manager-table-stage" :aria-busy="isRefreshing ? 'true' : undefined">
              <div v-if="showRefreshIndicator" class="qms-refresh-bar" aria-hidden="true" />

              <!-- 桌面端表格 -->
              <el-table
                v-if="!isMobile"
                ref="fileTableRef"
                v-loading="initialLoading"
                :inert="isStaleListPending || undefined"
                :class="[
                  'qms-table',
                  {
                    'batch-selection-hidden': !batchMode,
                    'qms-refresh-dimmed': showRefreshIndicator,
                  },
                ]"
                :data="fileList"
                :row-key="getFileRowKey"
                :row-class-name="getFileTableRowClassName"
                style="width: 100%"
                @row-dblclick="handleRowDoubleClick"
                @row-contextmenu="handleRowContextMenu"
                @selection-change="handleFileSelectionChange"
              >
                <template #empty>
                  <el-empty v-if="!initialLoading" description="当前目录为空" :image-size="80">
                    <el-button
                      size="small"
                      :icon="FolderAdd"
                      :disabled="!selectedAccountId"
                      @click="openCreateDialog"
                    >
                      新建文件夹
                    </el-button>
                  </el-empty>
                </template>
                <!-- 选择列常驻，避免插入列时重建整页单元格；0 会触发 Element Plus 默认宽度。 -->
                <el-table-column type="selection" :width="batchMode ? 42 : 1" reserve-selection />
                <el-table-column label="名称" min-width="200">
                  <template #default="{ row }">
                    <div class="file-item-cell">
                      <span
                        class="file-item-icon"
                        :class="{ 'is-directory': row.is_directory }"
                        role="img"
                        :aria-label="row.is_directory ? '文件夹' : '文件'"
                      >
                        <el-icon :size="16" aria-hidden="true">
                          <component :is="getFileIconByName(row.name, row.is_directory)" />
                        </el-icon>
                      </span>
                      <button
                        v-if="row.is_directory"
                        type="button"
                        class="file-directory-link"
                        @click.stop="openDirectory(row)"
                        @dblclick.stop
                      >
                        {{ row.name }}
                      </button>
                      <MiddleTruncateText v-else class="file-item-name" :text="row.name" />
                    </div>
                  </template>
                </el-table-column>
                <el-table-column label="大小" width="96" align="right">
                  <template #default="{ row }">
                    <span v-if="!row.is_directory" class="qms-tabular">{{
                      formatFileSize(row.size)
                    }}</span>
                    <span v-else class="file-meta-muted">--</span>
                  </template>
                </el-table-column>
                <el-table-column label="修改时间" width="156">
                  <template #default="{ row }">
                    <span class="qms-tabular file-meta-secondary">{{
                      formatDateTime(row.modified_time)
                    }}</span>
                  </template>
                </el-table-column>
                <el-table-column label="操作" width="92" align="right">
                  <template #default="{ row }">
                    <el-button
                      size="small"
                      class="file-operation-trigger"
                      :class="{ 'is-menu-open': activeMenuRowKey === getFileRowKey(row) }"
                      :aria-label="`操作 ${row.name}`"
                      @pointerdown="handleOperationTriggerPointerDown"
                      @click.stop="openRowOperationMenu(row, $event)"
                    >
                      操作
                      <el-icon
                        class="el-icon--right file-operation-trigger-arrow"
                        aria-hidden="true"
                        ><ArrowDown
                      /></el-icon>
                    </el-button>
                  </template>
                </el-table-column>
              </el-table>

              <!-- 移动端表格 -->
              <el-table
                v-else
                ref="fileTableRef"
                v-loading="initialLoading"
                :inert="isStaleListPending || undefined"
                :class="[
                  'qms-table',
                  'file-manager-mobile-table',
                  {
                    'batch-selection-hidden': !batchMode,
                    'qms-refresh-dimmed': showRefreshIndicator,
                  },
                ]"
                :data="fileList"
                :row-key="getFileRowKey"
                :expand-row-keys="pageState.expandedRowKeys"
                @expand-change="handleExpandChange"
                style="width: 100%"
                @row-click="handleMobileRowClick"
                @row-dblclick="handleRowDoubleClick"
                @selection-change="handleFileSelectionChange"
              >
                <template #empty>
                  <el-empty v-if="!initialLoading" description="当前目录为空" :image-size="80">
                    <el-button
                      size="small"
                      :icon="FolderAdd"
                      :disabled="!selectedAccountId"
                      @click="openCreateDialog"
                    >
                      新建文件夹
                    </el-button>
                  </el-empty>
                </template>
                <!-- 选择列常驻，避免插入列时重建整页单元格；0 会触发 Element Plus 默认宽度。 -->
                <el-table-column type="selection" :width="batchMode ? 42 : 1" reserve-selection />
                <el-table-column type="expand" width="42">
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
                    <div class="file-item-cell">
                      <span
                        class="file-item-icon"
                        :class="{ 'is-directory': row.is_directory }"
                        role="img"
                        :aria-label="row.is_directory ? '文件夹' : '文件'"
                      >
                        <el-icon :size="16" aria-hidden="true">
                          <component :is="getFileIconByName(row.name, row.is_directory)" />
                        </el-icon>
                      </span>
                      <button
                        v-if="row.is_directory"
                        type="button"
                        class="file-directory-link"
                        @click.stop="openDirectory(row)"
                        @dblclick.stop
                      >
                        {{ row.name }}
                      </button>
                      <MiddleTruncateText v-else class="file-item-name" :text="row.name" />
                    </div>
                  </template>
                </el-table-column>
              </el-table>
            </div>

            <FileOperationMenu
              v-if="!isMobile"
              ref="fileOperationMenuRef"
              @command="handleSingleOperation"
            />

            <!-- 分页器 -->
            <div v-show="total > 0" class="file-manager-pagination">
              <ResponsivePagination
                v-model:current-page="currentPage"
                v-model:page-size="pageSize"
                :page-sizes="fileManagerPageSizes"
                :total="total"
                :is-mobile="isMobile"
                @size-change="handlePageSizeChange"
                @current-change="handlePageChange"
              />
            </div>
          </template>
        </div>
      </div>
    </section>

    <FileCreateDirDialog
      ref="createDialogRef"
      v-model:visible="showCreateDialog"
      v-model:name="createDirName"
      :loading="createLoading"
      @cancel="handleCreateDirectoryDialogCancel"
      @confirm="handleCreateDirectory"
      @closed="handleCreateDirectoryDialogClosed"
    />

    <FileStrmTargetDialog
      v-model:visible="showStrmTargetDialog"
      v-model:target-dir="strmTargetDir"
      :title="strmTargetDialogTitle"
      :has-source-items="strmSourceItems.length > 0"
      :source-info-label="strmSourceInfoLabel"
      :source-info-text="strmSourceInfoText"
      :store-path="strmStorePath"
      :loading="strmGenerateLoading"
      @cancel="handleStrmTargetDialogCancel"
      @select="confirmStrmGenerate"
      @closed="handleStrmTargetDialogClosed"
    />

    <FileTargetDialog
      v-model:visible="showFileTargetDialog"
      v-model:target-dir="fileTargetDir"
      :title="fileTargetDialogTitle"
      :tip="fileTargetDialogTip"
      :operation="fileTargetOperation"
      :source-type="fileTargetSourceType"
      :account-id="fileTargetAccountId"
      :loading="fileTargetLoading"
      :root-action-disabled="!isFileTargetContextReady"
      @confirm-root="confirmFileRootTargetOperation"
      @select="confirmFileTargetOperation"
      @cancel="handleFileTargetDialogCancel"
      @closed="handleFileTargetDialogClosed"
    />
  </div>
</template>

<script setup lang="ts">
import {
  ref,
  computed,
  inject,
  onMounted,
  onActivated,
  onDeactivated,
  onBeforeUnmount,
  onUnmounted,
  useTemplateRef,
  watch,
} from 'vue'
import { routerKey } from 'vue-router'
import { ElMessage, ElMessageBox, type TableInstance } from 'element-plus'
import { ArrowDown, Back, FolderAdd, Refresh } from '@element-plus/icons-vue'
import MiddleTruncateText from '@/components/common/MiddleTruncateText.vue'
import type { CloudAccount } from '@/types/account'
import type { FileSystemItem, FileOperationType, DirInfo } from '@/types/files'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useBackgroundRefresh } from '@/composables/useBackgroundRefresh'
import { browseSortQuery, useBrowseSort } from '@/composables/useBrowseSort'
import { useDelayedFlag } from '@/composables/useDelayedFlag'
import { useDeviceType } from '@/composables/useDeviceType'
import { useHttpClient } from '@/http/client'
import {
  useOperationContext,
  type OperationContextSnapshot,
} from '@/composables/useOperationContext'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { accountPublicMessages, listAccounts } from '@/api/accounts'
import { usePageScrollRestore } from '@/composables/usePageScrollRestore'
import { mergeStableList, retainExistingKeys } from '@/composables/useStableList'
import { usePageStateStore, type FileManagerBreadcrumbItem } from '@/stores/pageState'
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'
import { getFileType, getFileIconByName } from '@/utils/fileIconUtils'
import { formatFileSize } from '@/utils/fileSizeUtils'
import { formatDateTime } from '@/utils/timeUtils'
import { showOperationResult } from '@/utils/operationFeedback'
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
import BrowseSortControl from '@/components/files/BrowseSortControl.vue'
import FileAccountSidebar from '@/components/files/FileAccountSidebar.vue'
import FileBatchBar from '@/components/files/FileBatchBar.vue'
import FileCreateDirDialog from '@/components/files/FileCreateDirDialog.vue'
import FileOperationMenu from '@/components/files/FileOperationMenu.vue'
import FileStrmTargetDialog from '@/components/files/FileStrmTargetDialog.vue'
import FileTargetDialog from '@/components/files/FileTargetDialog.vue'

interface LoadFileListOptions {
  refresh?: boolean
}

const netFileSortFields = ['default', 'name', 'time', 'size', 'type'] as const
const netFileSortOrders = ['asc', 'desc'] as const
const fileManagerPageSizes = [50, 100, 200, 500]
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
if (!fileManagerPageSizes.includes(pageState.pageSize)) {
  pageStateStore.setPagination('file-manager', pageState.currentPage, 50)
}
const { hasLoaded, initialLoading, isRefreshing, backgroundRefreshing, runRefresh } =
  useBackgroundRefresh()
const isStaleListPending = ref(false)
let clearStaleListOnError = false
const pageContainerRef = useTemplateRef<HTMLElement>('pageContainerRef')
const fileOperationMenuRef =
  useTemplateRef<InstanceType<typeof FileOperationMenu>>('fileOperationMenuRef')
const activeMenuRowKey = computed(() => fileOperationMenuRef.value?.activeRowKey ?? null)
const isOperationMenuOpen = computed(() => Boolean(fileOperationMenuRef.value?.isOpen))

function getFileRowKey(row: FileSystemItem): string {
  return String(row.id || row.path)
}

function getFileTableRowClassName({ row }: { row: FileSystemItem }): string {
  return activeMenuRowKey.value !== null && getFileRowKey(row) === activeMenuRowKey.value
    ? 'file-row-menu-active'
    : ''
}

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
  if (isStaleListPending.value) return
  fileOperationMenuRef.value?.markTriggerPointerDown?.(resolveOperationTriggerElement(event))
}

const openRowOperationMenu = (row: FileSystemItem, event: MouseEvent) => {
  if (isStaleListPending.value) return
  const triggerEl = resolveOperationTriggerElement(event)
  if (!triggerEl) return
  void fileOperationMenuRef.value?.open?.(row, triggerEl)
}

const handleRowContextMenu = (row: FileSystemItem, _column: unknown, event?: MouseEvent) => {
  event?.preventDefault()
  if (!event || isStaleListPending.value) return
  const fallbackTrigger =
    event.target instanceof Element
      ? (event.target.closest('tr')?.querySelector<HTMLElement>('.file-operation-trigger') ?? null)
      : null
  if (event.clientX === 0 && event.clientY === 0 && fallbackTrigger) {
    void fileOperationMenuRef.value?.open?.(row, fallbackTrigger)
    return
  }
  void fileOperationMenuRef.value?.openAtPoint?.(row, event.clientX, event.clientY)
}

const closeOperationMenu = () => {
  fileOperationMenuRef.value?.close?.()
}
const { cancelPendingRestore } = usePageScrollRestore({
  pageKey: 'file-manager',
  getScrollContainer: pageContainerRef,
  isReady: () => hasLoaded.value,
})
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
const showRefreshIndicator = useDelayedFlag(
  () => backgroundRefreshing.value && fileList.value.length > 0,
)
const { isMobile } = useDeviceType()

const http = useHttpClient()
const router = inject(routerKey, null)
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
const collapsedPathEntries = computed(() =>
  pathItems.value.length > 4
    ? pathItems.value.slice(0, -3).map((item, index) => ({ item, index }))
    : [],
)
const visiblePathEntries = computed(() =>
  pathItems.value.length > 4
    ? pathItems.value.slice(-3).map((item, offset) => ({
        item,
        index: pathItems.value.length - 3 + offset,
      }))
    : pathItems.value.map((item, index) => ({ item, index })),
)
const handleCollapsedPathCommand = (index: number) => {
  navigateToPath(index)
}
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
const accountListRequestGate = useActiveRequestGate({ isActive: () => isPageActive })
const fileListRequestGate = useActiveRequestGate({ isActive: () => isPageActive })
const directoryMutationGate = useActiveRequestGate({ isActive: () => isPageActive })
let directoryContextId = directoryMutationGate.next()

type DirectoryMutationSnapshot = {
  contextId: number
  accountId: number | null
  parentId: string
}

type FileDialogKind = 'strm' | 'create-dir' | 'file-target'

type FileDialogPayload = {
  kind: FileDialogKind
  accountId: number | null
  parentId: string
  parentPath: string
  sourceType: CloudAccount['source_type'] | null
}

type FileDialogSnapshot = OperationContextSnapshot<FileDialogPayload>

const batchDeleteLoading = ref(false)
let batchDeleteToken = 0
const fileTargetLoading = ref(false)
let fileTargetToken = 0
const fileOperationContext = useOperationContext<FileDialogPayload>({
  isActive: () => isPageActive,
  onInvalidate: () => {
    closeOperationMenu()
    resetStrmTargetDialog()
    resetCreateDirectoryDialog()
    resetFileTargetDialog()
  },
})

const showCreateDialog = ref(false)
const createLoading = ref(false)
const createDialogRef = useTemplateRef<InstanceType<typeof FileCreateDirDialog>>('createDialogRef')
const createDirName = ref('')

const showStrmTargetDialog = ref(false)
const strmTargetDir = ref<DirInfo | null>(null)
// 提交目标在打开弹窗时快照；单项为单个生成，多项为批量逐项提交。
const strmSourceItems = ref<FileSystemItem[]>([])
const strmGenerateLoading = ref(false)
const isBatchStrmOperation = ref(false)

type BatchFileTargetOperation = 'move' | 'copy'

const fileTableRef = useTemplateRef<TableInstance>('fileTableRef')
const batchMode = ref(false)
const selectedFileItems = ref<FileSystemItem[]>([])
let batchDeleteConfirmationPending = false
let batchDeleteConfirmationToken = 0
const showFileTargetDialog = ref(false)
const fileTargetOperation = ref<BatchFileTargetOperation | null>(null)
const fileTargetDir = ref<DirInfo | null>(null)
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

function captureDirectoryMutationContext(): DirectoryMutationSnapshot {
  return {
    contextId: directoryContextId,
    accountId: selectedAccountId.value,
    parentId: getCurrentParentId(),
  }
}

function isDirectoryMutationCurrent(snapshot: DirectoryMutationSnapshot): boolean {
  return (
    directoryMutationGate.isCurrent(snapshot.contextId) &&
    snapshot.accountId === selectedAccountId.value &&
    snapshot.parentId === getCurrentParentId()
  )
}

function invalidateDirectoryContext() {
  directoryContextId = directoryMutationGate.next()
  fileOperationContext.invalidate()
  batchDeleteConfirmationToken += 1
  batchDeleteConfirmationPending = false
  batchDeleteToken += 1
  batchDeleteLoading.value = false
  fileTargetToken += 1
  fileTargetLoading.value = false
}

function startFileOperation(kind: FileDialogKind): FileDialogSnapshot {
  const account = getSelectedAccount()

  return fileOperationContext.start({
    kind,
    accountId: selectedAccountId.value,
    parentId: getCurrentParentId(),
    parentPath: getCurrentParentPath(),
    sourceType: account?.source_type ?? null,
  })
}

function isCurrentFileOperation(
  snapshot: FileDialogSnapshot | null | undefined,
  kind?: FileDialogKind,
): snapshot is FileDialogSnapshot {
  return fileOperationContext.isCurrent(
    snapshot,
    (current) =>
      (kind === undefined || current.kind === kind) &&
      current.accountId === selectedAccountId.value &&
      current.parentId === getCurrentParentId(),
  )
}

const isFileTargetContextReady = computed(() =>
  isCurrentFileOperation(fileOperationContext.active.value, 'file-target'),
)

function resetStrmTargetDialog() {
  showStrmTargetDialog.value = false
  strmSourceItems.value = []
  strmTargetDir.value = null
  strmGenerateLoading.value = false
  isBatchStrmOperation.value = false
  if (fileOperationContext.active.value?.kind === 'strm') {
    fileOperationContext.finish(fileOperationContext.active.value)
  }
}

function handleStrmTargetDialogCancel() {
  if (strmGenerateLoading.value) return
  resetStrmTargetDialog()
}

function handleStrmTargetDialogClosed() {
  if (!showStrmTargetDialog.value) {
    resetStrmTargetDialog()
  }
}

function resetCreateDirectoryDialog() {
  showCreateDialog.value = false
  createDirName.value = ''
  createLoading.value = false
  if (fileOperationContext.active.value?.kind === 'create-dir') {
    fileOperationContext.finish(fileOperationContext.active.value)
  }
}

function handleCreateDirectoryDialogCancel() {
  if (createLoading.value) return
  resetCreateDirectoryDialog()
}

function handleCreateDirectoryDialogClosed() {
  if (!showCreateDialog.value) {
    resetCreateDirectoryDialog()
  }
}

function resetFileTargetDialog() {
  showFileTargetDialog.value = false
  fileTargetOperation.value = null
  fileTargetDir.value = null
  singleTargetItem.value = null
  if (fileOperationContext.active.value?.kind === 'file-target') {
    fileOperationContext.finish(fileOperationContext.active.value)
  }
  if (fileTargetLoading.value) {
    fileTargetToken += 1
    fileTargetLoading.value = false
  }
}

function handleFileTargetDialogCancel() {
  if (fileTargetLoading.value) return
  resetFileTargetDialog()
}

function handleFileTargetDialogClosed() {
  if (!showFileTargetDialog.value) {
    resetFileTargetDialog()
  }
}

function clearFileSelection() {
  selectedFileItems.value = []
  fileTableRef.value?.clearSelection?.()
}

function handleFileSelectionChange(rows: FileSystemItem[]) {
  // 原生全选有延迟，退出批量或目录/分页切换期间到达的事件不能恢复隐藏选择。
  if ((!batchMode.value || isStaleListPending.value) && rows.length > 0) {
    clearFileSelection()
    return
  }
  selectedFileItems.value = rows
}

function toggleSelectAllFiles() {
  if (isStaleListPending.value) return
  fileTableRef.value?.toggleAllSelection?.()
}

function exitBatchMode() {
  batchMode.value = false
}

let batchEscapeListenerAttached = false

function hasOpenMessageBox(): boolean {
  if (typeof document === 'undefined') return false
  return Array.from(document.querySelectorAll<HTMLElement>('.el-overlay-message-box')).some(
    (overlay) => overlay.style.display !== 'none',
  )
}

function handleBatchEscapeKeydown(event: KeyboardEvent) {
  if (event.key !== 'Escape' || event.defaultPrevented) return
  if (!isPageActive || !batchMode.value) return
  if (batchDeleteLoading.value || fileTargetLoading.value) return
  if (
    showCreateDialog.value ||
    showStrmTargetDialog.value ||
    showFileTargetDialog.value ||
    batchDeleteConfirmationPending ||
    isOperationMenuOpen.value ||
    hasOpenMessageBox()
  ) {
    return
  }
  const target = event.target instanceof HTMLElement ? event.target : null
  if (
    target &&
    (target.isContentEditable || ['INPUT', 'TEXTAREA', 'SELECT'].includes(target.tagName))
  ) {
    return
  }
  exitBatchMode()
}

function syncBatchEscapeListener() {
  if (typeof document === 'undefined') return
  const shouldAttach = isPageActive && batchMode.value
  if (shouldAttach && !batchEscapeListenerAttached) {
    // 捕获阶段先于 Element Plus 弹窗/菜单的冒泡 Escape 监听执行，确保关闭上层弹层时不连带退出批量模式。
    document.addEventListener('keydown', handleBatchEscapeKeydown, true)
    batchEscapeListenerAttached = true
  } else if (!shouldAttach && batchEscapeListenerAttached) {
    document.removeEventListener('keydown', handleBatchEscapeKeydown, true)
    batchEscapeListenerAttached = false
  }
}

watch(batchMode, (enabled) => {
  if (!enabled) {
    clearFileSelection()
  }
  syncBatchEscapeListener()
})

watch(isMobile, () => {
  closeOperationMenu()
  clearFileSelection()
  if (batchDeleteConfirmationPending) {
    batchDeleteConfirmationToken += 1
    batchDeleteConfirmationPending = false
    ElMessageBox.close()
  }
  if (!fileTargetLoading.value && !singleTargetItem.value) {
    resetFileTargetDialog()
  }
  if (!strmGenerateLoading.value && isBatchStrmOperation.value) {
    resetStrmTargetDialog()
  }
})

function clearFileListForContextSwitch() {
  invalidateDirectoryContext()
  fileListRequestGate.invalidate()
  fileListAbortController?.abort()
  fileList.value = []
  total.value = 0
  isStaleListPending.value = false
  clearStaleListOnError = false
  clearFileSelection()
  pageStateStore.setExpandedRowKeys('file-manager', [])
}

function prepareFileListForContextSwitch(clearOnError = true) {
  invalidateDirectoryContext()
  fileListRequestGate.invalidate()
  fileListAbortController?.abort()
  clearFileSelection()
  pageStateStore.setExpandedRowKeys('file-manager', [])
  isStaleListPending.value = fileList.value.length > 0
  clearStaleListOnError = clearOnError
}

function prepareFileListForPageChange() {
  closeOperationMenu()
  fileListRequestGate.invalidate()
  fileListAbortController?.abort()
  clearFileSelection()
  pageStateStore.setExpandedRowKeys('file-manager', [])
  isStaleListPending.value = fileList.value.length > 0
  clearStaleListOnError = false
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
async function loadAccountList(): Promise<boolean> {
  const requestId = accountListRequestGate.next()

  if (!accountListRequestGate.isCurrent(requestId)) {
    return false
  }

  try {
    const data = await listAccounts(http)

    if (!accountListRequestGate.isCurrent(requestId)) {
      return false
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
      deprecated: item.deprecated,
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
    return true
  } catch (error) {
    if (!accountListRequestGate.isCurrent(requestId)) {
      return false
    }
    notifyHttpError(error, '加载账号列表失败：', {
      publicMessages: accountPublicMessages,
      fallbackMessage: '加载账号列表失败',
    })
    return false
  }
}

// 选择账号
function selectAccount(account: CloudAccount) {
  selectedAccountId.value = account.id
  setPathItems([])
  pageStateStore.setPagination('file-manager', 1, pageState.pageSize)
  loadFileListForContextSwitch()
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

  if (!selectedAccountId.value || !selectedAccount.value?.source_type) {
    fileList.value = []
    total.value = 0
    isStaleListPending.value = false
    clearStaleListOnError = false
    pageStateStore.setExpandedRowKeys('file-manager', [])
    return
  }

  try {
    await runRefresh(async () => {
      if (!selectedAccountId.value || !selectedAccount.value?.source_type) {
        return false
      }
      if (!(await prepareSort()) || !fileListRequestGate.isCurrent(requestId)) return false
      const requestedSort = { ...sortSelection.value }
      const accountId = selectedAccountId.value
      if (!accountId) {
        return false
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
        return false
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
        return false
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
      isStaleListPending.value = false
      clearStaleListOnError = false
      commitSort(requestedSort)
      return true
    })
  } catch (error) {
    if (!fileListRequestGate.isCurrent(requestId)) {
      return
    }
    if (clearStaleListOnError) {
      fileList.value = []
      total.value = 0
    }
    isStaleListPending.value = false
    clearStaleListOnError = false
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

function loadFileListForContextSwitch(clearOnError = true) {
  prepareFileListForContextSwitch(clearOnError)
  loadFileList()
}

function loadFileListForPageChange() {
  prepareFileListForPageChange()
  loadFileList()
}

async function handleRefreshFileList() {
  closeOperationMenu()
  clearFileSelection()
  await loadFileList({ refresh: true })
}

function handleSortChange(value: BrowseSortValue) {
  cancelPendingRestore()
  chooseSort(value)
  pageStateStore.setPagination('file-manager', 1, pageState.pageSize)
  loadFileListForContextSwitch(false)
}

// 导航到指定路径
function navigateToPath(index: number) {
  if (index === pathItems.value.length - 1) {
    return
  }
  setPathItems(pathItems.value.slice(0, index + 1))
  pageStateStore.setPagination('file-manager', 1, pageState.pageSize)
  loadFileListForContextSwitch()
}

function openDirectory(row: FileSystemItem) {
  if (!row.is_directory || isStaleListPending.value) return
  setPathItems([...pathItems.value, row])
  pageStateStore.setPagination('file-manager', 1, pageState.pageSize)
  loadFileListForContextSwitch()
}

// 处理行双击事件（进入目录）
function handleRowDoubleClick(row: FileSystemItem) {
  openDirectory(row)
}

function handleMobileRowClick(row: FileSystemItem, _column: unknown, event?: Event) {
  if (isStaleListPending.value) return
  const target = event?.target instanceof Element ? event.target : null
  if (
    target?.closest(
      'button, a, input, textarea, select, label, .el-button, .el-checkbox, .el-switch, .el-select, .el-table__expand-icon',
    )
  ) {
    return
  }
  if (typeof window !== 'undefined' && window.getSelection?.()?.toString()) {
    return
  }
  fileTableRef.value?.toggleRowExpansion(row)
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
  if (isStaleListPending.value) return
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
      `对文件“${item.name}”执行 ${operationMap[operation]} 操作？`,
      operationMap[operation],
      {
        confirmButtonText: operationMap[operation],
        cancelButtonText: '取消',
        type: 'warning',
        closeOnClickModal: false,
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
  if (type === 'info' && !result.warnings.length) {
    ElMessage.info(result.message?.trim() || fallback)
    return
  }
  showOperationResult(result, fallback)
}

async function handleDeleteItem(item: FileSystemItem) {
  const mutationContext = captureDirectoryMutationContext()

  try {
    await ElMessageBox.confirm(
      `删除“${item.name}”？${item.is_directory ? '文件夹内的所有内容也将一并删除' : ''}`,
      item.is_directory ? '删除文件夹' : '删除文件',
      {
        confirmButtonText: '删除',
        cancelButtonText: '取消',
        type: 'warning',
        closeOnClickModal: false,
      },
    )

    if (!isDirectoryMutationCurrent(mutationContext)) {
      return
    }

    if (!mutationContext.accountId) {
      ElMessage.warning('请先选择网盘账号')
      return
    }

    const result = await deleteFile(http, {
      parent_id: mutationContext.parentId,
      file_id: item.id,
      account_id: mutationContext.accountId,
    })

    if (!isDirectoryMutationCurrent(mutationContext)) {
      return
    }

    showFileResult(result, '删除成功')
    await loadFileList({ refresh: true })
  } catch (error) {
    if (!isDirectoryMutationCurrent(mutationContext)) {
      return
    }

    if (!isMessageBoxCancelError(error)) {
      reportFileError(error, '删除失败')
    }
  }
}

async function handleRenameItem(item: FileSystemItem) {
  const mutationContext = captureDirectoryMutationContext()
  let result: SettingsSaveResult | undefined

  try {
    await ElMessageBox.prompt(`将“${item.name}”重命名为：`, '重命名', {
      confirmButtonText: '重命名',
      cancelButtonText: '取消',
      closeOnClickModal: false,
      inputValue: item.name,
      inputPattern: /\S+/,
      inputErrorMessage: '请输入新名称',
      beforeClose: async (action, instance, done) => {
        if (instance.confirmButtonLoading) return
        if (action !== 'confirm' || !isDirectoryMutationCurrent(mutationContext)) {
          done()
          return
        }
        if (!mutationContext.accountId) {
          ElMessage.warning('请先选择网盘账号')
          return
        }

        instance.confirmButtonLoading = true
        try {
          result = await renameFile(http, {
            parent_id: mutationContext.parentId,
            file_id: item.id,
            new_name: instance.inputValue.trim(),
            account_id: mutationContext.accountId,
          })
          // 提交期间被拦截的取消动作不能把已完成的写入变成取消结果。
          instance.action = 'confirm'
          done()
        } catch (error) {
          if (isDirectoryMutationCurrent(mutationContext)) {
            reportFileError(error, '重命名失败')
          } else {
            done()
          }
        } finally {
          instance.confirmButtonLoading = false
        }
      },
    })

    if (!result || !isDirectoryMutationCurrent(mutationContext)) {
      return
    }

    showFileResult(result, '重命名成功')
    await loadFileList({ refresh: true })
  } catch (error) {
    if (!isDirectoryMutationCurrent(mutationContext)) {
      return
    }

    if (!isMessageBoxCancelError(error)) {
      reportFileError(error, '重命名失败')
    }
  }
}

async function handleBatchDelete() {
  const items = selectedFileItems.value
  if (items.length === 0 || batchDeleteLoading.value || fileTargetLoading.value) {
    return
  }

  const mutationContext = captureDirectoryMutationContext()
  const folderCount = items.filter((item) => item.is_directory).length
  const confirmToken = ++batchDeleteConfirmationToken
  let submitted = false
  let operateToken: number | null = null

  try {
    batchDeleteConfirmationPending = true
    await ElMessageBox.confirm(
      `删除选中的 ${items.length} 项？${folderCount > 0 ? '所选文件夹内的所有内容也将一并删除' : ''}`,
      '批量删除',
      {
        confirmButtonText: '删除',
        cancelButtonText: '取消',
        type: 'warning',
        closeOnClickModal: false,
      },
    )
    const isCurrentConfirm = confirmToken === batchDeleteConfirmationToken
    if (isCurrentConfirm) {
      batchDeleteConfirmationPending = false
    }

    if (
      !isCurrentConfirm ||
      items !== selectedFileItems.value ||
      batchDeleteLoading.value ||
      fileTargetLoading.value ||
      !isDirectoryMutationCurrent(mutationContext)
    ) {
      return
    }

    if (!mutationContext.accountId) {
      ElMessage.warning('请先选择网盘账号')
      return
    }

    operateToken = ++batchDeleteToken
    batchDeleteLoading.value = true

    submitted = true
    const result = await deleteFiles(http, {
      parent_id: mutationContext.parentId,
      file_ids: items.map((item) => item.id),
      account_id: mutationContext.accountId,
    })

    if (!isDirectoryMutationCurrent(mutationContext)) {
      return
    }

    showFileResult(result, `已删除 ${items.length} 项`)
    clearFileSelection()
    if (operateToken === batchDeleteToken) {
      batchDeleteToken += 1
      batchDeleteLoading.value = false
    }
    await loadFileList({ refresh: true })
  } catch (error) {
    if (!isDirectoryMutationCurrent(mutationContext)) {
      return
    }

    if (!isMessageBoxCancelError(error)) {
      reportFileError(error, '批量删除失败')
      if (submitted) {
        clearFileSelection()
        if (operateToken === batchDeleteToken) {
          batchDeleteToken += 1
          batchDeleteLoading.value = false
        }
        await loadFileList({ refresh: true })
      }
    }
  } finally {
    if (confirmToken === batchDeleteConfirmationToken) {
      batchDeleteConfirmationPending = false
    }
    if (operateToken !== null && operateToken === batchDeleteToken) {
      batchDeleteLoading.value = false
    }
  }
}

// 单个和批量 STRM 生成共用目标目录弹窗；提交列表在打开时快照，
// 弹窗打开期间的选择变化不影响本次提交范围。
function openStrmTargetDialog(items: FileSystemItem[], isBatch = false) {
  if (!selectedAccountId.value) {
    ElMessage.warning('请先选择网盘账号')
    return
  }

  startFileOperation('strm')
  strmSourceItems.value = items
  isBatchStrmOperation.value = isBatch
  strmTargetDir.value = null
  showStrmTargetDialog.value = true
}

function openBatchStrmDialog() {
  if (selectedFileItems.value.length === 0 || batchDeleteLoading.value || fileTargetLoading.value) {
    return
  }

  openStrmTargetDialog([...selectedFileItems.value], true)
}

function openBatchTargetDialog(operation: BatchFileTargetOperation) {
  if (selectedFileItems.value.length === 0 || batchDeleteLoading.value || fileTargetLoading.value) {
    return
  }

  const account = getSelectedAccount()
  if (!selectedAccountId.value || !account?.source_type) {
    ElMessage.warning('请先选择网盘账号')
    return
  }

  const operationContext = startFileOperation('file-target')
  fileTargetOperation.value = operation
  fileTargetDir.value = null
  singleTargetItem.value = null
  fileTargetSourceType.value = operationContext.sourceType ?? ''
  fileTargetAccountId.value = operationContext.accountId ?? 0
  showFileTargetDialog.value = true
}

function openSingleTargetDialog(operation: BatchFileTargetOperation, item: FileSystemItem) {
  const account = getSelectedAccount()
  if (!selectedAccountId.value || !account?.source_type) {
    ElMessage.warning('请先选择网盘账号')
    return
  }

  const operationContext = startFileOperation('file-target')
  fileTargetOperation.value = operation
  fileTargetDir.value = null
  singleTargetItem.value = item
  fileTargetSourceType.value = operationContext.sourceType ?? ''
  fileTargetAccountId.value = operationContext.accountId ?? 0
  showFileTargetDialog.value = true
}

async function confirmFileRootTargetOperation() {
  if (
    fileTargetLoading.value ||
    !isCurrentFileOperation(fileOperationContext.active.value, 'file-target')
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
  if (fileTargetLoading.value) {
    return
  }

  const operation = fileTargetOperation.value
  const targetDir = fileTargetDir.value
  if (!operation || !targetDir) {
    ElMessage.warning('请选择目标目录')
    return
  }

  const operationContext = fileOperationContext.active.value
  if (!isCurrentFileOperation(operationContext, 'file-target')) {
    resetFileTargetDialog()
    return
  }

  if (!operationContext.accountId) {
    ElMessage.warning('请先选择网盘账号')
    return
  }

  const isSingleOperation = singleTargetItem.value !== null
  const items = isSingleOperation ? [singleTargetItem.value!] : selectedFileItems.value
  const operateToken = ++fileTargetToken
  try {
    fileTargetLoading.value = true

    const payload = {
      parent_id: operationContext.parentId,
      file_ids: items.map((item) => item.id),
      target_parent_id: targetDir.id,
      account_id: operationContext.accountId,
    }
    const result =
      operation === 'move' ? await moveFiles(http, payload) : await copyFiles(http, payload)

    if (!isCurrentFileOperation(operationContext, 'file-target')) {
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
    if (operateToken === fileTargetToken) {
      fileTargetToken += 1
      fileTargetLoading.value = false
    }
    if (!isSingleOperation) {
      clearFileSelection()
    }
    await loadFileList({ refresh: true })
  } catch (error) {
    if (!isCurrentFileOperation(operationContext, 'file-target')) {
      return
    }

    reportFileError(error, operation === 'move' ? '移动失败' : '复制失败')
    resetFileTargetDialog()
    if (operateToken === fileTargetToken) {
      fileTargetToken += 1
      fileTargetLoading.value = false
    }
    clearFileSelection()
    await loadFileList({ refresh: true })
  } finally {
    if (operateToken === fileTargetToken) {
      fileTargetLoading.value = false
    }
  }
}

function openCreateDialog() {
  const account = getSelectedAccount()
  if (!selectedAccountId.value || !account?.source_type) {
    ElMessage.warning('请先选择网盘账号')
    return
  }

  startFileOperation('create-dir')
  createDirName.value = ''
  showCreateDialog.value = true
}

async function handleCreateDirectory() {
  if (createLoading.value || !createDialogRef.value) return

  const operationContext = fileOperationContext.active.value
  if (!isCurrentFileOperation(operationContext, 'create-dir')) {
    resetCreateDirectoryDialog()
    return
  }

  if (!operationContext.accountId || !operationContext.sourceType) {
    ElMessage.warning('请先选择网盘账号')
    return
  }

  createLoading.value = true
  try {
    const validated = await createDialogRef.value.validate()
    if (!validated) return

    if (!isCurrentFileOperation(operationContext, 'create-dir')) {
      return
    }

    const result = await createDirectory(http, {
      parent_id: operationContext.parentId,
      parent_path: operationContext.parentPath,
      name: createDirName.value.trim(),
      source_type: operationContext.sourceType,
      account_id: operationContext.accountId,
    })

    if (!isCurrentFileOperation(operationContext, 'create-dir')) {
      return
    }

    showFileResult(result, '创建文件夹成功')
    resetCreateDirectoryDialog()
    await loadFileList({ refresh: true })
  } catch (error) {
    if (!isCurrentFileOperation(operationContext, 'create-dir')) {
      return
    }

    reportFileError(error, '创建文件夹失败')
  } finally {
    if (isCurrentFileOperation(operationContext, 'create-dir')) {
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

  const operationContext = fileOperationContext.active.value
  if (!isCurrentFileOperation(operationContext, 'strm')) {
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
      if (!isCurrentFileOperation(operationContext, 'strm')) {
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
        if (!isCurrentFileOperation(operationContext, 'strm')) {
          return
        }
        firstError ??= error
      }
    }

    if (!isCurrentFileOperation(operationContext, 'strm')) {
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
    if (isCurrentFileOperation(operationContext, 'strm')) {
      strmGenerateLoading.value = false
    }
  }
}

async function activateFileManagerPage() {
  if (isPageActive) {
    return
  }
  isPageActive = true
  syncBatchEscapeListener()
  directoryContextId = directoryMutationGate.next()
  const loaded = await loadAccountList()
  if (!isPageActive) {
    return
  }
  if (!loaded || !selectedAccountId.value || !selectedAccount.value?.source_type) {
    cancelPendingRestore()
    return
  }
  await loadFileList()
}

function deactivateFileManagerPage() {
  isPageActive = false
  syncBatchEscapeListener()
  pendingFileListRefresh.value = null
  isStaleListPending.value = false
  clearStaleListOnError = false
  fileListAbortController?.abort()
  invalidateDirectoryContext()
  clearFileSelection()
}

// 页面生命周期
onMounted(activateFileManagerPage)

onActivated(activateFileManagerPage)

onDeactivated(deactivateFileManagerPage)

onBeforeUnmount(() => {
  isPageActive = false
  syncBatchEscapeListener()
  invalidateDirectoryContext()
})

onUnmounted(deactivateFileManagerPage)
</script>

<style scoped>
.file-item-cell {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.file-item-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 30px;
  height: 30px;
  border-radius: 9px;
  flex-shrink: 0;
  background: var(--qms-brand-soft);
  color: var(--qms-brand);
}

.file-item-icon.is-directory {
  background: var(--qms-warning-soft);
  color: var(--qms-warning);
}

.file-directory-link {
  min-width: 0;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--qms-text-primary);
  font: inherit;
  font-weight: 500;
  text-align: left;
  cursor: pointer;
  overflow-wrap: anywhere;
  word-break: break-word;
  transition:
    color var(--qms-duration-fast) var(--qms-ease-out),
    transform var(--qms-duration-instant) var(--qms-ease-out);
}

.file-item-name {
  min-width: 0;
  overflow-wrap: anywhere;
  word-break: break-word;
}

@media (hover: hover) {
  .file-directory-link:hover {
    color: var(--qms-brand);
  }
}

.file-directory-link:focus-visible {
  outline: 2px solid var(--qms-brand);
  outline-offset: -2px;
  border-radius: var(--qms-radius-xs, 4px);
}

.file-manager-batch-toggle {
  min-width: 74px;
}

.file-manager-mobile-table :deep(.el-table__row) {
  cursor: pointer;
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
  container-type: inline-size;
  container-name: file-manager;
}

.file-manager-layout {
  display: flex;
  width: 100%;
  min-height: calc(100vh - 240px);
  min-height: calc(100dvh - 240px);
}

.file-manager-table-stage {
  position: relative;
}

.file-manager-table-stage > .qms-refresh-bar {
  position: absolute;
  top: 0;
  left: 0;
  right: 0;
  z-index: 2;
}

.qms-table :deep(tr.file-row-menu-active > td.el-table__cell) {
  background-color: var(--qms-bg-active);
}

.file-content {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  background: var(--qms-bg-surface);
  padding: 0;
}

.file-manager-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 12px;
  padding: 12px 18px;
  margin-bottom: 0;
  border-bottom: 1px solid var(--qms-hairline);
}

.file-manager-breadcrumb {
  flex: 1 1 160px;
  max-width: 100%;
  min-width: min(160px, 100%);
  white-space: normal;
  overflow-wrap: anywhere;
}

.file-manager-breadcrumb :deep(.el-breadcrumb__item) {
  max-width: 100%;
  min-width: 0;
  white-space: normal;
  overflow-wrap: anywhere;
}

.file-manager-breadcrumb :deep(.el-breadcrumb__inner) {
  max-width: 100%;
  min-width: 0;
  white-space: normal;
  overflow-wrap: anywhere;
}

.file-manager-breadcrumb :deep(.el-breadcrumb__separator) {
  color: var(--qms-text-muted);
  margin: 0 6px;
}

.file-manager-breadcrumb-btn {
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

.file-manager-breadcrumb-btn:hover {
  color: var(--qms-brand-hover);
  text-decoration: underline;
}

.file-manager-breadcrumb-btn.is-current {
  color: var(--qms-text-primary);
  font-weight: 600;
  cursor: default;
}

.file-manager-breadcrumb-btn.is-current:hover {
  color: var(--qms-text-primary);
  text-decoration: none;
}

.file-manager-breadcrumb-btn:focus-visible {
  outline: 2px solid var(--qms-brand);
  outline-offset: 1px;
}

.file-manager-toolbar-actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  flex-wrap: wrap;
  gap: 8px;
}

.file-manager-sort-slot {
  display: flex;
  align-items: center;
  min-width: 0;
}

.file-manager-primary-actions {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.file-manager-primary-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.toolbar-divider {
  width: 1px;
  height: 16px;
  background: var(--qms-hairline);
  flex-shrink: 0;
}

.el-button.file-operation-trigger {
  --el-button-bg-color: var(--qms-bg-grouped);
  --el-button-border-color: transparent;
  --el-button-text-color: var(--qms-text-primary);
  --el-button-hover-bg-color: var(--qms-bg-track);
  --el-button-hover-border-color: transparent;
  --el-button-hover-text-color: var(--qms-text-primary);
  --el-button-active-bg-color: var(--qms-bg-hover);
  --el-button-active-border-color: transparent;
  --el-button-active-text-color: var(--qms-text-primary);
}

.file-operation-trigger-arrow {
  transition: transform var(--qms-duration-fast) var(--qms-ease-out);
}

.file-operation-trigger.is-menu-open .file-operation-trigger-arrow {
  transform: rotate(180deg);
}

.file-manager-parent-directory {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  min-height: 42px;
  padding: 8px 18px;
  border: 0;
  border-bottom: 1px solid var(--qms-hairline);
  background: var(--qms-bg-subtle);
  color: var(--qms-brand);
  font: inherit;
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 500;
  text-align: left;
  cursor: pointer;
  transition:
    background-color var(--qms-duration-fast) var(--qms-ease-out),
    color var(--qms-duration-fast) var(--qms-ease-out);
}

.file-manager-pagination {
  padding: 12px 18px;
  border-top: 1px solid var(--qms-hairline);
}

.file-manager-pagination :deep(.responsive-pagination) {
  margin-top: 0;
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

.no-account-selected {
  display: flex;
  align-items: center;
  justify-content: center;
  height: 100%;
  min-height: 360px;
}

@container file-manager (max-width: 960px) {
  .toolbar-divider {
    display: none;
  }
}

@media (max-width: 768px) {
  .file-manager-layout {
    flex-direction: column;
    min-height: auto;
  }

  .file-manager-toolbar {
    align-items: flex-start;
    flex-direction: column;
    flex-wrap: nowrap;
    gap: 8px;
    padding: 10px 12px;
  }

  .file-manager-breadcrumb {
    flex: 0 0 auto;
    width: 100%;
    min-width: 0;
    font-size: var(--qms-font-size-sub, 12.5px);
  }

  .file-manager-parent-directory {
    min-height: 38px;
    padding: 8px 12px;
  }

  .file-manager-pagination {
    padding: 10px 12px;
  }

  .file-manager-toolbar-actions {
    flex-direction: column;
    align-items: stretch;
    justify-content: flex-start;
    width: 100%;
  }

  .file-manager-primary-actions {
    display: flex;
    width: 100%;
    gap: 6px;
  }

  .file-manager-primary-actions :deep(.el-button.file-manager-create-btn) {
    margin-left: auto;
  }

  .file-manager-sort-slot {
    width: 100%;
    padding-top: 8px;
    border-top: 1px solid var(--qms-hairline);
  }
}
</style>
