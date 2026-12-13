<template>
  <div class="sync-directories-page">
    <PageHeader>
      <template #actions>
        <div class="header-actions">
          <el-button
            :size="isMobile ? 'small' : 'default'"
            :icon="List"
            @click="openStrmResultsDialog"
            >处理结果</el-button
          >
          <el-button
            type="primary"
            :size="isMobile ? 'small' : 'default'"
            :icon="Plus"
            @click="handleAdd"
            >添加同步目录</el-button
          >
        </div>
      </template>
      <template #stats>
        <PageStats :items="stats" />
      </template>
    </PageHeader>

    <div class="directories-content">
      <StatusFilterBar
        v-if="directories.length > 0"
        v-model="statusFilter"
        :options="statusFilterOptions"
        :is-mobile="isMobile"
        mobile-mode="pills"
        :size="isMobile ? 'small' : 'default'"
        aria-label="按状态筛选"
        class="directories-status-filter"
      />

      <div class="directories-grid" v-if="filteredDirectories.length > 0">
        <EntityCard
          class="directory-card"
          v-for="row in filteredDirectories"
          :key="row.id"
          :status-tone="getDirectoryRunStatusTone(row)"
        >
          <template #header>
            <div class="card-title-wrapper">
              <el-tooltip :content="'目录 ID：' + row.base_cid" placement="bottom">
                <span class="card-id qms-tabular">#{{ row.id }}</span>
              </el-tooltip>
              <div class="card-path-group">
                <span class="card-path">{{ row.remote_path }}</span>
                <CopyTextButton
                  v-if="row.remote_path"
                  :text="row.remote_path"
                  icon-only
                  aria-label="复制远端路径"
                />
              </div>
            </div>
            <el-tag :type="sourceTypeTagMap[row.source_type]" class="source-tag" effect="light">
              {{ sourceTypeMap[row.source_type] }}
            </el-tag>
          </template>

          <div class="card-body">
            <div class="qms-grouped-list info-list">
              <div class="qms-grouped-row info-row" v-if="row.source_type !== 'local'">
                <span class="info-label">
                  <el-icon class="info-icon"><User /></el-icon>
                  <span>关联账号</span>
                </span>
                <span class="info-value">{{ row.account_name }}</span>
              </div>

              <div class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><Folder /></el-icon>
                  <span>目标路径</span>
                </span>
                <div class="info-value-group">
                  <span class="info-value path-value qms-mono">{{ GetFullPath(row) }}</span>
                  <CopyTextButton :text="GetFullPath(row)" icon-only aria-label="复制目标路径" />
                </div>
              </div>

              <div class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><Calendar /></el-icon>
                  <span>添加时间</span>
                </span>
                <span class="info-value qms-tabular">{{ formatDateTime(row.created_at) }}</span>
              </div>

              <div class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><Refresh /></el-icon>
                  <span>最后同步</span>
                </span>
                <span class="info-value qms-tabular">{{
                  row.last_sync_at ? formatDateTime(row.last_sync_at) : '从未同步'
                }}</span>
              </div>

              <div class="qms-grouped-row info-row toggle-row">
                <el-tooltip
                  content="开启后会根据 STRM 设置中的 Cron 表达式定时同步数据，如果该同步目录内的资源变动概率较小，建议关闭定时同步"
                  placement="top"
                  popper-class="qms-contained-tooltip"
                  append-to="body"
                >
                  <span class="info-label with-tooltip">
                    <el-icon class="info-icon"><Timer /></el-icon>
                    <span>定时同步</span>
                    <el-icon class="help-icon"><QuestionFilled /></el-icon>
                  </span>
                </el-tooltip>
                <el-switch
                  v-model="row.enable_cron"
                  :active-value="true"
                  :inactive-value="false"
                  :loading="isCronToggling(row.id)"
                  aria-label="定时同步"
                  @change="toggleCron(row)"
                />
              </div>

              <div class="qms-grouped-row info-row" v-if="row.source_type !== 'local'">
                <span class="info-label">
                  <el-icon class="info-icon"><Upload /></el-icon>
                  <span>目录监控上传</span>
                </span>
                <span class="info-value">
                  <el-tag :type="getDirectoryUploadStatusType(row)" size="small" effect="light">
                    {{ getDirectoryUploadStatusText(row) }}
                  </el-tag>
                </span>
              </div>

              <div class="qms-grouped-row info-row" v-if="getDirectoryUploadRules(row).length > 0">
                <span class="info-label">
                  <el-icon class="info-icon"><Folder /></el-icon>
                  <span>监控目录</span>
                </span>
                <div class="info-value-group">
                  <span class="info-value path-value qms-mono">
                    {{ getDirectoryUploadPathText(row) }}
                  </span>
                  <CopyTextButton
                    v-if="getDirectoryUploadCopyText(row)"
                    :text="getDirectoryUploadCopyText(row)"
                    icon-only
                    aria-label="复制监控目录"
                  />
                </div>
              </div>
            </div>

            <div class="status-row">
              <div class="status-indicator" :class="getDirectoryRunStatusClass(row)">
                <el-icon v-if="row.is_running === 2" class="rotating"><Loading /></el-icon>
                <el-icon v-else-if="row.is_running === 1"><Clock /></el-icon>
                <el-icon v-else><CircleCheck /></el-icon>
                <span>{{ getDirectoryRunStatusText(row) }}</span>
              </div>
            </div>
          </div>

          <template #footer>
            <div
              class="card-footer"
              :class="{ 'card-footer--single-primary': !hasDualPrimaryActions(row) }"
            >
              <div class="card-footer__primary">
                <template v-if="row.is_running === 0">
                  <el-button
                    v-if="row.source_type === '115' || row.source_type === 'baidupan'"
                    type="warning"
                    size="small"
                    plain
                    :loading="getStartingMode(row.id) === 'full'"
                    :disabled="getStartingMode(row.id) === 'inc'"
                    aria-label="全量同步"
                    @click="handleFullStart(row)"
                  >
                    全量同步
                  </el-button>
                  <el-button
                    type="success"
                    size="small"
                    plain
                    :loading="getStartingMode(row.id) === 'inc'"
                    :disabled="getStartingMode(row.id) === 'full'"
                    :aria-label="getStartButtonText(row)"
                    @click="handleStart(row)"
                  >
                    {{ getStartButtonText(row) }}
                  </el-button>
                </template>
                <InlineConfirmPopover
                  v-else
                  title="确定停止该同步任务吗？"
                  description="将请求中断当前同步任务，可随时重新启动。"
                  confirm-text="停止"
                  confirm-type="warning"
                  :loading="isStopping(row.id)"
                  :disabled="isStopping(row.id)"
                  @confirm="handleStop(row)"
                >
                  <template #reference>
                    <el-button
                      type="warning"
                      size="small"
                      plain
                      :icon="VideoPause"
                      :loading="isStopping(row.id)"
                      aria-label="停止同步"
                    >
                      停止
                    </el-button>
                  </template>
                </InlineConfirmPopover>
              </div>

              <div class="card-footer__secondary">
                <el-tooltip
                  v-if="hasEnabledDirectoryUploadRules(row)"
                  content="目录监控扫描"
                  placement="top"
                >
                  <el-button
                    class="qms-card-tool"
                    circle
                    :icon="Refresh"
                    :loading="isDirectoryUploadScanning(row)"
                    aria-label="目录监控扫描"
                    @click="scanDirectoryUploadRule(row)"
                  />
                </el-tooltip>
                <el-tooltip content="编辑同步目录" placement="top">
                  <el-button
                    class="qms-card-tool"
                    circle
                    :icon="Edit"
                    aria-label="编辑同步目录"
                    @click="handleEdit(row)"
                  />
                </el-tooltip>
                <el-tooltip content="关联刮削目录" placement="top">
                  <el-button
                    class="qms-card-tool"
                    circle
                    :icon="Link"
                    aria-label="关联刮削目录"
                    @click="openScrapePathDialog(row)"
                  />
                </el-tooltip>
                <el-tooltip
                  v-if="needsDeleteActionDialog(row)"
                  content="删除同步目录"
                  placement="top"
                >
                  <el-button
                    class="qms-card-tool qms-card-tool--danger"
                    circle
                    :icon="Delete"
                    :loading="isDeleting(row.id)"
                    :disabled="isDeleting(row.id)"
                    aria-label="删除同步目录"
                    @click="openDeleteDialog(row)"
                  />
                </el-tooltip>
                <InlineConfirmPopover
                  v-else
                  title="确定要删除该同步目录吗？"
                  :description="`不会删除已经同步的元数据和 STRM 文件，将删除同步目录“${row.local_path}”。`"
                  confirm-text="确定删除"
                  confirm-type="danger"
                  placement="top-end"
                  :loading="isDeleting(row.id)"
                  :disabled="isDeleting(row.id)"
                  @confirm="handleDelete(row)"
                >
                  <template #reference="{ open }">
                    <span class="card-tool-trigger">
                      <el-tooltip :disabled="open" content="删除同步目录" placement="top">
                        <el-button
                          class="qms-card-tool qms-card-tool--danger"
                          circle
                          :icon="Delete"
                          :loading="isDeleting(row.id)"
                          :disabled="isDeleting(row.id)"
                          aria-label="删除同步目录"
                        />
                      </el-tooltip>
                    </span>
                  </template>
                </InlineConfirmPopover>
              </div>
            </div>
          </template>
        </EntityCard>
      </div>

      <div class="qms-card empty-state" v-else-if="directories.length > 0 && !loading">
        <el-empty description="当前状态下暂无同步目录" :image-size="80">
          <el-button @click="statusFilter = 'all'">查看全部</el-button>
        </el-empty>
      </div>

      <div class="qms-card empty-state" v-else-if="!loading">
        <el-empty description="暂无同步目录" :image-size="80">
          <el-button type="primary" :icon="Plus" @click="handleAdd">添加同步目录</el-button>
        </el-empty>
      </div>

      <div class="qms-card loading-state" v-if="loading">
        <el-icon class="loading-icon rotating"><Loading /></el-icon>
        <span>加载中…</span>
      </div>

      <DirectoryRelationDialog
        v-model="showScrapePathDialog"
        v-model:selected-ids="selectedScrapePathIds"
        title="关联刮削目录"
        tip="请选择要关联的本地类型刮削目录："
        info-message="STRM 同步完成 30 秒后，会自动触发已关联的刮削目录执行刮削"
        placeholder="请选择刮削目录"
        :options="scrapePathOptions"
        :loading="scrapePathsLoading"
        :saving="saveScrapePathLoading"
        :ready="scrapeRelationLoaded"
        :load-failed="scrapePathLoadFailed"
        :load-error="scrapePathLoadError"
        @reload="loadScrapePathRelation"
        @save="saveScrapePathRelation"
      />

      <el-dialog
        v-if="deleteTarget"
        v-model="showDeleteDialog"
        title="删除同步目录"
        width="min(500px, calc(100vw - 32px))"
        :close-on-click-modal="false"
        :close-on-press-escape="!isDeleting(deleteTarget.id)"
        :show-close="!isDeleting(deleteTarget.id)"
        :before-close="handleDeleteDialogBeforeClose"
        @closed="handleDeleteDialogClosed"
      >
        <div class="delete-sync-dialog">
          <p class="delete-sync-dialog__summary">
            不会删除已经同步的元数据和 STRM 文件，将删除同步目录“<span class="qms-mono">{{
              deleteTarget.local_path
            }}</span
            >”。
          </p>
          <p v-if="deleteTargetRules.length > 0" class="delete-sync-dialog__rules-note">
            当前同步目录关联了
            {{ deleteTargetRules.length }} 条目录监控规则，请选择删除后的处理方式：
          </p>
          <p v-else class="delete-sync-dialog__rules-note">
            目录监控规则未能加载，请选择若存在关联目录监控规则时的处理方式：
          </p>
          <el-radio-group
            v-model="deleteDirectoryUploadAction"
            :disabled="isDeleting(deleteTarget.id)"
            class="delete-sync-dialog__options"
          >
            <label class="delete-sync-dialog__option">
              <el-radio value="detach">转为独立监控（推荐）</el-radio>
              <span class="delete-sync-dialog__option-desc">
                保留关联的目录监控规则，自动解绑为独立监控并沿用当前 STRM 输出设置。
              </span>
            </label>
            <label class="delete-sync-dialog__option">
              <el-radio value="delete">一并删除关联规则</el-radio>
              <span class="delete-sync-dialog__option-desc">
                删除同步目录的同时，一并删除绑定到该同步目录的全部目录监控规则。
              </span>
            </label>
          </el-radio-group>
        </div>
        <template #footer>
          <div class="delete-sync-dialog__footer">
            <el-button :disabled="isDeleting(deleteTarget.id)" @click="showDeleteDialog = false">
              取消
            </el-button>
            <el-button
              type="danger"
              :loading="isDeleting(deleteTarget.id)"
              :disabled="isDeleting(deleteTarget.id)"
              @click="confirmDeleteWithAction"
            >
              确定删除
            </el-button>
          </div>
        </template>
      </el-dialog>

      <PageFooterTips title="使用说明">
        <div class="qms-footer-tips__groups">
          <div class="qms-footer-tips__group">
            <div class="qms-footer-tips__group-title">
              <el-icon><Warning /></el-icon>
              <span>115 网盘</span>
            </div>
            <div class="qms-footer-tips__list">
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">•</span>
                <span
                  >无法感知网盘文件夹重命名等操作；如果同步后的文件夹名称不对，可以手动点击<strong
                    >“全量同步”</strong
                  ></span
                >
              </div>
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">•</span>
                <span
                  >“全量同步”会删除所有缓存数据（不会删除本地文件），然后重新同步网盘文件变更</span
                >
              </div>
              <div class="qms-footer-tips__item qms-footer-tips__item--highlight">
                <span class="qms-footer-tips__bullet">•</span>
                <span
                  >请按照电影和电视剧分开添加同步目录，电影的同步速度非常快，电视剧的同步速度较慢</span
                >
              </div>
            </div>
          </div>
          <div class="qms-footer-tips__group">
            <div class="qms-footer-tips__group-title">
              <el-icon><Timer /></el-icon>
              <span>百度网盘</span>
            </div>
            <div class="qms-footer-tips__list">
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">•</span>
                <span
                  >只查询上次同步时间之后修改的文件列表，不会查询所有文件、无法感知文件和文件夹删除</span
                >
              </div>
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">•</span>
                <span
                  >增量同步目前只能单线程执行；每分钟最多 8 次请求，每次最多 1000
                  个文件。单次变更超过 8000 个文件时，同步会比较慢</span
                >
              </div>
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">•</span>
                <span>“全量同步”会删除所有缓存数据（不会删除本地文件），然后递归查询所有文件</span>
              </div>
              <div class="qms-footer-tips__item qms-footer-tips__item--highlight">
                <span class="qms-footer-tips__bullet">•</span>
                <span>每天第一次同步会执行“全量同步”，后续同步会执行“增量同步”</span>
              </div>
            </div>
          </div>
        </div>
      </PageFooterTips>
    </div>

    <StrmResultsDialog v-if="strmResultsMounted" v-model="showStrmResultsDialog" />
  </div>
