<script setup lang="ts">
import { computed, inject, onBeforeUnmount, reactive, ref } from 'vue'
import { routerKey } from 'vue-router'
import { getActivePinia } from 'pinia'
import { ElMessage } from 'element-plus'
import { Delete, WarningFilled } from '@element-plus/icons-vue'
import {
  cleanupDatabase as requestDatabaseCleanup,
  deleteAllTables as requestDeleteAllTables,
  repairDatabase as requestDatabaseRepair,
  type DatabaseCleanupRequest,
  type DatabaseCleanupResult,
} from '@/api/systemMaintenance'
import PageHeader from '@/components/common/PageHeader.vue'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'
import { useHttpClient } from '@/http/client'
import { isAPIResponse } from '@/http/envelope'
import { parseHttpError } from '@/http/errors'
import { useAuthStore } from '@/stores/auth'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { showOperationResult } from '@/utils/operationFeedback'

const http = useHttpClient()
const router = inject(routerKey, null)

const loading = ref(false)
const cleanupLoading = ref(false)
const cleanupResult = ref<DatabaseCleanupResult | null>(null)
const cleanupInProgressMessage = ref('')

const cleanupForm = reactive<DatabaseCleanupRequest>({
  clean_sync_and_transfer: true,
  clean_media_server_history: true,
  clean_sessions_and_temp: true,
  clean_scrape_records: true,
  clean_failed_backups: false,
  compact_database: false,
})

const cleanupItems: Array<{
  key: keyof DatabaseCleanupRequest
  label: string
  description: string
}> = [
  {
    key: 'clean_sync_and_transfer',
    label: '同步与传输记录',
    description: '清理已完成的旧同步任务记录、上传/下载历史及临时后处理记录',
  },
  {
    key: 'clean_media_server_history',
    label: '媒体库旧记录与快照',
    description: '清理过期的媒体库通知记录、已完成的刷新队列与历史同步快照',
  },
  {
    key: 'clean_sessions_and_temp',
    label: '失效会话与临时记录',
    description: '清理已过期或已注销的登录会话以及临时任务状态记录',
  },
  {
    key: 'clean_scrape_records',
    label: '过期刮削记录',
    description: '默认保留最近 30 天记录，不影响正常回滚',
  },
  {
    key: 'clean_failed_backups',
    label: '无效历史备份记录',
    description: '清理失败或已失效的备份历史记录，不会删除有效的备份文件',
  },
  {
    key: 'compact_database',
    label: '空间压缩',
    description: '按需勾选，大数据库可能耗时数秒',
  },
]

const hasCleanupSelection = computed(() => cleanupItems.some((item) => cleanupForm[item.key]))

const cleanupResultRows = computed(() => {
  const result = cleanupResult.value
  if (!result) return []
  return [
    { label: '同步与传输记录', value: `${result.sync_and_transfer} 条` },
    { label: '媒体库旧记录与快照', value: `${result.media_server_history} 条` },
    { label: '失效会话与临时记录', value: `${result.sessions_and_temp} 条` },
    { label: '过期刮削记录', value: `${result.scrape_records} 条` },
    { label: '无效历史备份记录', value: `${result.failed_backups} 条` },
    { label: '空间压缩', value: result.compacted ? '已执行压缩' : '未执行' },
    { label: '合计清理', value: `${result.total_deleted} 条` },
  ]
})

// 清空全部数据表与重启引导状态
const showResetConfirmDialog = ref(false)
const resetConfirmed = ref(false)
const resetLoading = ref(false)
const restartRequired = ref(false)
const showRestartGuidanceDialog = ref(false)

let mounted = true

onBeforeUnmount(() => {
  mounted = false
  loading.value = false
  cleanupLoading.value = false
  resetLoading.value = false
})

const clearLocalAuthState = () => {
  const activePinia = getActivePinia()
  if (activePinia) {
    useAuthStore(activePinia).clearAuth()
  }
}

const enterRestartRequiredState = () => {
  clearLocalAuthState()
  restartRequired.value = true
  showResetConfirmDialog.value = false
  showRestartGuidanceDialog.value = true
}

const hasRestartRequiredInError = (error: unknown): boolean => {
  const parsed = parseHttpError(error)
  if (!parsed.response || !isAPIResponse(parsed.response)) return false
  const body = parsed.response.data
  if (!body || typeof body !== 'object' || !('data' in body)) return false
  const data = (body as { data?: unknown }).data
  return (
    data !== null &&
    typeof data === 'object' &&
    'restart_required' in data &&
    (data as { restart_required?: unknown }).restart_required === true
  )
}

