<script setup lang="ts">
import { computed, onDeactivated, ref, useTemplateRef, watch } from 'vue'
import {
  cancelStrmTask,
  fetchStrmResults,
  strmRefreshStatus,
  strmResultStatus,
  type StrmResult,
} from '@/api/strmResults'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDelayedFlag } from '@/composables/useDelayedFlag'
import { useDeviceType } from '@/composables/useDeviceType'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'
import { useHttpClient } from '@/http/client'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { showOperationResult } from '@/utils/operationFeedback'
import { sourceTypeMap, sourceTypeTagMap } from '@/utils/sourceTypeUtils'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'

const requestGate = useActiveRequestGate()
const visible = defineModel<boolean>({ required: true })
const props = defineProps<{
  uploadTaskId?: number
  syncPathId?: number
  directoryUploadRuleId?: number
}>()
const http = useHttpClient()
const { isMobile } = useDeviceType()
const items = ref<StrmResult[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = ref(20)
const paginationResetKey = ref(0)
const parent = ref<StrmResult | undefined>(undefined)
const tableRef = useTemplateRef<{ setScrollTop?: (top?: number) => void }>('tableRef')
const loading = ref(false)
let pendingQuery:
  | {
      page: number
      pageSize: number
      parent: StrmResult | undefined
      scrollTop?: boolean
    }
  | undefined

function clearPendingQuery(resetPageSizeUi = false) {
  const hasPendingResize = Boolean(pendingQuery && pendingQuery.pageSize !== pageSize.value)
  pendingQuery = undefined
  if (resetPageSizeUi && hasPendingResize) {
    paginationResetKey.value += 1
  }
}
const cancellingIds = ref<Set<number>>(new Set())
const hasActiveCancel = computed(() => cancellingIds.value.size > 0)
const showInitialLoading = useDelayedFlag(() => loading.value && items.value.length === 0)
const isListRefreshing = computed(() => loading.value && items.value.length > 0)
const { handleBeforeClose } = useDialogSubmitGuard(hasActiveCancel)

type StrmResultTagType = 'success' | 'primary' | 'warning' | 'danger' | 'info'

const CANCELLABLE_STATUSES = new Set(['pending', 'running', 'finalizing', 'waiting_children'])

const isBatchTask = (row: StrmResult) =>
  row.task_type === 'batch_files' || row.task_type === 'directory_scan'

function statusTagType(status: string): StrmResultTagType {
  switch (status) {
    case 'completed':
      return 'success'
    case 'running':
    case 'finalizing':
    case 'waiting_children':
      return 'primary'
    case 'skipped':
    case 'pending':
      return 'warning'
    case 'failed':
      return 'danger'
    default:
      return 'info'
  }
}

function refreshStatusTagType(status?: string): StrmResultTagType {
  switch (status) {
    case 'submitted':
    case 'completed':
      return 'success'
    case 'pending':
    case 'queued':
    case 'retrying':
      return 'primary'
    case 'skipped':
      return 'warning'
    case 'failed':
      return 'danger'
    default:
      return 'info'
  }
}

function sourceLabel(sourceType?: string): string {
  if (!sourceType) return ''
  return sourceTypeMap[sourceType] ?? sourceType
}

function sourceTagType(sourceType?: string): StrmResultTagType {
  if (!sourceType) return 'info'
  return (sourceTypeTagMap[sourceType] as StrmResultTagType | undefined) ?? 'info'
}

function canCancelTask(row: StrmResult): boolean {
  return CANCELLABLE_STATUSES.has(row.status)
}

function isCancelling(id: number): boolean {
  return cancellingIds.value.has(id)
}

function hasChangeCounts(row: StrmResult): boolean {
  return typeof row.changed_items === 'number' || typeof row.new_meta_items === 'number'
}

function formatChangeSummary(row: StrmResult): string {
  const parts: string[] = []
  if (typeof row.changed_items === 'number') {
    parts.push(`变更 ${row.changed_items}`)
  }
  if (typeof row.new_meta_items === 'number') {
    parts.push(`新增元数据 ${row.new_meta_items}`)
  }
  return parts.join('，')
}

async function load(options?: {
  page?: number
  pageSize?: number
  parent?: StrmResult | undefined
  scrollTop?: boolean
}) {
  const targetPage = options?.page ?? page.value
  const targetPageSize = options?.pageSize ?? pageSize.value
  const targetParent = options && 'parent' in options ? options.parent : parent.value
  if (
    pendingQuery &&
    pendingQuery.pageSize !== pageSize.value &&
    targetPageSize === pageSize.value
  ) {
    paginationResetKey.value += 1
  }
  const requestId = requestGate.next()
  pendingQuery = {
    page: targetPage,
    pageSize: targetPageSize,
    parent: targetParent,
    scrollTop: options?.scrollTop,
  }
  loading.value = true
  try {
    const result = await fetchStrmResults(http, {
      page: targetPage,
      page_size: targetPageSize,
      upload_task_id: props.uploadTaskId,
      sync_path_id: props.syncPathId,
      directory_upload_rule_id: props.directoryUploadRuleId,
      parent_task_id: targetParent?.id,
    })
    if (requestGate.isCurrent(requestId)) {
      page.value = targetPage
      pageSize.value = targetPageSize
      parent.value = targetParent
      items.value = result.items
      total.value = result.total
      if (options?.scrollTop) {
        tableRef.value?.setScrollTop?.(0)
      }
    }
  } catch (error) {
    if (requestGate.isCurrent(requestId)) {
      if (options?.pageSize !== undefined && options.pageSize !== pageSize.value) {
        paginationResetKey.value += 1
      }
      notifyHttpError(error, '读取 STRM 结果失败')
    }
  } finally {
    if (requestGate.isCurrent(requestId)) {
      pendingQuery = undefined
      loading.value = false
    }
  }
}

async function handleCancelTask(row: StrmResult) {
  if (!requestGate.isActive() || cancellingIds.value.has(row.id) || !canCancelTask(row)) return
  cancellingIds.value.add(row.id)
  try {
    const result = await cancelStrmTask(http, row.id)
    if (!requestGate.isActive()) return
    const fallback = result.data.already_cancelled ? '该 STRM 任务已取消' : 'STRM 任务已取消'
    showOperationResult(result, fallback, { includeFallbackWithWarnings: false })
    void load(pendingQuery)
  } catch (error) {
    if (!requestGate.isActive()) return
    notifyHttpError(error, '取消 STRM 任务失败')
  } finally {
    cancellingIds.value.delete(row.id)
  }
}

function handlePageChange(nextPage: number) {
  void load({ page: nextPage, scrollTop: true })
}

function resizePage(nextPageSize: number) {
  void load({ page: 1, pageSize: nextPageSize, scrollTop: true })
}

function showChildren(item?: StrmResult) {
  void load({ parent: item, page: 1, scrollTop: true })
}

onDeactivated(() => {
  clearPendingQuery(true)
  visible.value = false
  loading.value = false
})

watch(
  () => [visible.value, props.uploadTaskId, props.syncPathId, props.directoryUploadRuleId],
  () => {
    requestGate.invalidate()
    clearPendingQuery(true)
    if (!visible.value) {
      loading.value = false
      return
    }
    parent.value = undefined
    page.value = 1
    items.value = []
    total.value = 0
    void load()
  },
  { immediate: true },
)
</script>

<template>
  <el-drawer
    v-model="visible"
    title="STRM 后处理结果"
    direction="rtl"
    size="min(1040px, 100vw)"
    class="strm-results-drawer"
    :close-on-click-modal="!hasActiveCancel"
    :close-on-press-escape="!hasActiveCancel"
    :show-close="!hasActiveCancel"
    :before-close="handleBeforeClose"
  >
    <div class="strm-results-dialog">
      <p class="strm-results-dialog__tip">
        此处展示由外部 Webhook、目录监控上传或上传队列触发的异步 STRM
        生成任务结果（常规目录同步任务请在「同步记录」查看）；从单条规则或任务进入时仅显示该范围记录。已跳过的文件会保留上传源文件。
      </p>
      <div class="strm-results-dialog__toolbar">
        <el-button v-if="parent" :size="isMobile ? 'small' : 'default'" @click="showChildren()">
          返回任务列表
        </el-button>
        <el-button :size="isMobile ? 'small' : 'default'" :loading="loading" @click="load()">
          刷新结果
        </el-button>
        <p v-if="parent" class="strm-results-dialog__scope qms-tabular">
          任务 <span class="qms-mono">#{{ parent.id }}</span> 的子项
        </p>
      </div>
      <div
        class="strm-results-dialog__table-wrap"
        :aria-busy="showInitialLoading || isListRefreshing || undefined"
      >
        <div v-if="isListRefreshing" class="qms-refresh-bar" aria-hidden="true" />
        <el-table
          ref="tableRef"
          :class="['qms-table', { 'qms-refresh-dimmed': isListRefreshing }]"
          :inert="isListRefreshing || undefined"
          :data="items"
          row-key="id"
          :show-header="!isMobile"
          height="100%"
          style="width: 100%"
          v-loading="showInitialLoading"
        >
          <template #empty>
            <el-empty description="暂无 STRM 后处理记录" :image-size="56">
              <el-button size="small" :loading="loading" @click="load()">刷新结果</el-button>
            </el-empty>
          </template>
          <template v-if="!isMobile">
            <el-table-column prop="id" label="任务 ID" width="76">
              <template #default="{ row, $index }">
                <span v-if="$index >= 0" class="strm-results-dialog__id qms-mono qms-tabular"
                  >#{{ row.id }}</span
                >
              </template>
            </el-table-column>
            <el-table-column label="来源" width="94">
              <template #default="{ row, $index }">
                <template v-if="$index >= 0">
                  <el-tag
                    v-if="row.source_type"
                    :type="sourceTagType(row.source_type)"
                    size="small"
                    effect="light"
                  >
                    {{ sourceLabel(row.source_type) }}
                  </el-tag>
                  <span v-else class="strm-results-dialog__muted">—</span>
                </template>
              </template>
            </el-table-column>
            <el-table-column label="文件或目录" min-width="200">
              <template #default="{ row, $index }">
                <span v-if="$index >= 0" class="strm-results-dialog__target qms-mono">
                  {{ row.file_name || row.directory_path || row.path || '批量文件' }}
                </span>
              </template>
            </el-table-column>
            <el-table-column label="状态" width="118">
              <template #default="{ row, $index }">
                <el-tag
                  v-if="$index >= 0"
                  :type="statusTagType(row.status)"
                  size="small"
                  effect="light"
                >
                  {{ strmResultStatus(row.status) }}
                </el-tag>
              </template>
            </el-table-column>
            <el-table-column label="媒体库刷新" width="132">
              <template #default="{ row, $index }">
                <template v-if="$index >= 0">
                  <el-tag
                    v-if="row.refresh_status"
                    :type="refreshStatusTagType(row.refresh_status)"
                    size="small"
                    effect="light"
                  >
                    {{ strmRefreshStatus(row.refresh_status) }}
                  </el-tag>
                  <span v-else class="strm-results-dialog__muted">—</span>
                </template>
              </template>
            </el-table-column>
            <el-table-column label="结果说明" min-width="110">
              <template #default="{ row, $index }">
                <template v-if="$index >= 0">
                  <div v-if="row.error_message" class="strm-results-dialog__error-message">
                    {{ row.error_message }}
                  </div>
                  <div
                    v-if="row.skip_reason || row.status === 'skipped'"
                    class="strm-results-dialog__skip-reason"
                  >
                    {{ row.skip_reason || '未记录' }}
                  </div>
                  <span
                    v-if="!row.error_message && !row.skip_reason && row.status !== 'skipped'"
                    class="strm-results-dialog__muted"
                    >—</span
                  >
                </template>
              </template>
            </el-table-column>
            <el-table-column label="处理统计与操作" min-width="170">
              <template #default="{ row, $index }">
                <template v-if="$index >= 0">
                  <div class="strm-results-dialog__stats-cell">
                    <span v-if="isBatchTask(row)" class="qms-tabular">
                      总计 {{ row.total_items ?? '未记录' }}，完成
                      {{ row.accepted_items ?? '未记录' }}，失败
                      {{ row.failed_items ?? '未记录' }}，跳过 {{ row.skipped_items ?? '未记录' }}
                    </span>
                    <span
                      v-if="hasChangeCounts(row)"
                      class="strm-results-dialog__changes qms-tabular"
                    >
                      {{ formatChangeSummary(row) }}
                    </span>
                    <span
                      v-if="!isBatchTask(row) && !hasChangeCounts(row) && !canCancelTask(row)"
                      class="strm-results-dialog__muted"
                      >—</span
                    >
                    <div
                      v-if="isBatchTask(row) || canCancelTask(row)"
                      class="strm-results-dialog__row-actions"
                    >
                      <el-button
                        v-if="isBatchTask(row)"
                        class="strm-results-dialog__children-btn"
                        link
                        type="primary"
                        @click="showChildren(row)"
                      >
                        查看子项
                      </el-button>
                      <InlineConfirmPopover
                        v-if="canCancelTask(row)"
                        title="取消该 STRM 任务？"
                        description="将中止尚未完成的任务及待处理子项"
                        confirm-text="取消任务"
                        confirm-type="warning"
                        placement="top-end"
                        :loading="isCancelling(row.id)"
                        :disabled="isCancelling(row.id)"
                        @confirm="handleCancelTask(row)"
                      >
                        <template #reference>
                          <el-button
                            class="strm-results-dialog__cancel-btn"
                            link
                            type="warning"
                            :loading="isCancelling(row.id)"
                            :disabled="isCancelling(row.id)"
                          >
                            取消任务
                          </el-button>
                        </template>
                      </InlineConfirmPopover>
                    </div>
                  </div>
                </template>
              </template>
            </el-table-column>
          </template>
          <el-table-column v-else min-width="0">
            <template #default="{ row, $index }">
              <div v-if="$index >= 0" class="strm-results-dialog__mobile-row">
                <div class="strm-results-dialog__mobile-head">
                  <span class="strm-results-dialog__id qms-mono qms-tabular">#{{ row.id }}</span>
                  <el-tag :type="statusTagType(row.status)" size="small" effect="light">
                    {{ strmResultStatus(row.status) }}
                  </el-tag>
                  <el-tag
                    v-if="row.source_type"
                    :type="sourceTagType(row.source_type)"
                    size="small"
                    effect="light"
                  >
                    {{ sourceLabel(row.source_type) }}
                  </el-tag>
                  <el-tag
                    v-if="row.refresh_status"
                    :type="refreshStatusTagType(row.refresh_status)"
                    size="small"
                    effect="light"
                  >
                    {{ strmRefreshStatus(row.refresh_status) }}
                  </el-tag>
                  <div class="strm-results-dialog__mobile-actions">
                    <el-button
                      v-if="isBatchTask(row)"
                      class="strm-results-dialog__mobile-children-btn"
                      size="small"
                      link
                      type="primary"
                      @click="showChildren(row)"
                    >
                      查看子项
                    </el-button>
                    <InlineConfirmPopover
                      v-if="canCancelTask(row)"
                      title="取消该 STRM 任务？"
                      description="将中止尚未完成的任务及待处理子项"
                      confirm-text="取消任务"
                      confirm-type="warning"
                      placement="top-end"
                      :loading="isCancelling(row.id)"
                      :disabled="isCancelling(row.id)"
                      @confirm="handleCancelTask(row)"
                    >
                      <template #reference>
                        <el-button
                          class="strm-results-dialog__cancel-btn"
                          size="small"
                          link
                          type="warning"
                          :loading="isCancelling(row.id)"
                          :disabled="isCancelling(row.id)"
                        >
                          取消任务
                        </el-button>
                      </template>
                    </InlineConfirmPopover>
                  </div>
                </div>
                <div class="strm-results-dialog__mobile-target qms-mono">
                  {{ row.file_name || row.directory_path || row.path || '批量文件' }}
                </div>
                <div
                  v-if="row.error_message"
                  class="strm-results-dialog__mobile-meta strm-results-dialog__error-message"
                >
                  失败原因：{{ row.error_message }}
                </div>
                <div
                  v-if="row.skip_reason || row.status === 'skipped'"
                  class="strm-results-dialog__mobile-meta strm-results-dialog__skip-reason"
                >
                  跳过原因：{{ row.skip_reason || '未记录' }}
                </div>
                <div v-if="isBatchTask(row)" class="strm-results-dialog__mobile-meta qms-tabular">
                  总计 {{ row.total_items ?? '未记录' }} · 完成
                  {{ row.accepted_items ?? '未记录' }} · 失败 {{ row.failed_items ?? '未记录' }} ·
                  跳过 {{ row.skipped_items ?? '未记录' }}
                </div>
                <div
                  v-if="hasChangeCounts(row)"
                  class="strm-results-dialog__mobile-meta qms-tabular"
                >
                  {{ formatChangeSummary(row) }}
                </div>
              </div>
            </template>
          </el-table-column>
        </el-table>
      </div>
      <!-- 保留空 @update:* 监听：Vue defineModel 需显式监听才能保持受控态，防止翻页或改条数失败后高亮漂移及切条数重复请求 -->
      <ResponsivePagination
        :key="paginationResetKey"
        class="strm-results-dialog__pagination"
        :current-page="page"
        :page-size="pageSize"
        :total="total"
        :is-mobile="isMobile"
        @update:current-page="() => {}"
        @update:page-size="() => {}"
        @current-change="handlePageChange"
        @size-change="resizePage"
      />
    </div>
  </el-drawer>
</template>

<style scoped>
.strm-results-dialog {
  display: flex;
  flex-direction: column;
  gap: 12px;
  height: 100%;
  min-height: 0;
}

.strm-results-dialog__tip {
  margin: 0;
  font-size: var(--qms-font-size-sub, 13px);
  line-height: 1.5;
  color: var(--qms-text-secondary);
}

.strm-results-dialog__toolbar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.strm-results-dialog__toolbar :deep(.el-button + .el-button) {
  margin-left: 0;
}

.strm-results-dialog__scope {
  margin: 0;
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-regular);
}