</template>

<script setup lang="ts">
import { useDirectoryOperationRefresh } from '@/composables/useDirectoryOperationRefresh'
import type { SettingsSaveResult } from '@/api/types'
import {
  deleteSyncPath,
  directoryUploadScanResult,
  fetchDirectoryUploadRules,
  fetchSyncPaths,
  fetchSyncPathScrapeRelations,
  saveSyncPathScrapeRelations,
  scanSyncPathDirectoryUpload,
  startSyncPath,
  stopSyncPath,
  syncPathPublicMessages,
  toggleSyncPathCron,
  type SyncPath,
  type SyncPathDeleteDirectoryUploadAction,
} from '@/api/syncPaths'
import { fetchScrapePaths } from '@/api/scrapePaths'
import { parseHttpError } from '@/http/errors'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { showOperationResult as notifyOperationResult } from '@/utils/operationFeedback'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import EntityCard from '@/components/common/EntityCard.vue'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageFooterTips from '@/components/common/PageFooterTips.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import PageStats from '@/components/common/PageStats.vue'
import StatusFilterBar from '@/components/common/StatusFilterBar.vue'
import DirectoryRelationDialog from '@/components/sync/DirectoryRelationDialog.vue'
import { useDeviceType } from '@/composables/useDeviceType'
import { useDirectoryRelationDialog } from '@/composables/useDirectoryRelationDialog'
import { useRealtimeEvent } from '@/composables/useRealtimeEvents'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useHttpClient } from '@/http/client'
import {
  Calendar,
  CircleCheck,
  Clock,
  Delete,
  Edit,
  Files,
  Folder,
  Link,
  List,
  Loading,
  Plus,
  QuestionFilled,
  Refresh,
  Timer,
  User,
  Upload,
  VideoPause,
  Warning,
} from '@element-plus/icons-vue'
import { ElMessage } from 'element-plus'
import { computed, defineAsyncComponent, onBeforeUnmount, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import {
  getDirectoryRunStatusClass,
  getDirectoryRunStatusText,
  getDirectoryRunStatusTone,
} from '@/utils/directoryRunStatusUtils'
import { sourceTypeTagMap, sourceTypeMap } from '@/utils/sourceTypeUtils'
import {
  resetSyncTaskEventSequences,
  shouldApplySyncTaskEvent,
} from '@/utils/syncTaskEventSequence'
import { formatDateTime } from '@/utils/timeUtils'
import { isSyncTaskTerminal } from '@/utils/syncTaskStatusUtils'
import {
  formatDirectoryUploadPathSummary,
  formatDirectoryUploadStatus,
  getEnabledDirectoryUploadRules,
  groupDirectoryUploadRulesBySyncPath,
} from '@/utils/directoryUploadRules'
import type { DirectoryUploadRule } from '@/types/directoryUpload'
import type { SyncLedgerState } from '@/types/syncTaskStream'

type SyncDirectory = SyncPath

type SyncDirectoryStatusFilter = 'all' | 'running' | 'waiting' | 'idle' | 'cron'

interface SyncTaskEventPayload extends SyncLedgerState {
  sync_id?: number
  sync_path_id: number
  status?: number
  sequence?: number
  event_time?: number
  is_running?: number
  deleted?: boolean
}

const { isMobile } = useDeviceType()
const http = useHttpClient()
const showOperationResult = (result: SettingsSaveResult, fallbackMessage: string) => {
  if (result.submitted) ElMessage.info(result.message || '已提交，等待后台处理')
  else notifyOperationResult(result, fallbackMessage, { includeFallbackWithWarnings: false })
}

const router = useRouter()

const StrmResultsDialog = defineAsyncComponent(
  () => import('@/components/sync/StrmResultsDialog.vue'),
)
const showStrmResultsDialog = ref(false)
const strmResultsMounted = ref(false)
const openStrmResultsDialog = () => {
  strmResultsMounted.value = true
  showStrmResultsDialog.value = true
}

const directories = ref<SyncDirectory[]>([])
const statusFilter = ref<SyncDirectoryStatusFilter>('all')
const startingModes = ref<Map<number, 'full' | 'inc'>>(new Map())
const stoppingIds = ref<Set<number>>(new Set())
const cronTogglingIds = ref<Set<number>>(new Set())
const deletingIds = ref<Set<number>>(new Set())
const scanningUploadIds = ref<Set<number>>(new Set())
const showDeleteDialog = ref(false)
const deleteTarget = ref<SyncDirectory | null>(null)
const deleteDirectoryUploadAction = ref<SyncPathDeleteDirectoryUploadAction>('detach')
const getStartingMode = (id: number) => startingModes.value.get(id) ?? null
const isStopping = (id: number) => stoppingIds.value.has(id)
const isCronToggling = (id: number) => cronTogglingIds.value.has(id)
const isDeleting = (id: number) => deletingIds.value.has(id)
const directoryUploadRules = ref<Record<number, DirectoryUploadRule[]>>({})
const directoryUploadRulesLoadFailed = ref(false)
const loading = ref(false)
const total = ref(0)
const currentPage = ref(1)
const pageSize = ref(9999)
const directoryRequestGate = useActiveRequestGate()
const statusRequestGate = useActiveRequestGate()
let statusRefreshInFlight = false
let statusRefreshPending = false
let statusErrorNotified = false

const {
  visible: showScrapePathDialog,
  selectedIds: selectedScrapePathIds,
  options: scrapePathOptions,
  loading: scrapePathsLoading,
  saving: saveScrapePathLoading,
  ready: scrapeRelationLoaded,
  loadFailed: scrapePathLoadFailed,
  loadError: scrapePathLoadError,
  open: openScrapePathDialog,
  reload: loadScrapePathRelation,
  save: saveScrapePathRelation,
} = useDirectoryRelationDialog<SyncDirectory>({
  loadOptions: async () => {
    const data = await fetchScrapePaths(http, { source_type: 'local' })
    return (data || []).map((item) => ({
      id: item.id,
      label: `#${item.id} - ${item.source_path}`,
    }))
  },
  loadRelated: (directory) => fetchSyncPathScrapeRelations(http, directory.id),
  saveRelations: (directory, ids) => saveSyncPathScrapeRelations(http, directory.id, ids),
  loadErrorFallbackMessage: '加载关联刮削目录失败',
  saveSuccessFallbackMessage: '关联刮削目录成功',
  saveErrorFallbackMessage: '关联刮削目录失败',
  publicMessages: syncPathPublicMessages,
})

onBeforeUnmount(() => {
  statusRefreshPending = false
})

const lastSyncPathEventSequence = new Map<number, number>()
const lastSyncPathEventTime = new Map<number, number>()

const runningCount = computed(() => directories.value.filter((d) => d.is_running === 2).length)
const waitingCount = computed(() => directories.value.filter((d) => d.is_running === 1).length)
const idleCount = computed(() => directories.value.filter((d) => d.is_running === 0).length)
const cronEnabledCount = computed(() => directories.value.filter((d) => d.enable_cron).length)
const statusFilterOptions = computed<{ label: string; value: SyncDirectoryStatusFilter }[]>(() => [
  { label: `全部 (${directories.value.length})`, value: 'all' },
  { label: `运行中 (${runningCount.value})`, value: 'running' },
  { label: `等待中 (${waitingCount.value})`, value: 'waiting' },
  { label: `空闲 (${idleCount.value})`, value: 'idle' },
  { label: `定时同步 (${cronEnabledCount.value})`, value: 'cron' },
])
const filteredDirectories = computed(() => {
  switch (statusFilter.value) {
    case 'running':
      return directories.value.filter((d) => d.is_running === 2)
    case 'waiting':
      return directories.value.filter((d) => d.is_running === 1)
    case 'idle':
      return directories.value.filter((d) => d.is_running === 0)
    case 'cron':
      return directories.value.filter((d) => d.enable_cron)
    default:
      return directories.value
  }
})
const stats = computed(() => [
  { icon: Files, value: directories.value.length, label: '总目录数', tone: 'total' },
  { icon: Loading, value: runningCount.value, label: '运行中', tone: 'running' },
  { icon: Clock, value: waitingCount.value, label: '等待中', tone: 'waiting' },
  { icon: Timer, value: cronEnabledCount.value, label: '定时同步', tone: 'cron' },
])

const getDirectoryUploadRules = (row: SyncDirectory): DirectoryUploadRule[] => {
  return directoryUploadRules.value[row.id] || []
}

const deleteTargetRules = computed(() =>
  deleteTarget.value ? getDirectoryUploadRules(deleteTarget.value) : [],
)

const needsDeleteActionDialog = (row: SyncDirectory): boolean =>
  getDirectoryUploadRules(row).length > 0 || directoryUploadRulesLoadFailed.value

const hasEnabledDirectoryUploadRules = (row: SyncDirectory): boolean => {
  return getEnabledDirectoryUploadRules(getDirectoryUploadRules(row)).length > 0
}

const isDirectoryUploadScanning = (row: SyncDirectory): boolean => {
  return scanningUploadIds.value.has(row.id)
}

const getDirectoryUploadStatusText = (row: SyncDirectory): string => {
  return formatDirectoryUploadStatus(
    getDirectoryUploadRules(row),
    true,
    directoryUploadRulesLoadFailed.value,
  )
}

const getDirectoryUploadStatusType = (
  row: SyncDirectory,
): 'success' | 'info' | 'warning' | 'danger' => {
  if (directoryUploadRulesLoadFailed.value) {
    return 'danger'
  }
  const rules = getDirectoryUploadRules(row)
  if (rules.length === 0) {
    return 'info'
  }
  return getEnabledDirectoryUploadRules(rules).length > 0 ? 'success' : 'warning'
}

const getDirectoryUploadPathText = (row: SyncDirectory): string => {
  return formatDirectoryUploadPathSummary(getDirectoryUploadRules(row))
}

const getDirectoryUploadCopyText = (row: SyncDirectory): string => {
  return getDirectoryUploadRules(row)
    .map((rule) => rule.monitor_path?.trim())
    .filter(Boolean)
    .join('\n')
}

const getStartButtonText = (row: SyncDirectory) => {
  return `${row.source_type === '115' || row.source_type === 'baidupan' ? '增量' : ''}同步`
}

const hasDualPrimaryActions = (row: SyncDirectory) =>
  row.is_running === 0 && (row.source_type === '115' || row.source_type === 'baidupan')

const GetFullPath = (row: SyncDirectory) => {
  if (row.source_type === 'local') {
    return row.local_path
  }
  const localPath = row.local_path || ''
  const rawSubPath = row.root_local_path || row.remote_path || ''
  const useBackslash = localPath.includes('\\') && !localPath.includes('/')
  const separator = useBackslash ? '\\' : '/'
  const cleanSubPath = rawSubPath
    .replace(/^[/\\]+/, '')
    .replace(useBackslash ? /\//g : /\\/g, separator)
  if (!cleanSubPath) {
    return localPath
  }
  if (!localPath) {
    return rawSubPath
  }
  const cleanLocalPath = localPath.replace(/[/\\]+$/, '')
  return `${cleanLocalPath}${separator}${cleanSubPath}`
}

const reportRequestError = (error: unknown, fallbackMessage: string) => {
  return notifyHttpError(error, fallbackMessage, {
    publicMessages: syncPathPublicMessages,
    fallbackMessage,
  })
}

const loadDirectories = async () => {
  if (!directoryRequestGate.isActive()) return
  const requestId = directoryRequestGate.next()
  statusRefreshPending = false
  statusRequestGate.invalidate()
  try {
    loading.value = true
    const data = await fetchSyncPaths(
      http,
      {
        page: currentPage.value,
        page_size: pageSize.value,
      },
      { timeout: 5000 },
    )
    if (!directoryRequestGate.isCurrent(requestId)) return
    statusRequestGate.invalidate()
    directories.value = data.list
    total.value = data.total
    statusErrorNotified = false
    await loadDirectoryUploadRules(requestId)
  } catch (error) {
    if (directoryRequestGate.isCurrent(requestId)) reportRequestError(error, '加载同步目录失败')
  } finally {
    if (directoryRequestGate.isCurrent(requestId)) loading.value = false
  }
}

const loadDirectoryUploadRules = async (requestId: number) => {
  directoryUploadRulesLoadFailed.value = false
  try {
    const rules = await fetchDirectoryUploadRules(http)
    if (!directoryRequestGate.isCurrent(requestId)) return
    directoryUploadRules.value = groupDirectoryUploadRulesBySyncPath(rules)
  } catch (error) {
    if (!directoryRequestGate.isCurrent(requestId)) return
    const failure = reportRequestError(error, '加载目录监控上传规则失败')
    if (failure.shouldNotify) {
      directoryUploadRules.value = {}
      directoryUploadRulesLoadFailed.value = true
    }
  }
}

const updatePathesStatus = async () => {
  if (!statusRequestGate.isActive()) return
  if (statusRefreshInFlight) {
    statusRefreshPending = true
    return
  }
  const requestId = statusRequestGate.next()
  statusRefreshInFlight = true
  try {
    const data = await fetchSyncPaths(http, {
      page: currentPage.value,
      page_size: pageSize.value,
    })
    if (!statusRequestGate.isCurrent(requestId)) return
    statusErrorNotified = false
    for (const p of data.list) {
      const path = directories.value.find((pa) => pa.id === p.id)
      if (path) path.is_running = p.is_running
    }
  } catch (error) {
    if (!statusRequestGate.isCurrent(requestId)) return
    if (!statusErrorNotified) {
      statusErrorNotified = reportRequestError(error, '刷新同步目录状态失败').shouldNotify
    }
  } finally {
    statusRefreshInFlight = false
    if (statusRequestGate.isActive() && statusRefreshPending) {
      statusRefreshPending = false
      void updatePathesStatus()
    }
  }
}

const applySyncPathRunningStatus = (syncPathId: number, isRunning: number) => {
  const path = directories.value.find((item) => item.id === syncPathId)
  if (!path) {
    statusRequestGate.invalidate()
    void updatePathesStatus()
    return
  }
  if (path.is_running === isRunning) {
    return
  }
  if (statusRefreshInFlight) {
    statusRefreshPending = true
  }
  statusRequestGate.invalidate()
  path.is_running = isRunning
}

const patchSyncPathStatus = (raw: Record<string, unknown>) => {
  const payload = raw as unknown as SyncTaskEventPayload
  if (!payload.sync_path_id) {
    return
  }

  if (payload.deleted) {
    statusRequestGate.invalidate()
    lastSyncPathEventSequence.delete(payload.sync_id || payload.sync_path_id)
    void updatePathesStatus()
    return
  }

  // 旧任务的后台更新不代表当前目录的生成状态，也不能抬高目录事件水位。
  if (
    payload.ledger_status === 'running' ||
    payload.ledger_status === 'completed' ||
    payload.ledger_status === 'failed' ||
    payload.ledger_status === 'interrupted'
  ) {
    return
  }

  const lastEventTime = lastSyncPathEventTime.get(payload.sync_path_id) || 0
  if (payload.event_time && payload.event_time < lastEventTime) {
    return
  }
  if (payload.event_time) {
    lastSyncPathEventTime.set(payload.sync_path_id, payload.event_time)
  }

  const sequenceKey = payload.sync_id || payload.sync_path_id
  if (!shouldApplySyncTaskEvent(lastSyncPathEventSequence, sequenceKey, payload.sequence, false)) {
    return
  }

  if (typeof payload.is_running === 'number') {
    applySyncPathRunningStatus(payload.sync_path_id, payload.is_running)
    return
  }

  if (isSyncTaskTerminal(payload.status)) {
    applySyncPathRunningStatus(payload.sync_path_id, 0)
    return
  }
  if (payload.status === 0) {
    applySyncPathRunningStatus(payload.sync_path_id, 1)
    return
  }
  if (payload.status === 1) {
    applySyncPathRunningStatus(payload.sync_path_id, 2)
    return
  }
  if (!directories.value.some((item) => item.id === payload.sync_path_id)) {
    statusRequestGate.invalidate()
    void updatePathesStatus()
  }
}

const handleAdd = () => {
  router.push({ name: 'sync-directory-add' })
}

const handleEdit = (row: SyncDirectory) => {
  router.push({ name: 'sync-directory-edit', params: { id: row.id } })
}

const openDeleteDialog = (row: SyncDirectory) => {
  if (deletingIds.value.has(row.id)) return
  deleteTarget.value = row
  deleteDirectoryUploadAction.value = 'detach'
  showDeleteDialog.value = true
}

const handleDeleteDialogBeforeClose = (done: () => void) => {
  if (deleteTarget.value && deletingIds.value.has(deleteTarget.value.id)) return
  done()
}

const handleDeleteDialogClosed = () => {
  if (deleteTarget.value && deletingIds.value.has(deleteTarget.value.id)) return
  deleteTarget.value = null
}

const confirmDeleteWithAction = () => {
  if (!deleteTarget.value) return
  void handleDelete(deleteTarget.value, deleteDirectoryUploadAction.value)
}

const handleDelete = async (
  row: SyncDirectory,
  directoryUploadAction?: SyncPathDeleteDirectoryUploadAction,
) => {
  const id = row.id
  if (!directoryRequestGate.isActive() || deletingIds.value.has(id)) return
  deletingIds.value.add(id)
  try {
    const result = await deleteSyncPath(http, id, directoryUploadAction)
    if (!directoryRequestGate.isActive()) return
    if (deleteTarget.value?.id === id) {
      showDeleteDialog.value = false
      deleteTarget.value = null
    }
    showOperationResult(result, '删除同步目录成功')
    void loadDirectories()
  } catch (error) {
    if (!directoryRequestGate.isActive()) return
    reportRequestError(error, '删除同步目录失败')
  } finally {
    deletingIds.value.delete(id)
  }
}

const handleFullStart = async (row: SyncDirectory) => {
  const id = row.id
  if (!directoryRequestGate.isActive() || startingModes.value.has(id) || stoppingIds.value.has(id))
    return
  try {
    startingModes.value.set(id, 'full')

    const result = await startSyncPath(http, id, true)
    if (!directoryRequestGate.isActive()) return
    applySyncPathRunningStatus(id, Number(result.data?.is_running ?? 1))
    showOperationResult(result, `同步目录“${row.local_path}”请求已受理`)
  } catch (error) {
    if (!directoryRequestGate.isActive()) return
    reportRequestError(error, '启动同步目录失败')
  } finally {
    startingModes.value.delete(id)
  }
}

const handleStart = async (row: SyncDirectory) => {
  const id = row.id
  if (!directoryRequestGate.isActive() || startingModes.value.has(id) || stoppingIds.value.has(id))
    return
  try {
    startingModes.value.set(id, 'inc')

    const result = await startSyncPath(http, id)
    if (!directoryRequestGate.isActive()) return
    applySyncPathRunningStatus(id, Number(result.data?.is_running ?? 1))
    showOperationResult(result, `同步目录“${row.local_path}”请求已受理`)
  } catch (error) {
    if (!directoryRequestGate.isActive()) return
    reportRequestError(error, '启动同步目录失败')
  } finally {
    startingModes.value.delete(id)
  }
}

const handleStop = async (row: SyncDirectory) => {
  const id = row.id
  if (!directoryRequestGate.isActive() || stoppingIds.value.has(id) || startingModes.value.has(id))
    return
  try {
    stoppingIds.value.add(id)

    const result = await stopSyncPath(http, id)
    if (!directoryRequestGate.isActive()) return
    showOperationResult(result, '已请求停止同步任务')
  } catch (error) {
    if (!directoryRequestGate.isActive()) return
    reportRequestError(error, '停止同步目录失败')
  } finally {
    stoppingIds.value.delete(id)
  }
}

const scanDirectoryUploadRule = async (row: SyncDirectory) => {
  const id = row.id
  if (!directoryRequestGate.isActive() || scanningUploadIds.value.has(id)) return
  if (directoryUploadRulesLoadFailed.value) {
    ElMessage.warning('目录监控上传规则加载失败，请刷新后重试')
    return
  }
  const rules = getDirectoryUploadRules(row)
  if (rules.length === 0) {
    ElMessage.warning('该同步目录尚未配置目录监控上传')
    return
  }
  const enabledRules = getEnabledDirectoryUploadRules(rules)
  if (enabledRules.length === 0) {
    ElMessage.warning('目录监控上传未启用')
    return
  }

  scanningUploadIds.value.add(id)
  try {
    const data = await scanSyncPathDirectoryUpload(http, id)
    if (!directoryRequestGate.isActive()) return
    const accepted = data?.accepted
    const summary = data.submitted
      ? '扫描已提交，后台将继续处理'
      : typeof accepted === 'number'
        ? `扫描完成，已加入 ${accepted} 个候选文件`
        : '扫描已触发'
    showOperationResult(
      { ...data, message: [data.message?.trim(), summary].filter(Boolean).join('；') },
      summary,
    )
  } catch (error) {
    if (!directoryRequestGate.isActive()) return
    const failure = parseHttpError(error, {
      publicMessages: syncPathPublicMessages,
      fallbackMessage: '触发扫描失败',
    })
    if (!failure.shouldNotify) return
    const partial = directoryUploadScanResult(failure)
    if (partial) {
      console.error('触发扫描失败', failure.diagnostics)
      ElMessage.error(`已加入 ${partial.accepted} 个候选文件；${failure.message}`)
    } else {
      reportRequestError(error, '触发扫描失败')
    }
  } finally {
    scanningUploadIds.value.delete(id)
  }
}

const toggleCron = async (row: SyncDirectory) => {
  const id = row.id
  if (!directoryRequestGate.isActive() || cronTogglingIds.value.has(id)) return
  const nextEnabled = row.enable_cron
  cronTogglingIds.value.add(id)
  try {
    const result = await toggleSyncPathCron(http, id, nextEnabled)
    if (!directoryRequestGate.isActive()) return
    showOperationResult(result, nextEnabled ? '开启定时同步成功' : '关闭定时同步成功')
  } catch (error) {
    if (!directoryRequestGate.isActive()) return
    const currentRow = directories.value.find((item) => item.id === id)
    if (currentRow) currentRow.enable_cron = !nextEnabled
    reportRequestError(error, '切换定时同步状态失败')
  } finally {
    cronTogglingIds.value.delete(id)
  }
}

const onLegacySyncEvent = () => {
  void updatePathesStatus()
}

// 全局实时事件监听
useRealtimeEvent('sync_task_created', patchSyncPathStatus, () => {
  resetSyncTaskEventSequences(lastSyncPathEventSequence)
  lastSyncPathEventTime.clear()
  void loadDirectories()
})
useRealtimeEvent('sync_task_updated', patchSyncPathStatus)
useRealtimeEvent('sync_task_deleted', patchSyncPathStatus)
useRealtimeEvent('strm_sync_task_queued', patchSyncPathStatus)
useRealtimeEvent('strm_sync_task_start', onLegacySyncEvent)
useRealtimeEvent('strm_sync_task_complete', onLegacySyncEvent)

useDirectoryOperationRefresh(() => loadDirectories())

onMounted(() => {
  loadDirectories()
})
</script>

<style scoped>
.sync-directories-page {
  position: relative;
  min-height: 100%;
  padding: 0;
}

.header-actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.directories-content {
  padding: 0;
}

.directories-status-filter {
  margin-bottom: 16px;
}

.directories-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(420px, 1fr));
  gap: 16px;
  margin-bottom: 20px;
}

