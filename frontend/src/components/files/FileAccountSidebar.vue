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
              class="mobile-file-manager-info"
              link
              :icon="InfoFilled"
              aria-label="页面说明"
            />
          </template>
        </el-popover>
      </div>
    </div>
    <div class="account-list-wrap">
      <div ref="accountListRef" class="account-list">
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
              <span class="account-type">{{ sourceTypeMap[account.source_type] || '其他' }}</span>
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
  </div>
</template>

<script setup lang="ts">
import { useTemplateRef, watch } from 'vue'
import { InfoFilled } from '@element-plus/icons-vue'
import { useDeviceType } from '@/composables/useDeviceType'
import type { CloudAccount } from '@/types/account'
import { sourceTypeMap } from '@/utils/sourceTypeUtils'

const props = defineProps<{
  accounts: CloudAccount[]
  selectedAccountId: number | null
}>()

const emit = defineEmits<{
  select: [account: CloudAccount]
}>()

const { isMobile } = useDeviceType()
const accountListRef = useTemplateRef<HTMLElement>('accountListRef')

watch(
  [() => props.selectedAccountId, () => props.accounts.length, isMobile],
  ([selectedId, , mobile]) => {
    if (!mobile || selectedId == null) return
    const activeItem = accountListRef.value?.querySelector<HTMLElement>('.account-item.active')
    activeItem?.scrollIntoView?.({ inline: 'nearest', block: 'nearest' })
  },
  { flush: 'post' },
)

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
  font-size: var(--qms-font-size-section-title, 12px);
  font-weight: 600;
  letter-spacing: 0.02em;
  color: var(--qms-text-secondary);
}

.mobile-file-manager-info {
  display: none;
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
  font-size: var(--qms-font-size-micro, 12px);
  line-height: 1.45;
}

.account-list-wrap {
  position: relative;
  min-width: 0;
}

.account-list {
  padding: 6px 8px 10px;
  display: flex;
  flex-direction: column;
  gap: 4px;
  max-height: calc(100vh - 320px);
  max-height: calc(100dvh - 320px);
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
    background-color var(--qms-duration-fast) var(--qms-ease-out),
    transform var(--qms-duration-instant) var(--qms-ease-out);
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
  font-size: var(--qms-font-size-body, 13.5px);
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
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
}

.account-item.active .account-type {
  color: var(--qms-text-regular);
}

.account-auth-status {
  flex-shrink: 0;
  font-size: var(--qms-font-size-micro, 11.5px);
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
    border-right: 0;
    border-bottom: 1px solid var(--qms-hairline);
  }

  .sidebar-header {
    padding: 8px 12px 4px;
  }

  .mobile-file-manager-info {
    display: inline-flex;
  }

  .account-list-wrap::after {
    content: '';
    position: absolute;
    top: 0;
    right: 0;
    bottom: 0;
    width: 24px;
    pointer-events: none;
    background: linear-gradient(to right, transparent, var(--qms-bg-grouped));
  }

  .account-list {
    flex-direction: row;
    gap: 6px;
    padding: 4px 20px 10px 12px;
    max-height: none;
    overflow-x: auto;
    overflow-y: hidden;
    scrollbar-width: none;
    -webkit-overflow-scrolling: touch;
  }

  .account-list::-webkit-scrollbar {
    display: none;
  }

  .account-item {
    flex: 0 0 auto;
    width: auto;
    max-width: 220px;
    padding: 6px 10px;
    background: var(--qms-bg-surface);
    border: 1px solid var(--qms-border-subtle);
  }

  .account-item.active {
    border-color: var(--qms-brand-border);
  }

  .account-name {
    font-size: var(--qms-font-size-sub, 12.5px);
    margin-bottom: 2px;
  }
}
</style>
