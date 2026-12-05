<template>
  <div class="scrape-pathes-page">
    <PageHeader>
      <template #actions>
        <div class="header-actions">
          <el-button type="primary" :icon="Plus" @click="goToAdd">添加刮削目录</el-button>
        </div>
      </template>
      <template #stats>
        <PageStats :items="stats" />
      </template>
    </PageHeader>

    <div class="pathes-content">
      <div v-if="pathes.length > 0" class="status-filter-bar">
        <el-segmented
          v-model="statusFilter"
          :options="statusFilterOptions"
          :size="isMobile ? 'small' : 'default'"
          aria-label="按状态筛选"
        />
      </div>

      <div class="pathes-grid" v-if="filteredPathes.length > 0">
        <EntityCard
          class="path-card"
          v-for="row in filteredPathes"
          :key="row.id"
          :status-tone="getPathStatusTone(row)"
        >
          <template #header>
            <div class="card-title-wrapper">
              <el-tooltip :content="'目录 ID：' + row.id" placement="bottom">
                <span class="card-id qms-tabular">#{{ row.id }}</span>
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
            <div class="qms-grouped-list info-list">
              <div class="qms-grouped-row info-row" v-if="row.source_type !== 'local'">
                <span class="info-label">
                  <el-icon class="info-icon"><User /></el-icon>
                  <span>关联账号</span>
                </span>
                <span class="info-value">{{ getAccountName(row.account_id) }}</span>
              </div>

              <div class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><VideoCamera /></el-icon>
                  <span>媒体类型</span>
                </span>
                <span class="info-value">{{ getMediaTypeText(row.media_type) }}</span>
              </div>

              <div class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><Folder /></el-icon>
                  <span>目标路径</span>
                </span>
                <div class="info-value-group">
                  <span class="info-value path-value qms-mono">{{
                    row.scrape_type === 'only_scrape' ? '-' : row.dest_path
                  }}</span>
                  <CopyTextButton
                    v-if="row.scrape_type !== 'only_scrape' && row.dest_path"
                    :text="row.dest_path"
                    icon-only
                    aria-label="复制目标路径"
                  />
                </div>
              </div>

              <div class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><Operation /></el-icon>
                  <span>操作方式</span>
                </span>
                <span class="info-value">{{ getScrapeTypeText(row.scrape_type) }}</span>
              </div>

              <div class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><Sort /></el-icon>
                  <span>整理方式</span>
                </span>
                <span class="info-value">{{ getRenameTypeText(row.rename_type) }}</span>
              </div>

              <div class="qms-grouped-row info-row toggle-row">
                <span class="info-label">
                  <el-icon class="info-icon"><Timer /></el-icon>
                  <span>定时任务</span>
                </span>
                <el-switch
                  v-model="row.enable_cron"
                  :active-value="true"
                  :inactive-value="false"
                  :loading="row.cronToggling"
                  aria-label="定时任务"
                  @change="toggleCron(row)"
                />
              </div>

              <div class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><Calendar /></el-icon>
                  <span>创建时间</span>
                </span>
                <span class="info-value qms-tabular">{{
                  formatDateTime(row.created_at || 0)
                }}</span>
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
            <div class="card-footer">
              <div class="card-footer__primary">
                <el-button
                  v-if="row.is_running === 0"
                  type="success"
                  size="small"
                  plain
                  :icon="VideoPlay"
                  :loading="row.starting"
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
                  :loading="row.stopping"
                  :disabled="row.stopping"
                  @confirm="handleStop(row)"
                >
                  <template #reference>
                    <el-button
                      type="warning"
                      size="small"
                      plain
                      :icon="VideoPause"
                      :loading="row.stopping"
                      aria-label="停止刮削"
                    >
                      停止
                    </el-button>
                  </template>
                </InlineConfirmPopover>
              </div>

              <div class="card-footer__secondary">
                <el-tooltip content="编辑刮削目录" placement="top">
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
                  :loading="row.deleting"
                  :disabled="Boolean(row.deleting)"
                  @confirm="handleDelete(row)"
                >
                  <template #reference="{ open }">
                    <span class="card-tool-trigger">
                      <el-tooltip :disabled="open" content="删除刮削目录" placement="top">
                        <el-button
                          class="qms-card-tool qms-card-tool--danger"
                          circle
                          :icon="Delete"
                          :loading="row.deleting"
                          :disabled="row.deleting"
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
      </div>

      <div class="qms-card empty-state" v-else-if="pathes.length > 0 && !loading">
        <el-empty description="当前状态下暂无刮削目录" :image-size="80">
          <el-button @click="statusFilter = 'all'">查看全部</el-button>
        </el-empty>
      </div>

      <div class="qms-card empty-state" v-else-if="!loading">
        <el-empty description="暂无刮削目录" :image-size="80">
          <el-button type="primary" :icon="Plus" @click="goToAdd">添加刮削目录</el-button>
        </el-empty>
      </div>

      <div class="qms-card loading-state" v-if="loading">
        <el-icon class="loading-icon rotating"><Loading /></el-icon>
        <span>加载中…</span>
      </div>

      <PageFooterTips title="使用说明">
        <div class="tips-content">
          <div class="tip-group">
            <div class="tip-group-title">
              <el-icon><Warning /></el-icon>
              <span>基本规则</span>
            </div>
            <div class="tip-group-items">
              <div class="tip-item tip-highlight">
                <span class="tip-bullet">•</span>
                <span>来源路径请按照电影和电视剧区分，不要设置成同一个文件夹</span>
              </div>
              <div class="tip-item">
                <span class="tip-bullet">•</span>
                <span>字幕等其他文件的处理方式都是移动到目标位置，不受整理方式的影响</span>
              </div>
              <div class="tip-item">
                <span class="tip-bullet">•</span>
                <span>开启定时任务后，每 13 分钟执行一次</span>
              </div>
            </div>
          </div>
          <div class="tip-group">
            <div class="tip-group-title">
              <el-icon><Setting /></el-icon>
              <span>性能设置</span>
            </div>
            <div class="tip-group-items">
              <div class="tip-item">
                <span class="tip-bullet">•</span>
                <span
                  >默认刮削并发数为 5；并发越高速度越快，但触发 TMDB 或网盘限流的概率也会增加</span
                >
              </div>
              <div class="tip-item">
                <span class="tip-bullet">•</span>
                <span
                  >如需调整并发数，请在
                  <router-link to="/settings/tmdb">刮削设置</router-link> 中配置自己的 TMDB API
                  Key；否则会使用默认并发数</span
                >
              </div>
              <div class="tip-item">
                <span class="tip-bullet">•</span>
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
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { useDirectoryOperationRefresh } from '@/composables/useDirectoryOperationRefresh'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import EntityCard, { type EntityCardStatusTone } from '@/components/common/EntityCard.vue'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageFooterTips from '@/components/common/PageFooterTips.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import PageStats from '@/components/common/PageStats.vue'
import DirectoryRelationDialog from '@/components/sync/DirectoryRelationDialog.vue'
import type { CloudAccount } from '@/types/account'
import { useHttpClient } from '@/http/client'
import { accountPublicMessages, listAccounts } from '@/api/accounts'
import { parseHttpError } from '@/http/errors'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { showOperationResult } from '@/utils/operationFeedback'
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
  type ScrapePath as ScrapePathData,
} from '@/api/scrapePaths'
import type { SettingsSaveResult } from '@/api/types'
import { onBeforeUnmount, onMounted, ref, computed, watch } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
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
  Setting,
  Warning,
  Link,
} from '@element-plus/icons-vue'
import { formatDateTime } from '@/utils/timeUtils'
import {
  getDirectoryRunStatusClass,
  getDirectoryRunStatusText,
} from '@/utils/directoryRunStatusUtils'
import { sourceTypeTagMap, sourceTypeMap } from '@/utils/sourceTypeUtils'

