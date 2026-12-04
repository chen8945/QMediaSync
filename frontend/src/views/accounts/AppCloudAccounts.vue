<template>
  <div class="cloud-accounts-page">
    <PageHeader>
      <template #actions>
        <div class="header-actions">
          <el-button
            type="primary"
            class="add-btn"
            :icon="Plus"
            @click="showAddAccountDialog = true"
          >
            <span class="btn-text">添加账号</span>
          </el-button>
        </div>
      </template>
      <template #stats>
        <PageStats :items="stats" />
      </template>
    </PageHeader>

    <div class="accounts-content">
      <div class="accounts-grid" v-if="accounts.length > 0">
        <EntityCard
          class="account-card"
          v-for="account in accounts"
          :key="account.id"
          :class="getCardStatusClass(account)"
          :status-tone="getAccountStatusTone(account)"
        >
          <template #header>
            <div class="card-title-wrapper">
              <el-tooltip :content="'账号 ID：' + account.id" placement="bottom">
                <span class="card-id qms-tabular">#{{ account.id }}</span>
              </el-tooltip>
              <span class="card-name">{{ account.name }}</span>
            </div>
            <el-tag :type="sourceTypeTagMap[account.source_type]" class="source-tag" effect="light">
              {{ sourceTypeMap[account.source_type] }}
            </el-tag>
          </template>

          <div class="card-body">
            <div class="qms-grouped-list info-list">
              <div
                class="qms-grouped-row info-row"
                v-for="appInfo in account.source_type === '115' ? getV115AppInfoRows(account) : []"
                :key="appInfo.label"
              >
                <span class="info-label">
                  <el-icon class="info-icon"><Key /></el-icon>
                  <span>{{ appInfo.label }}</span>
                </span>
                <span class="info-value">{{ appInfo.value }}</span>
              </div>

              <template v-if="account.source_type === 'openlist'">
                <div class="qms-grouped-row info-row">
                  <span class="info-label">
                    <el-icon class="info-icon"><Link /></el-icon>
                    <span>访问地址</span>
                  </span>
                  <div class="info-value-group">
                    <span class="info-value path-value qms-mono">{{ account.base_url }}</span>
                    <CopyTextButton
                      v-if="account.base_url"
                      :text="account.base_url"
                      icon-only
                      aria-label="复制访问地址"
                    />
                  </div>
                </div>
                <div class="qms-grouped-row info-row">
                  <span class="info-label">
                    <el-icon class="info-icon"><Postcard /></el-icon>
                    <span>用户 ID</span>
                  </span>
                  <span class="info-value qms-mono">{{ account.user_id || '-' }}</span>
                </div>
              </template>

              <div class="qms-grouped-row info-row">
                <span class="info-label">
                  <el-icon class="info-icon"><Calendar /></el-icon>
                  <span>添加时间</span>
                </span>
                <span class="info-value qms-tabular">{{ formatDateTime(account.created_at) }}</span>
              </div>
            </div>

            <div
              v-if="
                (account.source_type === '115' || account.source_type === 'baidupan') &&
                account.authorized
              "
              class="disk-status-section"
            >
              <div class="status-header">
                <span class="status-title">网盘状态</span>
                <el-button
                  type="primary"
                  size="small"
                  text
                  :icon="RefreshRight"
                  :loading="account.statusLoading"
                  @click="loadAccountStatus(account, true)"
                >
                  刷新
                </el-button>
              </div>
              <div v-if="account.status" class="qms-grouped-list disk-status-list">
                <div class="qms-grouped-row info-row" v-if="account.status.member_level">
                  <span class="info-label">
                    <el-icon class="info-icon"><Postcard /></el-icon>
                    <span>用户 ID</span>
                  </span>
                  <span class="info-value qms-mono">{{ account.user_id }}</span>
                </div>
                <div class="qms-grouped-row info-row" v-if="account.status.member_level">
                  <span class="info-label">
                    <el-icon class="info-icon"><Avatar /></el-icon>
                    <span>用户名</span>
                  </span>
                  <span class="info-value">{{ account.username }}</span>
                </div>
                <div class="qms-grouped-row info-row space-row">
                  <span class="info-label">
                    <el-icon class="info-icon"><PieChart /></el-icon>
                    <span>空间使用</span>
                  </span>
                  <div class="space-info">
                    <el-progress
                      class="space-progress"
                      :percentage="
                        account.status.total_space > 0
                          ? Math.round(
                              (account.status.used_space / account.status.total_space) * 100,
                            )
                          : 0
                      "
                      :stroke-width="8"
                      :show-text="false"
                      :color="getSpaceColor(account.status.used_space, account.status.total_space)"
                    />
                    <span class="space-text qms-tabular"
                      >{{ formatFileSize(account.status.used_space) }} /
                      {{ formatFileSize(account.status.total_space) }}</span
                    >
                  </div>
                </div>
                <div class="qms-grouped-row info-row" v-if="account.status.member_level">
                  <span class="info-label">
                    <el-icon class="info-icon"><Medal /></el-icon>
                    <span>会员等级</span>
                  </span>
                  <el-tag size="small" type="warning" effect="plain">{{
                    account.status.member_level
                  }}</el-tag>
                </div>
                <div
                  class="qms-grouped-row info-row"
                  v-if="
                    account.status.expire_time &&
                    account.status.expire_time !== '0001-01-01T00:00:00Z'
                  "
                >
                  <span class="info-label">
                    <el-icon class="info-icon"><Calendar /></el-icon>
                    <span>到期时间</span>
                  </span>
                  <span
                    class="info-value qms-tabular"
                    :class="{ 'expire-warning': isExpiringSoon(account.status.expire_time) }"
                  >
                    {{ formatExpireTime(account.status.expire_time) }}
                  </span>
                </div>
              </div>
              <div v-else-if="!account.statusLoading" class="no-status">暂无状态信息</div>
            </div>

            <div class="status-row">
              <div class="status-indicator" :class="getStatusClass(account)">
                <el-icon v-if="account.token_failed_reason && !account.authorized">
                  <CircleClose />
                </el-icon>
                <el-icon v-else-if="account.authorized">
                  <CircleCheck />
                </el-icon>
                <el-icon v-else>
                  <WarningFilled />
                </el-icon>
                <span>{{ getStatusText(account) }}</span>
              </div>
              <el-tooltip
                v-if="account.token_failed_reason && !account.authorized"
                :content="account.token_failed_reason"
                placement="top"
                popper-class="qms-contained-tooltip"
                append-to="body"
              >
                <el-icon class="error-help-icon">
                  <QuestionFilled />
                </el-icon>
              </el-tooltip>
            </div>
          </div>

          <template #footer>
            <div class="card-footer">
              <el-button
                type="danger"
                size="small"
                plain
                :icon="Delete"
                @click="handleDelete(account)"
              >
                删除
              </el-button>

              <el-button
                type="warning"
                size="small"
                plain
                :icon="Key"
                :disabled="authorizationFlowBusy"
                @click="handleAuthorize(account)"
                v-if="isAuthorizableSource(account.source_type)"
              >
                {{ account.authorized ? '重新授权' : '授权' }}
              </el-button>

              <el-button
                v-if="account.source_type === '115'"
                type="primary"
                size="small"
                plain
                :icon="RefreshRight"
                :disabled="authorizationFlowBusy"
                @click="handleChangeAuthorization(account)"
              >
                更换授权
              </el-button>

              <el-button
                type="primary"
                size="small"
                plain
                :icon="Edit"
                @click="handleEdit(account)"
              >
                编辑
              </el-button>
            </div>
          </template>
        </EntityCard>
      </div>

      <div class="qms-card empty-state" v-else-if="!loading">
        <el-empty description="暂无网盘账号" :image-size="80">
          <el-button type="primary" :icon="Plus" @click="showAddAccountDialog = true">
            添加账号
          </el-button>
        </el-empty>
      </div>

      <div class="qms-card loading-state" v-if="loading">
        <el-icon class="loading-icon rotating">
          <Loading />
        </el-icon>
        <span>加载中…</span>
      </div>

      <PageFooterTips title="使用说明">
        <div class="tips-content">
          <div class="tip-group">
            <div class="tip-group-title">
              <el-icon><Warning /></el-icon>
              <span>操作流程</span>
            </div>
            <div class="tip-group-items">
              <div class="tip-item">
                <span class="tip-bullet">1.</span>
                <span>点击“添加账号”，选择网盘类型并填写相关信息</span>
              </div>
              <div class="tip-item">
                <span class="tip-bullet">2.</span>
                <span>添加成功后，点击列表中的“授权”完成账号绑定</span>
              </div>
              <div class="tip-item tip-highlight">
                <span class="tip-bullet">★</span>
                <span>只有已授权的账号才能用于 STRM 同步目录配置</span>
              </div>
            </div>
          </div>
          <div class="tip-group">
            <div class="tip-group-title">
              <el-icon><Key /></el-icon>
              <span>授权说明</span>
            </div>
            <div class="tip-group-items">
              <div class="tip-item">
                <span class="tip-bullet">•</span>
                <span>115 网盘：通过 OAuth 授权，将跳转到授权页面</span>
              </div>
              <div class="tip-item">
                <span class="tip-bullet">•</span>
                <span>百度网盘：通过 OAuth 授权，将跳转到授权页面</span>
              </div>
              <div class="tip-item">
                <span class="tip-bullet">•</span>
                <span>OpenList：支持用户名密码或令牌两种认证方式</span>
              </div>
            </div>
          </div>
        </div>
      </PageFooterTips>
    </div>
  </div>

  <AccountFormDialog
    v-model:visible="showAddAccountDialog"
    mode="add"
    :loading="addAccountLoading"
    :is-mobile="isMobile"
    :reset-seed="addFormResetSeed"
    @submit-add="handleAddAccount"
  />

  <AccountFormDialog
    v-model:visible="showEditAccountDialog"
    mode="edit"
    :account="currentEditAccount"
    :is-mobile="isMobile"
    @submit-edit="handleUpdateAccount"
  />

  <V115AuthorizationDialog
    v-model:visible="showV115AuthDialog"
    :account-id="selectedV115Account?.id ?? null"
    :account-name="selectedV115Account?.name ?? ''"
    :authorization-id="selectedV115AuthorizationId"
    @confirmed="loadAccounts"
  />

  <V115AuthorizationChangeDialog
    v-model:visible="showV115AuthorizationChangeDialog"
    :account="selectedV115AuthorizationAccount"
    @confirmed="prepareV115AuthorizationChange"
  />
