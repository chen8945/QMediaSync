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

    <ConsoleSurface>
      <div class="accounts-content">
        <div class="accounts-grid" v-if="accounts.length > 0">
          <div
            class="account-card"
            v-for="account in accounts"
            :key="account.id"
            :class="getCardStatusClass(account)"
          >
            <div class="card-status-bar" :class="getStatusClass(account)"></div>
            <div class="card-main">
              <div class="card-header">
                <div class="card-title-wrapper">
                  <el-tooltip :content="'账号 ID：' + account.id" placement="bottom">
                    <span class="card-id">#{{ account.id }}</span>
                  </el-tooltip>
                  <span class="card-name">{{ account.name }}</span>
                </div>
                <el-tag
                  :type="sourceTypeTagMap[account.source_type]"
                  class="source-tag"
                  effect="light"
                >
                  {{ sourceTypeMap[account.source_type] }}
                </el-tag>
              </div>

              <div class="card-body">
                <div
                  class="info-row"
                  v-for="appInfo in account.source_type === '115'
                    ? getV115AppInfoRows(account)
                    : []"
                  :key="appInfo.label"
                >
                  <div class="info-icon">
                    <el-icon>
                      <Key />
                    </el-icon>
                  </div>
                  <div class="info-content">
                    <span class="info-label">{{ appInfo.label }}</span>
                    <span class="info-value">{{ appInfo.value }}</span>
                  </div>
                </div>

                <template v-if="account.source_type === 'openlist'">
                  <div class="info-row">
                    <div class="info-icon">
                      <el-icon>
                        <Link />
                      </el-icon>
                    </div>
                    <div class="info-content">
                      <span class="info-label">访问地址</span>
                      <span class="info-value path-value">{{ account.base_url }}</span>
                    </div>
                  </div>
                  <div class="info-row">
                    <div class="info-icon">
                      <el-icon>
                        <Postcard />
                      </el-icon>
                    </div>
                    <div class="info-content">
                      <span class="info-label">用户 ID</span>
                      <span class="info-value">{{ account.user_id || '-' }}</span>
                    </div>
                  </div>
                </template>

                <div class="info-row">
                  <div class="info-icon">
                    <el-icon>
                      <Calendar />
                    </el-icon>
                  </div>
                  <div class="info-content">
                    <span class="info-label">添加时间</span>
                    <span class="info-value">{{ formatTimestamp(account.created_at) }}</span>
                  </div>
                </div>

                <template
                  v-if="
                    (account.source_type === '115' || account.source_type === 'baidupan') &&
                    account.authorized
                  "
                >
                  <div class="status-divider"></div>
                  <div class="disk-status-section">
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
                    <template v-if="account.status">
                      <div class="info-row" v-if="account.status.member_level">
                        <div class="info-icon member-icon">
                          <el-icon>
                            <Postcard />
                          </el-icon>
                        </div>
                        <div class="info-content">
                          <span class="info-label">用户 ID</span>
                          <span class="info-value">{{ account.user_id }}</span>
                        </div>
                      </div>
                      <div class="info-row" v-if="account.status.member_level">
                        <div class="info-icon member-icon">
                          <el-icon>
                            <Avatar />
                          </el-icon>
                        </div>
                        <div class="info-content">
                          <span class="info-label">用户名</span>
                          <span class="info-value">{{ account.username }}</span>
                        </div>
                      </div>
                      <div class="info-row space-row">
                        <div class="info-icon space-icon">
                          <el-icon>
                            <PieChart />
                          </el-icon>
                        </div>
                        <div class="info-content space-content">
                          <span class="info-label">空间使用</span>
                          <div class="space-info">
                            <el-progress
                              style="width: 80%"
                              :percentage="
                                account.status.total_space > 0
                                  ? Math.round(
                                      (account.status.used_space / account.status.total_space) *
                                        100,
                                    )
                                  : 0
                              "
                              :stroke-width="10"
                              :show-text="false"
                              :color="
                                getSpaceColor(account.status.used_space, account.status.total_space)
                              "
                            />
                            <span class="space-text"
                              >{{ formatFileSize(account.status.used_space) }} /
                              {{ formatFileSize(account.status.total_space) }}</span
                            >
                          </div>
                        </div>
                      </div>
                      <div class="info-row" v-if="account.status.member_level">
                        <div class="info-icon member-icon">
                          <el-icon>
                            <Medal />
                          </el-icon>
                        </div>
                        <div class="info-content">
                          <span class="info-label">会员等级</span>
                          <el-tag size="small" type="warning" effect="plain">{{
                            account.status.member_level
                          }}</el-tag>
                        </div>
                      </div>
                      <div
                        class="info-row"
                        v-if="
                          account.status.expire_time &&
                          account.status.expire_time !== '0001-01-01T00:00:00Z'
                        "
                      >
                        <div class="info-icon expire-icon">
                          <el-icon>
                            <Calendar />
                          </el-icon>
                        </div>
                        <div class="info-content">
                          <span class="info-label">到期时间</span>
                          <span
                            class="info-value"
                            :class="{
                              'expire-warning': isExpiringSoon(account.status.expire_time),
                            }"
                          >
                            {{ formatExpireTime(account.status.expire_time) }}
                          </span>
                        </div>
                      </div>
                    </template>
                    <template v-else-if="!account.statusLoading">
                      <div class="no-status">暂无状态信息</div>
                    </template>
                  </div>
                </template>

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
                  type="primary"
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
            </div>
          </div>
        </div>

        <div class="empty-state" v-else-if="!loading">
          <ConsoleEmpty text="暂无网盘账号，点击上方按钮添加第一个网盘账号" illustration>
            <template #icon>
              <el-icon :size="64" color="var(--el-text-color-placeholder)"><Cloudy /></el-icon>
            </template>
            <el-button type="primary" :icon="Plus" @click="showAddAccountDialog = true">
              添加账号
            </el-button>
          </ConsoleEmpty>
        </div>

        <div class="loading-state" v-if="loading">
          <el-icon class="loading-icon rotating">
            <Loading />
          </el-icon>
          <span>加载中…</span>
        </div>

        <div class="page-footer-tips">
          <div class="tips-header">
            <el-icon class="tips-icon">
              <InfoFilled />
            </el-icon>
            <span>使用说明</span>
          </div>
          <div class="tips-content">
            <div class="tip-group">
              <div class="tip-group-title">
                <el-icon>
                  <Warning />
                </el-icon>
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
                <el-icon>
                  <Key />
                </el-icon>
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
        </div>
      </div>
    </ConsoleSurface>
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
import ConsoleSurface from '@/components/console/ConsoleSurface.vue'
import ConsoleEmpty from '@/components/console/ConsoleEmpty.vue'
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
import PageHeader from '@/components/common/PageHeader.vue'
import PageStats from '@/components/common/PageStats.vue'
import V115AuthorizationDialog from '@/components/cloud-auth/V115AuthorizationDialog.vue'
import V115AuthorizationChangeDialog from '@/components/cloud-auth/V115AuthorizationChangeDialog.vue'
import V115AppSelector from '@/components/cloud-auth/V115AppSelector.vue'
import { ref, computed, onMounted, onUnmounted, watch } from 'vue'

