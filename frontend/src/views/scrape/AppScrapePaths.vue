<template>
  <div class="scrape-pathes-page">
    <PageHeader>
      <template v-if="!mobileHeaderTarget" #actions>
        <div class="header-actions">
          <el-button
            type="primary"
            :size="isMobile ? 'small' : 'default'"
            :icon="Plus"
            @click="goToAdd"
            >添加刮削目录</el-button
          >
        </div>
      </template>
      <template #stats>
        <PageStats :items="stats" />
      </template>
    </PageHeader>

    <Teleport v-if="mobileHeaderTarget" :to="mobileHeaderTarget">
      <button
        type="button"
        class="qms-mobile-header-action qms-mobile-header-action--icon-only qms-mobile-header-action--primary"
        aria-label="添加刮削目录"
        @click="goToAdd"
      >
        <el-icon :size="15" aria-hidden="true">
          <Plus />
        </el-icon>
      </button>
    </Teleport>

    <div class="pathes-content">
      <StatusFilterBar
        v-if="pathes.length > 0"
        v-model="statusFilter"
        :options="statusFilterOptions"
        :is-mobile="isMobile"
        mobile-mode="pills"
        :size="isMobile ? 'small' : 'default'"
        aria-label="按状态筛选"
        class="pathes-status-filter"
      />

      <div class="pathes-state-block">
        <ListStateBlock
          :loading="loading && !pathes.length"
          :filtered-empty="pathes.length > 0 && filteredPathes.length === 0"
          :empty="pathes.length === 0"
          empty-description="暂无刮削目录"
          filtered-empty-description="当前状态下暂无刮削目录"
        >
          <template #filtered-actions>
            <el-button @click="statusFilter = 'all'">查看全部</el-button>
          </template>
          <template #empty-actions>
            <el-button type="primary" :icon="Plus" @click="goToAdd">添加刮削目录</el-button>
          </template>

          <TransitionGroup tag="div" :name="cardTransitionName" class="qms-card-grid">
            <EntityCard
              class="path-card"
              v-for="row in filteredPathes"
              :key="row.id"
              :status-tone="getDirectoryRunStatusTone(row)"
            >
              <template #header>
                <div class="qms-entity-card__title-wrapper">
                  <el-tooltip
                    :content="'目录 ID：' + row.id"
                    placement="bottom"
                    popper-class="qms-contained-tooltip"
                    :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                  >
                    <span class="qms-entity-card__id qms-tabular">#{{ row.id }}</span>
                  </el-tooltip>
                  <div class="card-path-group">
                    <span class="card-path">{{ row.source_path }}</span>
                    <CopyTextButton
                      v-if="row.source_path"
                      :text="row.source_path"
                      icon-only
                      aria-label="复制源路径"
                    />
                  </div>
                </div>
                <el-tag :type="sourceTypeTagMap[row.source_type]" class="source-tag" effect="light">
                  {{ sourceTypeMap[row.source_type] }}
                </el-tag>
              </template>

              <div class="card-body">
                <div class="qms-grouped-list qms-entity-card__info-list">
                  <div
                    class="qms-grouped-row qms-entity-card__info-row"
                    v-if="row.source_type !== 'local'"
                  >
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><User /></el-icon>
                      <span>关联账号</span>
                    </span>
                    <span class="qms-entity-card__info-value">{{
                      getAccountName(row.account_id)
                    }}</span>
                  </div>

                  <div class="qms-grouped-row qms-entity-card__info-row">
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><VideoCamera /></el-icon>
                      <span>媒体类型</span>
                    </span>
                    <span class="qms-entity-card__info-value">{{
                      getScrapeMediaTypeLabel(row.media_type)
                    }}</span>
                  </div>

                  <div class="qms-grouped-row qms-entity-card__info-row">
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><Folder /></el-icon>
                      <span>目标路径</span>
                    </span>
                    <div class="qms-entity-card__info-value-group">
                      <span
                        class="qms-entity-card__info-value qms-entity-card__path-value qms-mono"
                        >{{ row.scrape_type === 'only_scrape' ? '-' : row.dest_path }}</span
                      >
                      <CopyTextButton
                        v-if="row.scrape_type !== 'only_scrape' && row.dest_path"
                        :text="row.dest_path"
                        icon-only
                        aria-label="复制目标路径"
                      />
                    </div>
                  </div>

                  <div class="qms-grouped-row qms-entity-card__info-row">
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><Operation /></el-icon>
                      <span>操作方式</span>
                    </span>
                    <span class="qms-entity-card__info-value">{{
                      getScrapeTypeLabel(row.scrape_type)
                    }}</span>
                  </div>

                  <div class="qms-grouped-row qms-entity-card__info-row">
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><Sort /></el-icon>
                      <span>整理方式</span>
                    </span>
                    <span class="qms-entity-card__info-value">{{
                      getScrapeRenameTypeLabel(row.rename_type)
                    }}</span>
                  </div>

                  <div class="qms-grouped-row qms-entity-card__info-row toggle-row">
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><Timer /></el-icon>
                      <span>定时任务</span>
                    </span>
                    <el-switch
                      v-model="row.enable_cron"
                      :active-value="true"
                      :inactive-value="false"
                      :loading="cronToggling.isPending(row.id)"
                      aria-label="定时任务"
                      @change="toggleCron(row)"
                    />
                  </div>

                  <div
                    v-if="row.enable_cron && getNextRunAt(row) > 0"
                    class="qms-grouped-row qms-entity-card__info-row"
                  >
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><Clock /></el-icon>
                      <span>下次运行</span>
                    </span>
                    <el-tooltip
                      :content="formatDateTime(getNextRunAt(row))"
                      placement="top"
                      popper-class="qms-contained-tooltip"
                      :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                    >
                      <span class="qms-entity-card__info-value qms-tabular">{{
                        formatUpcomingTime(getNextRunAt(row), relativeNow)
                      }}</span>
                    </el-tooltip>
                  </div>

                  <div class="qms-grouped-row qms-entity-card__info-row">
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><Refresh /></el-icon>
                      <span>上次刮削</span>
                    </span>
                    <div
                      v-if="(row.last_scrape_at ?? 0) > 0"
                      class="qms-entity-card__info-value-group scrape-last-run"
                    >
                      <el-tooltip
                        :content="formatDateTime(row.last_scrape_at!)"
                        placement="top"
                        popper-class="qms-contained-tooltip"
                        :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                      >
                        <span class="qms-entity-card__info-value qms-tabular">{{
                          formatRelativeTime(row.last_scrape_at!, relativeNow)
                        }}</span>
                      </el-tooltip>
                      <span
                        v-if="getScrapeCountSummary(row)"
                        class="scrape-run-summary qms-tabular"
                      >
                        {{ getScrapeCountSummary(row) }}
                      </span>
                    </div>
                    <span v-else class="qms-entity-card__info-value qms-tabular">尚未刮削</span>
                  </div>

                  <div class="qms-grouped-row qms-entity-card__info-row">
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><Calendar /></el-icon>
                      <span>创建时间</span>
                    </span>
                    <span class="qms-entity-card__info-value qms-tabular">{{
                      formatDateTime(row.created_at || 0)
                    }}</span>
                  </div>
                </div>

                <div class="status-row">
                  <div
                    class="qms-status-pill"
                    :class="`qms-status-pill--${getDirectoryRunStatusTone(row)}`"
                  >
                    <el-icon v-if="isDirectoryRunning(row)" class="qms-spin"><Loading /></el-icon>
                    <el-icon v-else-if="isDirectoryWaiting(row)"><Clock /></el-icon>
                    <el-icon v-else><CircleCheck /></el-icon>
                    <span>{{ getDirectoryRunStatusText(row) }}</span>
                  </div>
                </div>
              </div>

              <template #footer>
                <div class="qms-entity-card__footer">
                  <div class="qms-entity-card__footer-primary">
                    <el-button
                      v-if="isDirectoryIdle(row)"
                      type="success"
                      size="small"
                      plain
                      :icon="VideoPlay"
                      :loading="starting.isPending(row.id)"
                      aria-label="启动刮削"
                      @click="handleScan(row)"
                    >
                      启动
                    </el-button>
                    <InlineConfirmPopover
                      v-else
                      title="确定停止该刮削任务吗？"
                      description="将请求中断当前刮削任务，可随时重新启动。"
                      confirm-text="停止"
                      confirm-type="warning"
                      :loading="stopping.isPending(row.id)"
                      :disabled="stopping.isPending(row.id)"
                      @confirm="handleStop(row)"
                    >
                      <template #reference>
                        <el-button
                          type="warning"
                          size="small"
                          plain
                          :icon="VideoPause"
                          :loading="stopping.isPending(row.id)"
                          aria-label="停止刮削"
                        >
                          停止
                        </el-button>
                      </template>
                    </InlineConfirmPopover>
                  </div>

                  <div class="qms-entity-card__footer-secondary">
                    <el-tooltip
                      content="编辑刮削目录"
                      placement="top"
                      popper-class="qms-contained-tooltip"
                      :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                    >
                      <el-button
                        class="qms-card-tool"
                        circle
                        :icon="Edit"
                        aria-label="编辑刮削目录"
                        @click="goToEdit(row)"
                      />
                    </el-tooltip>
                    <el-tooltip
                      v-if="row.source_type !== 'local'"
                      content="关联同步目录"
                      placement="top"
                      popper-class="qms-contained-tooltip"
                      :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                    >
                      <el-button
                        class="qms-card-tool"
                        circle
                        :icon="Link"
                        aria-label="关联同步目录"
                        @click="openSyncPathDialog(row)"
                      />
                    </el-tooltip>
                    <InlineConfirmPopover
                      title="确定要删除该刮削目录吗？"
                      :description="`将删除刮削目录“${row.source_path}”配置，不会删除网盘或本地媒体文件。`"
                      confirm-text="确定删除"
                      confirm-type="danger"
                      placement="top-end"
                      :loading="deleting.isPending(row.id)"
                      :disabled="deleting.isPending(row.id)"
                      @confirm="handleDelete(row)"
                    >
                      <template #reference="{ open }">
                        <span class="card-tool-trigger">
                          <el-tooltip
                            :disabled="open"
                            content="删除刮削目录"
                            placement="top"
                            popper-class="qms-contained-tooltip"
                            :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                          >
                            <el-button
                              class="qms-card-tool qms-card-tool--danger"
                              circle
                              :icon="Delete"
                              :loading="deleting.isPending(row.id)"
                              :disabled="deleting.isPending(row.id)"
                              aria-label="删除刮削目录"
                            />
                          </el-tooltip>
                        </span>
                      </template>
                    </InlineConfirmPopover>
                  </div>
                </div>
              </template>
            </EntityCard>
          </TransitionGroup>
        </ListStateBlock>
      </div>

      <PageFooterTips title="使用说明">
        <div class="qms-footer-tips__groups">
          <div class="qms-footer-tips__group">
            <div class="qms-footer-tips__group-title">
              <el-icon><Warning /></el-icon>
              <span>基本规则</span>
            </div>
            <div class="qms-footer-tips__list">
              <div class="qms-footer-tips__item qms-footer-tips__item--highlight">
                <span class="qms-footer-tips__bullet">•</span>
                <span>来源路径请按照电影和电视剧区分，不要设置成同一个文件夹</span>
              </div>
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">•</span>
                <span>字幕等其他文件的处理方式都是移动到目标位置，不受整理方式的影响</span>
              </div>
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">•</span>
                <span>开启定时任务后，每 13 分钟执行一次</span>
              </div>
            </div>
          </div>
          <div class="qms-footer-tips__group">
            <div class="qms-footer-tips__group-title">
              <el-icon><Setting /></el-icon>
              <span>性能设置</span>
            </div>
            <div class="qms-footer-tips__list">
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">•</span>
                <span
                  >默认刮削并发数为 5；并发越高速度越快，但触发 TMDB 或网盘限流的概率也会增加</span
                >
              </div>
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">•</span>
                <span
                  >如需调整并发数，请在
                  <router-link to="/settings/scrape#tmdb">刮削设置</router-link> 中配置自己的 TMDB
                  API Key；否则会使用默认并发数</span
                >
              </div>
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">•</span>
                <span
                  >刮削流程：扫描待刮削文件 → 刮削 →
                  整理。文件较多时，首次刮削可能需要较长时间</span
                >
              </div>
            </div>
          </div>
        </div>
      </PageFooterTips>
    </div>

    <DirectoryRelationDialog
      v-model="showSyncPathDialog"
      v-model:selected-ids="selectedSyncPathIds"
      title="关联同步目录"
      tip="请选择要关联的同步目录："
      info-message="刮削完成后，会自动将元数据放入同步目录并生成 STRM 文件"
      placeholder="请选择同步目录"
      :options="syncPathOptions"
      :loading="syncPathsLoading"
      :saving="saveSyncPathLoading"
      :ready="syncPathRelationReady"
      :load-failed="syncPathLoadFailed"
      :load-error="syncPathLoadError"
      @reload="loadSyncPathRelation"
      @save="saveSyncPathRelation"
    />
  </div>
