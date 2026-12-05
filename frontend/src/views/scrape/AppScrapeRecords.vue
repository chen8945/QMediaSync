<template>
  <div class="scrape-records-container" ref="pageContainerRef">
    <div class="header-section">
      <PageHeader class="scrape-records-page-header">
        <template #actions>
          <div class="global-action-buttons">
            <el-tooltip
              content="将同一部电视剧的所有集合并为一条记录，方便查看"
              placement="top"
              popper-class="qms-contained-tooltip"
            >
              <el-button
                :size="isMobileView ? 'small' : 'default'"
                :type="isMerged ? 'primary' : undefined"
                :plain="isMerged"
                @click="toggleMergeEpisodes"
              >
                {{ isMerged ? '显示电视剧集' : '合并电视剧集' }}
              </el-button>
            </el-tooltip>
            <InlineConfirmPopover
              title="确认清除所有刮削失败记录？"
              description="将清除全部刮削失败的记录，对应文件会在下次扫描时重新识别和刮削。"
              confirm-text="确定清除"
              confirm-type="danger"
              :disabled="hasActiveBatchMutation"
              :loading="clearingFailed"
              @confirm="handleDeleteFailedRecords"
            >
              <template #reference>
                <span class="action-trigger-wrap">
                  <el-button
                    :size="isMobileView ? 'small' : 'default'"
                    :loading="clearingFailed"
                    :disabled="hasActiveBatchMutation"
                  >
                    清除失败记录
                  </el-button>
                </span>
              </template>
            </InlineConfirmPopover>
            <el-tooltip content="删除所有刮削记录，慎用！" placement="top">
              <el-button
                type="danger"
                plain
                :size="isMobileView ? 'small' : 'default'"
                :loading="truncatingAll"
                :disabled="hasActiveBatchMutation"
                @click="handleTruncateAll"
              >
                清空记录
              </el-button>
            </el-tooltip>
          </div>
        </template>
      </PageHeader>

      <div class="search-filter-section qms-card-sm">
        <div class="status-filter-bar">
          <el-segmented
            v-model="statusFilter"
            :options="scrapeStatusOptions"
            :size="isMobileView ? 'small' : 'default'"
            aria-label="按状态筛选"
            class="status-filter-segmented"
            @change="handleStatusFilterChange"
          />
        </div>
        <div class="search-filter-controls">
          <el-input
            v-model="nameFilter"
            aria-label="按文件名模糊搜索"
            placeholder="按文件名模糊搜索"
            class="filter-input"
            @keyup.enter="applyFilter"
          />
          <el-select v-model="typeFilter" placeholder="筛选类型" class="filter-select-small">
            <el-option label="全部" value=""></el-option>
            <el-option label="电影" value="movie"></el-option>
            <el-option label="电视剧" value="tvshow"></el-option>
            <el-option label="其他" value="other"></el-option>
          </el-select>
          <el-button type="primary" @click="applyFilter">筛选</el-button>
          <el-button @click="resetFilter">重置</el-button>
        </div>
      </div>

      <div
        v-if="selectedRecords.length > 0"
        class="scrape-batch-bar"
        role="region"
        aria-label="刮削记录批量操作栏"
      >
        <div class="selected-count qms-tabular">已选择 {{ selectedRecords.length }} 条记录</div>
        <div class="action-buttons">
          <el-tooltip
            content="将所选识别错误记录导出为文件，方便反馈问题"
            placement="top"
            popper-class="qms-contained-tooltip"
            :popper-options="{ strategy: 'fixed' }"
            :append-to="pageContainerRef ?? undefined"
          >
            <el-button size="small" @click="handleExportErrors">导出识别错误</el-button>
          </el-tooltip>
          <InlineConfirmPopover
            :title="`确认重新整理选中的 ${selectedRecords.length} 条记录？`"
            description="所选记录会被标记为待整理，并在下次整理时重试。"
            confirm-text="确定"
            confirm-type="warning"
            :disabled="hasActiveBatchMutation"
            :loading="renamingSelected"
            @confirm="handleRename"
          >
            <template #reference="{ open }">
              <span class="action-trigger-wrap">
                <el-tooltip
                  :disabled="open"
                  content="请选择整理失败的记录；所选记录会被标记为待整理，并在下次整理时重试。"
                  placement="top"
                  popper-class="qms-contained-tooltip"
                  :popper-options="{ strategy: 'fixed' }"
                  :append-to="pageContainerRef ?? undefined"
                >
                  <el-button
                    size="small"
                    :disabled="hasActiveBatchMutation"
                    :loading="renamingSelected"
                    >重新整理所选</el-button
                  >
                </el-tooltip>
              </span>
            </template>
          </InlineConfirmPopover>
          <InlineConfirmPopover
            :title="`确认删除选中的 ${selectedRecords.length} 条记录？`"
            description="删除后对应文件会在下次扫描时重新识别和刮削。"
            confirm-text="确定删除"
            confirm-type="danger"
            :disabled="hasActiveBatchMutation"
            :loading="deletingSelected"
            @confirm="handleDeleteSelectedRecords"
          >
            <template #reference="{ open }">
              <span class="action-trigger-wrap">
                <el-tooltip
                  :disabled="open"
                  content="删除刮削记录后，对应文件会在下次扫描时重新识别和刮削。"
                  placement="top"
                  popper-class="qms-contained-tooltip"
                  :popper-options="{ strategy: 'fixed' }"
                  :append-to="pageContainerRef ?? undefined"
                >
                  <el-button
                    class="qms-btn-tinted-danger"
                    size="small"
                    :disabled="hasActiveBatchMutation"
                    :loading="deletingSelected"
                    >删除所选记录</el-button
                  >
                </el-tooltip>
              </span>
            </template>
          </InlineConfirmPopover>
        </div>
      </div>
    </div>

    <div class="table-section">
      <div class="table-container">
        <ResponsiveRecordTable
          ref="recordTableRef"
          class="scrape-record-table"
          :rows="records"
          :columns="scrapeRecordColumns"
          :actions="scrapeRecordActions"
          :row-key="getScrapeRecordRowKey"
          :loading="initialLoading || queryLoading"
          :is-mobile="isMobileView"
          :expanded-row-keys="pageState.expandedRowKeys"
          show-all-details
          :detail-copyable-keys="scrapeDetailCopyableKeys"
          show-selection
          @selection-change="handleSelectionChange"
          @expand-change="handleExpandChange"
          @action="handleScrapeRecordAction"
        >
          <template #cell-path_is_scraping="{ row }">
            <span class="info-value" v-if="row.path_is_scraping">
              <el-icon class="is-loading">
                <Loading />
              </el-icon>
              <el-text type="primary">刮削中…</el-text>
            </span>
            <span class="info-value" v-else>
              <el-text type="info" size="small">未执行</el-text>
            </span>
          </template>
          <template #cell-status="{ row }">
            <div class="scrape-status-cell">
              <el-tag
                :type="getStatusTagType(row.status)"
                class="scrape-status-tag"
                @mouseenter="showStatusTooltip($event, row.status)"
                @mouseleave="hideStatusTooltip($event)"
              >
                {{ getStatusName(row.status) }}
              </el-tag>
            </div>
          </template>
          <template #cell-type="{ row }">
            <el-tag :type="getTypeTagType(row.type)">
              {{ getTypeName(row.type) }}
            </el-tag>
          </template>
          <template #cell-source_type="{ row }">
            <el-tag :type="getSourceTypeTagType(row.source_type)">
              {{ getSourceTypeName(row.source_type) }}
            </el-tag>
          </template>
          <template #cell-path="{ row }">
            <div
              class="scrape-path-cell"
              @mouseenter="showPathTooltip($event, row)"
              @mouseleave="hidePathTooltip($event)"
            >
              <div class="scrape-path-line scrape-path-line--source qms-mono">
                {{ row.source_full_path || '-' }}
              </div>
              <div class="scrape-path-line scrape-path-line--dest">
                <el-tag size="small" :type="getRenameTypeTagType(row.rename_type)">
                  {{ getRenameTypeName(row.rename_type) }}
                </el-tag>
                <span class="scrape-path-arrow" aria-hidden="true">→</span>
                <span class="scrape-path-dest-text qms-mono">{{ row.dest_full_path || '-' }}</span>
              </div>
            </div>
          </template>
        </ResponsiveRecordTable>

        <!-- 页面级单例虚拟触发 Tooltip，避免 500 行表格每行挂载独立 Popper 实例。 -->
        <el-tooltip
          :visible="Boolean(activeStatusTooltip)"
          :virtual-ref="activeStatusTooltip?.trigger"
          virtual-triggering
          :persistent="false"
          :enterable="false"
          :content="activeStatusTooltip?.content ?? ''"
          placement="top"
          popper-class="qms-contained-tooltip"
          :popper-options="{ strategy: 'fixed' }"
          :append-to="pageContainerRef ?? undefined"
        />
        <el-tooltip
          v-for="(row, index) in activePathTooltipRows"
          :key="index"
          :visible="true"
          :virtual-ref="activePathTooltipTrigger ?? undefined"
          virtual-triggering
          :persistent="false"
          :enterable="false"
          :content="getPathTooltip(row)"
          placement="top"
          popper-class="qms-contained-tooltip"
          :popper-options="{ strategy: 'fixed' }"
          :append-to="pageContainerRef ?? undefined"
        />

        <ResponsivePagination
          v-model:current-page="currentPage"
          v-model:page-size="pageSize"
          :page-sizes="[20, 100, 200, 500]"
          :total="total"
          :is-mobile="isMobileView"
          @size-change="handleSizeChange"
          @current-change="handleCurrentChange"
        />
      </div>
    </div>

    <!-- 详情对话框 -->
    <ScrapeRecordDetailDialog
      v-model:visible="showDetailDialog"
      :record="selectedRecord"
      :type-label="selectedRecord ? getTypeName(selectedRecord.type) : ''"
      :status-label="selectedRecord ? getStatusName(selectedRecord.status) : ''"
    />

    <!-- 重新识别对话框 -->
    <ScrapeReScrapeDialog
      :visible="showReScrapeDialog"
      v-model:form="reScrapeForm"
      v-model:search-mode="searchMode"
      :search-results="searchResults"
      :search-loading="searchLoading"
      :reidentifying="reidentifying"
      :has-searched="hasSearched"
      :before-close="handleReScrapeDialogBeforeClose"
      @update:visible="handleReScrapeDialogVisibleUpdate"
      @search-mode-change="handleSearchModeChange"
      @search="searchTmdb"
      @select-result="selectSearchResult"
      @cancel="closeReScrapeDialog"
    />

    <!-- 回滚对话框 -->
    <ScrapeRollbackDialog
      v-model:visible="showRollbackDialog"
      :before-close="handleRollbackDialogBeforeClose"
      @cancel="invalidateRecordActionContext"
      @confirm="openRollbackReScrapeDialog"
    />
  </div>