import {
  Avatar,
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
  InfoFilled,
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
  if (total === 0) return 'var(--c-green)'
  const percentage = used / total
  if (percentage < 0.5) return 'var(--c-green)'
  if (percentage < 0.8) return 'var(--c-yellow)'
  return 'var(--c-red)'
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

.accounts-content {
  padding: 0;
}

.accounts-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(360px, 1fr));
  gap: 20px;
  margin-bottom: 24px;
}

.account-card {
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

.account-card:hover {
  transform: translateY(-4px);
  box-shadow: var(--c-shadow-md);
}

.account-card.is-authorized {
  border-color: var(--c-green);
  box-shadow: 0 2px 12px rgba(var(--c-green-rgb), 0.2);
}

.account-card.is-authorized:hover {
  box-shadow: 0 8px 24px rgba(var(--c-green-rgb), 0.3);
}

.account-card.is-unauthorized {
  border-color: var(--c-yellow);
  box-shadow: 0 2px 12px rgba(var(--c-yellow-rgb), 0.2);
}

.account-card.is-unauthorized:hover {
  box-shadow: 0 8px 24px rgba(var(--c-yellow-rgb), 0.3);
}

.account-card.is-failed {
  border-color: var(--c-red);
  box-shadow: 0 2px 12px rgba(var(--c-red-rgb), 0.2);
}

.account-card.is-failed:hover {
  box-shadow: 0 8px 24px rgba(var(--c-red-rgb), 0.3);
}

.card-status-bar {
  height: 4px;
  background: var(--el-border-color-light);
}

.card-status-bar.status-authorized {
  background: var(--c-green);
}

.card-status-bar.status-unauthorized {
  background: var(--c-yellow);
}

.card-status-bar.status-failed {
  background: var(--c-red);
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
  border-bottom: 1px solid var(--c-border-soft);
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

.card-name {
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
  align-items: middle;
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
  font-size: 14px;
  color: var(--el-text-color-primary);
  text-align: right;
}

.path-value {
  font-family: 'SF Mono', Monaco, monospace;
  font-size: 12px;
  word-break: break-all;
  max-width: 200px;
}

.status-row {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 8px;
  padding-top: 12px;
  border-top: 1px dashed var(--el-border-color-lighter);
}

.status-divider {
  height: 1px;
  background: var(--el-border-color-lighter);
  margin: 8px 0;
}

.disk-status-section {
  background: var(--c-panel);
  border-radius: var(--c-radius-sm);
  padding: 12px;
  margin-top: 4px;
}

.status-header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  margin-bottom: 12px;
}

.status-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--el-text-color-regular);
}

