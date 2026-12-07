<template>
  <EntityCard class="account-card" :status-tone="accountStatusTone">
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
          v-for="appInfo in v115AppInfoRows"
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
            :loading="statusLoading"
            @click="emit('refreshStatus', account)"
          >
            刷新
          </el-button>
        </div>
        <div v-if="status" class="qms-grouped-list disk-status-list">
          <div class="qms-grouped-row info-row" v-if="status.member_level">
            <span class="info-label">
              <el-icon class="info-icon"><Postcard /></el-icon>
              <span>用户 ID</span>
            </span>
            <span class="info-value qms-mono">{{ account.user_id }}</span>
          </div>
          <div class="qms-grouped-row info-row" v-if="status.member_level">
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
                :percentage="getSpacePercentage(status.used_space, status.total_space)"
                :stroke-width="6"
                :show-text="false"
                :color="getSpaceColor(status.used_space, status.total_space)"
              />
              <span class="space-text qms-tabular">
                {{ formatFileSize(status.used_space) }} /
                {{ formatFileSize(status.total_space) }}
              </span>
            </div>
          </div>
          <div class="qms-grouped-row info-row" v-if="status.member_level">
            <span class="info-label">
              <el-icon class="info-icon"><Medal /></el-icon>
              <span>会员等级</span>
            </span>
            <el-tag size="small" type="warning" effect="light">{{ status.member_level }}</el-tag>
          </div>
          <div
            class="qms-grouped-row info-row"
            v-if="status.expire_time && status.expire_time !== '0001-01-01T00:00:00Z'"
          >
            <span class="info-label">
              <el-icon class="info-icon"><Calendar /></el-icon>
              <span>到期时间</span>
            </span>
            <span
              class="info-value qms-tabular"
              :class="{ 'expire-warning': isExpiringSoon(status.expire_time) }"
            >
              {{ formatExpireTime(status.expire_time) }}
            </span>
          </div>
        </div>
        <div v-else-if="!statusLoading" class="no-status">暂无状态信息</div>
      </div>

      <div class="status-block">
        <div class="status-row">
          <div class="status-indicator" :class="statusClass">
            <el-icon v-if="account.token_failed_reason && !account.authorized">
              <CircleClose />
            </el-icon>
            <el-icon v-else-if="account.authorized">
              <CircleCheck />
            </el-icon>
            <el-icon v-else>
              <WarningFilled />
            </el-icon>
            <span>{{ statusText }}</span>
          </div>
        </div>
        <p
          v-if="account.token_failed_reason && !account.authorized"
          class="status-error-note"
          role="note"
        >
          {{ account.token_failed_reason }}
        </p>
      </div>
    </div>

    <template #footer>
      <div
        class="card-footer"
        :class="{
          'card-footer--single-primary': !hasDualPrimaryActions,
          'card-footer--no-primary': !hasPrimaryActions,
        }"
      >
        <div v-if="hasPrimaryActions" class="card-footer__primary">
          <template v-if="authorizable">
            <InlineConfirmPopover
              v-if="needsOAuthRedirectConfirm"
              :title="oauthConfirmTitle"
              :description="oauthConfirmDescription"
              confirm-text="前往授权"
              confirm-type="primary"
              :disabled="authorizationFlowBusy"
              @confirm="emit('authorize', account)"
            >
              <template #reference>
                <el-button
                  type="warning"
                  size="small"
                  plain
                  :icon="Key"
                  :disabled="authorizationFlowBusy"
                >
                  {{ account.authorized ? '重新授权' : '授权' }}
                </el-button>
              </template>
            </InlineConfirmPopover>
            <el-button
              v-else
              type="warning"
              size="small"
              plain
              :icon="Key"
              :disabled="authorizationFlowBusy"
              @click="emit('authorize', account)"
            >
              {{ account.authorized ? '重新授权' : '授权' }}
            </el-button>
          </template>

          <el-button
            v-if="account.source_type === '115'"
            type="primary"
            size="small"
            plain
            :icon="RefreshRight"
            :disabled="authorizationFlowBusy"
            @click="emit('changeAuthorization', account)"
          >
            更换授权
          </el-button>
        </div>

        <div class="card-footer__secondary">
          <el-tooltip content="编辑账号" placement="top">
            <el-button
              class="qms-card-tool"
              circle
              :icon="Edit"
              aria-label="编辑账号"
              @click="emit('edit', account)"
            />
          </el-tooltip>
          <InlineConfirmPopover
            :title="`确定删除账号“${account.name}”吗？`"
            description="此操作不可恢复，删除后关联目录将无法继续使用该账号。"
            confirm-text="确定删除"
            confirm-type="danger"
            placement="top-end"
            :loading="deleting"
            :disabled="deleting"
            @confirm="emit('delete', account)"
          >
            <template #reference="{ open }">
              <span class="card-tool-trigger">
                <el-tooltip :disabled="open" content="删除账号" placement="top">
                  <el-button
                    class="qms-card-tool qms-card-tool--danger"
                    circle
                    :icon="Delete"
                    :loading="deleting"
                    :disabled="deleting"
                    aria-label="删除账号"
                  />
                </el-tooltip>
              </span>
            </template>
          </InlineConfirmPopover>
        </div>
      </div>
    </template>
  </EntityCard>
