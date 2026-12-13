<template>
  <div class="directory-uploads-page">
    <PageHeader>
      <template #actions>
        <div class="header-actions">
          <el-button
            :size="isMobile ? 'small' : 'default'"
            :icon="List"
            @click="openStrmResultsDialog()"
          >
            处理结果
          </el-button>
          <el-button
            v-if="!mobileHeaderTarget"
            type="primary"
            :size="isMobile ? 'small' : 'default'"
            :icon="Plus"
            @click="handleAdd"
          >
            新建目录监控
          </el-button>
        </div>
      </template>
      <template #stats>
        <PageStats :items="stats" />
      </template>
    </PageHeader>

    <Teleport v-if="mobileHeaderTarget" :to="mobileHeaderTarget">
      <button
        type="button"
        class="qms-mobile-header-action"
        aria-label="新建目录监控"
        @click="handleAdd"
      >
        <el-icon :size="14" aria-hidden="true">
          <Plus />
        </el-icon>
        <span>新建</span>
      </button>
    </Teleport>

    <div class="directory-uploads-content">
      <StatusFilterBar
        v-if="rules.length > 0"
        v-model="statusFilter"
        :options="statusFilterOptions"
        :is-mobile="isMobile"
        mobile-mode="pills"
        :size="isMobile ? 'small' : 'default'"
        aria-label="按规则状态筛选"
        class="rules-status-filter"
      />

      <div v-if="filteredRules.length > 0" class="rules-grid">
        <EntityCard
          v-for="rule in filteredRules"
          :key="rule.id"
          class="rule-card"
          :status-tone="getRuleStatusTone(rule)"
        >
          <template #header>
            <div class="card-title-wrapper">
              <span class="card-id qms-tabular">#{{ rule.id }}</span>
              <span class="card-name">{{ rule.name?.trim() || rule.monitor_path }}</span>
            </div>
            <div class="card-badges">
              <el-tag
                :type="isBoundRule(rule) ? 'primary' : 'info'"
                size="small"
                effect="light"
                class="mode-tag"
              >
                {{ isBoundRule(rule) ? '已绑定同步目录' : '独立监控' }}
              </el-tag>
              <el-tag
                v-if="rule.source_type"
                :type="sourceTypeTagMap[rule.source_type] || 'info'"
                size="small"
                effect="light"
                class="source-tag"
              >
                {{ sourceTypeMap[rule.source_type] || rule.source_type }}
              </el-tag>
            </div>
          </template>

          <div class="card-body">
            <div class="qms-grouped-list info-list">
              <div class="qms-grouped-row info-row toggle-row">
                <span class="info-label">
                  <el-icon class="info-icon"><SwitchButton /></el-icon>
                  <span>启用监控</span>
                </span>
                <el-switch
                  :model-value="rule.enabled"
                  :active-value="true"
                  :inactive-value="false"
                  :loading="isToggling(rule.id)"
                  :disabled="isToggling(rule.id) || isDeleting(rule.id)"
                  :aria-label="`启用规则 ${rule.name?.trim() || rule.id}`"
                  @change="handleToggleEnabled(rule, Boolean($event))"
                />
              </div>

              <div class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><User /></el-icon>
                  <span>关联账号</span>
                </span>
                <span class="info-value">{{ getAccountLabel(rule) }}</span>
              </div>

              <div v-if="isBoundRule(rule)" class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><Link /></el-icon>
                  <span>绑定同步目录</span>
                </span>
                <span class="info-value path-value qms-mono">{{ getSyncPathLabel(rule) }}</span>
              </div>

              <div class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><Folder /></el-icon>
                  <span>本地监控目录</span>
                </span>
                <div class="info-value-group">
                  <span class="info-value path-value qms-mono">{{ rule.monitor_path }}</span>
                  <CopyTextButton
                    v-if="rule.monitor_path"
                    :text="rule.monitor_path"
                    icon-only
                    aria-label="复制本地监控目录"
                  />
                </div>
              </div>

              <div class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><Upload /></el-icon>
                  <span>远端目标目录</span>
                </span>
                <div class="info-value-group">
                  <span class="info-value path-value qms-mono">{{ rule.remote_root_path }}</span>
                  <CopyTextButton
                    v-if="rule.remote_root_path"
                    :text="rule.remote_root_path"
                    icon-only
                    aria-label="复制远端目标目录"
                  />
                </div>
              </div>

              <div class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><DocumentCopy /></el-icon>
                  <span>生成 STRM</span>
                </span>
                <span class="info-value">
                  <el-tag
                    :type="rule.strm_enabled === false ? 'info' : 'success'"
                    size="small"
                    effect="light"
                  >
                    {{ rule.strm_enabled === false ? '已关闭' : '已开启' }}
                  </el-tag>
                  <span
                    v-if="rule.strm_enabled !== false && rule.local_strm_path"
                    class="strm-path-hint qms-mono"
                  >
                    {{ rule.local_strm_path }}
                  </span>
                </span>
              </div>

              <div class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><Monitor /></el-icon>
                  <span>运行状态</span>
                </span>
                <div class="runtime-summary">
                  <el-tag size="small" effect="plain" type="info">
                    {{ getWatchModeLabel(rule) }}
                  </el-tag>
                  <span v-if="(rule.runtime_status?.pending_count ?? 0) > 0" class="pending-badge">
                    待上传 {{ rule.runtime_status?.pending_count }}
                  </span>
                  <span class="runtime-scan-time qms-tabular">
                    {{
                      rule.runtime_status?.last_scan_at
                        ? `上次扫描 ${formatDateTime(rule.runtime_status.last_scan_at)}`
                        : '尚未扫描'
                    }}
                  </span>
                </div>
              </div>
            </div>

            <el-alert
              v-if="rule.runtime_status?.last_error"
              type="error"
              :title="rule.runtime_status.last_error"
              :closable="false"
              show-icon
              class="runtime-error-alert"
            />
          </div>

          <template #footer>
            <div class="card-footer">
              <div class="card-footer__primary">
                <el-button
                  type="primary"
                  size="small"
                  plain
                  :icon="Refresh"
                  :loading="isScanning(rule.id)"
                  :disabled="!rule.enabled || isScanning(rule.id) || isDeleting(rule.id)"
                  aria-label="立即扫描"
                  @click="handleScan(rule)"
                >
                  立即扫描
                </el-button>
                <InlineConfirmPopover
                  v-if="isBoundRule(rule)"
                  title="确定解绑该同步目录吗？"
                  description="解绑后将转为独立监控规则，并自动沿用当前同步目录的 STRM 输出设置。"
                  confirm-text="确定解绑"
                  confirm-type="warning"
                  :loading="isUnbinding(rule.id)"
                  :disabled="isUnbinding(rule.id) || isDeleting(rule.id)"
                  @confirm="handleUnbind(rule)"
                >
                  <template #reference>
                    <el-button
                      size="small"
                      plain
                      :icon="Switch"
                      :loading="isUnbinding(rule.id)"
                      :disabled="isUnbinding(rule.id) || isDeleting(rule.id)"
                      aria-label="解绑同步目录"
                    >
                      解绑
                    </el-button>
                  </template>
                </InlineConfirmPopover>
                <el-button
                  v-else
                  size="small"
                  plain
                  :icon="Link"
                  :disabled="isDeleting(rule.id)"
                  aria-label="绑定同步目录"
                  @click="openBindDialog(rule)"
                >
                  绑定同步目录
                </el-button>
              </div>

              <div class="card-footer__secondary">
                <el-tooltip content="查看处理结果" placement="top">
                  <el-button
                    class="qms-card-tool"
                    circle
                    :icon="List"
                    aria-label="查看处理结果"
                    @click="openStrmResultsDialog(rule.id)"
                  />
                </el-tooltip>
                <el-tooltip content="编辑目录监控" placement="top">
                  <el-button
                    class="qms-card-tool"
                    circle
                    :icon="Edit"
                    aria-label="编辑目录监控"
                    @click="handleEdit(rule)"
                  />
                </el-tooltip>
                <InlineConfirmPopover
                  title="确定要删除该目录监控规则吗？"
                  :description="`不会删除本地或网盘已存在的文件，仅删除监控规则“${rule.name?.trim() || rule.monitor_path}”。`"
                  confirm-text="确定删除"
                  confirm-type="danger"
                  placement="top-end"
                  :loading="isDeleting(rule.id)"
                  :disabled="isDeleting(rule.id)"
                  @confirm="handleDelete(rule)"
                >
                  <template #reference="{ open }">
                    <span class="card-tool-trigger">
                      <el-tooltip :disabled="open" content="删除目录监控" placement="top">
                        <el-button
                          class="qms-card-tool qms-card-tool--danger"
                          circle
                          :icon="Delete"
                          :loading="isDeleting(rule.id)"
                          :disabled="isDeleting(rule.id)"
                          aria-label="删除目录监控"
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

      <div v-else-if="rules.length > 0 && !loading" class="qms-card empty-state">
        <el-empty description="当前筛选条件下暂无目录监控规则" :image-size="80">
          <el-button @click="statusFilter = 'all'">查看全部</el-button>
        </el-empty>
      </div>

      <div v-else-if="!loading" class="qms-card empty-state">
        <el-empty description="暂无目录监控规则" :image-size="80">
          <el-button type="primary" :icon="Plus" @click="handleAdd">新建目录监控</el-button>
        </el-empty>
      </div>

      <div v-if="loading" class="qms-card loading-state">
        <el-icon class="loading-icon rotating"><Loading /></el-icon>
        <span>加载中…</span>
      </div>
    </div>

    <!-- 快捷绑定到同步目录弹窗 -->
    <el-dialog
      v-model="showBindDialog"
      title="绑定到同步目录"
      width="min(520px, calc(100vw - 32px))"
      :close-on-click-modal="!bindSaving"
      :close-on-press-escape="!bindSaving"
      :show-close="!bindSaving"
      destroy-on-close
    >
      <div class="bind-dialog-body">
        <p class="bind-dialog-tip">
          选择要绑定的同步目录。绑定后，规则将沿用同步目录的网盘账号与本地 STRM
          输出目录，且远端上传目录需位于所选同步目录的远端路径下。
        </p>

        <el-alert
          v-if="compatibleSyncPaths.length === 0"
          type="info"
          :closable="false"
          show-icon
          title="暂无可绑定的同步目录"
          description="请先在「同步目录」中创建相同网盘来源和账号的同步目录后再绑定。"
        />

        <el-select
          v-else
          v-model="selectedBindSyncPathId"
          placeholder="请选择同步目录"
          class="bind-dialog-select"
          :disabled="bindSaving"
        >
          <el-option
            v-for="item in compatibleSyncPaths"
            :key="item.id"
            :label="`#${item.id} · ${item.remote_path} → ${item.local_path}`"
            :value="item.id"
          />
        </el-select>
      </div>

      <template #footer>
        <div class="dialog-footer">
          <el-button :disabled="bindSaving" @click="showBindDialog = false">取消</el-button>
          <el-button
            type="primary"
            :loading="bindSaving"
            :disabled="!selectedBindSyncPathId || bindSaving"
            @click="confirmBind"
          >
            确定绑定
          </el-button>
        </div>
      </template>
    </el-dialog>

    <StrmResultsDialog
      v-if="strmResultsMounted"
      v-model="showStrmResultsDialog"
      :directory-upload-rule-id="activeStrmResultRuleId"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import {
  CircleCheck,
  Delete,
  DocumentCopy,
  Edit,
  Files,
  Folder,
  Link,
  List,
  Loading,
  Monitor,
  Plus,
  Refresh,
  Switch,
  SwitchButton,
  Upload,
  User,
} from '@element-plus/icons-vue'
import { listAccounts } from '@/api/accounts'
import {
  bindDirectoryUpload,
  deleteDirectoryUpload,
  directoryUploadPublicMessages,
  listDirectoryUploads,
  scanDirectoryUpload,
  unbindDirectoryUpload,
  updateDirectoryUpload,
  type SaveDirectoryUploadPayload,
} from '@/api/directoryUploads'
import { fetchSyncPaths, type SyncPath } from '@/api/syncPaths'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import EntityCard, { type EntityCardStatusTone } from '@/components/common/EntityCard.vue'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import PageStats from '@/components/common/PageStats.vue'
import StatusFilterBar from '@/components/common/StatusFilterBar.vue'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { useMobileHeaderAction } from '@/composables/useMobileHeaderTarget'
import { useHttpClient } from '@/http/client'
import type { CloudAccount } from '@/types/account'
import type { DirectoryUploadRule } from '@/types/directoryUpload'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { showOperationResult } from '@/utils/operationFeedback'
import { sourceTypeMap, sourceTypeTagMap } from '@/utils/sourceTypeUtils'
import { formatDateTime } from '@/utils/timeUtils'

