<script setup lang="ts">
import { onBeforeUnmount, onMounted, shallowRef } from 'vue'
import { ElMessage } from 'element-plus'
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
import { showOperationResult } from '@/utils/operationFeedback'
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageHeader from '@/components/common/PageHeader.vue'

const http = useHttpClient()
const { isMobile } = useDeviceType()
const sessions = shallowRef<LoginSession[]>([])
const loading = shallowRef(false)
const revokingId = shallowRef<string | null>(null)
const revokingOthers = shallowRef(false)
let mounted = true
const sessionsRequestGate = createActiveRequestGate(() => mounted)
const sessionMutationGate = createActiveRequestGate(() => mounted)

onBeforeUnmount(() => {
  mounted = false
  sessionsRequestGate.invalidate()
  sessionMutationGate.invalidate()
})

const reportError = (error: unknown, fallbackMessage: string) => {
  notifyHttpError(error, fallbackMessage, {
    publicMessages: userSettingsPublicMessages,
    fallbackMessage,
  })
}

const loadSessions = async () => {
  const requestId = sessionsRequestGate.next()
  loading.value = true
  try {
    const items = await fetchLoginSessions(http)
    if (!sessionsRequestGate.isCurrent(requestId)) return
    sessions.value = items
  } catch (error) {
    if (!sessionsRequestGate.isCurrent(requestId)) return
    reportError(error, '加载登录设备失败')
  } finally {
    if (sessionsRequestGate.isCurrent(requestId)) {
      loading.value = false
    }
  }
}

const revokeSession = async (session: LoginSession) => {
  if (session.current) {
    ElMessage.warning('当前设备请使用退出登录')
    return
  }
  if (revokingId.value || revokingOthers.value) return
  const requestId = sessionMutationGate.next()
  revokingId.value = session.session_id
  try {
    const result = await revokeLoginSession(http, session.session_id)
    if (!sessionMutationGate.isCurrent(requestId)) return
    showOperationResult(result, '登录设备已撤销')
    await loadSessions()
  } catch (error) {
    if (!sessionMutationGate.isCurrent(requestId)) return
    reportError(error, '撤销登录设备失败')
  } finally {
    if (sessionMutationGate.isCurrent(requestId)) {
      revokingId.value = null
    }
  }
}

const revokeOthers = async () => {
  if (revokingOthers.value || revokingId.value) return
  const requestId = sessionMutationGate.next()
  revokingOthers.value = true
  try {
    const result = await revokeOtherLoginSessions(http)
    if (!sessionMutationGate.isCurrent(requestId)) return
    showOperationResult(result, '其他登录设备已撤销')
    await loadSessions()
  } catch (error) {
    if (!sessionMutationGate.isCurrent(requestId)) return
    reportError(error, '撤销其他登录设备失败')
  } finally {
    if (sessionMutationGate.isCurrent(requestId)) {
      revokingOthers.value = false
    }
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
          <InlineConfirmPopover
            title="确定撤销除当前设备外的所有登录设备吗？"
            description="撤销后其他设备需要重新登录。"
            confirm-text="撤销"
            confirm-type="danger"
            placement="bottom-end"
            :disabled="loading || revokingOthers || revokingId !== null"
            :loading="revokingOthers"
            @confirm="revokeOthers"
          >
            <template #reference>
              <el-button
                type="danger"
                plain
                :loading="revokingOthers"
                :disabled="loading || revokingId !== null"
              >
                撤销其他设备
              </el-button>
            </template>
          </InlineConfirmPopover>
        </div>
      </template>
    </PageHeader>

    <section class="qms-card table-card">
      <el-table
        :data="sessions"
        v-loading="loading"
        stripe
        class="qms-table"
        empty-text="暂无登录设备"
      >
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
        <el-table-column label="操作" width="130" :fixed="isMobile ? false : 'right'">
          <template #default="{ row, $index }">
            <InlineConfirmPopover
              v-if="$index >= 0"
              title="确定撤销该登录设备吗？"
              description="撤销后该设备需要重新登录。"
              confirm-text="撤销"
              confirm-type="danger"
              placement="left"
              :disabled="row.current || revokingOthers || revokingId !== null"
              :loading="revokingId === row.session_id"
              @confirm="revokeSession(row)"
            >
              <template #reference>
                <el-button
                  type="danger"
                  size="small"
                  :icon="Delete"
                  :loading="revokingId === row.session_id"
                  :disabled="
                    row.current ||
                    revokingOthers ||
                    (revokingId !== null && revokingId !== row.session_id)
                  "
                >
                  撤销
                </el-button>
              </template>
            </InlineConfirmPopover>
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
