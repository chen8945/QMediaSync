<template>
  <div class="cloud-accounts-page">
    <PageHeader>
      <template #actions>
        <div class="header-actions">
          <el-button type="primary" :icon="Plus" @click="showAddAccountDialog = true">
            添加账号
          </el-button>
        </div>
      </template>
      <template #stats>
        <PageStats :items="stats" />
      </template>
    </PageHeader>

    <div class="accounts-content">
      <el-alert
        v-if="isOAuthPolling"
        :type="oauthPopupBlocked ? 'warning' : 'info'"
        :closable="false"
        show-icon
        class="oauth-polling-alert"
      >
        <template #title>
          {{
            oauthPopupBlocked
              ? '授权窗口已被浏览器阻止，请手动打开授权页面或取消当前授权'
              : '正在等待 115 授权完成，请在新打开的页面中确认授权'
          }}
        </template>
        <div class="oauth-polling-actions">
          <el-button
            v-if="oauthPollingUrl"
            type="primary"
            size="small"
            @click="openOAuthPollingUrl"
          >
            打开授权页面
          </el-button>
          <el-button type="danger" size="small" plain @click="cancelActiveAuthorizationFlow()">
            取消授权
          </el-button>
        </div>
      </el-alert>

      <div v-if="accountRows.length > 0" class="status-filter-bar">
        <el-segmented
          v-model="statusFilter"
          :options="statusFilterOptions"
          :size="isMobile ? 'small' : 'default'"
          aria-label="按状态筛选"
        />
      </div>

      <div class="accounts-grid" v-if="filteredAccountRows.length > 0">
        <AccountCard
          v-for="row in filteredAccountRows"
          :key="row.account.id"
          :account="row.account"
          :status="row.status"
          :status-loading="row.statusLoading"
          :authorization-flow-busy="authorizationFlowBusy"
          :authorizable="isAuthorizableSource(row.account.source_type)"
          :deleting="row.deleting"
          @refresh-status="loadAccountStatus(row, true)"
          @authorize="handleAuthorize"
          @change-authorization="handleChangeAuthorization"
          @edit="handleEdit"
          @delete="handleDelete(row)"
        />
      </div>

      <div class="qms-card empty-state" v-else-if="accountRows.length > 0 && !loading">
        <el-empty description="当前状态下暂无网盘账号" :image-size="80">
          <el-button @click="statusFilter = 'all'">查看全部</el-button>
        </el-empty>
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
                <span class="tip-bullet">•</span>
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
    :loading="editAccountLoading"
    :is-mobile="isMobile"
    @submit-edit="handleUpdateAccount"
  />

  <V115AuthorizationDialog
    v-model:visible="showV115AuthDialog"
    :account-id="selectedV115Account?.id ?? null"
    :account-name="selectedV115Account?.name ?? ''"
    :authorization-id="selectedV115AuthorizationId"
    @confirmed="handleV115Authorized"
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
import AccountCard from '@/components/accounts/AccountCard.vue'
import AccountFormDialog, {
  type AddAccountSubmitPayload,
  type EditAccountSubmitPayload,
} from '@/components/accounts/AccountFormDialog.vue'
import V115AuthorizationChangeDialog from '@/components/cloud-auth/V115AuthorizationChangeDialog.vue'
import V115AuthorizationDialog from '@/components/cloud-auth/V115AuthorizationDialog.vue'
import PageFooterTips from '@/components/common/PageFooterTips.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import PageStats from '@/components/common/PageStats.vue'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useCloudAccountOAuth } from '@/composables/useCloudAccountOAuth'
import { useDeviceType } from '@/composables/useDeviceType'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import type { CloudAccount, CloudDiskStatus } from '@/types/account'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { showOperationResult } from '@/utils/operationFeedback'
import {
  CircleCheck,
  CircleClose,
  Key,
  Loading,
  Plus,
  User,
  Warning,
  WarningFilled,
} from '@element-plus/icons-vue'
import { computed, onMounted, ref } from 'vue'

interface AccountRow {
  account: CloudAccount
  status?: CloudDiskStatus
  statusLoading: boolean
  deleting: boolean
}

type CloudAccountStatusFilter = 'all' | 'authorized' | 'unauthorized' | 'failed'

