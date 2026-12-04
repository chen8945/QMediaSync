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
                <span class="info-value qms-tabular">{{
                  formatTimestamp(account.created_at)
                }}</span>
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

  <el-dialog
    v-model="showAddAccountDialog"
    title="添加账号"
    class="account-dialog"
    :width="isMobile ? 'min(500px, calc(100vw - 32px))' : '500px'"
    :align-center="isMobile"
  >
    <el-form
      :model="newAccountForm"
      :label-position="isMobile ? 'top' : 'right'"
      :label-width="isMobile ? 'auto' : '100px'"
    >
      <el-form-item label="网盘类型">
        <el-select v-model="newAccountForm.type" placeholder="请选择网盘类型">
          <template v-for="typeItem in sourceTypeOptions" :key="typeItem.value">
            <el-option
              v-if="typeItem.value !== 'local'"
              :label="typeItem.label"
              :value="typeItem.value"
            ></el-option>
          </template>
        </el-select>
      </el-form-item>
      <el-form-item label="账号备注" v-if="newAccountForm.type !== 'openlist'">
        <el-input v-model="newAccountForm.name" placeholder="请输入账号备注" />
      </el-form-item>
      <el-form-item label="访问地址" v-if="newAccountForm.type === 'openlist'">
        <el-input
          v-model="newAccountForm.base_url"
          placeholder="请输入 OpenList 地址：http://ip:5244"
        />
      </el-form-item>
      <el-form-item label="认证方式" v-if="newAccountForm.type === 'openlist'">
        <el-select v-model="newAccountForm.auth_type" placeholder="请选择认证方式">
          <el-option label="用户名密码" value="password"></el-option>
          <el-option label="令牌" value="token"></el-option>
        </el-select>
      </el-form-item>
      <template
        v-if="newAccountForm.type === 'openlist' && newAccountForm.auth_type === 'password'"
      >
        <el-form-item label="用户名">
          <el-input v-model="newAccountForm.username" placeholder="请输入用户名" />
        </el-form-item>
        <el-form-item label="密码">
          <el-input type="password" v-model="newAccountForm.password" placeholder="请输入密码" />
        </el-form-item>
      </template>
      <el-form-item
        label="令牌"
        v-if="newAccountForm.type === 'openlist' && newAccountForm.auth_type === 'token'"
      >
        <el-input type="password" v-model="newAccountForm.token" placeholder="请输入令牌" />
      </el-form-item>
      <V115AppSelector
        v-if="newAccountForm.type === '115'"
        v-model:auth-mode="newAccountForm.auth_mode"
        v-model:selected-qr-app="newAccountForm.selected_qr_app"
        v-model:selected-web-provider="newAccountForm.selected_web_provider"
        v-model:custom-app-id="newAccountForm.custom_v115_app_id"
        v-model:custom-app-name="newAccountForm.custom_v115_app_name"
      />
    </el-form>
    <template #footer>
      <span class="dialog-footer">
        <el-button @click="showAddAccountDialog = false">取消</el-button>
        <el-button type="primary" @click="handleAddAccount" :loading="addAccountLoading"
          >确定</el-button
        >
      </span>
    </template>
  </el-dialog>

  <el-dialog
    v-model="showEditAccountDialog"
    :title="editDialogTitle"
    class="account-dialog"
    :width="isMobile ? 'min(500px, calc(100vw - 32px))' : '500px'"
    :align-center="isMobile"
  >
    <el-form
      :model="editAccountForm"
      :label-position="isMobile ? 'top' : 'right'"
      :label-width="isMobile ? 'auto' : '100px'"
    >
      <el-form-item label="账号备注">
        <el-input v-model="editAccountForm.name" placeholder="请输入账号备注" />
      </el-form-item>
      <template v-if="canEditCustomAppName">
        <el-form-item label="应用名">
          <el-input
            v-model="editAccountForm.app_id_name"
            placeholder="请输入应用名，可留空"
            clearable
          />
        </el-form-item>
        <el-form-item label="APP ID">
          <el-input v-model="editAccountForm.app_id" disabled />
        </el-form-item>
      </template>
      <template v-if="editAccountForm.source_type === 'openlist'">
        <el-form-item label="访问地址" prop="baseUrl">
          <el-input
            v-model="editAccountForm.base_url"
            placeholder="请输入 OpenList 地址：http://ip:5244"
          />
        </el-form-item>
        <el-form-item label="认证方式">
          <el-select v-model="editAccountForm.auth_type" placeholder="请选择认证方式">
            <el-option label="用户名密码" value="password"></el-option>
            <el-option label="令牌" value="token"></el-option>
          </el-select>
        </el-form-item>
        <template v-if="editAccountForm.auth_type === 'password'">
          <el-form-item label="用户名">
            <el-input v-model="editAccountForm.username" placeholder="请输入用户名" />
          </el-form-item>
          <el-form-item label="密码">
            <el-input
              type="password"
              v-model="editAccountForm.password"
              placeholder="请输入密码（留空则不修改）"
            />
          </el-form-item>
        </template>
        <el-form-item label="令牌" v-if="editAccountForm.auth_type === 'token'">
          <el-input type="password" v-model="editAccountForm.token" placeholder="请输入令牌" />
        </el-form-item>
      </template>
    </el-form>
    <template #footer>
      <span class="dialog-footer">
        <el-button @click="showEditAccountDialog = false">取消</el-button>
        <el-button type="primary" @click="handleUpdateAccount">确定</el-button>
      </span>
    </template>
  </el-dialog>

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
  cancelAccountAuthorization,
  confirmBaiduOAuth,
  confirmV115OAuth,
  createAccount,
  deleteAccount,
  fetchAccountStatus,
  fetchBaiduOAuthURL,
  fetchV115OAuthStatus,
  fetchV115OAuthURL,
  listAccounts,
  prepareAccountAuthorization,
  saveOpenListAccount,
  updateAccount,
  type CloudAccount as AccountData,
  type CloudDiskStatus,
  type CreateAccountPayload,
} from '@/api/accounts'
import type { SettingsSaveResult } from '@/api/types'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import EntityCard, { type EntityCardStatusTone } from '@/components/common/EntityCard.vue'
import PageFooterTips from '@/components/common/PageFooterTips.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import PageStats from '@/components/common/PageStats.vue'
import V115AuthorizationDialog from '@/components/cloud-auth/V115AuthorizationDialog.vue'
import V115AuthorizationChangeDialog from '@/components/cloud-auth/V115AuthorizationChangeDialog.vue'
import V115AppSelector from '@/components/cloud-auth/V115AppSelector.vue'
import { ref, computed, onMounted, onUnmounted, watch } from 'vue'