interface ScrapePath extends ScrapePathData {
  deleting?: boolean
  starting?: boolean
  stopping?: boolean
  cronToggling?: boolean
}

type ScrapePathStatusFilter = 'all' | 'running' | 'waiting' | 'idle' | 'cron'

const { isMobile } = useDeviceType()
const http = useHttpClient()
const router = useRouter()

const pathes = ref<ScrapePath[]>([])
const statusFilter = ref<ScrapePathStatusFilter>('all')
const loading = ref(false)
const accounts = ref<CloudAccount[]>([])
const accountsLoading = ref(false)
const showSyncPathDialog = ref(false)
const selectedSyncPathIds = ref<number[]>([])
const syncPathOptions = ref<{ id: number; label: string }[]>([])
const syncPathsLoading = ref(false)
const saveSyncPathLoading = ref(false)
const currentScrapePath = ref<ScrapePath | null>(null)
const syncPathRelationReady = ref(false)
const syncPathLoadFailed = ref(false)
const syncPathLoadError = ref('')
let syncPathRequestId = 0
type PathRefreshMode = 'snapshot' | 'status'
let isPageActive = true
const accountsRequestGate = createActiveRequestGate(() => isPageActive)
let pathRefreshGeneration = 0
let pathRefreshInFlight = false
let pendingPathRefresh: PathRefreshMode | null = null
let pathRefreshErrorNotified = false

