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
              :popper-options="{ strategy: 'fixed' }"
            >
              <el-button
                :size="isMobileView ? 'small' : 'default'"
                :type="isMerged ? 'primary' : undefined"
                :plain="isMerged"
                :disabled="isQueryRefreshing"
                @click="toggleMergeEpisodes"
              >
                {{ isMerged ? '显示电视剧集' : '合并电视剧集' }}
              </el-button>
            </el-tooltip>
            <InlineConfirmPopover
              title="清除所有刮削失败记录？"
              description="将清除全部刮削失败的记录，对应文件会在下次扫描时重新识别和刮削"
              confirm-text="清除失败记录"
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
            <el-tooltip
              content="删除所有刮削记录，操作不可恢复"
              placement="top"
              popper-class="qms-contained-tooltip"
              :popper-options="{ strategy: 'fixed' }"
            >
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
        <StatusFilterBar
          v-if="!isMobileView"
          v-model="statusFilter"
          :options="scrapeStatusOptions"
          :is-mobile="isMobileView"
          mobile-mode="select"
          size="default"
          aria-label="按状态筛选"
          select-prefix="状态"
          class="scrape-status-filter"
          @change="handleStatusFilterChange"
        />
        <div class="search-filter-controls">
          <el-input
            v-model="nameFilter"
            :size="isMobileView ? 'small' : 'default'"
            :prefix-icon="Search"
            clearable
            aria-label="按文件名模糊搜索"
            placeholder="按文件名模糊搜索"
            class="filter-input"
            @keyup.enter="handleNameFilterEnter"
            @clear="applyFilter"
          />
          <el-button
            v-if="isMobileView"
            type="primary"
            size="small"
            class="filter-apply-btn"
            @click="applyFilter"
            >筛选</el-button
          >
          <StatusFilterBar
            v-if="isMobileView"
            v-model="statusFilter"
            :options="scrapeStatusOptions"
            :is-mobile="isMobileView"
            mobile-mode="select"
            size="small"
            aria-label="按状态筛选"
            select-prefix="状态"
            class="scrape-status-filter"
            @change="handleStatusFilterChange"
          />
          <el-select
            v-model="typeFilter"
            :size="isMobileView ? 'small' : 'default'"
            aria-label="按类型筛选"
            placeholder="筛选类型"
            class="filter-select-small"
          >
            <template v-if="isMobileView" #prefix>
              <span class="filter-select-prefix">类型</span>
            </template>
            <el-option label="全部" :value="ALL_SCRAPE_TYPE_VALUE"></el-option>
            <el-option label="电影" value="movie"></el-option>
            <el-option label="电视剧" value="tvshow"></el-option>
            <el-option label="其他" value="other"></el-option>
          </el-select>
          <el-button
            v-if="!isMobileView"
            type="primary"
            size="default"
            class="filter-apply-btn"
            @click="applyFilter"
            >筛选</el-button
          >
          <el-button
            :size="isMobileView ? 'small' : 'default'"
            class="filter-reset-btn"
            @click="resetFilter"
            >重置</el-button
          >
        </div>
      </div>

      <Transition name="qms-batch-bar">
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
              :title="`重新整理选中的 ${selectedRecords.length} 条记录？`"
              description="所选记录会被标记为待整理，并在下次整理时重试"
              confirm-text="重新整理"
              confirm-type="warning"
              :disabled="hasActiveBatchMutation"
              :loading="renamingSelected"
              @confirm="handleRename"
            >
              <template #reference="{ open }">
                <span class="action-trigger-wrap">
                  <el-tooltip
                    :disabled="open"
                    content="请选择整理失败的记录；所选记录会被标记为待整理，并在下次整理时重试"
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
              :title="`删除选中的 ${selectedRecords.length} 条记录？`"
              description="删除后对应文件会在下次扫描时重新识别和刮削"
              confirm-text="删除记录"
              confirm-type="danger"
              :disabled="hasActiveBatchMutation"
              :loading="deletingSelected"
              @confirm="handleDeleteSelectedRecords"
            >
              <template #reference="{ open }">
                <span class="action-trigger-wrap">
                  <el-tooltip
                    :disabled="open"
                    content="删除刮削记录后，对应文件会在下次扫描时重新识别和刮削"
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
      </Transition>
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
          :loading="showInitialLoading"
          :refreshing="isQueryRefreshing"
          :is-mobile="isMobileView"
          :expanded-row-keys="pageState.expandedRowKeys"
          show-all-details
          :detail-copyable-keys="scrapeDetailCopyableKeys"
          show-selection
          @selection-change="handleSelectionChange"
          @expand-change="handleExpandChange"
          @action="handleScrapeRecordAction"
        >
          <template #empty>
            <el-empty
              :description="hasActiveFilters ? '没有符合筛选条件的刮削记录' : '暂无刮削记录'"
              :image-size="64"
            >
              <el-button v-if="hasActiveFilters" @click="resetFilter">重置筛选</el-button>
            </el-empty>
          </template>
          <template #cell-path_is_scraping="{ row }">
            <span class="info-value" v-if="row.path_is_scraping">
              <el-icon class="is-loading" aria-hidden="true">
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
                :type="getScrapeStatusTagType(row.status)"
                class="scrape-status-tag"
                tabindex="0"
                @mouseenter="showStatusTooltip($event, row)"
                @mouseleave="hideCellTooltip($event)"
                @focusin="showStatusTooltip($event, row)"
                @focusout="hideCellTooltip($event)"
              >
                {{ getScrapeStatusLabel(row.status) }}
              </el-tag>
            </div>
          </template>
          <template #cell-type="{ row }">
            <el-tag :type="getScrapeMediaTypeTagType(row.type)">
              {{ getScrapeMediaTypeLabel(row.type) }}
            </el-tag>
          </template>
          <template #cell-source_type="{ row }">
            <el-tag :type="sourceTypeTagMap[row.source_type] ?? 'info'">
              {{ getTaskSourceTypeName(row.source_type) }}
            </el-tag>
          </template>
          <template #cell-path="{ row }">
            <div
              class="scrape-path-cell"
              tabindex="0"
              @mouseenter="showPathTooltip($event, row)"
              @mouseleave="hideCellTooltip($event)"
              @focusin="showPathTooltip($event, row)"
              @focusout="hideCellTooltip($event)"
            >
              <div class="scrape-path-line scrape-path-line--source qms-mono">
                {{ row.source_full_path || '-' }}
              </div>
              <div class="scrape-path-line scrape-path-line--dest">
                <el-tag size="small" :type="getScrapeRenameTypeTagType(row.rename_type)">
                  {{ getScrapeRenameTypeLabel(row.rename_type) }}
                </el-tag>
                <span class="scrape-path-arrow" aria-hidden="true">→</span>
                <span class="scrape-path-dest-text qms-mono">{{ row.dest_full_path || '-' }}</span>
              </div>
            </div>
          </template>
        </ResponsiveRecordTable>

        <!-- 页面级单例虚拟触发 Tooltip，避免 500 行表格每行挂载独立 Popper 实例。 -->
        <VirtualCellTooltip
          :visible="Boolean(activeCellTooltip)"
          :virtual-ref="activeCellTooltip?.trigger"
          :content="activeCellTooltipContent"
          :append-to="pageContainerRef ?? undefined"
        >
          <template v-if="activePathTooltipSections.length" #content>
            <div class="qms-tooltip-sections">
              <div
                v-for="section in activePathTooltipSections"
                :key="section.label"
                class="qms-tooltip-section"
              >
                <span class="qms-tooltip-section__label">{{ section.label }}</span>
                <span class="qms-tooltip-section__value qms-mono">{{ section.value }}</span>
              </div>
            </div>
          </template>
        </VirtualCellTooltip>

        <ResponsivePagination
          v-show="total > 0"
          v-model:current-page="currentPage"
          v-model:page-size="pageSize"
          :page-sizes="scrapeRecordsPageSizes"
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
      :type-label="selectedRecord ? getScrapeMediaTypeLabel(selectedRecord.type) : ''"
      :status-label="selectedRecord ? getScrapeStatusLabel(selectedRecord.status) : ''"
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
      @cancel="recordActionContext.invalidate()"
      @confirm="openRollbackReScrapeDialog"
    />
  </div>