</template>

<script setup lang="ts">
import {
  authorizationPublicMessages,
  createAccount,
  deleteAccount,
  fetchAccountStatus,
  listAccounts,
  saveOpenListAccount,
  updateAccount,
} from '@/api/accounts'
import type { SettingsSaveResult } from '@/api/types'
import AccountFormDialog, {
  type AddAccountSubmitPayload,
  type EditAccountSubmitPayload,
} from '@/components/accounts/AccountFormDialog.vue'
import V115AuthorizationChangeDialog from '@/components/cloud-auth/V115AuthorizationChangeDialog.vue'
import V115AuthorizationDialog from '@/components/cloud-auth/V115AuthorizationDialog.vue'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import EntityCard, { type EntityCardStatusTone } from '@/components/common/EntityCard.vue'
import PageFooterTips from '@/components/common/PageFooterTips.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import PageStats from '@/components/common/PageStats.vue'
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useCloudAccountOAuth } from '@/composables/useCloudAccountOAuth'
import { useDeviceType } from '@/composables/useDeviceType'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import type { CloudAccount as AccountData, CloudDiskStatus } from '@/types/account'
import { getV115AppInfoRows } from '@/utils/cloudAccountUtils'
import { formatFileSize } from '@/utils/fileSizeUtils'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'
import { sourceTypeMap, sourceTypeTagMap } from '@/utils/sourceTypeUtils'
import { formatDateTime } from '@/utils/timeUtils'
import {
  Avatar,
  Calendar,
  CircleCheck,
  CircleClose,
  Delete,
  Edit,
  Key,
  Link,
  Loading,
  Medal,
  PieChart,
  Plus,
  Postcard,
  QuestionFilled,
  RefreshRight,
  User,
  Warning,
  WarningFilled,
} from '@element-plus/icons-vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, onMounted, onUnmounted, ref } from 'vue'