.card-title-wrapper {
  flex: 1;
  min-width: 0;
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.card-path-group {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
  max-width: 100%;
}

.card-id {
  display: inline-block;
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 500;
  color: var(--qms-text-secondary);
  background: var(--qms-bg-grouped);
  padding: 2px 8px;
  border-radius: var(--qms-radius-pill);
  flex-shrink: 0;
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

.info-list {
  width: 100%;
}

.info-row {
  min-height: 40px;
}

.info-label {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary);
}

.info-label.with-tooltip {
  cursor: help;
}

.info-icon {
  font-size: 14px;
  color: var(--qms-text-muted);
}

.help-icon {
  font-size: 14px;
  color: var(--qms-text-muted);
}

.info-value-group {
  display: inline-flex;
  align-items: center;
  justify-content: flex-end;
  gap: 4px;
  min-width: 0;
  max-width: 76%;
}

.info-value {
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-primary);
  text-align: right;
  word-break: break-word;
}

.path-value {
  font-size: var(--qms-font-size-caption, 12.5px);
  word-break: break-all;
}

.status-row {
  display: flex;
  align-items: center;
}

.status-indicator {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 4px 10px;
  border-radius: var(--qms-radius-pill);
  font-size: var(--qms-font-size-caption, 12.5px);
  font-weight: 500;
}