</template>

<script setup lang="ts">
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import ResponsiveRecordTable from '@/components/records/ResponsiveRecordTable.vue'
import ScrapeRecordDetailDialog from '@/components/scrape/ScrapeRecordDetailDialog.vue'
import ScrapeReScrapeDialog, {
  type ReScrapeFormState,
  type ReScrapeSearchMode,
  type SelectableTmdbSearchResult,
} from '@/components/scrape/ScrapeReScrapeDialog.vue'
import ScrapeRollbackDialog from '@/components/scrape/ScrapeRollbackDialog.vue'
import {
  clearFailedScrapeRecords,
  deleteScrapeRecords,
  fetchScrapeRecords,
  finishScrapeRecord,
  getScrapeRecordsExportUrl,
  reidentifyScrapeRecord,
  renameFailedScrapeRecords,
  scrapeRecordErrorOptions,
  searchScrapeTmdb,
  truncateScrapeRecords,
  type ScrapeRecord,
  type ScrapeRecordsQuery,
  type TmdbSearchQuery,
} from '@/api/scrapeRecords'
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useBackgroundRefresh } from '@/composables/useBackgroundRefresh'
import { useDeviceType } from '@/composables/useDeviceType'
import { useHttpClient } from '@/http/client'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { mergeStableList, retainExistingKeys } from '@/composables/useStableList'
import { usePageScrollRestore } from '@/composables/usePageScrollRestore'
import { useRealtimeEvent } from '@/composables/useRealtimeEvents'
import { usePageStateStore } from '@/stores/pageState'
import type { RecordAction, RecordActionPayload, RecordColumn } from '@/types/recordTable'
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'
import { formatDateTime } from '@/utils/timeUtils'
import { showOperationResult as notifyOperationResult } from '@/utils/operationFeedback'
import {
  computed,
  onActivated,
  onDeactivated,
  onMounted,
  onUnmounted,
  ref,
  shallowRef,
  useTemplateRef,
} from 'vue'
import { Finished, Loading, Refresh, View } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'

const http = useHttpClient()
const showOperationResult = (
  result: Parameters<typeof notifyOperationResult>[0],
  fallbackMessage: string,
) => notifyOperationResult(result, fallbackMessage, { includeFallbackWithWarnings: false })

interface RecordActionContextSnapshot {
  recordId: number
  contextVersion: number
}

interface ScrapeRecordsMutationContextSnapshot {
  contextVersion: number
}

type DialogCloseDone = () => void