const { isMobile } = useDeviceType()

interface CloudAccount extends AccountData {
  status?: CloudDiskStatus
  statusLoading?: boolean
}

const http = useHttpClient()

const reportError = (error: unknown, fallbackMessage: string) => {
  notifyHttpError(error, fallbackMessage, {
    publicMessages: authorizationPublicMessages,
    fallbackMessage,
  })
}

const accounts = ref<CloudAccount[]>([])
const accountStatusRequests = new WeakMap<CloudAccount, symbol>()
const pageRequestGate = createActiveRequestGate(() => true)
const pageRequestId = pageRequestGate.next()
const loading = ref(false)
const showAddAccountDialog = ref(false)
const addAccountLoading = ref(false)
const addFormResetSeed = ref(0)

const showEditAccountDialog = ref(false)
const currentEditAccount = ref<CloudAccount | null>(null)

const authorizedCount = computed(() => accounts.value.filter((a) => a.authorized).length)
const unauthorizedCount = computed(
  () => accounts.value.filter((a) => !a.authorized && !a.token_failed_reason).length,
)
const failedCount = computed(
  () => accounts.value.filter((a) => a.token_failed_reason && !a.authorized).length,
)
const stats = computed(() => [
  { icon: User, value: accounts.value.length, label: '总账号数', tone: 'total' },
  { icon: CircleCheck, value: authorizedCount.value, label: '已授权', tone: 'authorized' },
  { icon: WarningFilled, value: unauthorizedCount.value, label: '未授权', tone: 'unauthorized' },
  { icon: CircleClose, value: failedCount.value, label: '授权失败', tone: 'failed' },
])