import {
  Avatar,
  Warning,
  WarningFilled,
  Plus,
  Loading,
  User,
  Key,
  Link,
  Calendar,
  Delete,
  Edit,
  CircleCheck,
  CircleClose,
  Medal,
  PieChart,
  QuestionFilled,
  Postcard,
  RefreshRight,
} from '@element-plus/icons-vue'
import { ElMessageBox, ElMessage } from 'element-plus'
import { formatTimestamp } from '@/utils/timeUtils'
import { sourceTypeMap, sourceTypeOptions, sourceTypeTagMap } from '@/utils/sourceTypeUtils'
import { useDeviceType } from '@/composables/useDeviceType'
import { useHttpClient } from '@/http/client'
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import { parseHttpError } from '@/http/errors'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'
import { getV115AppInfoRows, isCustomV115App } from '@/utils/cloudAccountUtils'
import { collectOAuthCallbackParams } from '@/utils/oauthCallback'
import {
  clearPendingV115Authorization,
  loadPendingV115Authorization,
  savePendingV115Authorization,
} from '@/utils/v115AuthorizationSession'
import {
  buildV115CreatePayload,
  defaultWebAuthProviderValue,
  getV115AuthAction,
  type V115CreatePayload,
  type V115AuthMode,
  type V115SelectedQrApp,
} from '@/components/cloud-auth/v115AuthSources'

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