</template>

<script setup lang="ts">
import { getV115AuthAction } from '@/components/cloud-auth/v115AuthSources'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import EntityCard, { type EntityCardStatusTone } from '@/components/common/EntityCard.vue'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import type { CloudAccount, CloudDiskStatus } from '@/types/account'
import { getV115AppInfoRows } from '@/utils/cloudAccountUtils'
import { formatFileSize } from '@/utils/fileSizeUtils'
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
  Medal,
  PieChart,
  Postcard,
  RefreshRight,
  WarningFilled,
} from '@element-plus/icons-vue'
import { computed } from 'vue'

const props = withDefaults(
  defineProps<{
    account: CloudAccount
    status?: CloudDiskStatus
    statusLoading?: boolean
    authorizationFlowBusy?: boolean
    authorizable?: boolean
    deleting?: boolean
  }>(),
  {
    status: undefined,
    statusLoading: false,
    authorizationFlowBusy: false,
    authorizable: false,
    deleting: false,
  },
)

const emit = defineEmits<{
  refreshStatus: [account: CloudAccount]
  authorize: [account: CloudAccount]
  changeAuthorization: [account: CloudAccount]
  edit: [account: CloudAccount]
  delete: [account: CloudAccount]
}>()

const hasPrimaryActions = computed(() => props.authorizable || props.account.source_type === '115')
const hasDualPrimaryActions = computed(
  () => props.authorizable && props.account.source_type === '115',
)

const v115AppInfoRows = computed(() =>
  props.account.source_type === '115' ? getV115AppInfoRows(props.account) : [],
)

const statusClass = computed(() => {
  if (props.account.token_failed_reason && !props.account.authorized) return 'status-failed'
  if (props.account.authorized) return 'status-authorized'
  return 'status-unauthorized'
})

const statusText = computed(() => {
  if (props.account.token_failed_reason && !props.account.authorized) return '授权失败'
  if (props.account.authorized) return '已授权'
  return '未授权'
})

const accountStatusTone = computed<EntityCardStatusTone>(() => {
  if (props.account.token_failed_reason && !props.account.authorized) return 'danger'
  if (props.account.authorized) return 'running'
  return 'waiting'
})

const needsOAuthRedirectConfirm = computed(() => {
  if (props.account.source_type === 'baidupan') return true
  if (props.account.source_type === '115') {
    return getV115AuthAction(props.account) === 'oauth'
  }
  return false
})

const oauthProviderLabel = computed(
  () => sourceTypeMap[props.account.source_type] ?? props.account.source_type,
)

const oauthConfirmTitle = computed(() => `前往${oauthProviderLabel.value}授权？`)
const oauthConfirmDescription = computed(
  () => `即将跳转到${oauthProviderLabel.value}授权页面，请在新页面完成授权后返回本页面。`,
)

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

const getSpacePercentage = (used: number, total: number): number => {
  if (total <= 0) return 0
  return Math.min(100, Math.max(0, Math.round((used / total) * 100)))
}

const getSpaceColor = (used: number, total: number): string => {
  if (total <= 0) return 'var(--qms-success)'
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
</script>

<style scoped>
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

.source-tag {
  flex-shrink: 0;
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
  max-width: 76%;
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

.disk-status-section {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.status-header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  padding: 0 2px;
}

.status-title {
  font-size: var(--qms-font-size-caption, 12.5px);
  font-weight: 600;
  color: var(--qms-text-secondary);
}

.no-status {
  text-align: center;
  color: var(--qms-text-secondary);
  font-size: var(--qms-font-size-caption, 12.5px);
  padding: 12px;
  background: var(--qms-bg-grouped);
  border-radius: var(--qms-radius-inner);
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
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
}

.expire-warning {
  color: var(--qms-danger);
  font-weight: 500;
}

.status-block {
  display: flex;
  flex-direction: column;
  gap: 8px;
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
  font-size: var(--qms-font-size-caption, 12.5px);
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

.status-error-note {
  margin: 0;
  padding: 6px 10px;
  border-radius: var(--qms-radius-control, 10px);
  border-left: 3px solid var(--qms-danger);
  background: var(--qms-danger-soft);
  color: var(--qms-danger);
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1.5;
  overflow-wrap: anywhere;
  word-break: break-word;
}

.card-footer {
  width: 100%;
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  align-items: center;
  gap: 8px;
}

.card-footer--no-primary {
  grid-template-columns: auto;
  justify-content: end;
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

@media (max-width: 768px) {
  .card-footer:not(.card-footer--single-primary) {
    grid-template-columns: 1fr;
    gap: 10px;
  }

  .card-footer:not(.card-footer--single-primary) .card-footer__primary {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(112px, 1fr));
    width: 100%;
  }

  .card-footer:not(.card-footer--single-primary) .card-footer__primary :deep(.el-button) {
    width: 100%;
  }

  .card-footer:not(.card-footer--single-primary) .card-footer__secondary {
    display: flex;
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

  .space-info {
    align-items: flex-start;
    width: 100%;
    flex: none;
  }

  .space-progress {
    max-width: 100%;
  }
}
</style>