</template>

<script setup lang="ts">
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { useDirectoryOperationRefresh } from '@/composables/useDirectoryOperationRefresh'
import { useDirectoryRelationDialog } from '@/composables/useDirectoryRelationDialog'
import { useMobileHeaderAction } from '@/composables/useMobileHeaderTarget'
import { usePendingKeys } from '@/composables/usePendingKeys'
import { useRealtimeEvent } from '@/composables/useRealtimeEvents'
import { useRelativeTimeNow } from '@/composables/useRelativeTimeNow'
import { useStatusFilter } from '@/composables/useStatusFilter'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import EntityCard from '@/components/common/EntityCard.vue'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import ListStateBlock from '@/components/common/ListStateBlock.vue'
import PageFooterTips from '@/components/common/PageFooterTips.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import PageStats from '@/components/common/PageStats.vue'
import StatusFilterBar from '@/components/common/StatusFilterBar.vue'
import DirectoryRelationDialog from '@/components/sync/DirectoryRelationDialog.vue'
import { FETCH_ALL_PAGE_SIZE } from '@/constants/http'
import type { CloudAccount } from '@/types/account'
import { useHttpClient } from '@/http/client'
import { accountPublicMessages, listAccounts } from '@/api/accounts'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { createErrorReporter, showOperationResult } from '@/utils/operationFeedback'
import { fetchSyncPaths, syncPathPublicMessages } from '@/api/syncPaths'
import {
  fetchScrapePaths,
  deleteScrapePath,
  startScrapePath,
  stopScrapePath,
  toggleScrapePathCron,
  fetchScrapeSyncPathIDs,
  saveScrapeSyncPathIDs,
  scrapePathErrorOptions,
  type ScrapePath,
} from '@/api/scrapePaths'
import type { SettingsSaveResult } from '@/api/types'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import {
  Plus,
  Loading,
  Folder,
  Edit,
  Delete,
  VideoPlay,
  VideoPause,
  Timer,
  FolderOpened,
  Clock,
  User,
  Calendar,
  VideoCamera,
  Operation,
  Sort,
  CircleCheck,
  Refresh,
  Setting,
  Warning,
  Link,
} from '@element-plus/icons-vue'
import { formatDateTime, formatRelativeTime, formatUpcomingTime } from '@/utils/timeUtils'
import {
  getDirectoryRunStatusText,
  getDirectoryRunStatusTone,
  isDirectoryIdle,
  isDirectoryRunning,
  isDirectoryWaiting,
} from '@/utils/directoryRunStatusUtils'
import {
  getScrapeMediaTypeLabel,
  getScrapeRenameTypeLabel,
  getScrapeTypeLabel,
} from '@/utils/scrapeOptionLabels'
import { sourceTypeTagMap, sourceTypeMap } from '@/utils/sourceTypeUtils'