const repairDatabase = async () => {
  if (!mounted || loading.value || restartRequired.value) return
  try {
    loading.value = true
    const result = await requestDatabaseRepair(http)
    if (!mounted) return
    showOperationResult(result, '数据库修复成功', { includeFallbackWithWarnings: false })
  } catch (error) {
    if (!mounted) return
    notifyHttpError(error, '数据库修复失败：', {
      fallbackMessage: '数据库修复失败',
    })
  } finally {
    if (mounted) {
      loading.value = false
    }
  }
}

const runDatabaseCleanup = async () => {
  if (!mounted || cleanupLoading.value || restartRequired.value) return
  if (!hasCleanupSelection.value) {
    ElMessage.warning('请至少选择一项需要清理或整理的内容')
    return
  }

  cleanupInProgressMessage.value = ''
  try {
    cleanupLoading.value = true
    const payload: DatabaseCleanupRequest = { ...cleanupForm }
    const result = await requestDatabaseCleanup(http, payload, {
      timeout: payload.compact_database ? 120000 : 60000,
    })
    if (!mounted) return
    cleanupResult.value = result.data
    showOperationResult(result, result.data.summary || '历史数据清理完成', {
      includeFallbackWithWarnings: false,
    })
  } catch (error) {
    if (!mounted) return
    const parsed = parseHttpError(error, { fallbackMessage: '清理历史数据失败，请稍后重试' })
    if (!parsed.shouldNotify) return
    if (parsed.diagnostics.errorCode === 'CLEANUP_IN_PROGRESS' || parsed.response?.status === 409) {
      cleanupInProgressMessage.value = parsed.message || '数据库清理或维护正在进行中，请稍后再试'
      ElMessage.warning(cleanupInProgressMessage.value)
      return
    }
    notifyHttpError(error, '清理历史数据失败：', {
      fallbackMessage: '清理历史数据失败，请稍后重试',
    })
  } finally {
    if (mounted) {
      cleanupLoading.value = false
    }
  }
}

const openResetDialog = () => {
  if (restartRequired.value || resetLoading.value) return
  resetConfirmed.value = false
  showResetConfirmDialog.value = true
}

const {
  handleBeforeClose: handleResetDialogBeforeClose,
  createCancelHandler: createResetDialogCancelHandler,
} = useDialogSubmitGuard(resetLoading)

const handleResetDialogCancel = createResetDialogCancelHandler(() => {
  showResetConfirmDialog.value = false
})

const confirmDeleteAllTables = async () => {
  if (!mounted || resetLoading.value || !resetConfirmed.value || restartRequired.value) return
  try {
    resetLoading.value = true
    const result = await requestDeleteAllTables(http)
    if (!mounted) return
    if (result.data.restart_required !== false) {
      enterRestartRequiredState()
    } else {
      clearLocalAuthState()
      showOperationResult(result, '数据库已清空，请重启应用并重新初始化', {
        includeFallbackWithWarnings: false,
      })
      showResetConfirmDialog.value = false
    }
  } catch (error) {
    if (!mounted) return
    if (hasRestartRequiredInError(error)) {
      enterRestartRequiredState()
      return
    }
    notifyHttpError(error, '清空数据库失败：', {
      fallbackMessage: '清空数据库失败，请稍后重试',
    })
  } finally {
    if (mounted) {
      resetLoading.value = false
    }
  }
}

const goToLoginAfterReset = () => {
  if (router) {
    void router.replace({ name: 'login' })
  }
}
</script>