// 状态变量
const pageStateStore = usePageStateStore()
const pageState = pageStateStore.getPageState('scrape-records', {
  currentPage: 1,
  pageSize: 20,
  filters: {
    status: '',
    type: '',
    name: '',
  },
})
const { hasLoaded, initialLoading, isRefreshing, runRefresh } = useBackgroundRefresh()
const pageContainerRef = useTemplateRef<HTMLElement>('pageContainerRef')
const recordTableRef = useTemplateRef<{ clearSelection?: () => void }>('recordTableRef')
const activeStatusTooltip = shallowRef<{ trigger: HTMLElement; content: string } | null>(null)
const activePathTooltipTrigger = shallowRef<HTMLElement | null>(null)
const activePathTooltipRows = shallowRef<ScrapeRecord[]>([])

const clearCellTooltips = () => {
  activeStatusTooltip.value = null
  activePathTooltipTrigger.value = null
  activePathTooltipRows.value = []
}

const showStatusTooltip = (event: MouseEvent, status: string) => {
  const trigger = event.currentTarget as HTMLElement | null
  if (!trigger) return
  activePathTooltipTrigger.value = null
  activePathTooltipRows.value = []
  activeStatusTooltip.value = { trigger, content: getStatusTooltip(status) }
}

const hideStatusTooltip = (event: MouseEvent) => {
  if (activeStatusTooltip.value?.trigger === event.currentTarget) {
    activeStatusTooltip.value = null
  }
}

const showPathTooltip = (event: MouseEvent, row: ScrapeRecord) => {
  const trigger = event.currentTarget as HTMLElement | null
  if (!trigger) return
  activeStatusTooltip.value = null
  activePathTooltipTrigger.value = trigger
  activePathTooltipRows.value = [row]
}

const hidePathTooltip = (event: MouseEvent) => {
  if (activePathTooltipTrigger.value === event.currentTarget) {
    activePathTooltipTrigger.value = null
    activePathTooltipRows.value = []
  }
}
const getPageScrollContainer = () =>
  pageContainerRef.value?.closest<HTMLElement>('.main-content') ?? pageContainerRef.value
const { cancelPendingRestore } = usePageScrollRestore({
  pageKey: 'scrape-records',
  getScrollContainer: getPageScrollContainer,
  isReady: () => hasLoaded.value,
})
const records = ref<ScrapeRecord[]>([])
const originalRecords = ref<ScrapeRecord[]>([])
const isMerged = ref(false)
const selectedRecords = ref<ScrapeRecord[]>([])
const queryLoading = ref(false)
const deletingSelected = ref(false)
const renamingSelected = ref(false)
const clearingFailed = ref(false)
const truncatingAll = ref(false)
const { isMobile: isMobileView } = useDeviceType()
const scrapeStatusOptions = [
  { label: '全部', value: '' },
  { label: '未刮削', value: 'scanned' },
  { label: '刮削中', value: 'scraping' },
  { label: '已刮削', value: 'scraped' },
  { label: '刮削失败', value: 'scrape_failed' },
  { label: '整理中', value: 'renaming' },
  { label: '已整理', value: 'renamed' },
  { label: '整理失败', value: 'rename_failed' },
]

const statusFilter = computed({
  get: () => String(pageState.filters.status ?? ''),
  set: (value) => pageStateStore.setFilter('scrape-records', 'status', value),
})
const typeFilter = computed({
  get: () => String(pageState.filters.type ?? ''),
  set: (value) => pageStateStore.setFilter('scrape-records', 'type', value),
})
const nameFilter = computed({
  get: () => String(pageState.filters.name ?? ''),
  set: (value) => pageStateStore.setFilter('scrape-records', 'name', value),
})
const showDetailDialog = ref(false)
const selectedRecord = ref<ScrapeRecord | null>(null)
const showRollbackDialog = ref(false)
const recordActionContextVersion = ref(0)
const activeRecordActionContext = ref<RecordActionContextSnapshot | null>(null)
const scrapeRecordsMutationContextVersion = ref(0)
const activeScrapeRecordsMutationContext = ref<ScrapeRecordsMutationContextSnapshot | null>(null)
const hasActiveBatchMutation = computed(
  () =>
    activeScrapeRecordsMutationContext.value !== null ||
    deletingSelected.value ||
    renamingSelected.value ||
    clearingFailed.value ||
    truncatingAll.value,
)
const pendingScrapeRecordsRefresh = ref(false)
let isPageActive = false
const scrapeRecordsRequestGate = createActiveRequestGate(() => isPageActive)

// 分页相关
const currentPage = computed({
  get: () => pageState.currentPage,
  set: (value) => pageStateStore.setPagination('scrape-records', value, pageState.pageSize),
})
const pageSize = computed({
  get: () => pageState.pageSize,
  set: (value) => pageStateStore.setPagination('scrape-records', pageState.currentPage, value),
})
const total = ref(0)

function createDefaultReScrapeForm(): ReScrapeFormState {
  return {
    type: '',
    id: 0,
    name: '',
    year: '',
    tmdb_id: '',
    originalFileName: '',
    season: -1,
    episode: -1,
    status: '',
  }
}

function createRecordActionContextSnapshot(record: ScrapeRecord): RecordActionContextSnapshot {
  return {
    recordId: record.id,
    contextVersion: recordActionContextVersion.value,
  }
}

function startRecordActionContext(record: ScrapeRecord): RecordActionContextSnapshot {
  invalidateRecordActionContext()
  const snapshot = createRecordActionContextSnapshot(record)
  activeRecordActionContext.value = snapshot
  return snapshot
}

function isRecordActionContextCurrent(
  snapshot: RecordActionContextSnapshot | null,
  recordId?: number,
  options?: { allowMissingRecord?: boolean },
): snapshot is RecordActionContextSnapshot {
  const activeSnapshot = activeRecordActionContext.value

  return (
    isPageActive &&
    !!snapshot &&
    !!activeSnapshot &&
    activeSnapshot.recordId === snapshot.recordId &&
    activeSnapshot.contextVersion === snapshot.contextVersion &&
    snapshot.contextVersion === recordActionContextVersion.value &&
    (recordId === undefined || snapshot.recordId === recordId) &&
    (options?.allowMissingRecord || records.value.some((record) => record.id === snapshot.recordId))
  )
}

function resetRecordActionState() {
  showDetailDialog.value = false
  selectedRecord.value = null
  showReScrapeDialog.value = false
  showRollbackDialog.value = false
  activeRecordActionContext.value = null
  reScrapeForm.value = createDefaultReScrapeForm()
  searchResults.value = []
  searchLoading.value = false
  reidentifying.value = false
  hasSearched.value = false
  searchMode.value = 'name'
}

function invalidateRecordActionContext() {
  recordActionContextVersion.value += 1
  resetRecordActionState()
}