type RuleFilterValue = 'all' | 'enabled' | 'disabled' | 'bound' | 'unbound'

const StrmResultsDialog = defineAsyncComponent(
  () => import('@/components/sync/StrmResultsDialog.vue'),
)

const http = useHttpClient()
const router = useRouter()
const { isMobile } = useDeviceType()
const { mobileHeaderTarget } = useMobileHeaderAction()
const requestGate = useActiveRequestGate()

const rules = ref<DirectoryUploadRule[]>([])
const accounts = ref<CloudAccount[]>([])
const syncPaths = ref<SyncPath[]>([])
const loading = ref(false)
const statusFilter = ref<RuleFilterValue>('all')

const togglingIds = ref<Set<number>>(new Set())
const scanningIds = ref<Set<number>>(new Set())
const unbindingIds = ref<Set<number>>(new Set())
const deletingIds = ref<Set<number>>(new Set())

const showBindDialog = ref(false)
const bindTargetRule = ref<DirectoryUploadRule | null>(null)
const selectedBindSyncPathId = ref<number | undefined>(undefined)
const bindSaving = ref(false)

const showStrmResultsDialog = ref(false)
const strmResultsMounted = ref(false)
const activeStrmResultRuleId = ref<number | undefined>(undefined)

const isBoundRule = (rule: DirectoryUploadRule): boolean =>
  typeof rule.sync_path_id === 'number' && rule.sync_path_id > 0

