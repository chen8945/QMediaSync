<template>
  <div class="scrape-pathes-page">
    <PageHeader>
      <template #actions>
        <div class="header-actions">
          <el-button type="primary" class="add-btn" :icon="Plus" @click="goToAdd">
            <span class="btn-text">添加刮削目录</span>
          </el-button>
        </div>
      </template>
      <template #stats>
        <PageStats :items="stats" />
      </template>
    </PageHeader>

    <ConsoleSurface>
      <div class="pathes-content">
        <div class="pathes-grid" v-if="pathes.length > 0">
          <div
            class="path-card"
            v-for="(row, index) in pathes"
            :key="row.id || index"
            :class="{ 'is-running': row.is_running === 2, 'is-waiting': row.is_running === 1 }"
          >
            <div class="card-status-bar" :class="getDirectoryRunStatusClass(row)"></div>
            <div class="card-main">
              <div class="card-header">
                <div class="card-title-wrapper">
                  <el-tooltip :content="'目录 ID：' + row.id" placement="bottom">
                    <span class="card-id">#{{ row.id }}</span>
                  </el-tooltip>
                  <span class="card-path">{{ row.source_path }}</span>
                </div>
                <el-tag :type="sourceTypeTagMap[row.source_type]" class="source-tag" effect="light">
                  {{ sourceTypeMap[row.source_type] }}
                </el-tag>
              </div>

              <div class="card-body">
                <div class="info-row" v-if="row.source_type !== 'local'">
                  <div class="info-icon">
                    <el-icon><User /></el-icon>
                  </div>
                  <div class="info-content">
                    <span class="info-label">关联账号</span>
                    <span class="info-value">{{ getAccountName(row.account_id) }}</span>
                  </div>
                </div>

                <div class="info-row">
                  <div class="info-icon">
                    <el-icon><VideoCamera /></el-icon>
                  </div>
                  <div class="info-content">
                    <span class="info-label">媒体类型</span>
                    <span class="info-value">{{ getMediaTypeText(row.media_type) }}</span>
                  </div>
                </div>

                <div class="info-row">
                  <div class="info-icon">
                    <el-icon><Folder /></el-icon>
                  </div>
                  <div class="info-content">
                    <span class="info-label">目标路径</span>
                    <span class="info-value path-value">{{
                      row.scrape_type === 'only_scrape' ? '-' : row.dest_path
                    }}</span>
                  </div>
                </div>

                <div class="info-row">
                  <div class="info-icon">
                    <el-icon><Operation /></el-icon>
                  </div>
                  <div class="info-content">
                    <span class="info-label">操作方式</span>
                    <span class="info-value">{{ getScrapeTypeText(row.scrape_type) }}</span>
                  </div>
                </div>

                <div class="info-row">
                  <div class="info-icon">
                    <el-icon><Sort /></el-icon>
                  </div>
                  <div class="info-content">
                    <span class="info-label">整理方式</span>
                    <span class="info-value">{{ getRenameTypeText(row.rename_type) }}</span>
                  </div>
                </div>

                <div class="info-row toggle-row">
                  <div class="info-icon">
                    <el-icon><Timer /></el-icon>
                  </div>
                  <div class="info-content">
                    <span class="info-label">定时任务</span>
                    <el-switch
                      v-model="row.enable_cron"
                      :active-value="true"
                      :inactive-value="false"
                      @change="toggleCron(row)"
                      active-color="var(--c-green)"
                      inactive-color="var(--c-border)"
                    />
                  </div>
                </div>

                <div class="info-row">
                  <div class="info-icon">
                    <el-icon><Calendar /></el-icon>
                  </div>
                  <div class="info-content">
                    <span class="info-label">创建时间</span>
                    <span class="info-value">{{ formatTime(row.created_at || 0) }}</span>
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

              <div class="card-footer">
                <el-button
                  type="success"
                  size="small"
                  plain
                  :icon="VideoPlay"
                  @click="handleScan(row)"
                  :loading="row.scanning"
                  v-if="row.is_running === 0"
                >
                  启动
                </el-button>

                <el-button
                  type="info"
                  size="small"
                  plain
                  :icon="VideoPause"
                  @click="handleStop(row)"
                  :loading="row.scanning"
                  v-if="row.is_running !== 0"
                >
                  停止
                </el-button>

                <el-button type="primary" size="small" plain :icon="Edit" @click="goToEdit(row)">
                  编辑
                </el-button>

                <el-button
                  type="danger"
                  size="small"
                  plain
                  :icon="Delete"
                  @click="handleDelete(row, index)"
                  :loading="row.deleting"
                >
                  删除
                </el-button>

                <el-button
                  v-if="row.source_type !== 'local'"
                  type="warning"
                  size="small"
                  plain
                  :icon="Link"
                  @click="openSyncPathDialog(row)"
                >
                  关联
                </el-button>
              </div>
            </div>
          </div>
        </div>

        <div class="empty-state" v-else-if="!loading">
          <ConsoleEmpty text="暂无刮削目录，点击上方按钮添加第一个刮削目录" illustration>
            <template #icon>
              <el-icon :size="64" color="var(--el-text-color-placeholder)"><Film /></el-icon>
            </template>
            <el-button type="primary" :icon="Plus" @click="goToAdd"> 添加刮削目录 </el-button>
          </ConsoleEmpty>
        </div>

        <div class="loading-state" v-if="loading">
          <el-icon class="loading-icon rotating"><Loading /></el-icon>
          <span>加载中…</span>
        </div>

        <div class="page-footer-tips">
          <div class="tips-header">
            <el-icon class="tips-icon"><InfoFilled /></el-icon>
            <span>使用说明</span>
          </div>
          <div class="tips-content">
            <div class="tip-group">
              <div class="tip-group-title">
                <el-icon><Warning /></el-icon>
                <span>基本规则</span>
              </div>
              <div class="tip-group-items">
                <div class="tip-item tip-highlight">
                  <span class="tip-bullet">★</span>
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
                    >默认刮削并发数为 5；并发越高速度越快，但触发 TMDB
                    或网盘限流的概率也会增加</span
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
        </div>
      </div>

      <el-dialog
        v-model="showSyncPathDialog"
        title="关联 STRM 同步目录"
        width="500px"
        :close-on-click-modal="false"
      >
        <div class="sync-path-dialog-content">
          <p class="dialog-tip">请选择要关联的 STRM 同步目录：</p>
          <el-alert
            title="刮削完成后，会自动将元数据放入 STRM 同步目录并生成 STRM 文件"
            type="info"
            :closable="false"
            show-icon
            style="margin-bottom: 16px"
          />
          <el-select
            v-model="selectedSyncPathIds"
            multiple
            filterable
            placeholder="请选择同步目录"
            style="width: 100%"
            :loading="syncPathsLoading"
            :disabled="!syncPathRelationReady || saveSyncPathLoading"
          >
            <el-option
              v-for="item in syncPathOptions"
              :key="item.id"
              :label="item.label"
              :value="item.id"
            />
          </el-select>
          <el-alert
            v-if="syncPathLoadError"
            :title="syncPathLoadError"
            type="error"
            show-icon
            style="margin-top: 16px"
          />
        </div>
        <template #footer>
          <span class="dialog-footer">
            <el-button @click="showSyncPathDialog = false">取消</el-button>
            <el-button v-if="syncPathLoadFailed" @click="loadSyncPathRelation">重新加载</el-button>
            <el-button
              type="primary"
              @click="saveSyncPathRelation"
              :loading="saveSyncPathLoading"
              :disabled="!syncPathRelationReady"
            >
              确定
            </el-button>
          </span>
        </template>
      </el-dialog>
    </ConsoleSurface>
  </div>