type ScrapePathStatusFilter = 'all' | 'running' | 'waiting' | 'idle' | 'cron'

const FIXED_TOOLTIP_POPPER_OPTIONS = { strategy: 'fixed' as const }

const { isMobile } = useDeviceType()
const { mobileHeaderTarget } = useMobileHeaderAction()
const relativeNow = useRelativeTimeNow()
const http = useHttpClient()
const router = useRouter()

const pathes = ref<ScrapePath[]>([])
const suppressCardTransition = ref(false)
let cardTransitionToken = 0
const cardTransitionName = computed(() => (suppressCardTransition.value ? '' : 'qms-card-list'))
const runWithoutCardTransition = () => {
  suppressCardTransition.value = true
  const token = ++cardTransitionToken
  void nextTick(() => {
    if (token === cardTransitionToken) {
      suppressCardTransition.value = false
    }
  })
}

const loading = ref(false)
const starting = usePendingKeys<number>()
const stopping = usePendingKeys<number>()
const cronToggling = usePendingKeys<number>()
const deleting = usePendingKeys<number>()
const accounts = ref<CloudAccount[]>([])
const accountsLoading = ref(false)
type PathRefreshMode = 'snapshot' | 'status'
const accountsRequestGate = useActiveRequestGate()
const pathRefreshGate = useActiveRequestGate()
let pathRefreshInFlight = false
let pendingPathRefresh: PathRefreshMode | null = null
let pathRefreshErrorNotified = false

