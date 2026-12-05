<template>
  <div class="account-sidebar">
    <div class="sidebar-header">
      <div class="sidebar-title-row">
        <h3>网盘账号</h3>
        <el-popover
          trigger="click"
          placement="bottom-start"
          :width="240"
          popper-class="file-manager-summary-popover"
        >
          <p class="file-manager-summary-popover-text">浏览网盘目录，快速生成 STRM 或整理文件</p>
          <template #reference>
            <el-button
              class="mobile-file-manager-info show-on-mobile"
              link
              :icon="InfoFilled"
              aria-label="页面说明"
            />
          </template>
        </el-popover>
      </div>
    </div>
    <div class="account-list">
      <button
        v-for="account in accounts"
        :key="account.id"
        type="button"
        :class="['account-item', { active: selectedAccountId === account.id }]"
        :aria-pressed="selectedAccountId === account.id"
        @click="emit('select', account)"
      >
        <span class="account-details">
          <span class="account-name">
            {{ account.username }}
            <span v-if="account.source_type === '115'">({{ account.user_id }})</span>
          </span>
          <span class="account-meta-row">
            <span class="account-type">{{ getAccountTypeName(account.source_type) }}</span>
            <span
              v-for="abnormalStatus in [getAccountAbnormalStatus(account)].filter(Boolean)"
              :key="abnormalStatus!.label"
              class="account-auth-status"
              :class="`is-${abnormalStatus!.tone}`"
              :title="abnormalStatus!.title"
            >
              {{ abnormalStatus!.label }}
            </span>
          </span>
        </span>
      </button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { InfoFilled } from '@element-plus/icons-vue'
import type { CloudAccount } from '@/types/account'

defineProps<{
  accounts: CloudAccount[]
  selectedAccountId: number | null
}>()

const emit = defineEmits<{
  select: [account: CloudAccount]
}>()

interface AccountAbnormalStatus {
  label: string
  tone: 'danger' | 'warning'
  title: string
}

function getAccountAbnormalStatus(account: CloudAccount): AccountAbnormalStatus | null {
  const failedReason = account.token_failed_reason?.trim()
  if (failedReason) {
    return { label: '授权失败', tone: 'danger', title: failedReason }
  }
  if (account.authorized === false) {
    return { label: '未授权', tone: 'danger', title: '账号未授权' }
  }
  if (account.deprecated) {
    return { label: '已停用', tone: 'warning', title: '账号已停用' }
  }
  return null
}

function getAccountTypeName(sourceType: string): string {
  switch (sourceType) {
    case '115':
      return '115 网盘'
    case 'openlist':
      return 'OpenList'
    case 'baidupan':
      return '百度网盘'
    default:
      return '其他'
  }
}
</script>

<style scoped>
.account-sidebar {
  width: 236px;
  flex-shrink: 0;
  display: flex;
  flex-direction: column;
  background: var(--qms-bg-grouped);
  border-right: 1px solid var(--qms-hairline);
  overflow: hidden;
}

.sidebar-header {
  padding: 14px 16px 6px;
  background: transparent;
}

.sidebar-title-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.sidebar-header h3 {
  margin: 0;
  font-size: 12px;
  font-weight: 600;
  letter-spacing: 0.02em;
  color: var(--qms-text-secondary);
}

.mobile-file-manager-info {
  width: 24px;
  height: 24px;
  padding: 0;
  color: var(--qms-text-secondary);
}

:global(.file-manager-summary-popover) {
  max-width: calc(100vw - 32px);
}

:global(.file-manager-summary-popover-text) {
  margin: 0;
  color: var(--qms-text-regular);
  font-size: 12px;
  line-height: 1.45;
}

.account-list {
  padding: 6px 8px 10px;
  display: flex;
  flex-direction: column;
  gap: 4px;
  max-height: calc(100vh - 320px);
  overflow-y: auto;
}

.account-item {
  display: block;
  width: 100%;
  padding: 9px 12px;
  border: 0;
  font: inherit;
  text-align: left;
  background: transparent;
  border-radius: var(--qms-radius-control);
  cursor: pointer;
  transition:
    background-color 100ms ease,
    transform 80ms ease;
}

.account-item:hover {
  background: var(--qms-bg-hover);
}

.account-item.active {
  background: var(--qms-bg-active);
}

.account-details {
  display: block;
  min-width: 0;
}

.account-name {
  display: block;
  font-size: 13.5px;
  font-weight: 500;
  color: var(--qms-text-primary);
  margin-bottom: 3px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.account-item.active .account-name {
  color: var(--qms-brand);
  font-weight: 600;
}

.account-meta-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  min-width: 0;
}

.account-type {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 12px;
  color: var(--qms-text-secondary);
}

.account-auth-status {
  flex-shrink: 0;
  font-size: 11.5px;
  font-weight: 500;
  white-space: nowrap;
}

.account-auth-status.is-danger {
  color: var(--qms-danger);
}

.account-item.active .account-auth-status.is-danger {
  color: var(--qms-danger-hover);
}

.account-auth-status.is-warning {
  color: var(--qms-warning);
}

@media (max-width: 768px) {
  .account-sidebar {
    width: 100%;
    max-height: 148px;
    border-right: 0;
    border-bottom: 1px solid var(--qms-hairline);
  }

  .sidebar-header {
    padding: 8px 12px 4px;
  }

  .account-list {
    padding: 4px 8px 8px;
    max-height: 98px;
  }

  .account-item {
    padding: 7px 10px;
  }
}
</style>