</template>

<script setup lang="ts">
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import StatusFilterBar from '@/components/common/StatusFilterBar.vue'
import VirtualCellTooltip from '@/components/common/VirtualCellTooltip.vue'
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
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useBackgroundRefresh } from '@/composables/useBackgroundRefresh'
import { useDelayedFlag } from '@/composables/useDelayedFlag'
import { useDeviceType } from '@/composables/useDeviceType'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'
import { useHttpClient } from '@/http/client'
import {
  useOperationContext,
  type OperationContextSnapshot,
} from '@/composables/useOperationContext'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { mergeStableList, retainExistingKeys } from '@/composables/useStableList'
import { usePageScrollRestore } from '@/composables/usePageScrollRestore'
import { useRealtimeEvent } from '@/composables/useRealtimeEvents'
import { useVirtualTooltip } from '@/composables/useVirtualTooltip'
import { usePageStateStore } from '@/stores/pageState'
import type { RecordAction, RecordActionPayload, RecordColumn } from '@/types/recordTable'
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'
import {
  getScrapeMediaTypeLabel,
  getScrapeMediaTypeTagType,
  getScrapeRenameTypeLabel,
  getScrapeRenameTypeTagType,
  getScrapeStatusLabel,
  getScrapeStatusTagType,
} from '@/utils/scrapeOptionLabels'
import { sourceTypeTagMap } from '@/utils/sourceTypeUtils'
import { getTaskSourceTypeName } from '@/utils/taskSourceUtils'
import { formatDateTime } from '@/utils/timeUtils'
import { consumeWhitelistedStatusQuery } from '@/utils/routeQueryUtils'
import { showOperationResult } from '@/utils/operationFeedback'
import {
  computed,
  inject,
  onActivated,
  onDeactivated,
  onMounted,
  onUnmounted,
  ref,
  useTemplateRef,
  watch,
} from 'vue'
import { routeLocationKey, routerKey } from 'vue-router'
import { Finished, Loading, Refresh, Search, View } from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'

