<template>
  <div class="sync-directories-page">
    <PageHeader>
      <template v-if="!mobileHeaderTarget" #actions>
        <div class="header-actions">
          <el-tooltip
            content="查看 STRM 后处理结果（Webhook / 上传触发）"
            placement="bottom"
            :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
            popper-class="qms-contained-tooltip"
          >
            <el-button
              circle
              :size="isMobile ? 'small' : 'default'"
              :icon="List"
              aria-label="查看 STRM 后处理结果"
              @click="openStrmResultsDialog"
            />
          </el-tooltip>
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

    <Teleport v-if="mobileHeaderTarget" :to="mobileHeaderTarget">
      <button
        type="button"
        class="qms-mobile-header-action qms-mobile-header-action--icon-only"
        aria-label="查看 STRM 后处理结果"
        @click="openStrmResultsDialog"
      >
        <el-icon :size="15" aria-hidden="true">
          <List />
        </el-icon>
      </button>
      <button
        type="button"
        class="qms-mobile-header-action qms-mobile-header-action--icon-only qms-mobile-header-action--primary"
        aria-label="添加同步目录"
        @click="handleAdd"
      >
        <el-icon :size="15" aria-hidden="true">
          <Plus />
        </el-icon>
      </button>
    </Teleport>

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

      <div class="directories-state-block">
        <ListStateBlock
          :loading="loading && !directories.length"
          :filtered-empty="directories.length > 0 && filteredDirectories.length === 0"
          :empty="directories.length === 0"
          empty-description="暂无同步目录"
          filtered-empty-description="当前状态下暂无同步目录"
        >
          <template #filtered-actions>
            <el-button @click="statusFilter = 'all'">查看全部</el-button>
          </template>
          <template #empty-actions>
            <el-button type="primary" :icon="Plus" @click="handleAdd">添加同步目录</el-button>
          </template>

          <TransitionGroup tag="div" :name="cardTransitionName" class="qms-card-grid">
            <EntityCard
              class="directory-card"
              v-for="row in filteredDirectories"
              :key="row.id"
              :status-tone="getDirectoryRunStatusTone(row)"
            >
              <template #header>
                <div class="qms-entity-card__title-wrapper">
                  <el-tooltip
                    :content="'目录 ID：' + row.base_cid"
                    placement="bottom"
                    popper-class="qms-contained-tooltip"
                    :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                  >
                    <span class="qms-entity-card__id qms-tabular">#{{ row.id }}</span>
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
                <div class="qms-grouped-list qms-entity-card__info-list">
                  <div
                    class="qms-grouped-row qms-entity-card__info-row"
                    v-if="row.source_type !== 'local'"
                  >
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><User /></el-icon>
                      <span>关联账号</span>
                    </span>
                    <span class="qms-entity-card__info-value">{{ row.account_name }}</span>
                  </div>

                  <div class="qms-grouped-row qms-entity-card__info-row">
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><Folder /></el-icon>
                      <span>目标路径</span>
                    </span>
                    <div class="qms-entity-card__info-value-group">
                      <span
                        class="qms-entity-card__info-value qms-entity-card__path-value qms-mono"
                        >{{ GetFullPath(row) }}</span
                      >
                      <CopyTextButton
                        :text="GetFullPath(row)"
                        icon-only
                        aria-label="复制目标路径"
                      />
                    </div>
                  </div>

                  <div class="qms-grouped-row qms-entity-card__info-row">
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><Calendar /></el-icon>
                      <span>添加时间</span>
                    </span>
                    <span class="qms-entity-card__info-value qms-tabular">{{
                      formatDateTime(row.created_at)
                    }}</span>
                  </div>

                  <div class="qms-grouped-row qms-entity-card__info-row">
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><Refresh /></el-icon>
                      <span>最后同步</span>
                    </span>
                    <el-tooltip
                      v-if="(row.last_sync_at ?? 0) > 0"
                      :content="formatDateTime(row.last_sync_at)"
                      placement="top"
                      popper-class="qms-contained-tooltip"
                      :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                    >
                      <span class="qms-entity-card__info-value qms-tabular">{{
                        formatRelativeTime(row.last_sync_at, relativeNow)
                      }}</span>
                    </el-tooltip>
                    <span v-else class="qms-entity-card__info-value qms-tabular">从未同步</span>
                  </div>

                  <div class="qms-grouped-row qms-entity-card__info-row toggle-row">
                    <el-tooltip
                      content="开启后会根据 STRM 设置中的 Cron 表达式定时同步数据，如果该同步目录内的资源变动概率较小，建议关闭定时同步"
                      placement="top"
                      popper-class="qms-contained-tooltip"
                      :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                      append-to="body"
                    >
                      <span class="qms-entity-card__info-label with-tooltip">
                        <el-icon class="qms-entity-card__info-icon"><Timer /></el-icon>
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

                  <div
                    v-if="row.enable_cron && (row.next_run_at ?? 0) > 0"
                    class="qms-grouped-row qms-entity-card__info-row"
                  >
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><Clock /></el-icon>
                      <span>下次运行</span>
                    </span>
                    <el-tooltip
                      :content="formatDateTime(row.next_run_at!)"
                      placement="top"
                      popper-class="qms-contained-tooltip"
                      :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                    >
                      <span class="qms-entity-card__info-value qms-tabular">{{
                        formatUpcomingTime(row.next_run_at!, relativeNow)
                      }}</span>
                    </el-tooltip>
                  </div>

                  <div
                    class="qms-grouped-row qms-entity-card__info-row"
                    v-if="row.source_type !== 'local'"
                  >
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><Upload /></el-icon>
                      <span>目录监控上传</span>
                    </span>
                    <span class="qms-entity-card__info-value">
                      <el-tag :type="getDirectoryUploadStatusType(row)" size="small" effect="light">
                        {{ getDirectoryUploadStatusText(row) }}
                      </el-tag>
                    </span>
                  </div>

                  <div
                    class="qms-grouped-row qms-entity-card__info-row"
                    v-if="getDirectoryUploadRules(row).length > 0"
                  >
                    <span class="qms-entity-card__info-label">
                      <el-icon class="qms-entity-card__info-icon"><Folder /></el-icon>
                      <span>监控目录</span>
                    </span>
                    <div class="qms-entity-card__info-value-group">
                      <span
                        class="qms-entity-card__info-value qms-entity-card__path-value qms-mono"
                      >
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
                <div
                  class="qms-entity-card__footer"
                  :class="{
                    'qms-entity-card__footer--single-primary': !hasDualPrimaryActions(row),
                  }"
                >
                  <div class="qms-entity-card__footer-primary">
                    <template v-if="isDirectoryIdle(row)">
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

                  <div class="qms-entity-card__footer-secondary">
                    <el-tooltip
                      v-if="hasEnabledDirectoryUploadRules(row)"
                      content="目录监控扫描"
                      placement="top"
                      popper-class="qms-contained-tooltip"
                      :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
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
                    <el-tooltip
                      content="编辑同步目录"
                      placement="top"
                      popper-class="qms-contained-tooltip"
                      :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                    >
                      <el-button
                        class="qms-card-tool"
                        circle
                        :icon="Edit"
                        aria-label="编辑同步目录"
                        @click="handleEdit(row)"
                      />
                    </el-tooltip>
                    <el-tooltip
                      content="关联刮削目录"
                      placement="top"
                      popper-class="qms-contained-tooltip"
                      :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                    >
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
                      popper-class="qms-contained-tooltip"
                      :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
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
                      :description="`不会删除已经同步的元数据和 STRM 文件，将删除同步目录“${row.local_path}”`"
                      confirm-text="删除目录"
                      confirm-type="danger"
                      placement="top-end"
                      :loading="isDeleting(row.id)"
                      :disabled="isDeleting(row.id)"
                      @confirm="handleDelete(row)"
                    >
                      <template #reference="{ open }">
                        <span class="card-tool-trigger">
                          <el-tooltip
                            :disabled="open"
                            content="删除同步目录"
                            placement="top"
                            popper-class="qms-contained-tooltip"
                            :popper-options="FIXED_TOOLTIP_POPPER_OPTIONS"
                          >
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
          </TransitionGroup>
        </ListStateBlock>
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
        width="var(--qms-dialog-width-md)"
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
            <el-button :disabled="isDeleting(deleteTarget.id)" @click="handleCancelDeleteDialog">
              取消
            </el-button>
            <el-button
              type="danger"
              :loading="isDeleting(deleteTarget.id)"
              :disabled="isDeleting(deleteTarget.id)"
              @click="confirmDeleteWithAction"
            >
              删除目录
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
import { createErrorReporter, showOperationResult } from '@/utils/operationFeedback'
import { FETCH_ALL_PAGE_SIZE, HTTP_TIMEOUT_MS } from '@/constants/http'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import EntityCard from '@/components/common/EntityCard.vue'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import ListStateBlock from '@/components/common/ListStateBlock.vue'
import PageFooterTips from '@/components/common/PageFooterTips.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import PageStats from '@/components/common/PageStats.vue'
import StatusFilterBar from '@/components/common/StatusFilterBar.vue'
import DirectoryRelationDialog from '@/components/sync/DirectoryRelationDialog.vue'
import { useDeviceType } from '@/composables/useDeviceType'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'
import { useDirectoryRelationDialog } from '@/composables/useDirectoryRelationDialog'
import { useMobileHeaderAction } from '@/composables/useMobileHeaderTarget'
import { usePendingKeys } from '@/composables/usePendingKeys'
import { useRealtimeEvent } from '@/composables/useRealtimeEvents'
import { useRelativeTimeNow } from '@/composables/useRelativeTimeNow'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useStatusFilter } from '@/composables/useStatusFilter'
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
import {
  computed,
  defineAsyncComponent,
  nextTick,
  onBeforeUnmount,
  onMounted,
  ref,
  watch,
} from 'vue'
import { useRouter } from 'vue-router'
import {
  DirectoryRunState,
  getDirectoryRunStatusText,
  getDirectoryRunStatusTone,
  isDirectoryIdle,
  isDirectoryRunning,
  isDirectoryWaiting,
} from '@/utils/directoryRunStatusUtils'
import { sourceTypeTagMap, sourceTypeMap } from '@/utils/sourceTypeUtils'
import {
  resetSyncTaskEventSequences,
  shouldApplySyncTaskEvent,
} from '@/utils/syncTaskEventSequence'
import { formatDateTime, formatRelativeTime, formatUpcomingTime } from '@/utils/timeUtils'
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