</template>

<script setup lang="ts">
import ConsoleSurface from '@/components/console/ConsoleSurface.vue'
import ConsoleEmpty from '@/components/console/ConsoleEmpty.vue'
import { useDirectoryOperationRefresh } from '@/composables/useDirectoryOperationRefresh'
import PageHeader from '@/components/common/PageHeader.vue'
import PageStats from '@/components/common/PageStats.vue'
import { useHttpClient } from '@/http/client'
import { accountPublicMessages, listAccounts } from '@/api/accounts'
import { parseHttpError } from '@/http/errors'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'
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
import { onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, computed, watch } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage, ElMessageBox } from 'element-plus'
import {
  Plus,
  Loading,
  Folder,
  Edit,
  Delete,
  VideoPlay,
  VideoPause,
  InfoFilled,
  Timer,
  FolderOpened,
  Clock,
  User,
  Calendar,
  Film,
  VideoCamera,
  Operation,
  Sort,
  CircleCheck,
  Setting,
  Warning,
  Link,
} from '@element-plus/icons-vue'
import { formatTime } from '@/utils/timeUtils'
import {
  getDirectoryRunStatusClass,
  getDirectoryRunStatusText,
} from '@/utils/directoryRunStatusUtils'
import { sourceTypeTagMap, sourceTypeMap } from '@/utils/sourceTypeUtils'