const http = useHttpClient()
const route = inject(routeLocationKey, null)
const router = inject(routerKey, null)

const SCRAPE_RECORD_STATUS_QUERY_MAP: Readonly<Record<string, string>> = {
  all: '',
  scanned: 'scanned',
  scraping: 'scraping',
  scraped: 'scraped',
  failed: 'scrape_failed',
  scrape_failed: 'scrape_failed',
  renaming: 'renaming',
  renamed: 'renamed',
  rename_failed: 'rename_failed',
}

const SCRAPE_RECORDS_PAGE_SIZES = [20, 50, 100, 200, 500] as const
const DEFAULT_SCRAPE_RECORDS_PAGE_SIZE = SCRAPE_RECORDS_PAGE_SIZES[0]
const scrapeRecordsPageSizes: number[] = [...SCRAPE_RECORDS_PAGE_SIZES]

const normalizeScrapeRecordsPageSize = (value: number): number =>
  (SCRAPE_RECORDS_PAGE_SIZES as readonly number[]).includes(value)
    ? value
    : DEFAULT_SCRAPE_RECORDS_PAGE_SIZE

type DialogCloseDone = () => void

// 状态变量
const pageStateStore = usePageStateStore()
const pageState = pageStateStore.getPageState('scrape-records', {
  currentPage: 1,
  pageSize: DEFAULT_SCRAPE_RECORDS_PAGE_SIZE,
  filters: {
    status: '',
    type: '',
    name: '',
  },
})
if (normalizeScrapeRecordsPageSize(pageState.pageSize) !== pageState.pageSize) {
  pageStateStore.setPagination(
    'scrape-records',
    pageState.currentPage,
    DEFAULT_SCRAPE_RECORDS_PAGE_SIZE,
  )
}
const { hasLoaded, initialLoading, isRefreshing, runRefresh } = useBackgroundRefresh()
const pageContainerRef = useTemplateRef<HTMLElement>('pageContainerRef')
const recordTableRef = useTemplateRef<{ clearSelection?: () => void }>('recordTableRef')
const records = ref<ScrapeRecord[]>([])
const originalRecords = ref<ScrapeRecord[]>([])
const isMerged = ref(false)
const selectedRecords = ref<ScrapeRecord[]>([])
const queryLoading = ref(false)
const showInitialLoading = useDelayedFlag(
  () => initialLoading.value || (queryLoading.value && records.value.length === 0),
)
const isQueryRefreshing = computed(() => queryLoading.value && records.value.length > 0)
const deletingSelected = ref(false)
const renamingSelected = ref(false)
const clearingFailed = ref(false)
const truncatingAll = ref(false)
const { isMobile: isMobileView } = useDeviceType()
const {
  active: activeCellTooltip,
  show: showVirtualTooltip,
  hide: hideCellTooltip,
  clear: clearCellTooltips,
} = useVirtualTooltip<{ kind: 'status'; content: string } | { kind: 'path'; row: ScrapeRecord }>({
  clearOn: [isMobileView, isMerged],
  pruneOn: records,
})

const activeCellTooltipContent = computed(() => {
  const tip = activeCellTooltip.value
  if (!tip) return ''
  return tip.data.kind === 'status' ? tip.data.content : getPathTooltip(tip.data.row)
})

const activePathTooltipSections = computed(() => {
  const tip = activeCellTooltip.value
  if (!tip || tip.data.kind !== 'path') return []
  return [
    { label: '源路径', value: tip.data.row.source_full_path || '-' },
    { label: '目标路径', value: tip.data.row.dest_full_path || '-' },
  ]
})

const showStatusTooltip = (event: Event, row: ScrapeRecord) => {
  if (isQueryRefreshing.value) {
    clearCellTooltips()
    return
  }
  const baseTip = getStatusTooltip(row.status)
  const failedReason = row.failed_reason?.trim()
  const content = failedReason ? `${baseTip}\n失败原因：${failedReason}` : baseTip
  showVirtualTooltip(event, { kind: 'status', content })
}