const FIXED_TOOLTIP_POPPER_OPTIONS = { strategy: 'fixed' as const }

const { isMobile } = useDeviceType()
const { mobileHeaderTarget } = useMobileHeaderAction()
const relativeNow = useRelativeTimeNow()
const http = useHttpClient()
const presentOperationResult = (result: SettingsSaveResult, fallbackMessage: string) => {
  showOperationResult(
    result.submitted ? { ...result, data: { status: 'submitted' } } : result,
    fallbackMessage,
    { includeFallbackWithWarnings: false },
  )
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

const startingModes = ref<Map<number, 'full' | 'inc'>>(new Map())
const stopping = usePendingKeys<number>()
const cronToggling = usePendingKeys<number>()
const deleting = usePendingKeys<number>()
const scanningUpload = usePendingKeys<number>()
const showDeleteDialog = ref(false)
const deleteTarget = ref<SyncDirectory | null>(null)
const deleteDirectoryUploadAction = ref<SyncPathDeleteDirectoryUploadAction>('detach')
const getStartingMode = (id: number) => startingModes.value.get(id) ?? null
const isStopping = (id: number) => stopping.isPending(id)
const isCronToggling = (id: number) => cronToggling.isPending(id)
const isDeleting = (id: number) => deleting.isPending(id)
const directoryUploadRules = ref<Record<number, DirectoryUploadRule[]>>({})
const directoryUploadRulesLoadFailed = ref(false)
const loading = ref(false)
const total = ref(0)
const currentPage = ref(1)
const pageSize = ref(FETCH_ALL_PAGE_SIZE)
const directoryRequestGate = useActiveRequestGate()
const statusRequestGate = useActiveRequestGate()
let statusRefreshInFlight = false
let statusRefreshPending = false
let statusErrorNotified = false

const reportError = createErrorReporter(syncPathPublicMessages, {
  isActive: () => directoryRequestGate.isActive(),
})

const {
  handleBeforeClose: handleDeleteDialogBeforeClose,
  createCancelHandler: createDeleteCancelHandler,
} = useDialogSubmitGuard(() => Boolean(deleteTarget.value && isDeleting(deleteTarget.value.id)))
const handleCancelDeleteDialog = createDeleteCancelHandler(() => {
  showDeleteDialog.value = false
})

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

const {
  activeStatus: statusFilter,
  counts: statusCounts,
  options: statusFilterOptions,
  filtered: filteredDirectories,
} = useStatusFilter<SyncDirectory, SyncDirectoryStatusFilter>(
  directories,
  [
    { value: 'all', label: '全部' },
    { value: 'running', label: '运行中', match: (d) => isDirectoryRunning(d) },
    { value: 'waiting', label: '等待中', match: (d) => isDirectoryWaiting(d) },
    { value: 'idle', label: '空闲', match: (d) => isDirectoryIdle(d) },
    { value: 'cron', label: '定时同步', match: (d) => d.enable_cron },
  ],
  'all',
)

watch(statusFilter, runWithoutCardTransition, { flush: 'sync' })

const stats = computed(() => [
  { icon: Files, value: directories.value.length, label: '总目录数', tone: 'total' },
  { icon: Loading, value: statusCounts.value.running, label: '运行中', tone: 'running' },
  { icon: Clock, value: statusCounts.value.waiting, label: '等待中', tone: 'waiting' },
  { icon: Timer, value: statusCounts.value.cron, label: '定时同步', tone: 'cron' },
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
  return scanningUpload.isPending(row.id)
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
  isDirectoryIdle(row) && (row.source_type === '115' || row.source_type === 'baidupan')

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
      { timeout: HTTP_TIMEOUT_MS.quick },
    )
    if (!directoryRequestGate.isCurrent(requestId)) return
    statusRequestGate.invalidate()
    runWithoutCardTransition()
    directories.value = data.list
    total.value = data.total
    statusErrorNotified = false
    await loadDirectoryUploadRules(requestId)
  } catch (error) {
    if (directoryRequestGate.isCurrent(requestId)) reportError(error, '加载同步目录失败')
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
    const failure = notifyHttpError(error, '加载目录监控上传规则失败', {
      publicMessages: syncPathPublicMessages,
      fallbackMessage: '加载目录监控上传规则失败',
    })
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
      if (path) {
        path.is_running = p.is_running
        if (typeof p.last_sync_at === 'number') path.last_sync_at = p.last_sync_at
        if (typeof p.next_run_at === 'number') path.next_run_at = p.next_run_at
      }
    }
  } catch (error) {
    if (!statusRequestGate.isCurrent(requestId)) return
    if (!statusErrorNotified) {
      statusErrorNotified = notifyHttpError(error, '刷新同步目录状态失败', {
        publicMessages: syncPathPublicMessages,
        fallbackMessage: '刷新同步目录状态失败',
      }).shouldNotify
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
    applySyncPathRunningStatus(payload.sync_path_id, DirectoryRunState.Idle)
    return
  }
  if (payload.status === 0) {
    applySyncPathRunningStatus(payload.sync_path_id, DirectoryRunState.Waiting)
    return
  }
  if (payload.status === 1) {
    applySyncPathRunningStatus(payload.sync_path_id, DirectoryRunState.Running)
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
  if (isDeleting(row.id)) return
  deleteTarget.value = row
  deleteDirectoryUploadAction.value = 'detach'
  showDeleteDialog.value = true
}

const handleDeleteDialogClosed = () => {
  if (deleteTarget.value && isDeleting(deleteTarget.value.id)) return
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
  if (!directoryRequestGate.isActive()) return
  await deleting.run(id, async () => {
    try {
      const result = await deleteSyncPath(http, id, directoryUploadAction)
      if (!directoryRequestGate.isActive()) return
      if (deleteTarget.value?.id === id) {
        showDeleteDialog.value = false
        deleteTarget.value = null
      }
      presentOperationResult(result, '删除同步目录成功')
      void loadDirectories()
    } catch (error) {
      reportError(error, '删除同步目录失败')
    }
  })
}

const handleFullStart = async (row: SyncDirectory) => {
  const id = row.id
  if (!directoryRequestGate.isActive() || startingModes.value.has(id) || isStopping(id)) return
  try {
    startingModes.value.set(id, 'full')

    const result = await startSyncPath(http, id, true)
    if (!directoryRequestGate.isActive()) return
    applySyncPathRunningStatus(id, Number(result.data?.is_running ?? DirectoryRunState.Waiting))
    presentOperationResult(result, `同步目录“${row.local_path}”请求已受理`)
  } catch (error) {
    reportError(error, '启动同步目录失败')
  } finally {
    startingModes.value.delete(id)
  }
}

const handleStart = async (row: SyncDirectory) => {
  const id = row.id
  if (!directoryRequestGate.isActive() || startingModes.value.has(id) || isStopping(id)) return
  try {
    startingModes.value.set(id, 'inc')

    const result = await startSyncPath(http, id)
    if (!directoryRequestGate.isActive()) return
    applySyncPathRunningStatus(id, Number(result.data?.is_running ?? DirectoryRunState.Waiting))
    presentOperationResult(result, `同步目录“${row.local_path}”请求已受理`)
  } catch (error) {
    reportError(error, '启动同步目录失败')
  } finally {
    startingModes.value.delete(id)
  }
}

const handleStop = async (row: SyncDirectory) => {
  const id = row.id
  if (!directoryRequestGate.isActive() || startingModes.value.has(id)) return
  await stopping.run(id, async () => {
    try {
      const result = await stopSyncPath(http, id)
      if (!directoryRequestGate.isActive()) return
      presentOperationResult(result, '已请求停止同步任务')
    } catch (error) {
      reportError(error, '停止同步目录失败')
    }
  })
}

const scanDirectoryUploadRule = async (row: SyncDirectory) => {
  const id = row.id
  if (!directoryRequestGate.isActive() || scanningUpload.isPending(id)) return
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

  await scanningUpload.run(id, async () => {
    try {
      const data = await scanSyncPathDirectoryUpload(http, id)
      if (!directoryRequestGate.isActive()) return
      const accepted = data?.accepted
      const summary = data.submitted
        ? '扫描已提交，后台将继续处理'
        : typeof accepted === 'number'
          ? `扫描完成，已加入 ${accepted} 个候选文件`
          : '扫描已触发'
      presentOperationResult(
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
        reportError(error, '触发扫描失败')
      }
    }
  })
}

const toggleCron = async (row: SyncDirectory) => {
  const id = row.id
  if (!directoryRequestGate.isActive()) return
  const nextEnabled = row.enable_cron
  await cronToggling.run(id, async () => {
    try {
      const result = await toggleSyncPathCron(http, id, nextEnabled)
      if (!directoryRequestGate.isActive()) return
      presentOperationResult(result, nextEnabled ? '开启定时同步成功' : '关闭定时同步成功')
    } catch (error) {
      if (!directoryRequestGate.isActive()) return
      const currentRow = directories.value.find((item) => item.id === id)
      if (currentRow) currentRow.enable_cron = !nextEnabled
      reportError(error, '切换定时同步状态失败')
    }
  })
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

.directories-state-block :deep(.qms-list-state) {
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
  min-width: 0;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
  word-break: break-all;
  line-height: 1.4;
}

.source-tag {
  flex-shrink: 0;
}

.with-tooltip {
  cursor: help;
}

.help-icon {
  font-size: 14px;
  color: var(--qms-text-muted);
}

.status-row {
  display: flex;
  align-items: center;
}

.directory-card :deep(.qms-entity-card__footer) {
  padding: 12px 16px;
}

.directory-card :deep(.qms-entity-card__footer-primary .el-button) {
  padding: 5px 9px;
}

.card-tool-trigger {
  display: inline-flex;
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

  .directory-card :deep(.qms-entity-card__footer) {
    padding: 10px 16px;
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