onBeforeUnmount(() => {
  pendingPathRefresh = null
  loading.value = false
})

const reportError = createErrorReporter(scrapePathErrorOptions.publicMessages, {
  isActive: () => pathRefreshGate.isActive(),
})

const presentOperationResult = (result: SettingsSaveResult, successMessage: string) => {
  if (!pathRefreshGate.isActive()) return
  showOperationResult(
    result.submitted ? { ...result, data: { status: 'submitted' } } : result,
    successMessage,
    { includeFallbackWithWarnings: false },
  )
}

const {
  activeStatus: statusFilter,
  counts: statusCounts,
  options: statusFilterOptions,
  filtered: filteredPathes,
} = useStatusFilter<ScrapePath, ScrapePathStatusFilter>(
  pathes,
  [
    { value: 'all', label: '全部' },
    { value: 'running', label: '运行中', match: (p) => isDirectoryRunning(p) },
    { value: 'waiting', label: '等待中', match: (p) => isDirectoryWaiting(p) },
    { value: 'idle', label: '空闲', match: (p) => isDirectoryIdle(p) },
    { value: 'cron', label: '定时任务', match: (p) => Boolean(p.enable_cron) },
  ],
  'all',
)

watch(statusFilter, runWithoutCardTransition, { flush: 'sync' })