const deactivatePathRefresh = () => {
  isPageActive = false
  pathRefreshGeneration += 1
  pendingPathRefresh = null
  loading.value = false
}

const isSyncPathRequestCurrent = (requestId: number, directoryId: number) =>
  isPageActive &&
  requestId === syncPathRequestId &&
  showSyncPathDialog.value &&
  currentScrapePath.value?.id === directoryId

watch(
  showSyncPathDialog,
  (visible) => {
    if (visible) return
    syncPathRequestId += 1
    currentScrapePath.value = null
    syncPathRelationReady.value = false
    syncPathsLoading.value = false
    saveSyncPathLoading.value = false
  },
  { flush: 'sync' },
)

onBeforeUnmount(() => {
  deactivatePathRefresh()
  accountsRequestGate.invalidate()
  syncPathRequestId += 1
})

const reportError = (error: unknown, fallbackMessage: string) => {
  if (!isPageActive) return false
  return notifyHttpError(error, fallbackMessage, { ...scrapePathErrorOptions, fallbackMessage })
    .shouldNotify
}

const runningCount = computed(() => pathes.value.filter((p) => p.is_running === 2).length)
const waitingCount = computed(() => pathes.value.filter((p) => p.is_running === 1).length)
const idleCount = computed(() => pathes.value.filter((p) => p.is_running === 0).length)
const cronEnabledCount = computed(() => pathes.value.filter((p) => p.enable_cron).length)
const statusFilterOptions = computed<{ label: string; value: ScrapePathStatusFilter }[]>(() => [
  { label: `全部 (${pathes.value.length})`, value: 'all' },
  { label: `运行中 (${runningCount.value})`, value: 'running' },
  { label: `等待中 (${waitingCount.value})`, value: 'waiting' },
  { label: `空闲 (${idleCount.value})`, value: 'idle' },
  { label: `定时任务 (${cronEnabledCount.value})`, value: 'cron' },
])
const filteredPathes = computed(() => {
  switch (statusFilter.value) {
    case 'running':
      return pathes.value.filter((p) => p.is_running === 2)
    case 'waiting':
      return pathes.value.filter((p) => p.is_running === 1)
    case 'idle':
      return pathes.value.filter((p) => p.is_running === 0)
    case 'cron':
      return pathes.value.filter((p) => p.enable_cron)
    default:
      return pathes.value
  }
})
const stats = computed(() => [
  { icon: FolderOpened, value: pathes.value.length, label: '总目录数', tone: 'total' },
  { icon: Loading, value: runningCount.value, label: '运行中', tone: 'running' },
  { icon: Clock, value: waitingCount.value, label: '等待中', tone: 'waiting' },
  { icon: Timer, value: cronEnabledCount.value, label: '定时任务', tone: 'cron' },
])