<template>
  <div class="main-content-container database-repair-container">
    <PageHeader />

    <!-- 卡片一：数据库结构修复 -->
    <section class="qms-card repair-card">
      <div class="repair-body">
        <h2 class="card-section-title">修复数据库结构</h2>
        <p class="repair-description">
          本操作会补齐缺失的数据表、字段和索引，不会删除已存在的表和数据；PostgreSQL
          会同步检查并修复主键序列。当日志出现以下报错时，可执行修复数据库来解决：
        </p>

        <ul class="qms-grouped-list repair-error-list">
          <li class="qms-grouped-row repair-error-row">
            <span class="repair-error-label">SQLite 缺表</span>
            <code class="repair-error-code qms-mono">SQL logic error: no such table: 表名</code>
          </li>
          <li class="qms-grouped-row repair-error-row">
            <span class="repair-error-label">PostgreSQL 序列冲突</span>
            <code class="repair-error-code qms-mono">
              pg duplicate key value violates unique constraint "表名_pkey"
            </code>
          </li>
        </ul>
      </div>

      <div class="repair-footer">
        <el-button
          type="warning"
          class="repair-action-btn"
          :loading="loading"
          :disabled="loading || restartRequired"
          @click="repairDatabase"
        >
          {{ loading ? '修复中…' : '修复数据库' }}
        </el-button>
      </div>
    </section>

    <!-- 卡片二：清理历史数据 -->
    <section class="qms-card repair-card cleanup-card">
      <div class="repair-body">
        <h2 class="card-section-title">清理历史数据</h2>

        <el-alert
          type="info"
          show-icon
          :closable="false"
          class="cleanup-safe-banner"
          title="清理不会影响系统配置、网盘账号、同步/刮削规则及本地/网盘媒体文件"
        />

        <el-alert
          v-if="cleanupInProgressMessage"
          type="warning"
          show-icon
          class="cleanup-conflict-alert"
          :title="cleanupInProgressMessage"
          @close="cleanupInProgressMessage = ''"
        />

        <ul class="qms-grouped-list cleanup-options-list">
          <li
            v-for="item in cleanupItems"
            :key="item.key"
            class="qms-grouped-row cleanup-option-row"
          >
            <el-checkbox
              v-model="cleanupForm[item.key]"
              :disabled="cleanupLoading || restartRequired"
              :aria-describedby="`cleanup-desc-${item.key}`"
              class="cleanup-option-checkbox"
            >
              <span class="cleanup-option-label">{{ item.label }}</span>
            </el-checkbox>
            <span :id="`cleanup-desc-${item.key}`" class="cleanup-option-desc">{{
              item.description
            }}</span>
          </li>
        </ul>

        <div v-if="cleanupResult" class="cleanup-result-box qms-detail-card">
          <div class="cleanup-result-summary">{{ cleanupResult.summary }}</div>
          <ul class="cleanup-result-list">
            <li v-for="row in cleanupResultRows" :key="row.label" class="cleanup-result-item">
              <span class="cleanup-result-item__label">{{ row.label }}</span>
              <span class="cleanup-result-item__value qms-tabular">{{ row.value }}</span>
            </li>
          </ul>
        </div>
      </div>

      <div class="repair-footer">
        <el-button
          type="primary"
          class="repair-action-btn"
          :icon="Delete"
          :loading="cleanupLoading"
          :disabled="cleanupLoading || !hasCleanupSelection || restartRequired"
          @click="runDatabaseCleanup"
        >
          {{ cleanupLoading ? '清理中…' : '开始清理' }}
        </el-button>
      </div>
    </section>

    <!-- 卡片三：危险操作 - 清空全部数据表 -->
    <section class="qms-card repair-card danger-card">
      <div class="repair-body">
        <h2 class="card-section-title card-section-title--danger">重置数据库（危险操作）</h2>
        <p class="repair-description">
          清空全部数据表将删除所有系统设置、管理员账号、网盘账号、同步与刮削规则，且不可恢复。
          执行前请务必先完成备份；清空完成后需要重启应用并重新初始化管理员账号。
        </p>
      </div>

      <div class="repair-footer">
        <el-button
          type="danger"
          plain
          :icon="WarningFilled"
          :disabled="resetLoading || restartRequired"
          @click="openResetDialog"
        >
          清空全部数据表
        </el-button>
      </div>
    </section>

    <!-- 清空全部数据表确认弹窗 -->
    <el-dialog
      v-model="showResetConfirmDialog"
      title="清空全部数据表"
      width="var(--qms-dialog-width-sm)"
      :close-on-click-modal="false"
      :close-on-press-escape="!resetLoading"
      :show-close="!resetLoading"
      :before-close="handleResetDialogBeforeClose"
    >
      <div class="reset-dialog-body">
        <el-alert
          type="error"
          show-icon
          :closable="false"
          title="此操作将删除数据库中的所有数据且无法撤销"
          description="清空后当前登录会话会立即失效，需要重启应用并重新进入初始化流程"
        />
        <el-checkbox v-model="resetConfirmed" :disabled="resetLoading">
          我已确认备份完成，了解清空后需要重启应用并重新初始化
        </el-checkbox>
      </div>
      <template #footer>
        <div class="reset-dialog-footer">
          <el-button :disabled="resetLoading" @click="handleResetDialogCancel">取消</el-button>
          <el-button
            type="danger"
            class="reset-confirm-btn"
            :loading="resetLoading"
            :disabled="!resetConfirmed || resetLoading"
            @click="confirmDeleteAllTables"
          >
            {{ resetLoading ? '清空中…' : '清空数据库' }}
          </el-button>
        </div>
      </template>
    </el-dialog>

    <!-- 清空后重启与重新初始化引导弹窗 -->
    <el-dialog
      v-model="showRestartGuidanceDialog"
      title="请重启应用并重新初始化"
      width="var(--qms-dialog-width-md)"
      :close-on-click-modal="false"
      :close-on-press-escape="false"
      :show-close="false"
    >
      <div class="restart-guidance-body">
        <el-alert
          type="warning"
          show-icon
          :closable="false"
          title="数据库已重置，当前会话已清除"
          description="为避免旧运行状态干扰，服务已进入维护锁定状态。请按以下步骤完成重新初始化："
        />
        <ol class="restart-guidance-steps">
          <li>重启 QMediaSync 服务或 Docker 容器。</li>
          <li>等待应用重启完成后，刷新页面或点击下方按钮前往初始化页面。</li>
          <li>按向导重新创建管理员账号并配置系统。</li>
        </ol>
      </div>
      <template #footer>
        <div class="reset-dialog-footer">
          <el-button type="primary" @click="goToLoginAfterReset">前往登录 / 初始化页面</el-button>
        </div>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.database-repair-container {
  width: 100%;
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.database-repair-container :deep(.qms-page-header) {
  margin-bottom: 0;
}

.repair-card {
  overflow: hidden;
}

.card-section-title {
  margin: 0;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.card-section-title--danger {
  color: var(--qms-danger);
}

.repair-body {
  display: flex;
  flex-direction: column;
  gap: 14px;
  padding: 20px 22px;
}

.repair-description {
  margin: 0;
  font-size: var(--qms-font-size-body, 14px);
  line-height: 1.65;
  color: var(--qms-text-regular);
}

.repair-error-list,
.cleanup-options-list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.repair-error-row {
  flex-wrap: nowrap;
  align-items: baseline;
  justify-content: flex-start;
  gap: 6px 12px;
}

.repair-error-label {
  flex-shrink: 0;
  min-width: 136px;
  font-size: var(--qms-font-size-caption, 12.5px);
  font-weight: 500;
  color: var(--qms-text-secondary);
}

.repair-error-code {
  min-width: 0;
  padding: 2px 7px;
  border-radius: var(--qms-radius-xs, 4px);
  background: var(--qms-code-bg);
  color: var(--qms-text-primary);
  font-size: var(--qms-font-size-micro, 12px);
  overflow-wrap: anywhere;
}

.cleanup-option-row {
  flex-direction: column;
  align-items: flex-start;
  gap: 4px;
}

.cleanup-option-checkbox {
  height: auto;
}

.cleanup-option-label {
  font-weight: 500;
  color: var(--qms-text-primary);
}

.cleanup-option-desc {
  padding-left: 24px;
  font-size: var(--qms-font-size-caption, 12.5px);
  line-height: 1.5;
  color: var(--qms-text-secondary);
}

.cleanup-result-box {
  padding: 14px 16px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.cleanup-result-summary {
  font-size: var(--qms-font-size-sub, 13.5px);
  font-weight: 600;
  color: var(--qms-text-primary);
}

.cleanup-result-list {
  margin: 0;
  padding: 0;
  list-style: none;
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(min(100%, 220px), 1fr));
  gap: 8px 16px;
}

.cleanup-result-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: var(--qms-font-size-caption, 12.5px);
}

.cleanup-result-item__label {
  min-width: 0;
  color: var(--qms-text-secondary);
}

.cleanup-result-item__value {
  flex-shrink: 0;
  font-weight: 600;
  color: var(--qms-text-primary);
}

.repair-action-btn {
  min-width: 112px;
}

.reset-confirm-btn {
  min-width: 108px;
}

.repair-footer {
  display: flex;
  align-items: center;
  justify-content: flex-start;
  gap: 10px;
  padding: 14px 22px;
  border-top: 1px solid var(--qms-hairline);
}

.reset-dialog-body,
.restart-guidance-body {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.restart-guidance-steps {
  margin: 0;
  padding-left: 20px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: var(--qms-font-size-sub, 13.5px);
  line-height: 1.55;
  color: var(--qms-text-regular);
}

.reset-dialog-footer {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}

.reset-dialog-footer :deep(.el-button + .el-button) {
  margin-left: 0;
}

@media (max-width: 768px) {
  .repair-error-row {
    flex-wrap: wrap;
  }

  .repair-error-label {
    min-width: auto;
  }

  .repair-body {
    padding: 16px;
  }

  .repair-footer {
    padding: 12px 16px;
  }
}
</style>