const getStatusClass = (account: CloudAccount) => {
  if (account.token_failed_reason && !account.authorized) return 'status-failed'
  if (account.authorized) return 'status-authorized'
  return 'status-unauthorized'
}

const getStatusText = (account: CloudAccount) => {
  if (account.token_failed_reason && !account.authorized) return '授权失败'
  if (account.authorized) return '已授权'
  return '未授权'
}

const getCardStatusClass = (account: CloudAccount) => {
  if (account.token_failed_reason && !account.authorized) return 'is-failed'
  if (account.authorized) return 'is-authorized'
  return 'is-unauthorized'
}

const getAccountStatusTone = (account: CloudAccount): EntityCardStatusTone => {
  if (account.token_failed_reason && !account.authorized) return 'danger'
  if (account.authorized) return 'running'
  return 'waiting'
}

const loadAccounts = async () => {
  if (!pageRequestGate.isCurrent(pageRequestId)) return
  try {
    loading.value = true
    const data = await listAccounts(http)
    if (!pageRequestGate.isCurrent(pageRequestId)) return
    accounts.value = data.map((item) => ({
      id: item.id,
      source_type: item.source_type,
      name: item.name,
      user_id: item.user_id,
      username: item.username,
      created_at: item.created_at,
      authorized: item.authorized,
      base_url: item.base_url,
      password: item.password,
      auth_type: item.auth_type,
      app_id_name: item.app_id_name,
      app_name: item.app_name,
      display_name: item.display_name,
      app_id: item.app_id,
      auth_source_type: item.auth_source_type,
      auth_provider: item.auth_provider,
      requires_encryption_key: item.requires_encryption_key,
      deprecated: item.deprecated,
      token_failed_reason: item.token_failed_reason || '',
      status: undefined,
      statusLoading: false,
    }))
    accounts.value.forEach((account) => {
      if (
        (account.source_type === '115' || account.source_type === 'baidupan') &&
        account.authorized
      ) {
        loadAccountStatus(account)
      }
    })
  } catch (error) {
    if (!pageRequestGate.isCurrent(pageRequestId)) return
    reportError(error, '加载账号列表失败')
    accounts.value = []
  } finally {
    if (pageRequestGate.isCurrent(pageRequestId)) loading.value = false
  }
}

