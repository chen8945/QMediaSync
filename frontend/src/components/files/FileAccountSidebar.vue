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
        <span class="account-info">
          <el-icon class="account-icon">
            <component :is="getAccountIcon()" />
          </el-icon>
          <span class="account-details">
            <span class="account-name">
              {{ account.username }}
              <span v-if="account.source_type === '115'">({{ account.user_id }})</span>
            </span>
            <span class="account-type">{{ getAccountTypeName(account.source_type) }}</span>
          </span>
        </span>
      </button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { Files, InfoFilled } from '@element-plus/icons-vue'
import type { CloudAccount } from '@/types/account'

defineProps<{
  accounts: CloudAccount[]
  selectedAccountId: number | null
}>()

const emit = defineEmits<{
  select: [account: CloudAccount]
}>()

function getAccountIcon() {
  return Files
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
  width: 248px;
  flex-shrink: 0;
  display: flex;
  flex-direction: column;
  background: var(--qms-bg-grouped);
  border-right: 1px solid var(--qms-hairline);
  overflow: hidden;
}

.sidebar-header {
  padding: 14px 16px 10px;
  background: transparent;
  border-bottom: 1px solid var(--qms-hairline);
}

.sidebar-title-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.sidebar-header h3 {
  margin: 0;
  font-size: 13px;
  font-weight: 600;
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
  padding: 8px;
  display: flex;
  flex-direction: column;
  gap: 4px;
  max-height: calc(100vh - 320px);
  overflow-y: auto;
}

.account-item {
  display: block;
  width: 100%;
  padding: 10px 12px;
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

.account-info {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.account-icon {
  font-size: 20px;
  color: var(--qms-text-secondary);
  flex-shrink: 0;
}

.account-item.active .account-icon {
  color: var(--qms-brand);
}

.account-details {
  display: block;
  flex: 1;
  min-width: 0;
}

.account-name {
  display: block;
  font-size: 13.5px;
  font-weight: 500;
  color: var(--qms-text-primary);
  margin-bottom: 2px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.account-item.active .account-name {
  color: var(--qms-brand);
  font-weight: 600;
}

.account-type {
  display: block;
  font-size: 12px;
  color: var(--qms-text-secondary);
}

@media (max-width: 768px) {
  .account-sidebar {
    width: 100%;
    max-height: 148px;
    border-right: 0;
    border-bottom: 1px solid var(--qms-hairline);
  }

  .sidebar-header {
    padding: 8px 12px;
  }

  .account-list {
    padding: 6px 8px;
    max-height: 98px;
  }

  .account-item {
    padding: 7px 10px;
  }

  .account-info {
    gap: 8px;
  }

  .account-icon {
    font-size: 18px;
  }
}
</style>