function invalidateScrapeRecordsMutationContext() {
  scrapeRecordsMutationContextVersion.value += 1
  activeScrapeRecordsMutationContext.value = null
  deletingSelected.value = false
  renamingSelected.value = false
  clearingFailed.value = false
  truncatingAll.value = false
}

function startScrapeRecordsMutationContext(): ScrapeRecordsMutationContextSnapshot {
  invalidateScrapeRecordsMutationContext()
  const snapshot = {
    contextVersion: scrapeRecordsMutationContextVersion.value,
  }
  activeScrapeRecordsMutationContext.value = snapshot
  return snapshot
}

function isScrapeRecordsMutationContextCurrent(
  snapshot: ScrapeRecordsMutationContextSnapshot | null,
): snapshot is ScrapeRecordsMutationContextSnapshot {
  return (
    isPageActive &&
    !!snapshot &&
    !!activeScrapeRecordsMutationContext.value &&
    activeScrapeRecordsMutationContext.value.contextVersion === snapshot.contextVersion &&
    snapshot.contextVersion === scrapeRecordsMutationContextVersion.value
  )
}

function finishScrapeRecordsMutationContext(snapshot: ScrapeRecordsMutationContextSnapshot) {
  if (isScrapeRecordsMutationContextCurrent(snapshot)) {
    activeScrapeRecordsMutationContext.value = null
  }
}

const handleExpandChange = (row: ScrapeRecord, expandedRows: ScrapeRecord[]) => {
  pageStateStore.setExpandedRowKeys(
    'scrape-records',
    expandedRows.map((item) => String(item.id)),
  )
}

const getScrapeRecordRowKey = (row: ScrapeRecord) => row.id

function canReScrape(row: ScrapeRecord) {
  return (
    (row.type === 'movie' &&
      (row.status === 'scrape_failed' || row.status === 'scanned' || row.status === 'renamed')) ||
    (row.type === 'tvshow' && row.status === 'scrape_failed')
  )
}

function canMarkAsFinished(row: ScrapeRecord) {
  return row.status === 'renaming' || row.status === 'scraped'
}

const scrapeDetailCopyableKeys = ['path', 'failed_reason']

const scrapeRecordColumns: RecordColumn<ScrapeRecord>[] = [
  { key: 'path_is_scraping', label: '运行状态', priority: 'primary', width: 96, align: 'center' },
  {
    key: 'status',
    label: '文件状态',
    priority: 'primary',
    width: 132,
    align: 'center',
    showOverflowTooltip: false,
    detailField: {
      key: 'status',
      label: '文件状态',
      value: (row) => getStatusName(row.status),
    },
  },
  { key: 'type', label: '类型', priority: 'secondary', width: 88, align: 'center' },
  { key: 'source_type', label: '来源', priority: 'secondary', width: 88, align: 'center' },
  {
    key: 'path',
    label: '文件路径',
    priority: 'primary',
    minWidth: 320,
    showOverflowTooltip: false,
    detailField: {
      key: 'path',
      label: '文件路径',
      value: (row) => row.path,
      span: 2,
      isLongText: true,
    },
  },
  {
    key: 'media_name',
    label: '识别名称',
    priority: 'detail',
    detailField: {
      key: 'media_name',
      label: '识别名称',
      value: (row) => row.media_name || '-',
      span: 2,
      isLongText: true,
    },
  },
  {
    key: 'original_name',
    label: '原始名称',
    priority: 'detail',
    detailField: {
      key: 'original_name',
      label: '原始名称',
      value: (row) => row.original_name || '-',
      span: 2,
      isLongText: true,
    },
  },
  {
    key: 'tmdb_id',
    label: 'TMDB ID',
    priority: 'detail',
    detailField: { key: 'tmdb_id', label: 'TMDB ID', value: (row) => row.tmdb_id || '-' },
  },
  {
    key: 'year',
    label: '年份',
    priority: 'detail',
    detailField: { key: 'year', label: '年份', value: (row) => row.year || '-' },
  },
  {
    key: 'times',
    label: '时间',
    priority: 'detail',
    detailField: {
      key: 'times',
      label: '时间',
      value: (row) =>
        `创建 ${formatDateTime(row.created_at)}，刮削 ${formatDateTime(row.scraped_at)}，整理 ${formatDateTime(row.renamed_at)}`,
      span: 2,
    },
  },
  {
    key: 'failed_reason',
    label: '失败原因',
    priority: 'detail',
    detailField: {
      key: 'failed_reason',
      label: '失败原因',
      value: (row) => row.failed_reason || '-',
      span: 2,
      isLongText: true,
    },
  },
]

const scrapeRecordActions: RecordAction<ScrapeRecord>[] = [
  { key: 'detail', label: '详情', type: 'primary', icon: View },
  {
    key: 'rescrape',
    label: '重新识别',
    type: 'warning',
    icon: Refresh,
    visible: canReScrape,
  },
  {
    key: 'mark-finished',
    label: '标记已整理',
    type: 'success',
    icon: Finished,
    visible: canMarkAsFinished,
  },
]

const handleScrapeRecordAction = ({ actionKey, row }: RecordActionPayload<ScrapeRecord>) => {
  if (actionKey === 'detail') {
    handleDetail(row)
    return
  }
  if (actionKey === 'rescrape') {
    reScrape(row)
    return
  }
  if (actionKey === 'mark-finished') {
    void markAsFinished(row)
  }
}

function cloneScrapeRecords(rows: ScrapeRecord[]): ScrapeRecord[] {
  return rows.map((item: ScrapeRecord) => ({ ...item }))
}

function mergeEpisodeRecords(sourceRecords: ScrapeRecord[]): ScrapeRecord[] {
  const mergedMap = new Map<string, ScrapeRecord>()

  sourceRecords.forEach((record) => {
    if (record.type === 'tvshow' && record.tmdb_id && record.season_number) {
      const key = `${record.tmdb_id}-${record.season_number}`
      if (!mergedMap.has(key)) {
        mergedMap.set(key, record)
      }
    } else {
      mergedMap.set(`unique-${record.id}`, record)
    }
  })

  return Array.from(mergedMap.values())
}

function applyLoadedScrapeRecords(rows: ScrapeRecord[]) {
  originalRecords.value = cloneScrapeRecords(rows)
  const visibleRows = isMerged.value ? mergeEpisodeRecords(rows) : rows
  records.value = mergeStableList(records.value, visibleRows, (row) => row.id)
}

function clearSelectedRecords() {
  selectedRecords.value = []
  recordTableRef.value?.clearSelection?.()
}