const stats = computed(() => [
  { icon: FolderOpened, value: pathes.value.length, label: '总目录数', tone: 'total' },
  { icon: Loading, value: statusCounts.value.running, label: '运行中', tone: 'running' },
  { icon: Clock, value: statusCounts.value.waiting, label: '等待中', tone: 'waiting' },
  { icon: Timer, value: statusCounts.value.cron, label: '定时任务', tone: 'cron' },
])

const goToAdd = () => {
  router.push('/scrape-path/add')
}

const goToEdit = (row: ScrapePath) => {
  router.push(`/scrape-path/edit/${row.id}`)
}

const getAccountName = (accountId?: number): string => {
  if (!accountId) return ''
  const account = accounts.value.find((a) => a.id === accountId)
  return account ? account.name : ''
}

const getNextRunAt = (row: ScrapePath): number => {
  if (typeof row.next_run_at === 'number' && row.next_run_at > 0) {
    return row.next_run_at
  }
  if (typeof row.next_cron_run_at === 'number' && row.next_cron_run_at > 0) {
    return row.next_cron_run_at
  }
  return 0
}

const getScrapeCountSummary = (row: ScrapePath): string => {
  const hasSuccess = typeof row.scrape_success_count === 'number'
  const hasFailed = typeof row.scrape_failed_count === 'number'
  if (!hasSuccess && !hasFailed) return ''
  const parts: string[] = []
  if (hasSuccess) parts.push(`完成 ${row.scrape_success_count}`)
  if (hasFailed) parts.push(`失败 ${row.scrape_failed_count}`)
  return parts.join(' · ')
}