interface ScrapePath extends ScrapePathData {
  deleting?: boolean
  editing?: boolean
  scanning?: boolean
}

interface CloudAccount {
  id: number
  name: string
  source_type: string
}

const http = useHttpClient()
const router = useRouter()

const pathes = ref<ScrapePath[]>([])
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

onDeactivated(deactivatePathRefresh)
onActivated(() => {
  if (isPageActive) return
  isPageActive = true
  void loadPathes()
})

const isSyncPathRequestCurrent = (requestId: number, directoryId: number) =>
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
  syncPathRequestId += 1
})

const reportError = (error: unknown, fallbackMessage: string) => {
  return notifyHttpError(error, fallbackMessage, { ...scrapePathErrorOptions, fallbackMessage })
    .shouldNotify
}

const runningCount = computed(() => pathes.value.filter((p) => p.is_running === 2).length)
const waitingCount = computed(() => pathes.value.filter((p) => p.is_running === 1).length)
const cronEnabledCount = computed(() => pathes.value.filter((p) => p.enable_cron).length)
const stats = computed(() => [
  { icon: FolderOpened, value: pathes.value.length, label: '总目录数', tone: 'total' },
  { icon: Loading, value: runningCount.value, label: '运行中', tone: 'running' },
  { icon: Clock, value: waitingCount.value, label: '等待中', tone: 'waiting' },
  { icon: Timer, value: cronEnabledCount.value, label: '定时任务', tone: 'cron' },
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
  try {
    accountsLoading.value = true
    accounts.value = await listAccounts(http, sourceType)
  } catch (error) {
    notifyHttpError(error, '加载账号列表失败：', {
      publicMessages: accountPublicMessages,
      fallbackMessage: '加载账号列表失败',
    })
    accounts.value = []
  } finally {
    accountsLoading.value = false
  }
}

const showSaveResult = (result: SettingsSaveResult, successMessage: string) => {
  if (result.submitted) ElMessage.info(result.message || '已提交，等待后台处理')
  else if (result.warnings.length)
    ElMessage.warning([result.message?.trim(), ...result.warnings].filter(Boolean).join('；'))
  else ElMessage.success(result.message?.trim() || successMessage)
}

const handleDelete = async (row: ScrapePath, index: number) => {
  try {
    await ElMessageBox.confirm('确定要删除这个刮削目录吗？', '确认删除', {
      confirmButtonText: '确定',
      cancelButtonText: '取消',
      type: 'warning',
    })

    if (pathes.value[index]) {
      pathes.value[index].deleting = true
    }

    const result = await deleteScrapePath(http, row.id)
    showSaveResult(result, '删除刮削目录成功')
    void loadPathes()
  } catch (error) {
    if (!isMessageBoxCancelError(error)) {
      reportError(error, '删除刮削目录失败')
    }
  } finally {
    if (pathes.value[index]) {
      pathes.value[index].deleting = false
    }
  }
}

const handleScan = async (row: ScrapePath) => {
  try {
    row.scanning = true
    const result = await startScrapePath(http, row.id)
    showSaveResult(result, '刮削请求已受理')
  } catch (error) {
    reportError(error, '启动刮削任务失败')
  } finally {
    row.scanning = false
  }
}

const handleStop = async (row: ScrapePath) => {
  try {
    row.scanning = true
    const result = await stopScrapePath(http, row.id)
    showSaveResult(result, '刮削任务已停止')
  } catch (error) {
    reportError(error, '停止刮削任务失败')
  } finally {
    row.scanning = false
  }
}

const toggleCron = async (row: ScrapePath) => {
  try {
    const result = await toggleScrapePathCron(http, row.id || 0, row.enable_cron)
    showSaveResult(result, row.enable_cron ? '开启定时任务成功' : '关闭定时任务成功')
  } catch (error) {
    row.enable_cron = !row.enable_cron
    reportError(error, '切换定时任务状态失败')
  }
}

const loadSyncPathRelation = async () => {
  const directory = currentScrapePath.value
  if (!directory || !showSyncPathDialog.value) return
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
  currentScrapePath.value = row
  showSyncPathDialog.value = true
  await loadSyncPathRelation()
}

const saveSyncPathRelation = async () => {
  const directory = currentScrapePath.value
  if (!directory?.id || !syncPathRelationReady.value || saveSyncPathLoading.value) return
  const requestId = syncPathRequestId

  try {
    saveSyncPathLoading.value = true
    const result = await saveScrapeSyncPathIDs(http, directory.id, [...selectedSyncPathIds.value])
    if (!isSyncPathRequestCurrent(requestId, directory.id)) return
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
  padding: 0 24px 24px;
}

.header-actions {
  display: flex;
}

.add-btn {
  background: var(--el-color-primary) !important;
  border-color: var(--el-color-primary) !important;
  transition:
    background-color 0.2s ease,
    border-color 0.2s ease;
}

.add-btn:hover {
  background: var(--el-color-primary-light-3) !important;
  border-color: var(--el-color-primary-light-3) !important;
}

.pathes-content {
  padding: 0;
}

.pathes-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(360px, 1fr));
  gap: 20px;
  margin-bottom: 24px;
}