function clearRecordsForReload({ resetTotal }: { resetTotal: boolean }) {
  clearCellTooltips()
  queryLoading.value = true
  scrapeRecordsRequestGate.invalidate()
  invalidateRecordActionContext()
  invalidateScrapeRecordsMutationContext()
  records.value = []
  originalRecords.value = []
  if (resetTotal) {
    total.value = 0
  }
  clearSelectedRecords()
  isMerged.value = false
  pageStateStore.setExpandedRowKeys('scrape-records', [])
}

function finishRecordsQuerySwitchLoading() {
  if (!isRefreshing.value && !pendingScrapeRecordsRefresh.value) {
    queryLoading.value = false
  }
}

async function loadRecordsForQuerySwitch() {
  cancelPendingRestore()
  clearRecordsForReload({ resetTotal: true })
  await loadRecords()
}

async function loadRecordsForPageChange() {
  cancelPendingRestore()
  clearRecordsForReload({ resetTotal: false })
  await loadRecords()
}

// 加载刮削记录
const loadRecords = async () => {
  if (!isPageActive) {
    finishRecordsQuerySwitchLoading()
    return
  }

  const requestId = scrapeRecordsRequestGate.next()

  if (isRefreshing.value) {
    pendingScrapeRecordsRefresh.value = true
    return
  }

  try {
    await runRefresh(async () => {
      try {
        // 构建查询参数
        const params: ScrapeRecordsQuery = {
          page: currentPage.value,
          pageSize: pageSize.value,
        }

        // 根据需求，将 statusFilter 映射到 media_type 参数
        if (statusFilter.value) {
          params.status = statusFilter.value
        }

        // 添加类型筛选参数
        if (typeFilter.value) {
          params.type = typeFilter.value
        }

        // 添加名称搜索参数
        if (nameFilter.value) {
          params.name = nameFilter.value
        }

        const response = await fetchScrapeRecords(http, params)

        if (!scrapeRecordsRequestGate.isCurrent(requestId)) {
          return false
        }

        const rows = response.list || []
        applyLoadedScrapeRecords(rows)
        pageStateStore.setExpandedRowKeys(
          'scrape-records',
          retainExistingKeys(pageState.expandedRowKeys, records.value, (row) => row.id),
        )
        total.value = response.total
        return true
      } catch (error) {
        if (!scrapeRecordsRequestGate.isCurrent(requestId)) {
          return false
        }
        notifyHttpError(error, '加载刮削记录失败：', {
          ...scrapeRecordErrorOptions,
          fallbackMessage: '请稍后重试',
          messagePrefix: '加载刮削记录失败',
        })
        return false
      }
    })
  } finally {
    if (pendingScrapeRecordsRefresh.value && isPageActive) {
      pendingScrapeRecordsRefresh.value = false
      await loadRecords()
    }
    finishRecordsQuerySwitchLoading()
  }
}

// 合并/显示电视剧集
const toggleMergeEpisodes = () => {
  clearCellTooltips()
  if (!isMerged.value) {
    isMerged.value = true
    const visibleRows = mergeEpisodeRecords(originalRecords.value)
    records.value = mergeStableList(records.value, visibleRows, (row) => row.id)
  } else {
    isMerged.value = false
    const rows = originalRecords.value
    originalRecords.value = rows.map((item: ScrapeRecord) => ({ ...item }))
    records.value = mergeStableList(records.value, originalRecords.value, (row) => row.id)
  }
  pageStateStore.setExpandedRowKeys(
    'scrape-records',
    retainExistingKeys(pageState.expandedRowKeys, records.value, (row) => row.id),
  )
}

// 应用筛选
const applyFilter = () => {
  pageStateStore.setPagination('scrape-records', 1, pageState.pageSize)
  loadRecordsForQuerySwitch() // 重新加载数据
  // 重置合并状态
  if (isMerged.value) {
    isMerged.value = false
  }
}

const handleStatusFilterChange = (value: string | number | boolean) => {
  statusFilter.value = String(value)
  applyFilter()
}

// // 处理搜索
// const handleSearch = () => {
//   // 搜索逻辑
//   if (searchKeyword.value) {
//     // 如果有搜索关键词，使用本地过滤
//     if (isMerged.value) {
//       // 如果处于合并状态，先还原再过滤
//       records.value = JSON.parse(JSON.stringify(originalRecords.value))
//     }

//     const keyword = searchKeyword.value.toLowerCase()
//     records.value = originalRecords.value.filter(record =>
//       (record.file_name && record.file_name.toLowerCase().includes(keyword)) ||
//       (record.path && record.path.toLowerCase().includes(keyword))
//     )
//   } else {
//     // 如果没有搜索关键词，重新加载
//     if (isMerged.value) {
//       // 如果处于合并状态，保持合并状态
//       toggleMergeEpisodes()
//       toggleMergeEpisodes()
//     } else {
//       loadRecords()
//     }
//   }
// }

// 重置筛选
const resetFilter = () => {
  statusFilter.value = ''
  typeFilter.value = ''
  nameFilter.value = '' // 重置名称搜索过滤器
  pageStateStore.setPagination('scrape-records', 1, pageState.pageSize)
  loadRecordsForQuerySwitch() // 重新加载数据
}

// 分页处理
const handleSizeChange = (size: number) => {
  pageStateStore.setPagination('scrape-records', 1, size)
  loadRecordsForPageChange()
}

const handleCurrentChange = (current: number) => {
  pageStateStore.setPagination('scrape-records', current, pageState.pageSize)
  loadRecordsForPageChange()
}

// 处理选择变化
const handleSelectionChange = (selection: ScrapeRecord[]) => {
  selectedRecords.value = selection
}

// 导出识别错误文件
const handleExportErrors = () => {
  try {
    // 移除筛选条件，导出所有已选择的记录
    if (selectedRecords.value.length === 0) {
      ElMessage.warning('请选择记录')
      return
    }

    const ids = selectedRecords.value.map((record) => record.id)
    const downloadUrl = getScrapeRecordsExportUrl(ids)

    // 不传 noopener，避免 HTML 标准下成功打开仍返回 null 误判弹窗被拦截
    const popup = window.open(downloadUrl, '_blank')
    if (!popup) {
      ElMessage.error('浏览器阻止了下载窗口，请允许弹出窗口后重试')
      return
    }
    try {
      popup.opener = null
    } catch {
      // 忽略跨上下文只读 opener 限制
    }
    ElMessage.success('导出请求已发送')
  } catch {
    ElMessage.error('无法打开导出下载，请重试')
  }
}