.status-indicator.status-running {
  background: var(--qms-success-soft);
  color: var(--qms-success);
}

.status-indicator.status-waiting {
  background: var(--qms-warning-soft);
  color: var(--qms-warning);
}

.status-indicator.status-idle {
  background: var(--qms-info-soft);
  color: var(--qms-text-secondary);
}

.rotating {
  animation: rotate 1s linear infinite;
}

@keyframes rotate {
  from {
    transform: rotate(0deg);
  }
  to {
    transform: rotate(360deg);
  }
}

.directory-card :deep(.qms-entity-card__footer) {
  padding: 12px 16px;
}

.card-footer {
  width: 100%;
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  align-items: center;
  gap: 6px;
}

.card-footer__primary,
.card-footer__secondary {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.card-footer__primary {
  flex-wrap: wrap;
}

.card-footer__primary :deep(.el-button) {
  padding: 5px 9px;
}

.card-footer__secondary {
  justify-content: flex-end;
  flex-wrap: nowrap;
  width: max-content;
}

.card-tool-trigger {
  display: inline-flex;
}

.card-footer :deep(.el-button + .el-button) {
  margin-left: 0;
}

.empty-state {
  padding: 40px 20px;
  margin-bottom: 20px;
  text-align: center;
}

.loading-state {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  padding: 48px 20px;
  margin-bottom: 20px;
  color: var(--qms-text-secondary);
  gap: 12px;
}

.loading-icon {
  font-size: 28px;
  color: var(--qms-brand);
}

.delete-sync-dialog {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.delete-sync-dialog__summary,
.delete-sync-dialog__rules-note {
  margin: 0;
  font-size: var(--qms-font-size-sub, 13.5px);
  line-height: 1.55;
  color: var(--qms-text-regular);
  overflow-wrap: anywhere;
}

.delete-sync-dialog__rules-note {
  font-weight: 500;
  color: var(--qms-text-primary);
}

.delete-sync-dialog__options {
  display: flex;
  flex-direction: column;
  align-items: stretch;
  gap: 10px;
}

.delete-sync-dialog__option {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 10px 12px;
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-inner);
  background: var(--qms-bg-grouped);
  cursor: pointer;
}

.delete-sync-dialog__option-desc {
  padding-left: 24px;
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1.5;
  color: var(--qms-text-secondary);
}

.delete-sync-dialog__footer {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}

.delete-sync-dialog__footer :deep(.el-button + .el-button) {
  margin-left: 0;
}

@media (max-width: 768px) {
  .header-actions {
    flex-wrap: wrap;
  }

  .directories-status-filter {
    margin-bottom: 12px;
  }

  .directories-grid {
    grid-template-columns: 1fr;
    gap: 12px;
  }

  .directory-card :deep(.qms-entity-card__footer) {
    padding: 10px 16px;
  }

  .card-footer:not(.card-footer--single-primary) {
    grid-template-columns: 1fr;
    gap: 10px;
  }

  .card-footer:not(.card-footer--single-primary) .card-footer__primary {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(112px, 1fr));
    width: 100%;
  }

  .card-footer:not(.card-footer--single-primary) .card-footer__secondary {
    display: flex;
    justify-content: flex-end;
    width: 100%;
  }

  .card-footer:not(.card-footer--single-primary) .card-footer__primary :deep(.el-button) {
    width: 100%;
  }

  .card-footer__secondary :deep(.el-button.is-circle) {
    flex: 0 0 auto;
  }
}

@media (max-width: 480px) {
  .info-row {
    flex-direction: column;
    align-items: flex-start;
    gap: 4px;
  }

  .info-value-group {
    max-width: 100%;
    justify-content: flex-start;
  }

  .info-value {
    text-align: left;
  }

  .toggle-row {
    flex-direction: row;
    align-items: center;
    justify-content: space-between;
  }
}

@media (prefers-reduced-motion: reduce) {
  .rotating {
    animation: none;
  }
}
</style>