.path-card {
  background: var(--c-panel);
  border-radius: var(--c-radius);
  overflow: hidden;
  border: 1px solid var(--c-border);
  box-shadow: var(--c-shadow-sm);
  transition:
    transform 0.2s ease,
    box-shadow 0.2s ease;
  position: relative;
}

.path-card:hover {
  transform: translateY(-4px);
  box-shadow: var(--c-shadow-md);
}

.path-card.is-running {
  border-color: var(--c-green);
  box-shadow: 0 2px 12px rgba(var(--c-green-rgb), 0.2);
}

.path-card.is-running:hover {
  box-shadow: 0 8px 24px rgba(var(--c-green-rgb), 0.3);
}

.path-card.is-waiting {
  border-color: var(--c-yellow);
  box-shadow: 0 2px 12px rgba(var(--c-yellow-rgb), 0.2);
}

.path-card.is-waiting:hover {
  box-shadow: 0 8px 24px rgba(var(--c-yellow-rgb), 0.3);
}

.card-status-bar {
  height: 4px;
  background: var(--el-border-color-light);
}

.card-status-bar.status-running {
  background: var(--c-green);
  animation: pulse 2s infinite;
}

.card-status-bar.status-waiting {
  background: var(--c-yellow);
  animation: pulse 2s infinite;
}

.card-status-bar.status-idle {
  background: var(--c-muted);
}

@keyframes pulse {
  0%,
  100% {
    opacity: 1;
  }
  50% {
    opacity: 0.6;
  }
}

.card-main {
  padding: 16px;
}

.card-header {
  display: flex;
  justify-content: space-between;
  align-items: flex-start;
  margin-bottom: 16px;
  padding-bottom: 12px;
  border-bottom: 1px solid var(--el-border-color);
}

.card-title-wrapper {
  flex: 1;
  min-width: 0;
}

.card-id {
  display: inline-block;
  font-size: 12px;
  color: var(--el-text-color-secondary);
  background: var(--el-fill-color-light);
  padding: 2px 8px;
  border-radius: 4px;
  margin-right: 8px;
}

.card-path {
  font-size: 15px;
  font-weight: 600;
  color: var(--el-text-color-primary);
  word-break: break-all;
}

.source-tag {
  flex-shrink: 0;
  margin-left: 8px;
}

.card-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.info-row {
  display: flex;
  align-items: flex-start;
  gap: 12px;
}

.info-icon {
  width: 32px;
  height: 32px;
  border-radius: 8px;
  background: var(--el-fill-color-light);
  display: flex;
  align-items: center;
  justify-content: center;
  color: var(--el-text-color-secondary);
  flex-shrink: 0;
}