const {
  selectedV115Account,
  showV115AuthDialog,
  selectedV115AuthorizationId,
  selectedV115AuthorizationAccount,
  showV115AuthorizationChangeDialog,
  authorizationFlowBusy,
  isAuthorizableSource,
  handleAuthorize,
  handleChangeAuthorization,
  prepareV115AuthorizationChange,
  checkOAuthCallback,
} = useCloudAccountOAuth({
  http,
  onAuthorized: loadAccounts,
  onError: reportError,
})

const loadAccountStatus = async (account: CloudAccount, notify = false) => {
  if (
    !pageRequestGate.isCurrent(pageRequestId) ||
    !accounts.value.includes(account) ||
    (account.source_type !== '115' && account.source_type !== 'baidupan')
  ) {
    return
  }

  const requestId = Symbol()
  accountStatusRequests.set(account, requestId)
  // 列表刷新会替换行对象，同一行的新请求也会使旧请求失效。
  const isCurrentRequest = () =>
    pageRequestGate.isCurrent(pageRequestId) &&
    accounts.value.includes(account) &&
    accountStatusRequests.get(account) === requestId
  account.statusLoading = true

  try {
    const status = await fetchAccountStatus(http, account.source_type, account.id)
    if (isCurrentRequest()) account.status = status
  } catch (error) {
    if (!isCurrentRequest()) return
    if (notify) {
      reportError(error, '获取网盘状态失败')
    } else {
      const failure = parseHttpError(error)
      if (failure.shouldNotify) console.error('获取网盘状态失败', failure.diagnostics)
    }
  } finally {
    if (isCurrentRequest()) {
      account.statusLoading = false
      accountStatusRequests.delete(account)
    }
  }
}

const formatExpireTime = (expireTime: string): string => {
  if (
    !expireTime ||
    expireTime === '0001-01-01T00:00:00Z' ||
    expireTime === '1970-01-01T00:00:00Z'
  ) {
    return '-'
  }
  try {
    const date = new Date(expireTime)
    if (isNaN(date.getTime())) return '-'
    return date.toLocaleDateString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit' })
  } catch {
    return '-'
  }
}

const getSpaceColor = (used: number, total: number): string => {
  if (total === 0) return 'var(--qms-success)'
  const percentage = used / total
  if (percentage < 0.5) return 'var(--qms-success)'
  if (percentage < 0.8) return 'var(--qms-warning)'
  return 'var(--qms-danger)'
}

const isExpiringSoon = (expireTime: string): boolean => {
  if (!expireTime) return false
  try {
    const date = new Date(expireTime)
    if (isNaN(date.getTime())) return false
    const now = new Date()
    const diffDays = Math.ceil((date.getTime() - now.getTime()) / (1000 * 60 * 60 * 24))
    return diffDays <= 30
  } catch {
    return false
  }
}

const showSaveResults = (results: SettingsSaveResult[], fallbackMessage: string) => {
  const message =
    results
      .map((result) => result.message?.trim())
      .filter(Boolean)
      .join('；') || fallbackMessage
  const warnings = results.flatMap((result) => result.warnings)
  if (warnings.length) ElMessage.warning([message, ...warnings].filter(Boolean).join('；'))
  else ElMessage.success(message)
}

const handleDelete = async (row: CloudAccount) => {
  try {
    await ElMessageBox.confirm(`确定要删除账号 "${row.name}" 吗？此操作不可恢复。`, '确认删除', {
      confirmButtonText: '确定',
      cancelButtonText: '取消',
      type: 'warning',
    })

    const result = await deleteAccount(http, row.id)
    showSaveResults([result], '账号删除成功')
    loadAccounts()
  } catch (error) {
    if (!isMessageBoxCancelError(error)) {
      reportError(error, '删除账号失败')
    }
  }
}

const handleEdit = (account: CloudAccount) => {
  currentEditAccount.value = account
  showEditAccountDialog.value = true
}