const showPathTooltip = (event: Event, row: ScrapeRecord) => {
  if (isQueryRefreshing.value) {
    clearCellTooltips()
    return
  }
  showVirtualTooltip(event, { kind: 'path', row })
}

usePageScrollRestore({
  pageKey: 'scrape-records',
  getScrollContainer: pageContainerRef,
  isReady: () => hasLoaded.value,
  getExtraContextKey: () => String(isMerged.value),
})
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

const ALL_SCRAPE_TYPE_VALUE = 'all'
const statusFilter = computed({
  get: () => String(pageState.filters.status ?? ''),
  set: (value) => pageStateStore.setFilter('scrape-records', 'status', value),
})
const typeFilter = computed({
  get: () => {
    const value = String(pageState.filters.type ?? '')
    return value === '' ? ALL_SCRAPE_TYPE_VALUE : value
  },
  set: (value: string) => {
    const normalized = String(value ?? '')
    pageStateStore.setFilter(
      'scrape-records',
      'type',
      normalized === ALL_SCRAPE_TYPE_VALUE ? '' : normalized,
    )
  },
})
const nameFilter = computed({
  get: () => String(pageState.filters.name ?? ''),
  set: (value) => pageStateStore.setFilter('scrape-records', 'name', value),
})
const showDetailDialog = ref(false)
const selectedRecord = ref<ScrapeRecord | null>(null)
const showRollbackDialog = ref(false)
const pendingScrapeRecordsRefresh = ref(false)
let isPageActive = false
const scrapeRecordsRequestGate = useActiveRequestGate({ isActive: () => isPageActive })
const tmdbSearchGate = useActiveRequestGate({ isActive: () => isPageActive })
const finishingRecordId = ref<number | null>(null)
const recordActionContext = useOperationContext<{ recordId: number }>({
  isActive: () => isPageActive,
  onInvalidate: resetRecordActionState,
})
const finishOperationContext = useOperationContext<{ recordId: number }>({
  isActive: () => isPageActive,
  onInvalidate: () => {
    finishingRecordId.value = null
  },
})
const batchMutationContext = useOperationContext({
  isActive: () => isPageActive,
  onInvalidate: () => {
    deletingSelected.value = false
    renamingSelected.value = false
    clearingFailed.value = false
    truncatingAll.value = false
  },
})
const hasActiveBatchMutation = computed(
  () =>
    batchMutationContext.active.value !== null ||
    deletingSelected.value ||
    renamingSelected.value ||
    clearingFailed.value ||
    truncatingAll.value,
)

// 分页相关
const currentPage = computed({
  get: () => pageState.currentPage,
  set: (value) => pageStateStore.setPagination('scrape-records', value, pageState.pageSize),
})
const pageSize = computed({
  get: () => normalizeScrapeRecordsPageSize(pageState.pageSize),
  set: (value) =>
    pageStateStore.setPagination(
      'scrape-records',
      pageState.currentPage,
      normalizeScrapeRecordsPageSize(value),
    ),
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

function isRecordActionContextCurrent(
  snapshot: OperationContextSnapshot<{ recordId: number }> | null,
  recordId?: number,
  options?: { allowMissingRecord?: boolean },
): snapshot is OperationContextSnapshot<{ recordId: number }> {
  return recordActionContext.isCurrent(
    snapshot,
    (current) =>
      (recordId === undefined || current.recordId === recordId) &&
      (options?.allowMissingRecord ||
        records.value.some((record) => record.id === current.recordId)),
  )
}

function isFinishOperationContextCurrent(
  snapshot: OperationContextSnapshot<{ recordId: number }> | null,
  recordId: number,
  options?: { allowMissingRecord?: boolean },
): snapshot is OperationContextSnapshot<{ recordId: number }> {
  return finishOperationContext.isCurrent(
    snapshot,
    (current) =>
      current.recordId === recordId &&
      (options?.allowMissingRecord ||
        records.value.some((record) => record.id === current.recordId)),
  )
}

function resetRecordActionState() {
  tmdbSearchGate.invalidate()
  showDetailDialog.value = false
  selectedRecord.value = null
  showReScrapeDialog.value = false
  showRollbackDialog.value = false
  reScrapeForm.value = createDefaultReScrapeForm()
  searchResults.value = []
  searchLoading.value = false
  reidentifying.value = false
  hasSearched.value = false
  searchMode.value = 'name'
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
      value: (row) => getScrapeStatusLabel(row.status),
    },
  },
  { key: 'type', label: '类型', priority: 'secondary', width: 88, align: 'center' },
  {
    key: 'source_type',
    label: '来源',
    priority: 'secondary',
    width: 104,
    align: 'center',
    showOverflowTooltip: false,
  },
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
    disabled: () => finishingRecordId.value !== null,
  },
]