// 删除所选刮削记录
const handleDeleteSelectedRecords = async () => {
  if (hasActiveBatchMutation.value) {
    return
  }

  if (selectedRecords.value.length === 0) {
    ElMessage.warning('请选择记录')
    return
  }

  const operationContext = startScrapeRecordsMutationContext()

  try {
    if (!isScrapeRecordsMutationContextCurrent(operationContext)) {
      return
    }

    deletingSelected.value = true
    const ids = selectedRecords.value.map((record) => record.id)
    const result = await deleteScrapeRecords(http, ids)

    if (!isScrapeRecordsMutationContextCurrent(operationContext)) {
      return
    }

    showOperationResult(result, '删除成功')
    // 清空选择并同步清除内部表格勾选态
    clearSelectedRecords()
    // 刷新记录列表
    loadRecords()
  } catch (error) {
    if (!isScrapeRecordsMutationContextCurrent(operationContext)) {
      return
    }
    notifyHttpError(error, '删除失败：', {
      ...scrapeRecordErrorOptions,
      fallbackMessage: '请稍后重试',
      messagePrefix: '删除失败',
    })
  } finally {
    if (isScrapeRecordsMutationContextCurrent(operationContext)) {
      deletingSelected.value = false
      finishScrapeRecordsMutationContext(operationContext)
    }
  }
}

const handleRename = async () => {
  if (hasActiveBatchMutation.value) {
    return
  }

  if (selectedRecords.value.length === 0) {
    ElMessage.warning('请选择记录')
    return
  }

  const operationContext = startScrapeRecordsMutationContext()

  try {
    if (!isScrapeRecordsMutationContextCurrent(operationContext)) {
      return
    }

    renamingSelected.value = true
    const ids = selectedRecords.value.map((record) => record.id)
    const result = await renameFailedScrapeRecords(http, ids)

    if (!isScrapeRecordsMutationContextCurrent(operationContext)) {
      return
    }

    showOperationResult(result, '重新整理成功')
    // 清空选择并同步清除内部表格勾选态
    clearSelectedRecords()
    // 刷新记录列表
    loadRecords()
  } catch (error) {
    if (!isScrapeRecordsMutationContextCurrent(operationContext)) {
      return
    }
    notifyHttpError(error, '重新整理失败：', {
      ...scrapeRecordErrorOptions,
      fallbackMessage: '请稍后重试',
      messagePrefix: '重新整理失败',
    })
  } finally {
    if (isScrapeRecordsMutationContextCurrent(operationContext)) {
      renamingSelected.value = false
      finishScrapeRecordsMutationContext(operationContext)
    }
  }
}

// 查看详情
const handleDetail = (record: ScrapeRecord) => {
  startRecordActionContext(record)
  selectedRecord.value = record
  showDetailDialog.value = true
}

// 重识别相关变量
const showReScrapeDialog = ref(false)
const reScrapeForm = ref<ReScrapeFormState>(createDefaultReScrapeForm())
const searchResults = ref<SelectableTmdbSearchResult[]>([])
const searchLoading = ref(false)
const reidentifying = ref(false)
const hasSearched = ref(false)
const searchMode = ref<ReScrapeSearchMode>('name')

const handleSearchModeChange = (mode: ReScrapeSearchMode) => {
  if (reidentifying.value) {
    return
  }
  searchResults.value = []
  hasSearched.value = false
  if (mode === 'name') {
    reScrapeForm.value = {
      ...reScrapeForm.value,
      tmdb_id: '',
    }
  } else {
    reScrapeForm.value = {
      ...reScrapeForm.value,
      name: '',
      year: '',
    }
  }
}

const closeReScrapeDialog = () => {
  if (reidentifying.value) {
    return
  }
  invalidateRecordActionContext()
}

const handleReScrapeDialogVisibleUpdate = (visible: boolean) => {
  if (!visible && reidentifying.value) {
    return
  }
  showReScrapeDialog.value = visible
}

const handleReScrapeDialogBeforeClose = (done: DialogCloseDone) => {
  if (reidentifying.value) {
    return
  }
  done()
  invalidateRecordActionContext()
}

const handleRollbackDialogBeforeClose = (done: DialogCloseDone) => {
  done()
  invalidateRecordActionContext()
}

const searchTmdb = async () => {
  if (reidentifying.value || searchLoading.value) {
    return
  }
  const operationContext = activeRecordActionContext.value
  const recordId = reScrapeForm.value.id
  if (!isRecordActionContextCurrent(operationContext, recordId)) {
    return
  }

  if (searchMode.value === 'name') {
    if (!reScrapeForm.value.name) {
      ElMessage.warning('请输入影视剧名称')
      return
    }
  } else {
    if (!reScrapeForm.value.tmdb_id) {
      ElMessage.warning('请输入 TMDB ID')
      return
    }
  }

  try {
    searchLoading.value = true
    hasSearched.value = false
    searchResults.value = []

    const params: TmdbSearchQuery = {
      type: reScrapeForm.value.type,
    }

    if (searchMode.value === 'name') {
      params.name = reScrapeForm.value.name
      if (reScrapeForm.value.year) {
        params.year = reScrapeForm.value.year
      }
    } else {
      params.tmdb_id = reScrapeForm.value.tmdb_id
    }

    const response = await searchScrapeTmdb(http, params)

    if (!isRecordActionContextCurrent(operationContext, recordId)) {
      return
    }

    searchResults.value = (response || []).map((item) => ({
      ...item,
      selecting: false,
    }))
    hasSearched.value = true
  } catch (error) {
    if (!isRecordActionContextCurrent(operationContext, recordId)) {
      return
    }
    notifyHttpError(error, 'TMDB 搜索失败：', {
      ...scrapeRecordErrorOptions,
      fallbackMessage: '请稍后重试',
      messagePrefix: '搜索失败',
    })
  } finally {
    if (isPageActive && activeRecordActionContext.value === operationContext) {
      searchLoading.value = false
    }
  }
}

const selectSearchResult = async (item: SelectableTmdbSearchResult) => {
  if (reidentifying.value || searchLoading.value || !showReScrapeDialog.value) {
    return
  }
  const operationContext = activeRecordActionContext.value
  const recordId = reScrapeForm.value.id
  if (!isRecordActionContextCurrent(operationContext, recordId)) {
    return
  }

  try {
    reidentifying.value = true
    item.selecting = true

    const params = {
      id: recordId,
      tmdb_id: item.tmdb_id,
      season:
        Number(reScrapeForm.value.season) >= 0 ? parseInt(`${reScrapeForm.value.season}`) : -1,
      episode:
        Number(reScrapeForm.value.episode) >= 0 ? parseInt(`${reScrapeForm.value.episode}`) : -1,
    }

    const result = await reidentifyScrapeRecord(http, params)

    if (!isRecordActionContextCurrent(operationContext, recordId, { allowMissingRecord: true })) {
      return
    }

    showOperationResult(result, '重新识别请求已发送')
    invalidateRecordActionContext()
    loadRecords()
  } catch (error) {
    if (!isRecordActionContextCurrent(operationContext, recordId, { allowMissingRecord: true })) {
      return
    }
    notifyHttpError(error, '重新识别失败：', {
      ...scrapeRecordErrorOptions,
      fallbackMessage: '请稍后重试',
      messagePrefix: '重新识别失败',
    })
    if (!records.value.some((record) => record.id === recordId)) {
      invalidateRecordActionContext()
    }
  } finally {
    item.selecting = false
    if (isPageActive && activeRecordActionContext.value === operationContext) {
      reidentifying.value = false
    }
  }
}