.no-status {
  text-align: center;
  color: var(--el-text-color-secondary);
  font-size: 13px;
  padding: 8px 0;
}

.space-info {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  gap: 4px;
  flex: 1;
}

.space-text {
  font-size: 12px;
  color: var(--el-text-color-regular);
}

.expire-warning {
  color: var(--el-color-danger);
  font-weight: 500;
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

.status-indicator.status-authorized {
  background: var(--el-color-success-light-9);
  color: var(--el-color-success);
}

.status-indicator.status-unauthorized {
  background: var(--el-color-warning-light-9);
  color: var(--el-color-warning);
}

.status-indicator.status-failed {
  background: var(--el-color-danger-light-9);
  color: var(--el-color-danger);
}

.error-help-icon {
  font-size: 16px;
  color: var(--el-color-danger);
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
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px;
  padding-top: 16px;
  margin-top: 12px;
  border-top: 1px solid var(--c-border-soft);
}

.card-footer :deep(.el-button) {
  display: inline-flex;
  width: 100%;
  height: 32px;
  align-items: center;
  justify-content: center;
  gap: 4px;
  margin-left: 0 !important;
  padding: 0 10px;
  border-radius: 999px;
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
  font-size: 14px;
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
  color: var(--el-color-warning);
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

.tip-item strong {
  color: var(--el-color-primary);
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

.dialog-footer {
  display: flex;
  justify-content: center;
  gap: 12px;
}

.oauth-iframe-container {
  width: 100%;
  height: 500px;
  overflow: hidden;
}

.oauth-iframe {
  width: 100%;
  height: 100%;
  border: none;
}

@media (max-width: 768px) {
  .cloud-accounts-page {
    padding: 0 8px 8px;
  }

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

  .accounts-content {
    padding: 0;
  }

  .accounts-grid {
    grid-template-columns: 1fr;
    gap: 12px;
  }

  .account-card {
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

  .card-name {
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

  .disk-status-section {
    padding: 10px;
  }

  .status-header {
    margin-bottom: 10px;
  }

  .status-title {
    font-size: 12px;
  }

  .space-info {
    align-items: flex-start;
  }

  .space-text {
    font-size: 11px;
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

  .oauth-iframe-container {
    height: calc(100vh - 120px);
    min-height: 400px;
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

  .card-footer {
    grid-template-columns: 1fr;
    gap: 6px;
  }
}
@media (prefers-reduced-motion: reduce) {
  .rotating {
    animation: none;
  }

  .empty-dots span {
    animation: none;
  }
}
</style>