.info-content {
  flex: 1;
  display: flex;
  justify-content: space-between;
  align-items: center;
  min-width: 0;
}

.info-label {
  font-size: 13px;
  color: var(--el-text-color-secondary);
}

.info-value {
  font-size: var(--c-font-1);
  color: var(--el-text-color-primary);
  text-align: right;
}

.path-value {
  font-family: 'SF Mono', Monaco, monospace;
  font-size: 12px;
  word-break: break-all;
  max-width: 200px;
}

.toggle-row .info-content {
  justify-content: space-between;
}

.status-row {
  margin-top: 8px;
  padding-top: 12px;
  border-top: 1px dashed var(--el-border-color-lighter);
}

.status-indicator {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 6px 12px;
  border-radius: 20px;
  font-size: 13px;
  font-weight: 500;
}

.status-indicator.status-running {
  background: var(--el-color-success-light-9);
  color: var(--el-color-success);
}

.status-indicator.status-waiting {
  background: var(--el-color-warning-light-9);
  color: var(--el-color-warning);
}

.status-indicator.status-idle {
  background: var(--el-fill-color-light);
  color: var(--el-text-color-secondary);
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
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  padding-top: 16px;
  margin-top: 12px;
  border-top: 1px solid var(--el-border-color);
}

.card-footer .el-button {
  flex: 1;
  min-width: 70px;
}

.empty-state {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  padding: 60px 20px;
  background: var(--c-panel);
  border-radius: var(--c-radius);
  border: 1px solid var(--c-border);
  box-shadow: var(--c-shadow-sm);
  margin-bottom: 24px;
}

.empty-illustration {
  position: relative;
  margin-bottom: 24px;
}

.empty-icon {
  font-size: 80px;
  color: var(--el-border-color);
}

.empty-dots {
  display: flex;
  justify-content: center;
  gap: 8px;
  margin-top: 16px;
}

.empty-dots span {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--el-border-color);
  animation: bounce 1.4s infinite ease-in-out both;
}

.empty-dots span:nth-child(1) {
  animation-delay: -0.32s;
}
.empty-dots span:nth-child(2) {
  animation-delay: -0.16s;
}

@keyframes bounce {
  0%,
  80%,
  100% {
    transform: scale(0);
  }
  40% {
    transform: scale(1);
  }
}

.empty-title {
  margin: 0 0 8px 0;
  font-size: 18px;
  font-weight: 600;
  color: var(--el-text-color-primary);
}

.empty-description {
  margin: 0 0 24px 0;
  font-size: var(--c-font-1);
  color: var(--el-text-color-secondary);
}

.loading-state {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  padding: 60px 20px;
  background: var(--c-panel);
  border-radius: var(--c-radius);
  color: var(--el-text-color-secondary);
  gap: 12px;
}

.loading-icon {
  font-size: 32px;
  color: var(--el-color-primary);
}

.page-footer-tips {
  border: none;
  border-radius: var(--c-radius);
  overflow: hidden;
  background: var(--c-panel);
  box-shadow: var(--c-shadow-sm);
}

.tips-header {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 14px 20px;
  background: var(--c-panel-2);
  border-bottom: 1px solid var(--c-border);
  color: var(--c-text);
  font-size: 15px;
  font-weight: 600;
}

.tips-icon {
  font-size: 18px;
  color: var(--c-accent);
}

.tips-content {
  display: flex;
  flex-wrap: wrap;
  gap: 0;
}

.tip-group {
  flex: 1;
  min-width: 300px;
  padding: 20px;
  border-right: 1px solid var(--c-border-soft);
}

.tip-group:last-child {
  border-right: none;
}

.tip-group-title {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 16px;
  padding-bottom: 10px;
  border-bottom: 2px solid var(--c-border-soft);
  font-size: 15px;
  font-weight: 600;
  color: var(--el-text-color-primary);
}

.tip-group-title .el-icon {
  color: var(--el-color-primary);
  font-size: 18px;
}