const isToggling = (id: number) => togglingIds.value.has(id)
const isScanning = (id: number) => scanningIds.value.has(id)
const isUnbinding = (id: number) => unbindingIds.value.has(id)
const isDeleting = (id: number) => deletingIds.value.has(id)

const accountMap = computed(() => {
  const map = new Map<number, CloudAccount>()
  for (const item of accounts.value) {
    map.set(item.id, item)
  }
  return map
})

const syncPathMap = computed(() => {
  const map = new Map<number, SyncPath>()
  for (const item of syncPaths.value) {
    map.set(item.id, item)
  }
  return map
})

const enabledCount = computed(() => rules.value.filter((rule) => rule.enabled).length)
const disabledCount = computed(() => rules.value.filter((rule) => !rule.enabled).length)
const boundCount = computed(() => rules.value.filter(isBoundRule).length)
const unboundCount = computed(() => rules.value.filter((rule) => !isBoundRule(rule)).length)

const stats = computed(() => [
  { icon: Files, value: rules.value.length, label: '总规则数', tone: 'total' },
  { icon: CircleCheck, value: enabledCount.value, label: '已启用', tone: 'running' },
  { icon: Link, value: boundCount.value, label: '已绑定同步目录', tone: 'cron' },
  { icon: Monitor, value: unboundCount.value, label: '独立监控', tone: 'waiting' },
])