const newAccountForm = ref({
  type: '',
  name: '',
  base_url: '',
  username: '',
  password: '',
  token: '',
  auth_type: 'password',
  auth_mode: 'qr' as V115AuthMode,
  selected_qr_app: { appId: '100197849', appName: 'QMediaSync' } as V115SelectedQrApp,
  selected_web_provider: defaultWebAuthProviderValue,
  custom_v115_app_id: '',
  custom_v115_app_name: '',
})

const showEditAccountDialog = ref(false)
const currentEditAccount = ref<CloudAccount | null>(null)
const editAccountForm = ref({
  id: 0,
  source_type: '',
  base_url: '',
  username: '',
  password: '',
  token: '',
  auth_type: 'password',
  token_failed_reason: '',
  name: '',
  app_id: '',
  app_id_name: '',
})

const selectedV115Account = ref<CloudAccount | null>(null)
const showV115AuthDialog = ref(false)
const selectedV115AuthorizationId = ref<string | null>(null)
const selectedV115AuthorizationAccount = ref<CloudAccount | null>(null)
const showV115AuthorizationChangeDialog = ref(false)
const authorizationFlowBusy = ref(false)

let oauthPollingTimer: number | null = null
let oauthPollingRunId = 0
let oauthPollingContext: { accountId: number; authorizationId?: string } | null = null
let oauthPollingVisibilityHandler: (() => void) | null = null

const cancelAuthorizationSession = async (accountId: number, authorizationId?: string) => {
  if (!authorizationId) return true
  try {
    await cancelAccountAuthorization(http, accountId, authorizationId)
    return true
  } catch (error) {
    const failure = parseHttpError(error)
    if (failure.shouldNotify) console.error('取消 115 授权会话失败', failure.diagnostics)
    return false
  }
}

const cancelAndClearPendingAuthorization = async (accountId: number, authorizationId?: string) => {
  if (!authorizationId) return
  if (await cancelAuthorizationSession(accountId, authorizationId)) {
    clearPendingV115Authorization(authorizationId)
  }
}

const stopOAuthPolling = () => {
  oauthPollingRunId += 1
  if (oauthPollingTimer !== null) {
    window.clearInterval(oauthPollingTimer)
    oauthPollingTimer = null
  }
  if (oauthPollingVisibilityHandler !== null) {
    document.removeEventListener('visibilitychange', oauthPollingVisibilityHandler)
    oauthPollingVisibilityHandler = null
  }
}

const finishOAuthPolling = (cancel: boolean) => {
  const context = oauthPollingContext
  stopOAuthPolling()
  oauthPollingContext = null
  authorizationFlowBusy.value = false
  if (context?.authorizationId && selectedV115AuthorizationId.value === context.authorizationId) {
    selectedV115AuthorizationId.value = null
  }
  if (context?.authorizationId) {
    if (cancel) {
      void cancelAndClearPendingAuthorization(context.accountId, context.authorizationId)
    } else {
      clearPendingV115Authorization(context.authorizationId)
    }
  }
}

const cancelActiveAuthorizationFlow = async () => {
  const oauthContext = oauthPollingContext
  const qrAccountId = selectedV115Account.value?.id
  const qrAuthorizationId = selectedV115AuthorizationId.value
  const pendingRedirectAuthorization = loadPendingV115Authorization()

  stopOAuthPolling()
  oauthPollingContext = null
  authorizationFlowBusy.value = false
  selectedV115AuthorizationId.value = null
  showV115AuthDialog.value = false
  showV115AuthorizationChangeDialog.value = false

  const cancellations: Promise<unknown>[] = []
  if (oauthContext?.authorizationId) {
    cancellations.push(
      cancelAndClearPendingAuthorization(oauthContext.accountId, oauthContext.authorizationId),
    )
  }
  if (qrAccountId && qrAuthorizationId && qrAuthorizationId !== oauthContext?.authorizationId) {
    cancellations.push(cancelAndClearPendingAuthorization(qrAccountId, qrAuthorizationId))
  }
  if (
    pendingRedirectAuthorization &&
    pendingRedirectAuthorization.authorizationId !== oauthContext?.authorizationId &&
    pendingRedirectAuthorization.authorizationId !== qrAuthorizationId
  ) {
    cancellations.push(
      cancelAndClearPendingAuthorization(
        pendingRedirectAuthorization.accountId,
        pendingRedirectAuthorization.authorizationId,
      ),
    )
  }
  await Promise.all(cancellations)
}