// 处理重新识别
const reScrape = (record: ScrapeRecord) => {
  startRecordActionContext(record)
  searchResults.value = []
  hasSearched.value = false
  searchMode.value = 'name'
  reScrapeForm.value = {
    type: record.type,
    id: record.id,
    name: record.media_name || '',
    year: record.year?.toString() || '',
    tmdb_id: '',
    originalFileName: record.file_name || '',
    season: record.season_number || -1,
    episode: parseInt(record.episode_number + '') || -1,
    status: record.status || '',
  }
  if (record.status === 'renamed') {
    showRollbackDialog.value = true
  } else {
    showReScrapeDialog.value = true
  }
}

const openRollbackReScrapeDialog = () => {
  const operationContext = activeRecordActionContext.value
  if (!isRecordActionContextCurrent(operationContext, reScrapeForm.value.id)) {
    invalidateRecordActionContext()
    return
  }

  showRollbackDialog.value = false
  showReScrapeDialog.value = true
}

const handleDeleteFailedRecords = async () => {
  if (hasActiveBatchMutation.value) {
    return
  }

  const operationContext = startScrapeRecordsMutationContext()

  try {
    if (!isScrapeRecordsMutationContextCurrent(operationContext)) {
      return
    }

    clearingFailed.value = true
    const result = await clearFailedScrapeRecords(http)

    if (!isScrapeRecordsMutationContextCurrent(operationContext)) {
      return
    }

    showOperationResult(result, '刮削失败记录已清除')
    clearSelectedRecords()
    loadRecords()
  } catch (error) {
    if (!isScrapeRecordsMutationContextCurrent(operationContext)) {
      return
    }
    notifyHttpError(error, '清除刮削失败记录失败：', {
      ...scrapeRecordErrorOptions,
      fallbackMessage: '请稍后重试',
      messagePrefix: '清除刮削失败记录失败',
    })
  } finally {
    if (isScrapeRecordsMutationContextCurrent(operationContext)) {
      clearingFailed.value = false
      finishScrapeRecordsMutationContext(operationContext)
    }
  }
}

const handleTruncateAll = async () => {
  if (hasActiveBatchMutation.value) {
    return
  }

  const operationContext = startScrapeRecordsMutationContext()

  try {
    if (!isScrapeRecordsMutationContextCurrent(operationContext)) {
      return
    }

    // 第一次确认
    await ElMessageBox.confirm('此操作将删除所有刮削记录，是否继续？', '警告', {
      confirmButtonText: '确定',
      cancelButtonText: '取消',
      type: 'warning',
    })

    if (!isScrapeRecordsMutationContextCurrent(operationContext)) {
      return
    }

    // 第二次确认
    await ElMessageBox.confirm('确认要清空所有刮削记录吗？此操作不可恢复！', '二次确认', {
      confirmButtonText: '确认清空',
      cancelButtonText: '取消',
      type: 'error',
    })

    if (!isScrapeRecordsMutationContextCurrent(operationContext)) {
      return
    }

    truncatingAll.value = true
    // 发送请求
    const result = await truncateScrapeRecords(http)

    if (!isScrapeRecordsMutationContextCurrent(operationContext)) {
      return
    }

    showOperationResult(result, '清空记录成功')
    // 清空选择并同步清除内部表格勾选态
    clearSelectedRecords()
    // 刷新记录列表
    loadRecords()
  } catch (error) {
    if (!isScrapeRecordsMutationContextCurrent(operationContext)) {
      return
    }
    // 如果用户取消操作，不显示错误消息
    if (!isMessageBoxCancelError(error)) {
      notifyHttpError(error, '清空记录失败：', {
        ...scrapeRecordErrorOptions,
        fallbackMessage: '请稍后重试',
        messagePrefix: '清空记录失败',
      })
    }
  } finally {
    if (isScrapeRecordsMutationContextCurrent(operationContext)) {
      truncatingAll.value = false
      finishScrapeRecordsMutationContext(operationContext)
    }
  }
}

const markAsFinished = async (record: ScrapeRecord) => {
  const operationContext = startRecordActionContext(record)

  try {
    // 显示确认对话框
    await ElMessageBox.confirm(
      '请确保文件已在目标位置存在，变为已整理的文件不会继续整理',
      '确认操作',
      {
        confirmButtonText: '确定',
        cancelButtonText: '取消',
        type: 'warning',
      },
    )

    if (!isRecordActionContextCurrent(operationContext, record.id)) {
      return
    }

    const result = await finishScrapeRecord(http, record.id)

    if (!isRecordActionContextCurrent(operationContext, record.id)) {
      return
    }

    showOperationResult(result, '标记为已整理成功')
    // 刷新记录列表
    loadRecords()
  } catch (error) {
    if (!isRecordActionContextCurrent(operationContext, record.id)) {
      return
    }
    // 如果用户取消操作，不显示错误消息
    if (!isMessageBoxCancelError(error)) {
      notifyHttpError(error, '标记为已整理失败：', {
        ...scrapeRecordErrorOptions,
        fallbackMessage: '请稍后重试',
        messagePrefix: '标记为已整理失败',
      })
    }
  } finally {
    if (isRecordActionContextCurrent(operationContext, record.id)) {
      invalidateRecordActionContext()
    }
  }
}

const getStatusTooltip = (status: string): string => {
  switch (status) {
    case 'scanned':
      return '文件已扫描入库，等待刮削'
    case 'scraping':
      return '正在刮削中…'
    case 'scraped':
      return '刮削成功，等待整理。如果本次没有成功，下次任务启动时会继续处理'
    case 'scrape_failed':
      return '刮削失败，需要重新识别'
    case 'renaming':
      return '正在整理…'
    case 'renamed':
      return '整理成功，无需额外处理'
    case 'rename_failed':
      return '整理失败，可删除刮削记录，或标记为待整理后等待下次任务重新处理'
    case 'rollbacking':
      return '等待回滚任务执行时会将视频和字幕放回原目录，然后删除该刮削记录'
    default:
      return '未知状态'
  }
}

const getPathTooltip = (row: ScrapeRecord): string =>
  [row.source_full_path || '-', '到', row.dest_full_path || '-'].join('\n')

// 获取类型标签类型
const getTypeTagType = (type: string): string => {
  switch (type) {
    case 'movie':
      return 'primary'
    case 'tvshow':
      return 'success'
    default:
      return 'info'
  }
}