const statusFilterOptions = computed<{ label: string; value: RuleFilterValue }[]>(() => [
  { label: `全部 (${rules.value.length})`, value: 'all' },
  { label: `已启用 (${enabledCount.value})`, value: 'enabled' },
  { label: `已停用 (${disabledCount.value})`, value: 'disabled' },
  { label: `已绑定 (${boundCount.value})`, value: 'bound' },
  { label: `独立监控 (${unboundCount.value})`, value: 'unbound' },
])

const filteredRules = computed(() => {
  switch (statusFilter.value) {
    case 'enabled':
      return rules.value.filter((rule) => rule.enabled)
    case 'disabled':
      return rules.value.filter((rule) => !rule.enabled)
    case 'bound':
      return rules.value.filter(isBoundRule)
    case 'unbound':
      return rules.value.filter((rule) => !isBoundRule(rule))
    default:
      return rules.value
  }
})

const compatibleSyncPaths = computed(() => {
  const target = bindTargetRule.value
  if (!target) return []
  return syncPaths.value.filter((item) => {
    if (item.source_type === 'local') return false
    if (target.source_type && item.source_type !== target.source_type) return false
    if (target.account_id > 0 && item.account_id !== target.account_id) return false
    return true
  })
})

const getRuleStatusTone = (rule: DirectoryUploadRule): EntityCardStatusTone => {
  if (rule.runtime_status?.last_error) return 'danger'
  if (!rule.enabled) return 'idle'
  if ((rule.runtime_status?.pending_count ?? 0) > 0) return 'waiting'
  return 'running'
}

