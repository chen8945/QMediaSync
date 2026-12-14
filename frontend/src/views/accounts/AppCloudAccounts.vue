<template>
  <div class="cloud-accounts-page">
    <PageHeader>
      <template v-if="!mobileHeaderTarget" #actions>
        <div class="header-actions">
          <el-button
            type="primary"
            :size="isMobile ? 'small' : 'default'"
            :icon="Plus"
            @click="showAddAccountDialog = true"
          >
            添加账号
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
        class="qms-mobile-header-action qms-mobile-header-action--icon-only qms-mobile-header-action--primary"
        aria-label="添加账号"
        @click="showAddAccountDialog = true"
      >
        <el-icon :size="15" aria-hidden="true">
          <Plus />
        </el-icon>
      </button>
    </Teleport>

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

      <StatusFilterBar
        v-if="accountRows.length > 0"
        v-model="statusFilter"
        :options="statusFilterOptions"
        :is-mobile="isMobile"
        mobile-mode="pills"
        :size="isMobile ? 'small' : 'default'"
        aria-label="按状态筛选"
        class="accounts-status-filter"
      />

      <div class="accounts-state-block">
        <ListStateBlock
          :loading="loading && !accountRows.length"
          :filtered-empty="accountRows.length > 0 && filteredAccountRows.length === 0"
          :empty="accountRows.length === 0"
          empty-description="暂无网盘账号"
          filtered-empty-description="当前状态下暂无网盘账号"
        >
          <template #filtered-actions>
            <el-button @click="statusFilter = 'all'">查看全部</el-button>
          </template>
          <template #empty-actions>
            <el-button type="primary" :icon="Plus" @click="showAddAccountDialog = true">
              添加账号
            </el-button>
          </template>

          <TransitionGroup tag="div" :name="cardTransitionName" class="qms-card-grid">
            <AccountCard
              v-for="row in filteredAccountRows"
              :key="row.account.id"
              :account="row.account"
              :status="row.status"
              :status-loading="row.statusLoading"
              :authorization-flow-busy="authorizationFlowBusy"
              :authorizable="isAuthorizableSource(row.account.source_type)"
              :deleting="deletingIds.has(row.account.id)"
              @refresh-status="loadAccountStatus(row, true)"
              @authorize="handleAuthorize"
              @change-authorization="handleChangeAuthorization"
              @edit="handleEdit"
              @delete="handleDelete(row)"
            />
          </TransitionGroup>
        </ListStateBlock>
      </div>

      <PageFooterTips title="使用说明">
        <div class="qms-footer-tips__groups">
          <div class="qms-footer-tips__group">
            <div class="qms-footer-tips__group-title">
              <el-icon><Warning /></el-icon>
              <span>操作流程</span>
            </div>
            <div class="qms-footer-tips__list">
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">1.</span>
                <span>点击“添加账号”，选择网盘类型并填写相关信息</span>
              </div>
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">2.</span>
                <span>添加成功后，点击列表中的“授权”完成账号绑定</span>
              </div>
              <div class="qms-footer-tips__item qms-footer-tips__item--highlight">
                <span class="qms-footer-tips__bullet">•</span>
                <span>只有已授权的账号才能用于 STRM 同步目录配置</span>
              </div>
            </div>
          </div>
          <div class="qms-footer-tips__group">
            <div class="qms-footer-tips__group-title">
              <el-icon><Key /></el-icon>
              <span>授权说明</span>
            </div>
            <div class="qms-footer-tips__list">
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">•</span>
                <span>115 网盘：通过 OAuth 授权，将跳转到授权页面</span>
              </div>
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">•</span>
                <span>百度网盘：通过 OAuth 授权，将跳转到授权页面</span>
              </div>
              <div class="qms-footer-tips__item">
                <span class="qms-footer-tips__bullet">•</span>
                <span>OpenList：支持用户名密码或令牌两种认证方式</span>
              </div>
            </div>
          </div>
        </div>
      </PageFooterTips>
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
      :loading="preparingAuthorizationChange"
      @confirmed="prepareV115AuthorizationChange"
    />
  </div>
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
import ListStateBlock from '@/components/common/ListStateBlock.vue'
import PageFooterTips from '@/components/common/PageFooterTips.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import PageStats from '@/components/common/PageStats.vue'
import StatusFilterBar from '@/components/common/StatusFilterBar.vue'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useCloudAccountOAuth } from '@/composables/useCloudAccountOAuth'
import { useDeviceType } from '@/composables/useDeviceType'
import { useMobileHeaderAction } from '@/composables/useMobileHeaderTarget'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import type { CloudAccount, CloudDiskStatus } from '@/types/account'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { createErrorReporter, showOperationResult } from '@/utils/operationFeedback'
import { consumeWhitelistedStatusQuery } from '@/utils/routeQueryUtils'
import {
  CircleCheck,
  CircleClose,
  Key,
  Plus,
  User,
  Warning,
  WarningFilled,
} from '@element-plus/icons-vue'
import {
  computed,
  inject,
  nextTick,
  onActivated,
  onBeforeUnmount,
  onDeactivated,
  onMounted,
  ref,
  watch,
} from 'vue'
import { routeLocationKey, routerKey } from 'vue-router'