const refreshPathes = async (mode: PathRefreshMode) => {
  if (!pathRefreshGate.isActive()) return
  if (pathRefreshInFlight) {
    // 同一接口的全量读取与状态更新串行执行，最多补发一次，全量读取优先。
    pendingPathRefresh = pendingPathRefresh === 'snapshot' ? 'snapshot' : mode
    return
  }
  const requestId = pathRefreshGate.next()
  pathRefreshInFlight = true
  if (mode === 'snapshot') loading.value = true
  try {
    const paths = await fetchScrapePaths(http)
    if (!pathRefreshGate.isCurrent(requestId)) return
    if (mode === 'snapshot') {
      runWithoutCardTransition()
      pathes.value = paths || []
    } else {
      for (const p of paths || []) {
        const path = pathes.value.find((pa) => pa.id === p.id)
        if (path) {
          path.is_running = p.is_running
          if (typeof p.next_run_at === 'number') path.next_run_at = p.next_run_at
          if (typeof p.next_cron_run_at === 'number') path.next_cron_run_at = p.next_cron_run_at
          if (typeof p.last_scrape_at === 'number') path.last_scrape_at = p.last_scrape_at
          if (typeof p.scrape_success_count === 'number')
            path.scrape_success_count = p.scrape_success_count
          if (typeof p.scrape_failed_count === 'number')
            path.scrape_failed_count = p.scrape_failed_count
        }
      }
    }
    pathRefreshErrorNotified = false
  } catch (error) {
    if (!pathRefreshGate.isCurrent(requestId)) return
    if (!pathRefreshErrorNotified) {
      const fallbackMessage = mode === 'snapshot' ? '加载刮削目录失败' : '更新刮削目录状态失败'
      pathRefreshErrorNotified = notifyHttpError(error, fallbackMessage, {
        ...scrapePathErrorOptions,
        fallbackMessage,
      }).shouldNotify
    }
  } finally {
    pathRefreshInFlight = false
    if (pathRefreshGate.isCurrent(requestId)) loading.value = false
    const pending = pendingPathRefresh
    pendingPathRefresh = null
    if (pathRefreshGate.isActive() && pending) void refreshPathes(pending)
  }
}

const loadPathes = () => refreshPathes('snapshot')
const updatePathesStatus = () => refreshPathes('status')

const loadAccounts = async (sourceType?: string) => {
  if (!accountsRequestGate.isActive()) return
  const requestId = accountsRequestGate.next()
  try {
    accountsLoading.value = true
    const loadedAccounts = await listAccounts(http, sourceType)
    if (!accountsRequestGate.isCurrent(requestId)) return
    accounts.value = loadedAccounts
  } catch (error) {
    if (!accountsRequestGate.isCurrent(requestId)) return
    notifyHttpError(error, '加载账号列表失败：', {
      publicMessages: accountPublicMessages,
      fallbackMessage: '加载账号列表失败',
    })
    accounts.value = []
  } finally {
    if (accountsRequestGate.isCurrent(requestId)) {
      accountsLoading.value = false
    }
  }
}

const handleDelete = async (row: ScrapePath) => {
  const pathId = row.id
  if (!pathRefreshGate.isActive()) return
  await deleting.run(pathId, async () => {
    try {
      const result = await deleteScrapePath(http, pathId)
      if (!pathRefreshGate.isActive()) return
      presentOperationResult(result, '删除刮削目录成功')
      void loadPathes()
    } catch (error) {
      reportError(error, '删除刮削目录失败')
    }
  })
}

const handleScan = async (row: ScrapePath) => {
  const pathId = row.id
  if (!pathRefreshGate.isActive() || starting.isAnyPending(pathId, stopping)) return
  await starting.run(pathId, async () => {
    try {
      const result = await startScrapePath(http, pathId)
      if (!pathRefreshGate.isActive()) return
      presentOperationResult(result, '刮削请求已受理')
    } catch (error) {
      reportError(error, '启动刮削任务失败')
    }
  })
}