const getAccountLabel = (rule: DirectoryUploadRule): string => {
  const account = accountMap.value.get(rule.account_id)
  if (account?.name) return account.name
  return rule.account_id > 0 ? `账号 #${rule.account_id}` : '未指定'
}

const getSyncPathLabel = (rule: DirectoryUploadRule): string => {
  if (!rule.sync_path_id) return ''
  const syncPath = syncPathMap.value.get(rule.sync_path_id)
  if (syncPath) return `#${syncPath.id} · ${syncPath.remote_path}`
  return `同步目录 #${rule.sync_path_id}`
}

const watchModeLabelMap: Readonly<Record<string, string>> = {
  fsnotify: '实时监听',
  polling: '定时巡检',
  auto: '自动模式',
}

const getWatchModeLabel = (rule: DirectoryUploadRule): string => {
  const mode = rule.runtime_status?.actual_mode || rule.watch_mode || 'auto'
  const label = watchModeLabelMap[mode] ?? mode
  if (rule.runtime_status?.fallback_reason) {
    return `${label}（已回退）`
  }
  return label
}

const buildTogglePayload = (
  rule: DirectoryUploadRule,
  nextEnabled: boolean,
): SaveDirectoryUploadPayload => ({
  sync_path_id: isBoundRule(rule) ? rule.sync_path_id : null,
  account_id: rule.account_id,
  name: rule.name ?? '',
  source_type: rule.source_type || '',
  enabled: nextEnabled,
  monitor_path: rule.monitor_path,
  remote_root_path: rule.remote_root_path,
  remote_root_id: rule.remote_root_id,
  recursive: rule.recursive,
  upload_metadata: rule.upload_metadata,
  watch_mode: rule.watch_mode,
  startup_scan_enabled: rule.startup_scan_enabled,
  processed_cache_ttl_seconds: rule.processed_cache_ttl_seconds,
  delete_source_after_success: rule.delete_source_after_success,
  ignore_patterns: Array.isArray(rule.ignore_patterns) ? [...rule.ignore_patterns] : [],
  overwrite_mode: rule.overwrite_mode,
  strm_enabled: rule.strm_enabled !== false,
  local_strm_path: rule.local_strm_path ?? '',
  custom_strm_config: rule.custom_strm_config === true,
  strm_base_url: rule.strm_base_url ?? '',
  strm_url_path_mode: rule.strm_url_path_mode ?? -1,
  video_exts_json: rule.video_exts_json ?? '',
  meta_exts_json: rule.meta_exts_json ?? '',
  exclude_names_json: rule.exclude_names_json ?? '',
  exclude_name_regexes_json: rule.exclude_name_regexes_json ?? '',
  min_video_size_bytes: rule.min_video_size_bytes ?? null,
  refresh_media_servers: rule.refresh_media_servers !== false,
})