.strm-results-dialog__table-wrap {
  position: relative;
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-inner);
  overflow: hidden;
  flex: 1 1 auto;
  min-height: 200px;
}

.strm-results-dialog__id {
  font-size: var(--qms-font-size-caption, 12.5px);
  color: var(--qms-text-secondary);
}

.strm-results-dialog__target {
  overflow-wrap: anywhere;
  word-break: break-word;
}

.strm-results-dialog__error-message {
  color: var(--qms-danger);
  overflow-wrap: anywhere;
  word-break: break-word;
}

.strm-results-dialog__skip-reason {
  color: var(--qms-warning);
  overflow-wrap: anywhere;
  word-break: break-word;
}

.strm-results-dialog__muted {
  color: var(--qms-text-muted);
}

.strm-results-dialog__stats-cell {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.strm-results-dialog__changes {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
}

.strm-results-dialog__row-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.strm-results-dialog__row-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.strm-results-dialog__children-btn,
.strm-results-dialog__cancel-btn {
  min-height: 32px;
  padding: 0 4px;
}

@media (max-width: 768px) {
  .strm-results-dialog__children-btn,
  .strm-results-dialog__cancel-btn,
  .strm-results-dialog__mobile-children-btn {
    min-height: 44px;
    padding: 0 6px;
  }
}

.strm-results-dialog__mobile-row {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.strm-results-dialog__mobile-head {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.strm-results-dialog__mobile-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  margin-left: auto;
}

.strm-results-dialog__mobile-children-btn {
  padding: 0;
}

.strm-results-dialog__mobile-target {
  color: var(--qms-text-primary);
  font-size: var(--qms-font-size-sub, 12.5px);
  font-weight: 500;
  line-height: 1.45;
  overflow-wrap: anywhere;
  word-break: break-word;
}

.strm-results-dialog__mobile-meta {
  font-size: var(--qms-font-size-micro, 11.5px);
  line-height: 1.45;
  color: var(--qms-text-secondary);
  overflow-wrap: anywhere;
  word-break: break-word;
}

.strm-results-dialog__mobile-meta.strm-results-dialog__error-message {
  color: var(--qms-danger);
}

.strm-results-dialog__mobile-meta.strm-results-dialog__skip-reason {
  color: var(--qms-warning);
}

.strm-results-dialog__pagination {
  margin-top: 4px;
}

@media (max-width: 360px) {
  .strm-results-dialog__mobile-head {
    gap: 4px 6px;
  }

  .strm-results-dialog__mobile-actions {
    flex-basis: 100%;
    margin-left: 0;
    justify-content: flex-start;
  }
}
</style>
