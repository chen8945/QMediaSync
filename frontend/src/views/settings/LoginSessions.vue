<script setup lang="ts">
import { onMounted, shallowRef } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Delete, Refresh } from '@element-plus/icons-vue'
import { useHttpClient } from '@/http/client'
import {
  fetchLoginSessions,
  revokeLoginSession,
  revokeOtherLoginSessions,
  userSettingsPublicMessages,
  type LoginSession,
} from '@/api/userSettings'
import { formatDateTime } from '@/utils/timeUtils'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'
import type { SettingsSaveResult } from '@/api/types'
import PageHeader from '@/components/common/PageHeader.vue'

const http = useHttpClient()
const sessions = shallowRef<LoginSession[]>([])
const loading = shallowRef(false)

const showOperationResult = (result: SettingsSaveResult, fallback: string) => {
  const message = result.message?.trim() || fallback
  if (result.warnings.length) ElMessage.warning([message, ...result.warnings].join('；'))
  else ElMessage.success(message)
}

const reportError = (error: unknown, fallbackMessage: string) => {
  if (isMessageBoxCancelError(error)) return
  notifyHttpError(error, fallbackMessage, {
    publicMessages: userSettingsPublicMessages,
    fallbackMessage,
  })
}

const loadSessions = async () => {
  loading.value = true
  try {
    sessions.value = await fetchLoginSessions(http)
  } catch (error) {
    reportError(error, '加载登录设备失败')
  } finally {
    loading.value = false
  }
}

const revokeSession = async (session: LoginSession) => {
  if (session.current) {
    ElMessage.warning('当前设备请使用退出登录')
    return
  }
  try {
    await ElMessageBox.confirm('确定撤销该登录设备吗？', '撤销登录设备', {
      type: 'warning',
      confirmButtonText: '撤销',
      cancelButtonText: '取消',
    })
    const result = await revokeLoginSession(http, session.session_id)
    showOperationResult(result, '登录设备已撤销')
    await loadSessions()
  } catch (error) {
    reportError(error, '撤销登录设备失败')
  }
}

const revokeOthers = async () => {
  try {
    await ElMessageBox.confirm('确定撤销除当前设备外的所有登录设备吗？', '撤销其他设备', {
      type: 'warning',
      confirmButtonText: '撤销',
      cancelButtonText: '取消',
    })
    const result = await revokeOtherLoginSessions(http)
    showOperationResult(result, '其他登录设备已撤销')
    await loadSessions()
  } catch (error) {
    reportError(error, '撤销其他登录设备失败')
  }
}

onMounted(() => {
  void loadSessions()
})
</script>

<template>
  <div class="main-content-container login-sessions-container">
    <PageHeader>
      <template #actions>
        <div class="action-bar">
          <el-button :icon="Refresh" :loading="loading" @click="loadSessions">刷新</el-button>
          <el-button type="danger" plain @click="revokeOthers">撤销其他设备</el-button>
        </div>
      </template>
    </PageHeader>

    <section class="qms-card table-card">
      <el-table :data="sessions" v-loading="loading" stripe empty-text="暂无登录设备">
        <el-table-column label="状态" width="120">
          <template #default="{ row }">
            <el-tag :type="row.current ? 'success' : 'info'">
              {{ row.current ? '当前设备' : '其他设备' }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="ip_address" label="登录 IP" width="150">
          <template #default="{ row }">
            <span class="qms-mono qms-tabular">{{ row.ip_address }}</span>
          </template>
        </el-table-column>
        <el-table-column
          prop="user_agent"
          label="设备"
          min-width="260"
          :show-overflow-tooltip="{ popperClass: 'qms-contained-tooltip', strategy: 'fixed' }"
        />
        <el-table-column label="最后活跃" width="180">
          <template #default="{ row }">
            <span class="qms-tabular">{{ formatDateTime(row.last_seen_at) }}</span>
          </template>
        </el-table-column>
        <el-table-column label="过期时间" width="180">
          <template #default="{ row }">
            <span class="qms-tabular">{{ formatDateTime(row.expires_at) }}</span>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="130" fixed="right">
          <template #default="{ row }">
            <el-button
              type="danger"
              size="small"
              :icon="Delete"
              :disabled="row.current"
              @click="revokeSession(row)"
            >
              撤销
            </el-button>
          </template>
        </el-table-column>
      </el-table>
    </section>
  </div>
</template>

<style scoped>
.login-sessions-container {
  display: grid;
  gap: 16px;
}

.login-sessions-container :deep(.qms-page-header) {
  margin-bottom: 0;
}

.table-card {
  overflow: hidden;
}

.action-bar {
  display: flex;
  gap: 12px;
  align-items: center;
  flex-wrap: wrap;
}

.action-bar :deep(.el-button + .el-button) {
  margin-left: 0;
}
</style>