.tip-group-items {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.tip-item {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  font-size: 13px;
  color: var(--el-text-color-regular);
  line-height: 1.6;
}

.tip-bullet {
  flex-shrink: 0;
  width: 16px;
  color: var(--c-muted);
  text-align: center;
}

.tip-highlight {
  background: rgba(var(--c-yellow-rgb), 0.08);
  margin: 6px -12px;
  padding: 12px;
  border-radius: var(--c-radius-sm);
  border-left: 3px solid var(--el-color-warning);
}

.tip-highlight .tip-bullet {
  color: var(--el-color-warning);
}

.tip-highlight span:last-child {
  color: var(--c-yellow);
}

@media (max-width: 768px) {
  .scrape-pathes-page {
    padding: 0 8px 8px;
  }

  .header-actions {
    width: max-content;
    justify-content: stretch;
  }

  .header-actions .add-btn {
    width: auto;
    background: var(--el-color-primary) !important;
    border-color: var(--el-color-primary) !important;
    color: var(--c-on-accent) !important;
  }

  .header-actions .add-btn:hover {
    background: var(--el-color-primary-light-3) !important;
    border-color: var(--el-color-primary-light-3) !important;
    transform: none;
  }

  .pathes-grid {
    grid-template-columns: 1fr;
    gap: 12px;
  }

  .path-card {
    border-radius: var(--c-radius-md);
  }

  .card-main {
    padding: 12px;
  }

  .card-header {
    margin-bottom: 12px;
    padding-bottom: 10px;
  }

  .card-id {
    font-size: 11px;
    padding: 2px 6px;
  }

  .card-path {
    font-size: 14px;
  }

  .source-tag {
    font-size: 11px;
  }

  .card-body {
    gap: 10px;
  }

  .info-row {
    gap: 10px;
  }

  .info-icon {
    width: 28px;
    height: 28px;
    font-size: 14px;
  }

  .info-label {
    font-size: 12px;
  }

  .info-value {
    font-size: 13px;
  }

  .path-value {
    font-size: 11px;
    max-width: 140px;
  }

  .status-row {
    margin-top: 6px;
    padding-top: 10px;
  }

  .status-indicator {
    padding: 5px 10px;
    font-size: 12px;
  }

  .card-footer {
    display: grid;
    grid-template-columns: repeat(2, 1fr);
    gap: 8px;
    padding-top: 12px;
    margin-top: 10px;
  }

  .card-footer .el-button {
    flex: none;
    min-width: 0;
    width: 100%;
    margin: 0;
  }

  .empty-state {
    padding: 40px 16px;
    border-radius: var(--c-radius-md);
  }

  .empty-icon {
    font-size: 60px;
  }

  .empty-title {
    font-size: 16px;
  }

  .empty-description {
    font-size: 13px;
    margin-bottom: 20px;
  }

  .page-footer-tips {
    border-radius: var(--c-radius-md);
  }

  .tips-header {
    padding: 12px 14px;
    font-size: 14px;
  }

  .tip-group {
    padding: 14px;
    border-right: none;
    border-bottom: 1px solid var(--c-border-soft);
  }

  .tip-group:last-child {
    border-bottom: none;
  }

  .tip-group-title {
    font-size: 14px;
    margin-bottom: 12px;
    padding-bottom: 8px;
  }

  .tip-group-items {
    gap: 8px;
  }

  .tip-item {
    font-size: 12px;
  }

  .tip-highlight {
    margin: 4px -8px;
    padding: 10px;
  }
}

@media (max-width: 480px) {
  .info-content {
    flex-direction: column;
    align-items: flex-start;
    gap: 2px;
  }

  .info-value {
    text-align: left;
  }

  .path-value {
    max-width: 100%;
  }

  .toggle-row .info-content {
    flex-direction: row;
    justify-content: space-between;
    align-items: center;
    width: 100%;
  }

  .card-footer {
    grid-template-columns: 1fr;
    gap: 6px;
  }
}

.sync-path-dialog-content {
  padding: 10px 0;
}

.dialog-tip {
  margin: 0 0 12px 0;
  font-size: var(--c-font-1);
  color: var(--el-text-color-regular);
}
@media (prefers-reduced-motion: reduce) {
  .card-status-bar.status-running {
    animation: none;
  }

  .card-status-bar.status-waiting {
    animation: none;
  }

  .rotating {
    animation: none;
  }

  .empty-dots span {
    animation: none;
  }
}
</style>