interface AccountRow {
  account: CloudAccount
  status?: CloudDiskStatus
  statusLoading: boolean
}

type CloudAccountStatusFilter = 'all' | 'authorized' | 'unauthorized' | 'failed'

const ACCOUNT_STATUS_QUERY_MAP: Readonly<Record<string, CloudAccountStatusFilter>> = {
  all: 'all',
  authorized: 'authorized',
  unauthorized: 'unauthorized',
  failed: 'failed',
}

const { isMobile } = useDeviceType()
const { mobileHeaderTarget } = useMobileHeaderAction()
const http = useHttpClient()
const route = inject(routeLocationKey, null)
const router = inject(routerKey, null)

const accountRows = ref<AccountRow[]>([])
const statusFilter = ref<CloudAccountStatusFilter>('all')
const suppressCardTransition = ref(false)
let filterTransitionToken = 0
const cardTransitionName = computed(() => (suppressCardTransition.value ? '' : 'qms-card-list'))
const deletingIds = ref(new Set<number>())
const accountStatusRequests = new WeakMap<AccountRow, symbol>()
const accountsListGate = useActiveRequestGate()

const reportError = createErrorReporter(authorizationPublicMessages, {
  isActive: () => accountsListGate.isActive(),
})

watch(
  statusFilter,
  () => {
    suppressCardTransition.value = true
    const token = ++filterTransitionToken
    void nextTick(() => {
      if (token === filterTransitionToken) {
        suppressCardTransition.value = false
      }
    })
  },
  { flush: 'sync' },
)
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
  preparingAuthorizationChange,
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
  const accountId = row.account.id
  if (!accountsListGate.isActive() || deletingIds.value.has(accountId)) return
  deletingIds.value.add(accountId)
  try {
    const result = await deleteAccount(http, accountId)
    if (!accountsListGate.isActive()) return
    showSaveResults([result], '账号删除成功')
    loadAccounts()
  } catch (error) {
    if (!accountsListGate.isActive()) return
    reportError(error, '删除账号失败')
  } finally {
    deletingIds.value.delete(accountId)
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

let isPageActive = false

const applyRouteStatusQuery = (): boolean => {
  const matched = consumeWhitelistedStatusQuery(route, router, ACCOUNT_STATUS_QUERY_MAP)
  if (matched === undefined) return false
  statusFilter.value = matched
  return true
}

watch(
  () => route?.query?.status,
  () => {
    if (!isPageActive) return
    applyRouteStatusQuery()
  },
)

onMounted(async () => {
  if (isPageActive) return
  isPageActive = true
  applyRouteStatusQuery()
  await checkOAuthCallback()
  loadAccounts()
})

onActivated(() => {
  if (isPageActive) return
  isPageActive = true
  if (applyRouteStatusQuery()) {
    void loadAccounts()
  }
})

onDeactivated(() => {
  isPageActive = false
})

onBeforeUnmount(() => {
  isPageActive = false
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

.accounts-status-filter {
  margin-bottom: 16px;
}

.accounts-state-block :deep(.qms-list-state) {
  margin-bottom: 20px;
}

@media (max-width: 768px) {
  .accounts-status-filter {
    margin-bottom: 12px;
  }
}
</style>