const getPathStatusTone = (row: ScrapePath): EntityCardStatusTone => {
  if (row.is_running === 2) return 'running'
  if (row.is_running === 1) return 'waiting'
  return 'idle'
}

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

const getMediaTypeText = (mediaType: string): string => {
  const typeMap: Record<string, string> = {
    movie: '电影',
    tvshow: '电视剧',
    other: '其他',
  }
  return typeMap[mediaType] || mediaType
}

const getScrapeTypeText = (scrapeType: string): string => {
  const typeMap: Record<string, string> = {
    only_scrape: '仅刮削',
    scrape_and_rename: '刮削和整理',
    only_rename: '仅整理',
  }
  return typeMap[scrapeType] || scrapeType
}

const getRenameTypeText = (renameType: string): string => {
  const typeMap: Record<string, string> = {
    move: '移动',
    copy: '复制',
    soft_symlink: '软链接',
    hard_symlink: '硬链接',
    same: '-',
  }
  return typeMap[renameType] || renameType
}

const refreshPathes = async (mode: PathRefreshMode) => {
  if (!isPageActive) return
  if (pathRefreshInFlight) {
    // 同一接口的全量读取与状态更新串行执行，最多补发一次，全量读取优先。
    pendingPathRefresh = pendingPathRefresh === 'snapshot' ? 'snapshot' : mode
    return
  }
  const generation = pathRefreshGeneration
  pathRefreshInFlight = true
  if (mode === 'snapshot') loading.value = true
  try {
    const paths = await fetchScrapePaths(http)
    if (!isPageActive || generation !== pathRefreshGeneration) return
    if (mode === 'snapshot') {
      pathes.value = paths || []
    } else {
      for (const p of paths || []) {
        const path = pathes.value.find((pa) => pa.id === p.id)
        if (path) {
          path.is_running = p.is_running
        }
      }
    }
    pathRefreshErrorNotified = false
  } catch (error) {
    if (!isPageActive || generation !== pathRefreshGeneration) return
    if (!pathRefreshErrorNotified) {
      pathRefreshErrorNotified = reportError(
        error,
        mode === 'snapshot' ? '加载刮削目录失败' : '更新刮削目录状态失败',
      )
    }
  } finally {
    pathRefreshInFlight = false
    if (generation === pathRefreshGeneration) loading.value = false
    const pending = pendingPathRefresh
    pendingPathRefresh = null
    if (isPageActive && pending) void refreshPathes(pending)
  }
}

const loadPathes = () => refreshPathes('snapshot')
const updatePathesStatus = () => refreshPathes('status')