const handleStop = async (row: ScrapePath) => {
  const pathId = row.id
  if (!pathRefreshGate.isActive() || stopping.isAnyPending(pathId, starting)) return
  await stopping.run(pathId, async () => {
    try {
      const result = await stopScrapePath(http, pathId)
      if (!pathRefreshGate.isActive()) return
      presentOperationResult(result, '刮削任务已停止')
    } catch (error) {
      reportError(error, '停止刮削任务失败')
    }
  })
}

const toggleCron = async (row: ScrapePath) => {
  const pathId = row.id
  if (!pathRefreshGate.isActive()) return
  const nextEnabled = row.enable_cron
  await cronToggling.run(pathId, async () => {
    try {
      const result = await toggleScrapePathCron(http, pathId || 0, nextEnabled)
      if (!pathRefreshGate.isActive()) return
      presentOperationResult(result, nextEnabled ? '开启定时任务成功' : '关闭定时任务成功')
    } catch (error) {
      if (!pathRefreshGate.isActive()) return
      const currentRow = pathes.value.find((item) => item.id === pathId)
      if (currentRow) {
        currentRow.enable_cron = !nextEnabled
      }
      reportError(error, '切换定时任务状态失败')
    }
  })
}

const {
  visible: showSyncPathDialog,
  selectedIds: selectedSyncPathIds,
  options: syncPathOptions,
  loading: syncPathsLoading,
  saving: saveSyncPathLoading,
  ready: syncPathRelationReady,
  loadFailed: syncPathLoadFailed,
  loadError: syncPathLoadError,
  open: openSyncPathDialog,
  reload: loadSyncPathRelation,
  save: saveSyncPathRelation,
} = useDirectoryRelationDialog<ScrapePath>({
  loadOptions: async (directory) => {
    const result = await fetchSyncPaths(http, {
      page: 1,
      page_size: FETCH_ALL_PAGE_SIZE,
      source_type: directory.source_type,
    })
    return result.list.map((item) => ({
      id: item.id,
      label: `#${item.id} - ${item.source_type} - ${item.remote_path}`,
    }))
  },
  loadRelated: async (directory) => (await fetchScrapeSyncPathIDs(http, directory.id)) || [],
  saveRelations: (directory, ids) => saveScrapeSyncPathIDs(http, directory.id, ids),
  loadErrorFallbackMessage: '加载关联同步目录失败',
  saveSuccessFallbackMessage: '关联同步目录成功',
  saveErrorFallbackMessage: '关联同步目录失败',
  publicMessages: { ...syncPathPublicMessages, ...scrapePathErrorOptions.publicMessages },
  onSaved: (result) => {
    presentOperationResult(result, '关联同步目录成功')
  },
  onSaveError: (error) => {
    reportError(error, '关联同步目录失败')
  },
})

const onScraperEvent = () => {
  updatePathesStatus()
}

useRealtimeEvent('scraper_task_start', onScraperEvent, () => void loadPathes())
useRealtimeEvent('scraper_task_complete', onScraperEvent)
useRealtimeEvent('scraper_item_complete', onScraperEvent)

useDirectoryOperationRefresh(() => loadPathes())

onMounted(async () => {
  await loadPathes()
  if (accountsRequestGate.isActive()) await loadAccounts()
})
</script>

<style scoped>
.scrape-pathes-page {
  min-height: 100%;
  padding: 0;
}

.header-actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.pathes-content {
  padding: 0;
}

.pathes-status-filter {
  margin-bottom: 16px;
}

.pathes-state-block :deep(.qms-list-state) {
  margin-bottom: 20px;
}

.card-path-group {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
  max-width: 100%;
}

.card-path {
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
  word-break: break-all;
  line-height: 1.4;
}

.source-tag {
  flex-shrink: 0;
}

.scrape-last-run {
  flex-wrap: wrap;
  gap: 4px 8px;
}

.scrape-run-summary {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
}

.status-row {
  display: flex;
  align-items: center;
}

.card-tool-trigger {
  display: inline-flex;
}

@media (max-width: 768px) {
  .pathes-status-filter {
    margin-bottom: 12px;
  }
}

@media (max-width: 480px) {
  .toggle-row {
    flex-direction: row;
    align-items: center;
    justify-content: space-between;
  }
}
</style>