watch(showV115AuthDialog, (isVisible) => {
  if (!isVisible) {
    authorizationFlowBusy.value = false
    const accountId = selectedV115Account.value?.id
    const authorizationId = selectedV115AuthorizationId.value
    selectedV115AuthorizationId.value = null
    if (accountId && authorizationId) {
      void cancelAndClearPendingAuthorization(accountId, authorizationId)
    }
  }
})

watch(showV115AuthorizationChangeDialog, (isVisible) => {
  if (!isVisible && !oauthPollingContext) {
    selectedV115AuthorizationAccount.value = null
  }
})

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
const editDialogTitle = computed(() =>
  editAccountForm.value.source_type === 'openlist' ? '编辑 OpenList 账号' : '编辑账号',
)
const canEditCustomAppName = computed(() =>
  isCustomV115App({
    source_type: editAccountForm.value.source_type,
    app_id: editAccountForm.value.app_id,
  }),
)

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

const formatFileSize = (bytes: number): string => {
  if (bytes === 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']
  const k = 1024
  const i = Math.floor(Math.log(bytes) / Math.log(k))
  return parseFloat((bytes / Math.pow(k, i)).toFixed(2)) + ' ' + units[i]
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

const getOpenListAuthType = (account: CloudAccount): 'password' | 'token' => {
  if (account.auth_type === 'password' || account.auth_type === 'token') {
    return account.auth_type
  }
  return account.username && account.password ? 'password' : 'token'
}

const handleEdit = (account: CloudAccount) => {
  currentEditAccount.value = account

  const authType = getOpenListAuthType(account)

  editAccountForm.value = {
    id: account.id,
    source_type: account.source_type,
    name: account.name,
    base_url: account.base_url,
    username: account.username,
    password: account.password || '',
    token: '',
    auth_type: authType,
    token_failed_reason: account.token_failed_reason || '',
    app_id: account.app_id || '',
    app_id_name: account.app_id_name || '',
  }
  showEditAccountDialog.value = true
}

const getOpenListUpdateValidationMessage = (): string | null => {
  const original = currentEditAccount.value
  if (!original || editAccountForm.value.source_type !== 'openlist') {
    return null
  }

  const originalAuthType = getOpenListAuthType(original)
  const targetAuthType = editAccountForm.value.auth_type
  if (targetAuthType === 'token' && originalAuthType !== 'token') {
    if (!editAccountForm.value.token.trim()) {
      return '切换为令牌认证时请填写新的令牌'
    }
  }
  if (targetAuthType === 'password' && originalAuthType !== 'password') {
    if (!editAccountForm.value.username.trim()) {
      return '切换为用户名密码认证时请填写用户名'
    }
    if (!editAccountForm.value.password.trim()) {
      return '切换为用户名密码认证时请填写密码'
    }
  }
  return null
}

const hasOpenListConfigChanged = (): boolean => {
  const original = currentEditAccount.value
  if (!original || editAccountForm.value.source_type !== 'openlist') {
    return false
  }
  return (
    editAccountForm.value.base_url !== original.base_url ||
    editAccountForm.value.auth_type !== getOpenListAuthType(original) ||
    editAccountForm.value.username !== original.username ||
    (editAccountForm.value.auth_type === 'token' && editAccountForm.value.token.trim() !== '') ||
    editAccountForm.value.password !== ''
  )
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

const handleUpdateAccount = async () => {
  const results: SettingsSaveResult[] = []
  try {
    if (hasOpenListConfigChanged()) {
      const validationMessage = getOpenListUpdateValidationMessage()
      if (validationMessage) {
        ElMessage.warning(validationMessage)
        return
      }

      const openListRequestData = {
        id: editAccountForm.value.id,
        base_url: editAccountForm.value.base_url,
        auth_type: editAccountForm.value.auth_type,
        ...(editAccountForm.value.auth_type === 'token'
          ? { token: editAccountForm.value.token }
          : {
              username: editAccountForm.value.username,
              password: editAccountForm.value.password,
            }),
      }

      results.push(await saveOpenListAccount(http, openListRequestData))
    }

    results.push(
      await updateAccount(http, {
        id: editAccountForm.value.id,
        name: editAccountForm.value.name,
        app_id_name: editAccountForm.value.app_id_name,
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

// 只有 115 和百度网盘有授权流程。
const isAuthorizableSource = (sourceType: CloudAccount['source_type']) =>
  sourceType === '115' || sourceType === 'baidupan'

const handleAuthorize = async (row: CloudAccount) => {
  if (!isAuthorizableSource(row.source_type)) {
    ElMessage.error('不支持该网盘类型的授权')
    return
  }
  await cancelActiveAuthorizationFlow()
  if (row.source_type === '115') {
    authorizationFlowBusy.value = true
    selectedV115AuthorizationId.value = null
    const action = getV115AuthAction(row)
    if (action === 'pkce') {
      selectedV115Account.value = row
      showV115AuthDialog.value = true
      return
    }
    if (action === 'oauth') {
      void handle115OAuth(row.id)
      return
    }
    ElMessage.error('不支持的 115 开放平台应用')
    authorizationFlowBusy.value = false
    return
  }
  void handleBaiduOAuth(row.id)
}

const handleChangeAuthorization = async (row: CloudAccount) => {
  await cancelActiveAuthorizationFlow()
  selectedV115AuthorizationAccount.value = row
  showV115AuthorizationChangeDialog.value = true
}

const prepareV115AuthorizationChange = async (payload: V115CreatePayload) => {
  const account = selectedV115AuthorizationAccount.value
  if (!account) return
  authorizationFlowBusy.value = true
  const runId = oauthPollingRunId

  try {
    const { authorization_id: authorizationId } = await prepareAccountAuthorization(http, {
      account_id: account.id,
      source_type: account.source_type,
      confirmed: true,
      ...payload,
    })
    if (runId !== oauthPollingRunId) {
      void cancelAndClearPendingAuthorization(account.id, authorizationId)
      return
    }

    savePendingV115Authorization({ accountId: account.id, authorizationId })
    selectedV115AuthorizationId.value = authorizationId
    if (payload.auth_provider === 'official_pkce') {
      selectedV115Account.value = account
      showV115AuthDialog.value = true
      return
    }
    await handle115OAuth(account.id, authorizationId, false)
  } catch (error) {
    if (runId !== oauthPollingRunId) return
    authorizationFlowBusy.value = false
    reportError(error, '准备更换授权失败')
  }
}

const handle115OAuth = async (accountId: number, authorizationId?: string, showPrompt = true) => {
  const runId = oauthPollingRunId
  const cancelOnFailure = () => {
    if (accountId && authorizationId) {
      void cancelAndClearPendingAuthorization(accountId, authorizationId)
    }
    selectedV115AuthorizationId.value = null
    authorizationFlowBusy.value = false
  }
  try {
    if (showPrompt) {
      await ElMessageBox.confirm(
        '即将跳转到 115 网盘授权页面，请在新页面完成授权后返回本页面。',
        '授权提示',
        {
          confirmButtonText: '前往授权',
          cancelButtonText: '取消',
          type: 'info',
        },
      )
    }
    if (runId !== oauthPollingRunId) return

    const redirectUrl = window.location.href.split('?')[0]
    const data = await fetchV115OAuthURL(http, {
      account_id: accountId,
      redirect_url: redirectUrl,
      ...(authorizationId ? { authorization_id: authorizationId } : {}),
    })
    if (runId !== oauthPollingRunId) return

    if (typeof data === 'string' && data) {
      if (accountId && authorizationId) {
        savePendingV115Authorization({ accountId, authorizationId })
      }
      window.location.href = data
      return
    }
    if (typeof data !== 'string' && data.polling && data.state) {
      if (data.auth_url) {
        window.open(data.auth_url, '_blank', 'noopener,noreferrer')
      }
      poll115OAuthStatus(accountId, data.state, authorizationId)
      return
    }
    if (typeof data !== 'string' && data.auth_url) {
      if (accountId && authorizationId) {
        savePendingV115Authorization({ accountId, authorizationId })
      }
      window.location.href = data.auth_url
      return
    }
    ElMessage.error('授权服务未返回授权地址')
    cancelOnFailure()
  } catch (error) {
    if (runId !== oauthPollingRunId) return
    if (!isMessageBoxCancelError(error)) {
      reportError(error, '获取 115 授权地址失败')
    }
    cancelOnFailure()
  }
}

const poll115OAuthStatus = (
  accountId: number | undefined,
  state: string,
  authorizationId?: string,
) => {
  if (!accountId) return
  const previousContext = oauthPollingContext
  stopOAuthPolling()
  const runId = oauthPollingRunId
  oauthPollingContext = { accountId, authorizationId }
  if (
    previousContext?.authorizationId &&
    (previousContext.accountId !== accountId || previousContext.authorizationId !== authorizationId)
  ) {
    void cancelAndClearPendingAuthorization(
      previousContext.accountId,
      previousContext.authorizationId,
    )
  }
  let retries = 0
  const maxRetries = 60
  let inFlight = false
  const poll = async () => {
    if (runId !== oauthPollingRunId || inFlight) return
    if (document.hidden) return
    inFlight = true
    retries += 1
    try {
      const result = await fetchV115OAuthStatus(http, {
        account_id: accountId,
        state,
        ...(authorizationId ? { authorization_id: authorizationId } : {}),
      })
      if (runId !== oauthPollingRunId) return
      if (result.done) {
        finishOAuthPolling(false)
        ElMessage.success('授权成功')
        await loadAccounts()
        return
      }
      if (retries >= maxRetries) {
        finishOAuthPolling(true)
        ElMessage.error('授权等待超时')
      }
    } catch (error) {
      if (runId !== oauthPollingRunId) return
      finishOAuthPolling(true)
      reportError(error, '授权状态查询失败')
    } finally {
      inFlight = false
    }
    if (runId === oauthPollingRunId && !document.hidden && oauthPollingTimer === null) {
      startPolling()
    }
  }
  const startPolling = () => {
    if (runId !== oauthPollingRunId || document.hidden || inFlight || oauthPollingTimer !== null) {
      return
    }
    oauthPollingTimer = window.setInterval(() => void poll(), 3000)
  }
  oauthPollingVisibilityHandler = () => {
    if (document.hidden) {
      if (oauthPollingTimer !== null) {
        window.clearInterval(oauthPollingTimer)
        oauthPollingTimer = null
      }
      return
    }
    startPolling()
  }
  document.addEventListener('visibilitychange', oauthPollingVisibilityHandler)
  startPolling()
}

const handleBaiduOAuth = async (accountId: number) => {
  const runId = oauthPollingRunId
  try {
    await ElMessageBox.confirm(
      '即将跳转到百度网盘授权页面，请在新页面完成授权后返回本页面。',
      '授权提示',
      {
        confirmButtonText: '前往授权',
        cancelButtonText: '取消',
        type: 'info',
      },
    )
    if (runId !== oauthPollingRunId) return

    const redirectUrl = window.location.href.split('?')[0]
    const url = await fetchBaiduOAuthURL(http, {
      account_id: accountId,
      redirect_url: redirectUrl,
    })
    if (runId !== oauthPollingRunId) return

    if (url) {
      window.location.href = url
    } else {
      ElMessage.error('授权服务未返回授权地址')
    }
  } catch (error) {
    if (runId !== oauthPollingRunId) return
    if (!isMessageBoxCancelError(error)) {
      reportError(error, '获取百度网盘授权地址失败')
    }
  }
}

const resetForm = () => {
  newAccountForm.value = {
    type: '',
    name: '',
    base_url: '',
    username: '',
    password: '',
    token: '',
    auth_type: 'password',
    auth_mode: 'qr',
    selected_qr_app: { appId: '100197849', appName: 'QMediaSync' },
    selected_web_provider: defaultWebAuthProviderValue,
    custom_v115_app_id: '',
    custom_v115_app_name: '',
  }
}

const getAddAccountValidationMessage = (): string | null => {
  const form = newAccountForm.value
  const sourceType = form.type.trim()
  if (!sourceType) {
    return '请先选择网盘类型'
  }

  if (sourceType === 'openlist') {
    if (!form.base_url.trim()) {
      return '请先填写 OpenList 访问地址'
    }
    if (form.auth_type === 'token') {
      return form.token.trim() ? null : '请先填写 OpenList 令牌'
    }
    if (!form.username.trim()) {
      return '请先填写 OpenList 用户名'
    }
    if (!form.password.trim()) {
      return '请先填写 OpenList 密码'
    }
    return null
  }

  const accountName = form.name.trim()
  if (!accountName) {
    return '请先填写账号备注'
  }
  if (Array.from(accountName).length > 64) {
    return '账号备注不能超过 64 个字符'
  }
  return null
}

const handleAddAccount = async () => {
  if (addAccountLoading.value) return
  addAccountLoading.value = true
  try {
    const validationMessage = getAddAccountValidationMessage()
    if (validationMessage) {
      ElMessage.warning(validationMessage)
      return
    }

    const data: CreateAccountPayload = {
      source_type: newAccountForm.value.type,
      name: newAccountForm.value.name,
    }
    if (newAccountForm.value.type === '115') {
      Object.assign(data, {
        ...buildV115CreatePayload({
          authMode: newAccountForm.value.auth_mode,
          selectedQrApp: newAccountForm.value.selected_qr_app,
          selectedWebProvider: newAccountForm.value.selected_web_provider,
          customAppId: newAccountForm.value.custom_v115_app_id,
          customAppName: newAccountForm.value.custom_v115_app_name,
        }),
      })
    }

    let result: SettingsSaveResult
    if (newAccountForm.value.type === 'openlist') {
      result = await saveOpenListAccount(http, {
        ...data,
        base_url: newAccountForm.value.base_url,
        auth_type: newAccountForm.value.auth_type,
        ...(newAccountForm.value.auth_type === 'token'
          ? { token: newAccountForm.value.token }
          : {
              username: newAccountForm.value.username,
              password: newAccountForm.value.password,
            }),
      })
    } else {
      result = await createAccount(http, data)
    }

    showSaveResults([result], '添加账号成功')
    showAddAccountDialog.value = false
    loadAccounts()
    resetForm()
  } catch (error) {
    reportError(error, '添加账号失败')
  } finally {
    addAccountLoading.value = false
  }
}

const confirmOAuth = async (
  source: string,
  accountId: number,
  tokenData: string,
  payload: Record<string, string> = {},
): Promise<void> => {
  try {
    let confirm
    if (source === '' || source === '115') {
      confirm = confirmV115OAuth
    } else if (source === 'baidupan') {
      confirm = confirmBaiduOAuth
    } else {
      if (payload.authorization_id) {
        void cancelAndClearPendingAuthorization(accountId, payload.authorization_id)
      }
      ElMessage.error('不支持的授权来源')
      return
    }

    const result = await confirm(http, {
      account_id: accountId,
      ...(tokenData ? { data: tokenData } : { payload }),
      ...(payload.authorization_id ? { authorization_id: payload.authorization_id } : {}),
    })

    clearPendingV115Authorization(payload.authorization_id)
    const message = result.message?.trim()
      ? `${result.message.trim()}，2 秒后将自动刷新页面`
      : '授权成功，2 秒后将自动刷新页面'
    if (result.warnings.length)
      ElMessage.warning({ message: [message, ...result.warnings].join('；'), duration: 2000 })
    else ElMessage.success({ message, duration: 2000 })
    setTimeout(() => {
      const hash = window.location.hash
      const cleanHash = hash.split('?')[0]
      window.location.href = window.location.origin + cleanHash
    }, 2000)
  } catch (error) {
    if (payload.authorization_id) {
      void cancelAndClearPendingAuthorization(accountId, payload.authorization_id)
    }
    reportError(error, '授权确认失败')
  }
}

const checkOAuthCallback = async () => {
  const urlParams = collectOAuthCallbackParams(window.location.search, window.location.hash)
  const accountId = urlParams.get('account_id')
  const tokenData = urlParams.get('token_data')
  const source = urlParams.get('source') || '115'
  const callbackAuthorizationId = urlParams.get('authorization_id') || ''
  const callbackAccountId = accountId ? Number(accountId) : 0
  const hasValidCallbackAccountId = Number.isSafeInteger(callbackAccountId) && callbackAccountId > 0
  const pendingRedirectAuthorization = loadPendingV115Authorization()
  const hasCallbackData = Boolean(
    tokenData || urlParams.get('access_token') || urlParams.get('state'),
  )

  if (
    pendingRedirectAuthorization &&
    (pendingRedirectAuthorization.authorizationId !== callbackAuthorizationId ||
      (accountId &&
        (!hasValidCallbackAccountId ||
          pendingRedirectAuthorization.accountId !== callbackAccountId)))
  ) {
    await cancelAndClearPendingAuthorization(
      pendingRedirectAuthorization.accountId,
      pendingRedirectAuthorization.authorizationId,
    )
    return
  }

  if (hasValidCallbackAccountId && hasCallbackData) {
    const payload = Object.fromEntries(urlParams.entries())
    await confirmOAuth(source, callbackAccountId, tokenData || '', payload)
    return
  }

  if (pendingRedirectAuthorization) {
    await cancelAndClearPendingAuthorization(
      pendingRedirectAuthorization.accountId,
      pendingRedirectAuthorization.authorizationId,
    )
  }
}

onMounted(async () => {
  await checkOAuthCallback()
  loadAccounts()
})

onUnmounted(() => {
  pageRequestGate.invalidate()
  const qrAccountId = selectedV115Account.value?.id
  const qrAuthorizationId = selectedV115AuthorizationId.value
  const oauthContext = oauthPollingContext
  stopOAuthPolling()
  oauthPollingContext = null
  if (oauthContext?.authorizationId) {
    void cancelAndClearPendingAuthorization(oauthContext.accountId, oauthContext.authorizationId)
  }
  if (qrAccountId && qrAuthorizationId) {
    void cancelAndClearPendingAuthorization(qrAccountId, qrAuthorizationId)
  }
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

.dialog-footer {
  display: flex;
  justify-content: center;
  gap: 12px;
}

@media (max-width: 768px) {
  .account-dialog {
    display: flex;
    flex-direction: column;
    max-height: calc(100dvh - 32px);
  }

  .account-dialog :deep(.el-dialog__body) {
    flex: 1;
    min-height: 0;
    overflow-y: auto;
    overscroll-behavior: contain;
  }

  .account-dialog :deep(.el-dialog__header),
  .account-dialog :deep(.el-dialog__footer) {
    flex-shrink: 0;
  }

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