const { isMobile } = useDeviceType()
const http = useHttpClient()

const reportError = (error: unknown, fallbackMessage: string) => {
  notifyHttpError(error, fallbackMessage, {
    publicMessages: authorizationPublicMessages,
    fallbackMessage,
  })
}

const accountRows = ref<AccountRow[]>([])
const statusFilter = ref<CloudAccountStatusFilter>('all')
const accountStatusRequests = new WeakMap<AccountRow, symbol>()
const accountsListGate = useActiveRequestGate()
const loading = ref(false)
const showAddAccountDialog = ref(false)
const addAccountLoading = ref(false)
const addFormResetSeed = ref(0)

const showEditAccountDialog = ref(false)
const editAccountLoading = ref(false)
const currentEditAccount = ref<CloudAccount | null>(null)

const authorizedCount = computed(() => accountRows.value.filter((r) => r.account.authorized).length)
const unauthorizedCount = computed(
  () =>
    accountRows.value.filter((r) => !r.account.authorized && !r.account.token_failed_reason).length,
)
const failedCount = computed(
  () =>
    accountRows.value.filter((r) => r.account.token_failed_reason && !r.account.authorized).length,
)
const statusFilterOptions = computed<{ label: string; value: CloudAccountStatusFilter }[]>(() => [
  { label: `全部 (${accountRows.value.length})`, value: 'all' },
  { label: `已授权 (${authorizedCount.value})`, value: 'authorized' },
  { label: `未授权 (${unauthorizedCount.value})`, value: 'unauthorized' },
  { label: `授权失败 (${failedCount.value})`, value: 'failed' },
])
const filteredAccountRows = computed(() => {
  switch (statusFilter.value) {
    case 'authorized':
      return accountRows.value.filter((r) => r.account.authorized)
    case 'unauthorized':
      return accountRows.value.filter(
        (r) => !r.account.authorized && !r.account.token_failed_reason,
      )
    case 'failed':
      return accountRows.value.filter(
        (r) => Boolean(r.account.token_failed_reason) && !r.account.authorized,
      )
    default:
      return accountRows.value
  }
})
const stats = computed(() => [
  { icon: User, value: accountRows.value.length, label: '总账号数', tone: 'total' },
  { icon: CircleCheck, value: authorizedCount.value, label: '已授权', tone: 'authorized' },
  { icon: WarningFilled, value: unauthorizedCount.value, label: '未授权', tone: 'unauthorized' },
  { icon: CircleClose, value: failedCount.value, label: '授权失败', tone: 'failed' },
])

const loadAccounts = async () => {
  if (!accountsListGate.isActive()) return
  const requestId = accountsListGate.next()
  try {
    loading.value = true
    const data = await listAccounts(http)
    if (!accountsListGate.isCurrent(requestId)) return
    accountRows.value = data.map((item) => ({
      account: {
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
      },
      status: undefined,
      statusLoading: false,
      deleting: false,
    }))
    accountRows.value.forEach((row) => {
      if (
        (row.account.source_type === '115' || row.account.source_type === 'baidupan') &&
        row.account.authorized
      ) {
        loadAccountStatus(row)
      }
    })
  } catch (error) {
    if (!accountsListGate.isCurrent(requestId)) return
    reportError(error, '加载账号列表失败')
    accountRows.value = []
  } finally {
    if (accountsListGate.isCurrent(requestId)) loading.value = false
  }
}

const {
  selectedV115Account,
  showV115AuthDialog,
  selectedV115AuthorizationId,
  selectedV115AuthorizationAccount,
  showV115AuthorizationChangeDialog,
  authorizationFlowBusy,
  isOAuthPolling,
  oauthPopupBlocked,
  oauthPollingUrl,
  isAuthorizableSource,
  handleAuthorize,
  handleChangeAuthorization,
  prepareV115AuthorizationChange,
  handleV115QrConfirmed,
  openOAuthPollingUrl,
  checkOAuthCallback,
  cancelActiveAuthorizationFlow,
} = useCloudAccountOAuth({
  http,
  onAuthorized: loadAccounts,
  onError: reportError,
})

const handleV115Authorized = () => {
  handleV115QrConfirmed()
  void loadAccounts()
}