const handleScrapeRecordAction = ({ actionKey, row }: RecordActionPayload<ScrapeRecord>) => {
  if (isQueryRefreshing.value) {
    return
  }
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

function prepareRecordsForReload() {
  clearCellTooltips()
  queryLoading.value = true
  scrapeRecordsRequestGate.invalidate()
  recordActionContext.invalidate()
  finishOperationContext.invalidate()
  batchMutationContext.invalidate()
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
  prepareRecordsForReload()
  await loadRecords()
}

async function loadRecordsForPageChange() {
  prepareRecordsForReload()
  await loadRecords()
}

// 加载刮削记录
const loadRecords = async (options?: { allowPageClamp?: boolean }) => {
  const allowPageClamp = options?.allowPageClamp ?? true
  if (!isPageActive) {
    finishRecordsQuerySwitchLoading()
    return
  }

  if (isRefreshing.value) {
    pendingScrapeRecordsRefresh.value = true
    return
  }

  const requestId = scrapeRecordsRequestGate.next()

  let clampedReloadNeeded = false
  try {
    await runRefresh(async () => {
      try {
        // 构建查询参数
        const params: ScrapeRecordsQuery = {
          page: currentPage.value,
          page_size: pageSize.value,
        }

        // 添加状态筛选参数
        if (statusFilter.value) {
          params.status = statusFilter.value
        }

        // 添加类型筛选参数
        if (typeFilter.value && typeFilter.value !== ALL_SCRAPE_TYPE_VALUE) {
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

        const nextTotal = response.total || 0
        if (nextTotal === 0 && currentPage.value > 1) {
          currentPage.value = 1
        } else if (
          allowPageClamp &&
          nextTotal > 0 &&
          (currentPage.value - 1) * pageSize.value >= nextTotal
        ) {
          const clampedPage = Math.max(1, Math.ceil(nextTotal / pageSize.value))
          if (clampedPage !== currentPage.value) {
            currentPage.value = clampedPage
            total.value = nextTotal
            clampedReloadNeeded = true
            return false
          }
        }

        const rows = response.list || []
        applyLoadedScrapeRecords(rows)
        pageStateStore.setExpandedRowKeys(
          'scrape-records',
          retainExistingKeys(pageState.expandedRowKeys, records.value, (row) => row.id),
        )
        total.value = nextTotal
        return true
      } catch (error) {
        if (!scrapeRecordsRequestGate.isCurrent(requestId)) {
          return false
        }
        notifyHttpError(error, '加载刮削记录失败：', {
          ...scrapeRecordErrorOptions,
          publicMessages: {
            ...scrapeRecordErrorOptions.publicMessages,
            'page：取值超出允许范围': '页码超出允许范围',
            'page_size：取值超出允许范围': '每页条数超出允许范围',
          },
          fallbackMessage: '请稍后重试',
          messagePrefix: '加载刮削记录失败',
        })
        return false
      }
    })
  } finally {
    if (pendingScrapeRecordsRefresh.value && isPageActive) {
      pendingScrapeRecordsRefresh.value = false
      await loadRecords({ allowPageClamp: !clampedReloadNeeded })
    } else if (clampedReloadNeeded && isPageActive) {
      await loadRecords({ allowPageClamp: false })
    }
    finishRecordsQuerySwitchLoading()
  }
}

// 合并/显示电视剧集
const toggleMergeEpisodes = () => {
  if (isQueryRefreshing.value) {
    return
  }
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

const hasActiveFilters = computed(
  () =>
    Boolean(statusFilter.value) ||
    typeFilter.value !== ALL_SCRAPE_TYPE_VALUE ||
    Boolean(nameFilter.value.trim()),
)

// 应用筛选
const applyFilter = () => {
  pageStateStore.setPagination('scrape-records', 1, pageState.pageSize)
  loadRecordsForQuerySwitch() // 重新加载数据
  // 重置合并状态
  if (isMerged.value) {
    isMerged.value = false
  }
}

const handleNameFilterEnter = (event: KeyboardEvent) => {
  if (event.isComposing || event.keyCode === 229) return
  applyFilter()
}

const handleStatusFilterChange = (value: string | number | boolean) => {
  statusFilter.value = String(value)
  applyFilter()
}

// 重置筛选
const resetFilter = () => {
  statusFilter.value = ''
  typeFilter.value = ALL_SCRAPE_TYPE_VALUE
  nameFilter.value = '' // 重置名称搜索过滤器
  pageStateStore.setPagination('scrape-records', 1, pageState.pageSize)
  loadRecordsForQuerySwitch() // 重新加载数据
}

// 分页处理
const handleSizeChange = (size: number) => {
  pageStateStore.setPagination('scrape-records', 1, normalizeScrapeRecordsPageSize(size))
  loadRecordsForPageChange()
}

const handleCurrentChange = (current: number) => {
  pageStateStore.setPagination('scrape-records', current, pageSize.value)
  loadRecordsForPageChange()
}

// 处理选择变化
const handleSelectionChange = (selection: ScrapeRecord[]) => {
  if (isQueryRefreshing.value && selection.length > 0) {
    clearSelectedRecords()
    return
  }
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

  const operationContext = batchMutationContext.start()

  try {
    deletingSelected.value = true
    const ids = selectedRecords.value.map((record) => record.id)
    const result = await deleteScrapeRecords(http, ids)

    if (!batchMutationContext.isCurrent(operationContext)) {
      return
    }

    showOperationResult(result, '删除成功', { includeFallbackWithWarnings: false })
    // 清空选择并同步清除内部表格勾选态
    clearSelectedRecords()
    // 刷新记录列表
    loadRecords()
  } catch (error) {
    if (!batchMutationContext.isCurrent(operationContext)) {
      return
    }
    notifyHttpError(error, '删除失败：', {
      ...scrapeRecordErrorOptions,
      fallbackMessage: '请稍后重试',
      messagePrefix: '删除失败',
    })
  } finally {
    if (batchMutationContext.isCurrent(operationContext)) {
      deletingSelected.value = false
      batchMutationContext.finish(operationContext)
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

  const operationContext = batchMutationContext.start()

  try {
    renamingSelected.value = true
    const ids = selectedRecords.value.map((record) => record.id)
    const result = await renameFailedScrapeRecords(http, ids)

    if (!batchMutationContext.isCurrent(operationContext)) {
      return
    }

    showOperationResult(result, '重新整理成功', { includeFallbackWithWarnings: false })
    // 清空选择并同步清除内部表格勾选态
    clearSelectedRecords()
    // 刷新记录列表
    loadRecords()
  } catch (error) {
    if (!batchMutationContext.isCurrent(operationContext)) {
      return
    }
    notifyHttpError(error, '重新整理失败：', {
      ...scrapeRecordErrorOptions,
      fallbackMessage: '请稍后重试',
      messagePrefix: '重新整理失败',
    })
  } finally {
    if (batchMutationContext.isCurrent(operationContext)) {
      renamingSelected.value = false
      batchMutationContext.finish(operationContext)
    }
  }
}

// 查看详情
const handleDetail = (record: ScrapeRecord) => {
  recordActionContext.start({ recordId: record.id })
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
  tmdbSearchGate.invalidate()
  searchLoading.value = false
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

const {
  handleBeforeClose: guardReScrapeDialogBeforeClose,
  createCancelHandler: createReScrapeCancelHandler,
} = useDialogSubmitGuard(reidentifying)

const closeReScrapeDialog = createReScrapeCancelHandler(() => {
  recordActionContext.invalidate()
})

const handleReScrapeDialogVisibleUpdate = (visible: boolean) => {
  if (!visible && reidentifying.value) {
    return
  }
  showReScrapeDialog.value = visible
  if (!visible) {
    tmdbSearchGate.invalidate()
    searchLoading.value = false
  }
}

const handleReScrapeDialogBeforeClose = (done: DialogCloseDone) => {
  guardReScrapeDialogBeforeClose(() => {
    done()
    recordActionContext.invalidate()
  })
}

const handleRollbackDialogBeforeClose = (done: DialogCloseDone) => {
  done()
  recordActionContext.invalidate()
}

const searchTmdb = async () => {
  if (reidentifying.value || searchLoading.value) {
    return
  }
  const operationContext = recordActionContext.active.value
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

  const searchRequestId = tmdbSearchGate.next()

  try {
    searchLoading.value = true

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

    if (
      !tmdbSearchGate.isCurrent(searchRequestId) ||
      !isRecordActionContextCurrent(operationContext, recordId)
    ) {
      return
    }

    searchResults.value = (response || []).map((item) => ({
      ...item,
      selecting: false,
    }))
    hasSearched.value = true
  } catch (error) {
    if (
      !tmdbSearchGate.isCurrent(searchRequestId) ||
      !isRecordActionContextCurrent(operationContext, recordId)
    ) {
      return
    }
    notifyHttpError(error, 'TMDB 搜索失败：', {
      ...scrapeRecordErrorOptions,
      fallbackMessage: '请稍后重试',
      messagePrefix: '搜索失败',
    })
  } finally {
    if (
      tmdbSearchGate.isCurrent(searchRequestId) &&
      recordActionContext.active.value === operationContext
    ) {
      searchLoading.value = false
    }
  }
}

const parseReScrapeNumber = (value: unknown): number => {
  if (typeof value === 'number') {
    return Number.isInteger(value) && value >= 0 ? value : -1
  }
  if (typeof value === 'string') {
    const trimmed = value.trim()
    if (!trimmed) return -1
    const parsed = Number(trimmed)
    return Number.isInteger(parsed) && parsed >= 0 ? parsed : -1
  }
  return -1
}

const selectSearchResult = async (item: SelectableTmdbSearchResult) => {
  if (reidentifying.value || searchLoading.value || !showReScrapeDialog.value) {
    return
  }
  const operationContext = recordActionContext.active.value
  const recordId = reScrapeForm.value.id
  if (!isRecordActionContextCurrent(operationContext, recordId)) {
    return
  }

  tmdbSearchGate.invalidate()

  try {
    reidentifying.value = true
    item.selecting = true

    const params = {
      id: recordId,
      tmdb_id: item.tmdb_id,
      season: parseReScrapeNumber(reScrapeForm.value.season),
      episode: parseReScrapeNumber(reScrapeForm.value.episode),
    }

    const result = await reidentifyScrapeRecord(http, params)

    if (!isRecordActionContextCurrent(operationContext, recordId, { allowMissingRecord: true })) {
      return
    }

    showOperationResult(result, '重新识别请求已发送', { includeFallbackWithWarnings: false })
    recordActionContext.invalidate()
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
      recordActionContext.invalidate()
    }
  } finally {
    item.selecting = false
    if (isPageActive && recordActionContext.active.value === operationContext) {
      reidentifying.value = false
    }
  }
}

// 处理重新识别
const reScrape = (record: ScrapeRecord) => {
  recordActionContext.start({ recordId: record.id })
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
    season: parseReScrapeNumber(record.season_number),
    episode: parseReScrapeNumber(record.episode_number),
    status: record.status || '',
  }
  if (record.status === 'renamed') {
    showRollbackDialog.value = true
  } else {
    showReScrapeDialog.value = true
  }
}

const openRollbackReScrapeDialog = () => {
  const operationContext = recordActionContext.active.value
  if (!isRecordActionContextCurrent(operationContext, reScrapeForm.value.id)) {
    recordActionContext.invalidate()
    return
  }

  showRollbackDialog.value = false
  showReScrapeDialog.value = true
}

const handleDeleteFailedRecords = async () => {
  if (hasActiveBatchMutation.value) {
    return
  }

  const operationContext = batchMutationContext.start()

  try {
    clearingFailed.value = true
    const result = await clearFailedScrapeRecords(http)

    if (!batchMutationContext.isCurrent(operationContext)) {
      return
    }

    showOperationResult(result, '刮削失败记录已清除', { includeFallbackWithWarnings: false })
    clearSelectedRecords()
    loadRecords()
  } catch (error) {
    if (!batchMutationContext.isCurrent(operationContext)) {
      return
    }
    notifyHttpError(error, '清除刮削失败记录失败：', {
      ...scrapeRecordErrorOptions,
      fallbackMessage: '请稍后重试',
      messagePrefix: '清除刮削失败记录失败',
    })
  } finally {
    if (batchMutationContext.isCurrent(operationContext)) {
      clearingFailed.value = false
      batchMutationContext.finish(operationContext)
    }
  }
}

const handleTruncateAll = async () => {
  if (hasActiveBatchMutation.value) {
    return
  }

  const operationContext = batchMutationContext.start()

  try {
    // 第一次确认
    await ElMessageBox.confirm('此操作将删除所有刮削记录，是否继续？', '清空全部刮削记录', {
      confirmButtonText: '继续',
      cancelButtonText: '取消',
      type: 'warning',
      closeOnClickModal: false,
    })

    if (!batchMutationContext.isCurrent(operationContext)) {
      return
    }

    // 第二次确认
    await ElMessageBox.confirm('清空后无法恢复全部刮削记录，确认继续？', '再次确认清空', {
      confirmButtonText: '清空全部记录',
      cancelButtonText: '取消',
      type: 'error',
      closeOnClickModal: false,
    })

    if (!batchMutationContext.isCurrent(operationContext)) {
      return
    }

    truncatingAll.value = true
    // 发送请求
    const result = await truncateScrapeRecords(http)

    if (!batchMutationContext.isCurrent(operationContext)) {
      return
    }

    showOperationResult(result, '清空记录成功', { includeFallbackWithWarnings: false })
    // 清空选择并同步清除内部表格勾选态
    clearSelectedRecords()
    // 刷新记录列表
    loadRecords()
  } catch (error) {
    if (!batchMutationContext.isCurrent(operationContext)) {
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
    if (batchMutationContext.isCurrent(operationContext)) {
      truncatingAll.value = false
      batchMutationContext.finish(operationContext)
    }
  }
}

const markAsFinished = async (record: ScrapeRecord) => {
  if (finishingRecordId.value !== null) {
    return
  }
  const operationContext = finishOperationContext.start({ recordId: record.id })
  finishingRecordId.value = record.id

  try {
    // 显示确认对话框
    await ElMessageBox.confirm(
      '请确保文件已在目标位置存在，变为已整理的文件不会继续整理',
      '标记为已整理',
      {
        confirmButtonText: '标记为已整理',
        cancelButtonText: '取消',
        type: 'warning',
        closeOnClickModal: false,
      },
    )

    if (!isFinishOperationContextCurrent(operationContext, record.id)) {
      return
    }

    const result = await finishScrapeRecord(http, record.id)

    if (
      !isFinishOperationContextCurrent(operationContext, record.id, { allowMissingRecord: true })
    ) {
      return
    }

    showOperationResult(result, '标记为已整理成功', { includeFallbackWithWarnings: false })
    // 刷新记录列表
    loadRecords()
  } catch (error) {
    if (
      !isFinishOperationContextCurrent(operationContext, record.id, { allowMissingRecord: true })
    ) {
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
    if (
      finishOperationContext.isCurrent(
        operationContext,
        (current) => current.recordId === record.id,
      )
    ) {
      finishingRecordId.value = null
      finishOperationContext.finish(operationContext)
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

const applyRouteStatusQuery = (): boolean => {
  const matched = consumeWhitelistedStatusQuery(route, router, SCRAPE_RECORD_STATUS_QUERY_MAP)
  if (matched === undefined) return false
  statusFilter.value = matched
  pageStateStore.setPagination('scrape-records', 1, pageState.pageSize)
  clearSelectedRecords()
  isMerged.value = false
  pageStateStore.setExpandedRowKeys('scrape-records', [])
  return true
}

const activateScrapeRecordsPage = () => {
  if (isPageActive) {
    return
  }
  applyRouteStatusQuery()
  isPageActive = true
  loadRecords()
}

watch(
  () => route?.query?.status,
  () => {
    if (!isPageActive) return
    if (applyRouteStatusQuery()) {
      void loadRecordsForQuerySwitch()
    }
  },
)

const deactivateScrapeRecordsPage = () => {
  if (!isPageActive) {
    return
  }
  isPageActive = false
  pendingScrapeRecordsRefresh.value = false
  queryLoading.value = false
}

// 页面生命周期
onMounted(activateScrapeRecordsPage)

onActivated(activateScrapeRecordsPage)

onDeactivated(deactivateScrapeRecordsPage)

onUnmounted(() => {
  isPageActive = false
  pendingScrapeRecordsRefresh.value = false
  queryLoading.value = false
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
  font-size: var(--qms-font-size-sub, 13px);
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

.scrape-status-filter {
  min-width: 0;
  max-width: 100%;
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

.filter-select-prefix {
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: var(--qms-font-size-control-sm, 12px);
  white-space: nowrap;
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
  font-size: var(--qms-font-size-caption, 12px);
  line-height: 1.55;
  white-space: normal;
  overflow-wrap: anywhere;
  word-break: break-word;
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
}

@media (max-width: 768px) {
  .scrape-records-container {
    height: auto;
    display: block;
  }

  .scrape-records-container :deep(.scrape-records-page-header) {
    margin-bottom: 10px;
  }

  .scrape-batch-bar {
    flex-direction: column;
    align-items: stretch;
    gap: 8px;
    padding: 10px 12px;
  }

  .global-action-buttons,
  .action-buttons {
    width: 100%;
    gap: 6px 8px;
  }

  .search-filter-section {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto;
    align-items: center;
    gap: 8px;
    padding: 10px 12px;
  }

  .search-filter-controls {
    display: contents;
  }

  .filter-input {
    grid-column: 1 / 3;
    width: 100%;
    min-width: 0;
  }

  .scrape-status-filter {
    width: 100%;
  }

  .filter-select-small {
    width: 100%;
    min-width: 0;
  }

  .scrape-status-cell {
    width: auto;
    justify-content: flex-start;
  }

  .scrape-status-tag {
    width: auto;
  }

  .header-section {
    margin-bottom: 0;
  }
}

@media (max-width: 360px) {
  .search-filter-section {
    grid-template-columns: minmax(0, 1fr) auto;
    gap: 6px;
    padding: 10px;
  }

  .filter-input {
    grid-column: 1;
  }

  .scrape-status-filter {
    grid-column: 1 / -1;
  }
}
</style>