const loadAccounts = async (sourceType?: string) => {
  if (!isPageActive) return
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

const showSaveResult = (result: SettingsSaveResult, successMessage: string) => {
  if (!isPageActive) return
  if (result.submitted) ElMessage.info(result.message || '已提交，等待后台处理')
  else showOperationResult(result, successMessage, { includeFallbackWithWarnings: false })
}

const handleDelete = async (row: ScrapePath) => {
  if (!isPageActive || row.deleting) return
  row.deleting = true
  try {
    const result = await deleteScrapePath(http, row.id)
    if (!isPageActive) return
    showSaveResult(result, '删除刮削目录成功')
    void loadPathes()
  } catch (error) {
    if (!isPageActive) return
    reportError(error, '删除刮削目录失败')
  } finally {
    if (isPageActive) {
      row.deleting = false
    }
  }
}

const handleScan = async (row: ScrapePath) => {
  if (!isPageActive || row.starting || row.stopping) return
  try {
    row.starting = true
    const result = await startScrapePath(http, row.id)
    if (!isPageActive) return
    showSaveResult(result, '刮削请求已受理')
  } catch (error) {
    if (!isPageActive) return
    reportError(error, '启动刮削任务失败')
  } finally {
    if (isPageActive) {
      row.starting = false
    }
  }
}

const handleStop = async (row: ScrapePath) => {
  if (!isPageActive || row.stopping || row.starting) return
  try {
    row.stopping = true
    const result = await stopScrapePath(http, row.id)
    if (!isPageActive) return
    showSaveResult(result, '刮削任务已停止')
  } catch (error) {
    if (!isPageActive) return
    reportError(error, '停止刮削任务失败')
  } finally {
    if (isPageActive) {
      row.stopping = false
    }
  }
}

const toggleCron = async (row: ScrapePath) => {
  if (!isPageActive || row.cronToggling) return
  const nextEnabled = row.enable_cron
  row.cronToggling = true
  try {
    const result = await toggleScrapePathCron(http, row.id || 0, nextEnabled)
    if (!isPageActive) return
    showSaveResult(result, nextEnabled ? '开启定时任务成功' : '关闭定时任务成功')
  } catch (error) {
    if (!isPageActive) return
    row.enable_cron = !nextEnabled
    reportError(error, '切换定时任务状态失败')
  } finally {
    if (isPageActive) {
      row.cronToggling = false
    }
  }
}

const loadSyncPathRelation = async () => {
  const directory = currentScrapePath.value
  if (!isPageActive || !directory || !showSyncPathDialog.value) return
  const requestId = ++syncPathRequestId
  syncPathRelationReady.value = false
  syncPathLoadFailed.value = false
  syncPathLoadError.value = ''
  selectedSyncPathIds.value = []
  syncPathOptions.value = []
  try {
    syncPathsLoading.value = true
    const [result, selectedIDs] = await Promise.all([
      fetchSyncPaths(http, {
        page: 1,
        page_size: 9999,
        source_type: directory.source_type,
      }),
      fetchScrapeSyncPathIDs(http, directory.id),
    ])
    if (!isSyncPathRequestCurrent(requestId, directory.id)) return
    syncPathOptions.value = result.list.map((item) => ({
      id: item.id,
      label: `#${item.id} - ${item.source_type} - ${item.remote_path}`,
    }))
    selectedSyncPathIds.value = selectedIDs || []
    syncPathRelationReady.value = true
  } catch (error) {
    if (!isSyncPathRequestCurrent(requestId, directory.id)) return
    syncPathLoadFailed.value = true
    const parsed = parseHttpError(error, {
      fallbackMessage: '加载关联同步目录失败',
      publicMessages: { ...syncPathPublicMessages, ...scrapePathErrorOptions.publicMessages },
    })
    if (parsed.shouldNotify) {
      syncPathLoadError.value = parsed.message
      console.error('加载关联同步目录失败', parsed.diagnostics)
    }
  } finally {
    if (isSyncPathRequestCurrent(requestId, directory.id)) syncPathsLoading.value = false
  }
}

const openSyncPathDialog = async (row: ScrapePath) => {
  if (!isPageActive) return
  currentScrapePath.value = row
  showSyncPathDialog.value = true
  await loadSyncPathRelation()
}

const saveSyncPathRelation = async () => {
  const directory = currentScrapePath.value
  if (!isPageActive || !directory?.id || !syncPathRelationReady.value || saveSyncPathLoading.value)
    return
  const requestId = syncPathRequestId

  try {
    saveSyncPathLoading.value = true
    const result = await saveScrapeSyncPathIDs(http, directory.id, [...selectedSyncPathIds.value])
    if (!isSyncPathRequestCurrent(requestId, directory.id)) return
    saveSyncPathLoading.value = false
    showSaveResult(result, '关联同步目录成功')
    showSyncPathDialog.value = false
  } catch (error) {
    if (!isSyncPathRequestCurrent(requestId, directory.id)) return
    reportError(error, '关联同步目录失败')
  } finally {
    if (isSyncPathRequestCurrent(requestId, directory.id)) saveSyncPathLoading.value = false
  }
}

// 全局实时事件监听
import { useRealtimeEvent } from '@/composables/useRealtimeEvents'

const onScraperEvent = () => {
  updatePathesStatus()
}

useRealtimeEvent('scraper_task_start', onScraperEvent, () => void loadPathes())
useRealtimeEvent('scraper_task_complete', onScraperEvent)
useRealtimeEvent('scraper_item_complete', onScraperEvent)

useDirectoryOperationRefresh(() => loadPathes())

onMounted(async () => {
  await loadPathes()
  if (isPageActive) await loadAccounts()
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

.status-filter-bar {
  max-width: 100%;
  overflow-x: auto;
  scrollbar-width: thin;
  margin-bottom: 16px;
}

.pathes-grid {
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
  font-size: 12px;
  font-weight: 500;
  color: var(--qms-text-secondary);
  background: var(--qms-bg-grouped);
  padding: 2px 8px;
  border-radius: var(--qms-radius-pill);
  flex-shrink: 0;
}

.card-path {
  font-size: 15px;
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
  font-size: 13px;
  color: var(--qms-text-secondary);
}

.info-icon {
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
  font-size: 13px;
  color: var(--qms-text-primary);
  text-align: right;
  word-break: break-word;
}

.path-value {
  font-size: 12.5px;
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
  font-size: 12.5px;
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

.card-footer {
  width: 100%;
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  align-items: center;
  gap: 8px;
}

.card-footer__primary,
.card-footer__secondary {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.card-footer__primary {
  flex-wrap: wrap;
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

.tips-content {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 18px;
  padding-top: 6px;
}

.tip-group {
  min-width: 0;
  padding-right: 18px;
  border-right: 1px solid var(--qms-hairline);
}

.tip-group:last-child {
  padding-right: 0;
  border-right: none;
}

.tip-group-title {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-bottom: 10px;
  padding-bottom: 8px;
  border-bottom: 1px solid var(--qms-hairline);
  font-size: 13.5px;
  font-weight: 600;
  color: var(--qms-text-primary);
}

.tip-group-title .el-icon {
  color: var(--qms-brand);
  font-size: 15px;
}

.tip-group-items {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.tip-item {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  font-size: 13px;
  color: var(--qms-text-regular);
  line-height: 1.6;
}

.tip-item a {
  color: var(--qms-brand);
  text-decoration: none;
}

.tip-item a:hover {
  text-decoration: underline;
}

.tip-bullet {
  flex-shrink: 0;
  width: 14px;
  color: var(--qms-text-muted);
  text-align: center;
}

.tip-highlight {
  background: var(--qms-warning-soft);
  padding: 8px 10px;
  border-radius: var(--qms-radius-control);
  border-left: 3px solid var(--qms-warning);
}

.tip-highlight .tip-bullet {
  color: var(--qms-warning);
}

.tip-highlight span:last-child {
  color: var(--qms-text-primary);
}

@media (max-width: 768px) {
  .pathes-grid {
    grid-template-columns: 1fr;
    gap: 12px;
  }

  .card-path {
    font-size: 14px;
  }

  .card-footer {
    grid-template-columns: 1fr;
    gap: 10px;
  }

  .card-footer__primary {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(112px, 1fr));
    width: 100%;
  }

  .card-footer__primary :deep(.el-button) {
    width: 100%;
  }

  .card-footer__secondary {
    display: flex;
    justify-content: flex-end;
    width: 100%;
  }

  .tips-content {
    grid-template-columns: 1fr;
    gap: 14px;
  }

  .tip-group {
    padding-right: 0;
    padding-bottom: 14px;
    border-right: none;
    border-bottom: 1px solid var(--qms-hairline);
  }

  .tip-group:last-child {
    padding-bottom: 0;
    border-bottom: none;
  }

  .tip-item {
    font-size: 12.5px;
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