const loadAccountStatus = async (row: AccountRow, notify = false) => {
  if (
    !accountsListGate.isActive() ||
    !accountRows.value.includes(row) ||
    (row.account.source_type !== '115' && row.account.source_type !== 'baidupan')
  ) {
    return
  }

  const requestId = Symbol()
  accountStatusRequests.set(row, requestId)
  // 列表刷新会替换行对象，同一行的新请求也会使旧请求失效。
  const isCurrentRequest = () =>
    accountsListGate.isActive() &&
    accountRows.value.includes(row) &&
    accountStatusRequests.get(row) === requestId
  row.statusLoading = true

  try {
    const status = await fetchAccountStatus(http, row.account.source_type, row.account.id)
    if (isCurrentRequest()) row.status = status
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
      row.statusLoading = false
      accountStatusRequests.delete(row)
    }
  }
}

const showSaveResults = (results: SettingsSaveResult[], fallbackMessage: string) => {
  showOperationResult(
    {
      message: results
        .map((result) => result.message?.trim())
        .filter(Boolean)
        .join('；'),
      warnings: results.flatMap((result) => result.warnings),
    },
    fallbackMessage,
  )
}

const handleDelete = async (row: AccountRow) => {
  if (!accountsListGate.isActive() || row.deleting) return
  row.deleting = true
  try {
    const result = await deleteAccount(http, row.account.id)
    if (!accountsListGate.isActive()) return
    showSaveResults([result], '账号删除成功')
    loadAccounts()
  } catch (error) {
    if (!accountsListGate.isActive()) return
    reportError(error, '删除账号失败')
  } finally {
    if (accountsListGate.isActive()) {
      row.deleting = false
    }
  }
}

const handleEdit = (account: CloudAccount) => {
  currentEditAccount.value = account
  showEditAccountDialog.value = true
}

const handleUpdateAccount = async (payload: EditAccountSubmitPayload) => {
  if (!accountsListGate.isActive() || editAccountLoading.value) return
  editAccountLoading.value = true
  const results: SettingsSaveResult[] = []
  try {
    if (payload.openListConfig) {
      results.push(await saveOpenListAccount(http, payload.openListConfig))
      if (!accountsListGate.isActive()) return
    }

    results.push(
      await updateAccount(http, {
        id: payload.id,
        name: payload.name,
        ...(payload.app_id_name !== undefined ? { app_id_name: payload.app_id_name } : {}),
      }),
    )
    if (!accountsListGate.isActive()) return

    showEditAccountDialog.value = false
    loadAccounts()
    showSaveResults(results, '账号更新成功')
  } catch (error) {
    if (!accountsListGate.isActive()) return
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
  } finally {
    if (accountsListGate.isActive()) {
      editAccountLoading.value = false
    }
  }
}

const handleAddAccount = async (submit: AddAccountSubmitPayload) => {
  if (!accountsListGate.isActive() || addAccountLoading.value) return
  addAccountLoading.value = true
  try {
    const result =
      submit.kind === 'openlist'
        ? await saveOpenListAccount(http, submit.payload)
        : await createAccount(http, submit.payload)
    if (!accountsListGate.isActive()) return

    showSaveResults([result], '添加账号成功')
    showAddAccountDialog.value = false
    loadAccounts()
    addFormResetSeed.value += 1
  } catch (error) {
    if (!accountsListGate.isActive()) return
    reportError(error, '添加账号失败')
  } finally {
    if (accountsListGate.isActive()) {
      addAccountLoading.value = false
    }
  }
}

onMounted(async () => {
  await checkOAuthCallback()
  loadAccounts()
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

.oauth-polling-alert {
  margin-bottom: 16px;
  border-radius: var(--qms-radius-inner);
}

.oauth-polling-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  margin-top: 8px;
}

.oauth-polling-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.status-filter-bar {
  max-width: 100%;
  overflow-x: auto;
  scrollbar-width: thin;
  margin-bottom: 16px;
}

.accounts-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(420px, 1fr));
  gap: 16px;
  margin-bottom: 20px;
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

@media (prefers-reduced-motion: reduce) {
  .rotating {
    animation: none;
  }
}
</style>