const reportError = (error: unknown, fallbackMessage: string) =>
  notifyHttpError(error, fallbackMessage, {
    fallbackMessage,
    publicMessages: directoryUploadPublicMessages,
  })

const loadAll = async () => {
  if (!requestGate.isActive()) return
  const requestId = requestGate.next()
  loading.value = true
  try {
    const [rulesResult, accountsResult, syncPathsResult] = await Promise.allSettled([
      listDirectoryUploads(http),
      listAccounts(http),
      fetchSyncPaths(http, { page: 1, page_size: 9999 }),
    ])
    if (!requestGate.isCurrent(requestId)) return
    if (rulesResult.status === 'rejected') {
      throw rulesResult.reason
    }
    rules.value = rulesResult.value.items
    if (accountsResult.status === 'fulfilled') {
      accounts.value = accountsResult.value
    }
    if (syncPathsResult.status === 'fulfilled') {
      syncPaths.value = syncPathsResult.value.list
    }
  } catch (error) {
    if (requestGate.isCurrent(requestId)) {
      reportError(error, '加载目录监控规则失败')
    }
  } finally {
    if (requestGate.isCurrent(requestId)) {
      loading.value = false
    }
  }
}

const handleAdd = () => {
  void router.push({ name: 'directory-upload-add' })
}

const handleEdit = (rule: DirectoryUploadRule) => {
  void router.push({ name: 'directory-upload-edit', params: { id: rule.id } })
}

const openStrmResultsDialog = (ruleId?: number) => {
  activeStrmResultRuleId.value = ruleId
  strmResultsMounted.value = true
  showStrmResultsDialog.value = true
}

const handleToggleEnabled = async (rule: DirectoryUploadRule, nextEnabled: boolean) => {
  const id = rule.id
  if (!requestGate.isActive() || togglingIds.value.has(id)) return
  togglingIds.value.add(id)
  try {
    const result = await updateDirectoryUpload(http, id, buildTogglePayload(rule, nextEnabled))
    if (!requestGate.isActive()) return
    const index = rules.value.findIndex((item) => item.id === id)
    if (index !== -1) {
      rules.value[index] = result.data
    }
    showOperationResult(result, nextEnabled ? '已启用目录监控规则' : '已停用目录监控规则', {
      includeFallbackWithWarnings: false,
    })
  } catch (error) {
    if (!requestGate.isActive()) return
    reportError(error, '更新目录监控状态失败')
  } finally {
    togglingIds.value.delete(id)
  }
}

const handleScan = async (rule: DirectoryUploadRule) => {
  const id = rule.id
  if (!requestGate.isActive() || scanningIds.value.has(id)) return
  if (!rule.enabled) {
    ElMessage.warning('该目录监控规则未启用')
    return
  }
  scanningIds.value.add(id)
  try {
    const result = await scanDirectoryUpload(http, id)
    if (!requestGate.isActive()) return
    const accepted = result.data.accepted
    const summary = `扫描完成，已加入 ${accepted} 个候选文件`
    showOperationResult(
      { ...result, message: [result.message?.trim(), summary].filter(Boolean).join('；') },
      summary,
      { includeFallbackWithWarnings: false },
    )
    void loadAll()
  } catch (error) {
    if (!requestGate.isActive()) return
    reportError(error, '触发目录监控扫描失败')
  } finally {
    scanningIds.value.delete(id)
  }
}

const openBindDialog = (rule: DirectoryUploadRule) => {
  bindTargetRule.value = rule
  selectedBindSyncPathId.value = undefined
  showBindDialog.value = true
}