// 获取类型名称
const getTypeName = (type: string): string => {
  switch (type) {
    case 'movie':
      return '电影'
    case 'tvshow':
      return '电视剧'
    default:
      return '其他'
  }
}

const getSourceTypeName = (type: string): string => {
  switch (type) {
    case 'local':
      return '本地文件'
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

// 获取类型标签类型
const getSourceTypeTagType = (type: string): string => {
  switch (type) {
    case 'local':
      return 'warning'
    case '115':
      return 'primary'
    case 'openlist':
      return 'success'
    case 'baidupan':
      return 'warning'
    default:
      return 'info'
  }
}

// 获取类型标签类型
const getRenameTypeTagType = (type: string): string => {
  switch (type) {
    case 'move':
      return 'warning'
    case 'copy':
      return 'primary'
    case 'hard_symlink':
      return 'success'
    case 'soft_symlink':
      return 'info'
    default:
      return 'info'
  }
}

const getRenameTypeName = (type: string): string => {
  switch (type) {
    case 'move':
      return '移动'
    case 'copy':
      return '复制'
    case 'hard_symlink':
      return '硬链接'
    case 'soft_symlink':
      return '软链接'
    default:
      return '其他'
  }
}

// 获取状态标签类型
const getStatusTagType = (status: string): string => {
  switch (status) {
    case 'scanned':
      return 'info'
    case 'scraping':
      return 'info'
    case 'scraped':
      return 'primary'
    case 'scrape_failed':
      return 'danger'
    case 'renaming':
      return 'primary'
    case 'renamed':
      return 'success'
    case 'rename_failed':
      return 'danger'
    case 'rollbacking':
      return 'danger'
    default:
      return 'info'
  }
}

// 获取状态名称
const getStatusName = (status: string): string => {
  switch (status) {
    case 'scanned':
      return '未刮削'
    case 'scraping':
      return '刮削中'
    case 'scraped':
      return '已刮削'
    case 'scrape_failed':
      return '刮削失败'
    case 'renaming':
      return '整理中'
    case 'renamed':
      return '已整理'
    case 'rename_failed':
      return '整理失败'
    case 'rollbacking':
      return '回滚中'
    default:
      return '未知'
  }
}

// 全局实时事件监听：刮削单项完成时刷新记录列表
useRealtimeEvent(
  'scraper_item_complete',
  () => {
    loadRecords()
  },
  () => {
    if (isPageActive) void loadRecords()
  },
)

// 全局实时事件监听：刮削任务完成时刷新记录列表
useRealtimeEvent('scraper_task_complete', () => {
  loadRecords()
})

const activateScrapeRecordsPage = () => {
  if (isPageActive) {
    return
  }
  isPageActive = true
  loadRecords()
}

const deactivateScrapeRecordsPage = () => {
  if (!isPageActive) {
    return
  }
  clearCellTooltips()
  isPageActive = false
  pendingScrapeRecordsRefresh.value = false
  queryLoading.value = false
  scrapeRecordsRequestGate.invalidate()
  invalidateRecordActionContext()
  invalidateScrapeRecordsMutationContext()
}

// 页面生命周期
onMounted(activateScrapeRecordsPage)

onActivated(activateScrapeRecordsPage)

onDeactivated(deactivateScrapeRecordsPage)

onUnmounted(() => {
  clearCellTooltips()
  isPageActive = false
  pendingScrapeRecordsRefresh.value = false
  queryLoading.value = false
  scrapeRecordsRequestGate.invalidate()
  invalidateRecordActionContext()
  invalidateScrapeRecordsMutationContext()
})
</script>

<style scoped>
.scrape-records-container {
  position: relative;
  padding: 0;
  display: flex;
  flex-direction: column;
}

.scrape-records-container :deep(.scrape-records-page-header) {
  margin-bottom: 14px;
}

.header-section {
  flex-shrink: 0;
}

.global-action-buttons,
.action-buttons {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.global-action-buttons :deep(.el-button + .el-button),
.action-buttons :deep(.el-button + .el-button) {
  margin-left: 0;
}

.action-trigger-wrap {
  display: inline-flex;
}

.scrape-batch-bar {
  display: flex;
  flex-wrap: wrap;
  justify-content: space-between;
  align-items: center;
  gap: 10px 16px;
  padding: 10px 16px;
  margin-bottom: 12px;
  border-radius: var(--qms-radius-inner);
  background: var(--qms-brand-soft);
  border: 1px solid var(--qms-brand-border);
}

.selected-count {
  color: var(--qms-text-primary);
  font-size: 13px;
  font-weight: 500;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.search-filter-section {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 12px 16px;
  margin-bottom: 12px;
}

.status-filter-bar {
  max-width: 100%;
  overflow-x: auto;
  scrollbar-width: thin;
}

.search-filter-controls {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px 12px;
}

.filter-input {
  width: 220px;
}

.filter-select-small {
  width: 120px;
}

.table-section {
  display: block;
}

.table-container {
  padding: 0;
  display: block;
}

.scrape-record-table {
  width: 100%;
}

.scrape-path-cell {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.scrape-status-cell {
  display: flex;
  align-items: center;
  justify-content: center;
  width: 100%;
  min-height: 24px;
}

.scrape-status-tag {
  width: 84px;
  justify-content: center;
}

.scrape-path-line {
  min-width: 0;
  font-size: 12px;
  line-height: 1.45;
  overflow-wrap: anywhere;
}

.scrape-path-line--source {
  color: var(--qms-text-secondary);
}

.scrape-path-line--dest {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.scrape-path-arrow {
  color: var(--qms-text-muted);
}

.scrape-path-dest-text {
  color: var(--qms-text-primary);
  min-width: 0;
  overflow-wrap: anywhere;
}

@media (max-width: 768px) {
  .scrape-records-container {
    height: auto;
    display: block;
  }

  .scrape-batch-bar {
    flex-direction: column;
    align-items: stretch;
    padding: 10px 12px;
  }

  .global-action-buttons,
  .action-buttons {
    width: 100%;
  }

  .global-action-buttons .el-button,
  .action-buttons .el-button {
    flex: 1;
    min-width: 0;
  }

  .action-trigger-wrap {
    flex: 1;
    min-width: 0;
  }

  .action-trigger-wrap .el-button {
    width: 100%;
  }

  .search-filter-section {
    padding: 12px;
  }

  .search-filter-controls {
    flex-direction: column;
    align-items: stretch;
  }

  .filter-input,
  .filter-select-small {
    width: 100%;
  }

  .search-filter-controls .el-button {
    width: 100%;
    margin-left: 0;
  }

  .header-section {
    margin-bottom: 0;
  }
}
</style>
