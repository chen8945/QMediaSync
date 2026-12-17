<script setup lang="ts">
import { defineComponent, h, onMounted, shallowRef } from 'vue'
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
import { createErrorReporter, showOperationResult } from '@/utils/operationFeedback'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageHeader from '@/components/common/PageHeader.vue'

const PanelHeaderWrapper = defineComponent({
  name: 'LoginSessionsPanelHeaderWrapper',
  props: {
    embedded: { type: Boolean, required: true },
    title: { type: String, required: true },
    description: { type: String, required: true },
  },
  setup(wrapperProps, { slots }) {
    return () =>
      wrapperProps.embedded
        ? h('header', { class: 'qms-setting-group__header embedded-panel-header' }, [
            h('div', { class: 'qms-setting-group__heading' }, [
              h('h2', { class: 'qms-setting-group__title' }, wrapperProps.title),
              h('p', { class: 'qms-setting-group__desc' }, wrapperProps.description),
            ]),
            h('div', { class: 'qms-setting-group__actions' }, slots.actions?.()),
          ])
        : h(PageHeader, null, { actions: () => slots.actions?.() })
  },
})

withDefaults(
  defineProps<{
    embedded?: boolean
  }>(),
  {
    embedded: false,
  },
)

const http = useHttpClient()
const { isMobile } = useDeviceType()
const sessions = shallowRef<LoginSession[]>([])
const loading = shallowRef(false)
const revokingId = shallowRef<string | null>(null)
const revokingOthers = shallowRef(false)
const sessionsRequestGate = useActiveRequestGate()
const sessionMutationGate = useActiveRequestGate()

const reportError = createErrorReporter(userSettingsPublicMessages)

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
    <PanelHeaderWrapper
      :embedded="embedded"
      title="登录设备"
      description="查看当前已登录的浏览器会话，可随时撤销其他设备的登录状态"
    >
      <template #actions>
        <div class="action-bar qms-btn-stack-reset">
          <el-button
            :size="isMobile ? 'small' : 'default'"
            :icon="Refresh"
            :loading="loading"
            @click="loadSessions"
          >
            刷新
          </el-button>
          <InlineConfirmPopover
            title="确定撤销除当前设备外的所有登录设备吗？"
            description="撤销后其他设备需要重新登录"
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
                :size="isMobile ? 'small' : 'default'"
                :loading="revokingOthers"
                :disabled="loading || revokingId !== null"
              >
                撤销其他设备
              </el-button>
            </template>
          </InlineConfirmPopover>
        </div>
      </template>
    </PanelHeaderWrapper>

    <section class="qms-card table-card">
      <el-table
        :data="sessions"
        v-loading="loading"
        stripe
        :show-header="!isMobile"
        style="width: 100%"
        class="qms-table"
        empty-text="暂无登录设备"
      >
        <template v-if="!isMobile">
          <el-table-column label="状态" width="104">
            <template #default="{ row, $index }">
              <el-tag v-if="$index >= 0" :type="row.current ? 'success' : 'info'">
                {{ row.current ? '当前设备' : '其他设备' }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column prop="ip_address" label="登录 IP" width="140">
            <template #default="{ row, $index }">
              <span v-if="$index >= 0" class="qms-mono qms-tabular">{{ row.ip_address }}</span>
            </template>
          </el-table-column>
          <el-table-column
            prop="user_agent"
            label="设备"
            min-width="180"
            :show-overflow-tooltip="{ popperClass: 'qms-contained-tooltip', strategy: 'fixed' }"
          />
          <el-table-column label="最后活跃" width="160">
            <template #default="{ row, $index }">
              <span v-if="$index >= 0" class="qms-tabular">{{
                formatDateTime(row.last_seen_at)
              }}</span>
            </template>
          </el-table-column>
          <el-table-column label="过期时间" width="160">
            <template #default="{ row, $index }">
              <span v-if="$index >= 0" class="qms-tabular">{{
                formatDateTime(row.expires_at)
              }}</span>
            </template>
          </el-table-column>
        </template>
        <el-table-column v-else label="登录设备" min-width="0" class-name="session-mobile-column">
          <template #default="{ row, $index }">
            <div v-if="$index >= 0" class="session-mobile-row">
              <div class="session-mobile-row__head">
                <el-tag size="small" :type="row.current ? 'success' : 'info'">
                  {{ row.current ? '当前设备' : '其他设备' }}
                </el-tag>
                <span class="session-mobile-row__ip qms-mono qms-tabular">
                  {{ row.ip_address }}
                </span>
              </div>
              <div v-if="row.user_agent" class="session-mobile-row__agent">
                {{ row.user_agent }}
              </div>
              <div class="session-mobile-row__meta qms-tabular">
                <span>活跃：{{ formatDateTime(row.last_seen_at) }}</span>
                <span>过期：{{ formatDateTime(row.expires_at) }}</span>
              </div>
            </div>
          </template>
        </el-table-column>
        <el-table-column
          label="操作"
          :width="isMobile ? 76 : 104"
          :fixed="isMobile ? false : 'right'"
          :align="isMobile ? 'right' : 'left'"
        >
          <template #default="{ row, $index }">
            <InlineConfirmPopover
              v-if="$index >= 0"
              title="确定撤销该登录设备吗？"
              description="撤销后该设备需要重新登录"
              confirm-text="撤销"
              confirm-type="danger"
              :placement="isMobile ? 'top-end' : 'left'"
              :disabled="row.current || revokingOthers || revokingId !== null"
              :loading="revokingId === row.session_id"
              @confirm="revokeSession(row)"
            >
              <template #reference>
                <el-button
                  class="session-revoke-btn"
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
        <template #empty>
          <el-empty description="暂无登录设备" :image-size="72">
            <el-button size="small" :icon="Refresh" :loading="loading" @click="loadSessions">
              刷新
            </el-button>
          </el-empty>
        </template>
      </el-table>
    </section>
  </div>
</template>

<style scoped>
.login-sessions-container {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 16px;
}

.login-sessions-container :deep(.qms-page-header) {
  margin-bottom: 0;
}

.table-card {
  overflow: hidden;
  min-width: 0;
}

.login-sessions-container :deep(.embedded-panel-header) {
  margin-bottom: 10px;
}

.action-bar {
  display: flex;
  gap: 12px;
  align-items: center;
  flex-wrap: wrap;
}

.session-mobile-row {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
  padding: 2px 0;
}

.session-mobile-row__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.session-mobile-row__ip {
  font-size: var(--qms-font-size-sub, 12.5px);
  color: var(--qms-text-primary);
  overflow-wrap: anywhere;
  word-break: break-word;
}

.session-mobile-row__agent {
  font-size: var(--qms-font-size-sub, 12.5px);
  line-height: 1.4;
  color: var(--qms-text-regular);
  overflow-wrap: anywhere;
  word-break: break-word;
}

.session-mobile-row__meta {
  display: flex;
  flex-wrap: wrap;
  gap: 2px 12px;
  font-size: var(--qms-font-size-micro, 11.5px);
  line-height: 1.45;
  color: var(--qms-text-secondary);
}

@media (pointer: coarse) {
  .session-revoke-btn {
    min-height: 36px;
  }
}

@media (max-width: 768px) {
  .login-sessions-container {
    gap: 12px;
  }

  .action-bar {
    gap: 8px;
  }
}
</style>