const confirmBind = async () => {
  const target = bindTargetRule.value
  const syncPathId = selectedBindSyncPathId.value
  if (!requestGate.isActive() || !target || !syncPathId || bindSaving.value) return
  bindSaving.value = true
  try {
    const result = await bindDirectoryUpload(http, target.id, syncPathId)
    if (!requestGate.isActive()) return
    const index = rules.value.findIndex((item) => item.id === target.id)
    if (index !== -1) {
      rules.value[index] = result.data
    }
    showBindDialog.value = false
    showOperationResult(result, '已绑定到同步目录', { includeFallbackWithWarnings: false })
  } catch (error) {
    if (!requestGate.isActive()) return
    reportError(error, '绑定同步目录失败')
  } finally {
    bindSaving.value = false
  }
}

const handleUnbind = async (rule: DirectoryUploadRule) => {
  const id = rule.id
  if (!requestGate.isActive() || unbindingIds.value.has(id)) return
  unbindingIds.value.add(id)
  try {
    const result = await unbindDirectoryUpload(http, id)
    if (!requestGate.isActive()) return
    const index = rules.value.findIndex((item) => item.id === id)
    if (index !== -1) {
      rules.value[index] = result.data
    }
    showOperationResult(result, '已解绑为独立监控规则', { includeFallbackWithWarnings: false })
  } catch (error) {
    if (!requestGate.isActive()) return
    reportError(error, '解绑同步目录失败')
  } finally {
    unbindingIds.value.delete(id)
  }
}

const handleDelete = async (rule: DirectoryUploadRule) => {
  const id = rule.id
  if (!requestGate.isActive() || deletingIds.value.has(id)) return
  deletingIds.value.add(id)
  try {
    const result = await deleteDirectoryUpload(http, id)
    if (!requestGate.isActive()) return
    rules.value = rules.value.filter((item) => item.id !== id)
    showOperationResult(result, '目录监控规则已删除', { includeFallbackWithWarnings: false })
  } catch (error) {
    if (!requestGate.isActive()) return
    reportError(error, '删除目录监控规则失败')
  } finally {
    deletingIds.value.delete(id)
  }
}

onMounted(() => {
  void loadAll()
})
</script>

<style scoped>
.directory-uploads-page {
  position: relative;
  min-height: 100%;
  min-width: 0;
}

.header-actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.header-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.rules-status-filter {
  margin-bottom: 16px;
}

.rules-grid {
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

.card-name {
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
  word-break: break-all;
  line-height: 1.4;
}

.card-badges {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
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
  max-width: 74%;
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

.strm-path-hint {
  display: block;
  margin-top: 2px;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  word-break: break-all;
}

.runtime-summary {
  display: inline-flex;
  align-items: center;
  justify-content: flex-end;
  flex-wrap: wrap;
  gap: 6px;
}

.pending-badge {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-warning);
  font-weight: 500;
}

.runtime-scan-time {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
}

.runtime-error-alert {
  margin-top: 10px;
}

.rule-card :deep(.qms-entity-card__footer) {
  padding: 12px 16px;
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
  gap: 6px;
  min-width: 0;
}

.card-footer__primary {
  flex-wrap: wrap;
}

.card-footer__secondary {
  justify-content: flex-end;
  flex-wrap: nowrap;
}

.card-footer :deep(.el-button + .el-button) {
  margin-left: 0;
}

.card-tool-trigger {
  display: inline-flex;
}

.bind-dialog-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.bind-dialog-tip {
  margin: 0;
  font-size: var(--qms-font-size-sub, 13px);
  line-height: 1.55;
  color: var(--qms-text-secondary);
}

.bind-dialog-select {
  width: 100%;
}

.dialog-footer {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}

.dialog-footer :deep(.el-button + .el-button) {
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

@media (max-width: 768px) {
  .rules-status-filter {
    margin-bottom: 12px;
  }

  .rules-grid {
    grid-template-columns: 1fr;
    gap: 12px;
  }

  .card-footer {
    grid-template-columns: 1fr;
    gap: 10px;
  }

  .card-footer__secondary {
    justify-content: flex-end;
    width: 100%;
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