const handleUpdateAccount = async (payload: EditAccountSubmitPayload) => {
  const results: SettingsSaveResult[] = []
  try {
    if (payload.openListConfig) {
      results.push(await saveOpenListAccount(http, payload.openListConfig))
    }

    results.push(
      await updateAccount(http, {
        id: payload.id,
        name: payload.name,
        app_id_name: payload.app_id_name,
      }),
    )

    showEditAccountDialog.value = false
    loadAccounts()
    showSaveResults(results, '账号更新成功')
  } catch (error) {
    const savedMessage =
      results
        .map((result) => result.message?.trim())
        .filter(Boolean)
        .join('；') || 'OpenList 连接配置已保存'
    notifyHttpError(error, '更新账号失败', {
      publicMessages: authorizationPublicMessages,
      fallbackMessage: '更新账号失败',
      messagePrefix: results.length
        ? [savedMessage, ...results.flatMap((result) => result.warnings)].join('；')
        : undefined,
    })
  }
}

const handleAddAccount = async (submit: AddAccountSubmitPayload) => {
  if (addAccountLoading.value) return
  addAccountLoading.value = true
  try {
    const result =
      submit.kind === 'openlist'
        ? await saveOpenListAccount(http, submit.payload)
        : await createAccount(http, submit.payload)

    showSaveResults([result], '添加账号成功')
    showAddAccountDialog.value = false
    loadAccounts()
    addFormResetSeed.value += 1
  } catch (error) {
    reportError(error, '添加账号失败')
  } finally {
    addAccountLoading.value = false
  }
}

onMounted(async () => {
  await checkOAuthCallback()
  loadAccounts()
})

onUnmounted(() => {
  pageRequestGate.invalidate()
})
</script>

<style scoped>
.cloud-accounts-page {
  position: relative;
  min-height: 100%;
  padding: 0;
}

.header-actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.accounts-content {
  padding: 0;
}

.accounts-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(360px, 1fr));
  gap: 18px;
  margin-bottom: 20px;
}

.card-title-wrapper {
  flex: 1;
  min-width: 0;
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 8px;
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

.card-name {
  font-size: 15px;
  font-weight: 600;
  color: var(--qms-text-primary);
  word-break: break-all;
  line-height: 1.4;
}

.source-tag {
  flex-shrink: 0;
}

.card-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.info-list,
.disk-status-list {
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
  max-width: 68%;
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

.disk-status-section {
  background: var(--qms-bg-subtle);
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-inner);
  padding: 10px 12px 12px;
}

.status-header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  margin-bottom: 8px;
}

.status-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--qms-text-secondary);
}

.no-status {
  text-align: center;
  color: var(--qms-text-muted);
  font-size: 12.5px;
  padding: 8px 0;
}

.space-row {
  align-items: center;
}

.space-info {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  gap: 4px;
  flex: 1;
  min-width: 0;
}

.space-progress {
  width: 100%;
  max-width: 160px;
}

.space-text {
  font-size: 12px;
  color: var(--qms-text-secondary);
}

.expire-warning {
  color: var(--qms-danger);
  font-weight: 500;
}

.status-row {
  display: flex;
  align-items: center;
  gap: 8px;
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

.status-indicator.status-authorized {
  background: var(--qms-success-soft);
  color: var(--qms-success);
}

.status-indicator.status-unauthorized {
  background: var(--qms-warning-soft);
  color: var(--qms-warning);
}

.status-indicator.status-failed {
  background: var(--qms-danger-soft);
  color: var(--qms-danger);
}

.error-help-icon {
  font-size: 16px;
  color: var(--qms-danger);
  cursor: help;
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
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.card-footer :deep(.el-button) {
  flex: 1;
  min-width: 70px;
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
  color: var(--qms-warning);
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
  .accounts-grid {
    grid-template-columns: 1fr;
    gap: 12px;
  }

  .card-name {
    font-size: 14px;
  }

  .space-info {
    align-items: flex-start;
  }

  .card-footer {
    display: grid;
    grid-template-columns: repeat(2, 1fr);
    gap: 8px;
  }

  .card-footer :deep(.el-button) {
    flex: none;
    min-width: 0;
    width: 100%;
    margin: 0;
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

  .card-footer {
    grid-template-columns: 1fr;
    gap: 6px;
  }
}

@media (prefers-reduced-motion: reduce) {
  .rotating {
    animation: none;
  }
}
</style>
