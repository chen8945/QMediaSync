<template>
  <div class="notification-page">
    <PageHeader>
      <template #actions>
        <div class="header-actions">
          <ResponsiveIconButton
            type="primary"
            :icon="Plus"
            label="添加渠道"
            :is-mobile="checkIsMobile"
            @click="showCreateDialog"
          />
          <ResponsiveIconButton
            :icon="Refresh"
            label="刷新"
            :is-mobile="checkIsMobile"
            :loading="loading"
            @click="loadChannels"
          />
        </div>
      </template>
    </PageHeader>

    <div class="main-content-container">
      <div v-if="channels.length === 0 && !loading" class="qms-card empty-state">
        <el-empty description="暂无通知渠道" :image-size="80">
          <template #image>
            <el-icon :size="64" color="var(--el-text-color-placeholder)"><Bell /></el-icon>
          </template>
          <el-button type="primary" :icon="Plus" @click="showCreateDialog"
            >添加第一个渠道</el-button
          >
        </el-empty>
      </div>

      <div v-else class="channels-grid" v-loading="loading">
        <el-card
          v-for="channel in channels"
          :key="channel.id"
          class="qms-card channel-card"
          :class="{ 'channel-disabled': !channel.is_enabled }"
          shadow="never"
        >
          <div class="channel-card-header">
            <div class="channel-type-badge" :class="`type-${channel.channel_type}`">
              <el-icon :size="20">
                <component :is="getChannelIcon(channel.channel_type)" />
              </el-icon>
            </div>
            <div class="channel-info">
              <h3 class="channel-name">{{ channel.channel_name }}</h3>
              <span class="channel-type-label">{{ getChannelTypeName(channel.channel_type) }}</span>
            </div>
            <el-switch
              v-model="channel.is_enabled"
              :aria-label="
                channel.channel_name ? `启用通知渠道：${channel.channel_name}` : '启用通知渠道'
              "
              @change="toggleChannelStatus(channel)"
              :loading="isChannelSwitching(channel.id)"
            />
          </div>

          <div class="channel-card-body">
            <div class="channel-meta">
              <span class="meta-item qms-tabular">
                <el-icon><Clock /></el-icon>
                {{ formatDateTime(channel.created_at) }}
              </span>
            </div>
          </div>

          <div class="channel-card-actions">
            <div class="channel-card-actions__primary">
              <el-button
                size="small"
                type="primary"
                plain
                :icon="Promotion"
                @click="testChannel(channel)"
                :loading="isChannelTesting(channel.id)"
              >
                测试
              </el-button>
            </div>
            <div class="channel-card-actions__secondary">
              <el-tooltip content="编辑渠道" placement="top">
                <el-button
                  class="qms-card-tool"
                  circle
                  :icon="Edit"
                  :loading="editLoading"
                  aria-label="编辑渠道"
                  @click="showEditDialog(channel)"
                />
              </el-tooltip>
              <el-tooltip content="通知规则" placement="top">
                <el-button
                  class="qms-card-tool"
                  circle
                  :icon="Setting"
                  aria-label="通知规则"
                  @click="showRulesDialog(channel)"
                />
              </el-tooltip>
              <InlineConfirmPopover
                :title="`确定删除渠道“${channel.channel_name}”吗？`"
                description="此操作将同时删除所有相关配置和规则。"
                confirm-text="确定删除"
                confirm-type="danger"
                placement="top-end"
                :loading="isChannelDeleting(channel.id)"
                :disabled="isChannelDeleting(channel.id)"
                @confirm="deleteChannel(channel)"
              >
                <template #reference="{ open }">
                  <span class="card-tool-trigger">
                    <el-tooltip :disabled="open" content="删除渠道" placement="top">
                      <el-button
                        class="qms-card-tool qms-card-tool--danger"
                        circle
                        :icon="Delete"
                        :loading="isChannelDeleting(channel.id)"
                        :disabled="isChannelDeleting(channel.id)"
                        aria-label="删除渠道"
                      />
                    </el-tooltip>
                  </span>
                </template>
              </InlineConfirmPopover>
            </div>
          </div>
        </el-card>
      </div>
    </div>

    <!-- 创建渠道对话框 -->
    <el-dialog
      v-model="createDialogVisible"
      title="添加通知渠道"
      width="min(600px, calc(100vw - 32px))"
      :close-on-click-modal="false"
      :close-on-press-escape="!creating"
      :show-close="!creating"
      :before-close="handleCreateDialogBeforeClose"
      top="5vh"
    >
      <!-- 渠道类型选择 -->
      <div v-if="!selectedChannelType" class="channel-type-selector-wrapper">
        <p class="selector-title">选择通知渠道类型</p>
        <div class="channel-type-selector">
          <button
            v-for="type in channelTypes"
            :key="type.value"
            type="button"
            class="channel-type-card"
            :class="`type-${type.value}`"
            @click="selectedChannelType = type.value"
          >
            <span class="channel-type-icon">
              <el-icon :size="28"><component :is="type.icon" /></el-icon>
            </span>
            <span class="channel-type-info">
              <span class="channel-type-name">{{ type.label }}</span>
              <span class="channel-type-desc">{{ type.description }}</span>
            </span>
          </button>
        </div>
      </div>

      <!-- 渠道配置表单 -->
      <el-form
        v-else
        :model="channelForm"
        :label-position="checkIsMobile ? 'top' : 'left'"
        label-width="120px"
        @submit.prevent
      >
        <el-form-item>
          <el-button
            size="small"
            :disabled="creating"
            @click="resetSelectedChannelType"
            :icon="Back"
          >
            重新选择类型
          </el-button>
        </el-form-item>

        <NotificationChannelFormFields
          v-model="channelFormModel"
          :channel-type="selectedChannelType"
        />
      </el-form>

      <template #footer>
        <el-button :disabled="creating" @click="closeCreateDialog">取消</el-button>
        <el-button
          v-if="selectedChannelType"
          type="primary"
          :loading="creating"
          :disabled="creating"
          @click="createChannel"
        >
          创建
        </el-button>
      </template>
    </el-dialog>

    <!-- 通知规则对话框 -->
    <el-dialog
      v-model="rulesDialogVisible"
      :title="`${currentChannel?.channel_name} - 通知规则`"
      width="min(600px, calc(100vw - 32px))"
      top="5vh"
    >
      <el-table class="qms-table" :data="currentRules" v-loading="rulesLoading" style="width: 100%">
        <el-table-column prop="event_type" label="事件类型" min-width="140">
          <template #default="{ row, $index }">
            <div v-if="$index >= 0" class="rule-event-cell">
              <span>{{ getEventTypeName(row.event_type) }}</span>
              <span v-if="checkIsMobile" class="rule-time-sub qms-tabular">
                更新于 {{ formatRuleTimestamp(row) }}
              </span>
            </div>
          </template>
        </el-table-column>
        <el-table-column v-if="!checkIsMobile" prop="updated_at" label="更新时间" width="168">
          <template #default="{ row, $index }">
            <span v-if="$index >= 0" class="rule-time qms-tabular">{{
              formatRuleTimestamp(row)
            }}</span>
          </template>
        </el-table-column>
        <el-table-column prop="is_enabled" label="启用状态" width="88" align="right">
          <template #default="{ row, $index }">
            <el-switch
              v-if="$index >= 0"
              v-model="row.is_enabled"
              :aria-label="`启用通知规则：${getEventTypeName(row.event_type)}`"
              @change="updateRule(row)"
              :loading="row._updating"
            />
          </template>
        </el-table-column>
      </el-table>

      <template #footer>
        <el-button @click="rulesDialogVisible = false">关闭</el-button>
      </template>
    </el-dialog>

    <!-- 编辑渠道对话框 -->
    <el-dialog
      v-model="editDialogVisible"
      :title="`编辑渠道 - ${editingChannel?.channel_name}`"
      width="min(600px, calc(100vw - 32px))"
      :close-on-click-modal="false"
      :close-on-press-escape="!updating"
      :show-close="!updating"
      :before-close="handleEditDialogBeforeClose"
      top="5vh"
    >
      <el-form
        :model="channelForm"
        :label-position="checkIsMobile ? 'top' : 'left'"
        label-width="120px"
        @submit.prevent
      >
        <NotificationChannelFormFields
          v-model="channelFormModel"
          :channel-type="editingChannel?.channel_type ?? ''"
        />
      </el-form>

      <template #footer>
        <el-button :disabled="updating" @click="closeEditDialog">取消</el-button>
        <el-button type="primary" :loading="updating" :disabled="updating" @click="updateChannel">
          保存
        </el-button>
      </template>
    </el-dialog>
  </div>
</template>

<script setup lang="ts">
import { reactive, ref, onMounted, computed, watch, type Component } from 'vue'
import { ElMessage } from 'element-plus'
import {
  Plus,
  Refresh,
  Setting,
  Promotion,
  Delete,
  Back,
  Edit,
  Bell,
  Clock,
  ChatDotRound,
  Position,
  Apple,
  Cellphone,
  Link,
} from '@element-plus/icons-vue'
import {
  createNotificationChannel,
  deleteNotificationChannel,
  fetchNotificationChannel,
  fetchNotificationChannels,
  fetchNotificationRules,
  notificationPublicMessages,
  saveNotificationRule,
  setNotificationChannelEnabled,
  testNotificationChannel,
  updateNotificationChannel,
  type NotificationChannelPayload,
} from '@/api/notificationSettings'
import type { SettingsSaveResult } from '@/api/types'
import { useHttpClient } from '@/http/client'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { showOperationResult } from '@/utils/operationFeedback'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveIconButton from '@/components/common/ResponsiveIconButton.vue'
import NotificationChannelFormFields, {
  type NotificationChannelFormData,
} from '@/components/notification/NotificationChannelFormFields.vue'
import { useDeviceType } from '@/composables/useDeviceType'
import { formatDateTime } from '@/utils/timeUtils'
import {
  getChannelTypeName,
  getEventTypeName,
  webhookHeaderRecordToRows,
  webhookHeaderRowsToRecord,
  type NotificationChannel,
  type NotificationRule,
  type ChannelType,
} from '@/utils/notificationUtils'

// 规则状态扩展接口
interface RuleWithStatus extends NotificationRule {
  _updating: boolean
}

const { isMobile: checkIsMobile } = useDeviceType()
const http = useHttpClient()

const reportError = (error: unknown, fallbackMessage: string) => {
  notifyHttpError(error, fallbackMessage, {
    publicMessages: notificationPublicMessages,
    fallbackMessage,
  })
}

const loading = ref(false)
const creating = ref(false)
const updating = ref(false)
const editLoading = ref(false)
const channels = ref<NotificationChannel[]>([])
const switchingChannelIds = ref(new Set<number>())
const testingChannelIds = ref(new Set<number>())
const deletingChannelIds = ref(new Set<number>())
const isChannelSwitching = (id: number) => switchingChannelIds.value.has(id)
const isChannelTesting = (id: number) => testingChannelIds.value.has(id)
const isChannelDeleting = (id: number) => deletingChannelIds.value.has(id)
const createDialogVisible = ref(false)
const editDialogVisible = ref(false)
const rulesDialogVisible = ref(false)
const selectedChannelType = ref<ChannelType | ''>('')
const editingChannel = ref<NotificationChannel | null>(null)
const currentChannel = ref<NotificationChannel | null>(null)
const currentRules = ref<RuleWithStatus[]>([])
const rulesLoading = ref(false)

const formatRuleTimestamp = (rule: Partial<NotificationRule>): string => {
  const timestamp =
    typeof rule.updated_at === 'number' && Number.isFinite(rule.updated_at) && rule.updated_at > 0
      ? rule.updated_at
      : typeof rule.created_at === 'number' &&
          Number.isFinite(rule.created_at) &&
          rule.created_at > 0
        ? rule.created_at
        : 0
  return formatDateTime(timestamp)
}
const channelsRequestGate = useActiveRequestGate()
const rulesRequestGate = useActiveRequestGate({
  isActive: () => rulesDialogVisible.value,
})
const editRequestGate = useActiveRequestGate()
const createSubmitGate = useActiveRequestGate({
  isActive: () => createDialogVisible.value,
})
const editSubmitGate = useActiveRequestGate({
  isActive: () => editDialogVisible.value,
})
const invalidateRulesRequest = () => {
  rulesRequestGate.invalidate()
  rulesLoading.value = false
}
const invalidateEditRequest = () => {
  editRequestGate.invalidate()
  editLoading.value = false
}
const invalidateCreateSubmit = () => {
  createSubmitGate.invalidate()
  creating.value = false
}
const invalidateEditSubmit = () => {
  editSubmitGate.invalidate()
  updating.value = false
}
watch(rulesDialogVisible, () => invalidateRulesRequest(), { flush: 'sync' })
watch(
  createDialogVisible,
  (visible) => {
    if (!visible) invalidateCreateSubmit()
  },
  { flush: 'sync' },
)
watch(
  editDialogVisible,
  (visible) => {
    if (!visible) {
      invalidateEditRequest()
      invalidateEditSubmit()
    }
  },
  { flush: 'sync' },
)

const handleCreateDialogBeforeClose = (done: () => void) => {
  if (creating.value) return
  done()
}

const closeCreateDialog = () => {
  if (creating.value) return
  createDialogVisible.value = false
}

const resetSelectedChannelType = () => {
  if (creating.value) return
  selectedChannelType.value = ''
}

const handleEditDialogBeforeClose = (done: () => void) => {
  if (updating.value) return
  done()
}

const closeEditDialog = () => {
  if (updating.value) return
  editDialogVisible.value = false
}

// 所有渠道类型选项
const allChannelTypes = [
  {
    value: 'telegram' as ChannelType,
    label: 'Telegram',
    icon: Position,
    description: 'Telegram Bot 推送',
  },
  {
    value: 'meow' as ChannelType,
    label: 'MeoW',
    icon: ChatDotRound,
    description: 'MeoW 推送服务',
  },
  {
    value: 'bark' as ChannelType,
    label: 'Bark',
    icon: Apple,
    description: 'iOS Bark 推送',
  },
  {
    value: 'serverchan' as ChannelType,
    label: 'Server酱',
    icon: Cellphone,
    description: '微信推送服务',
  },
  {
    value: 'webhook' as ChannelType,
    label: 'Webhook',
    icon: Link,
    description: '自定义 Webhook 推送',
  },
]

const getChannelIcon = (type: ChannelType): Component => {
  const iconMap: Record<ChannelType, Component> = {
    telegram: Position,
    meow: ChatDotRound,
    bark: Apple,
    serverchan: Cellphone,
    webhook: Link,
  }
  return iconMap[type] || Link
}

const channelTypes = computed(() => allChannelTypes)

// 渠道表单
const channelForm = reactive<NotificationChannelFormData>({
  channel_name: '',
  bot_token: '',
  chat_id: '',
  nickname: '',
  endpoint: '',
  device_key: '',
  server_url: '',
  sound: '',
  icon: '',
  sc_key: '',
  // Webhook 字段
  method: 'POST',
  format: 'json',
  template: '',
  query_param: 'q',
  auth_type: 'none',
  auth_token: '',
  auth_user: '',
  auth_pass: '',
  auth_header_key: '',
  auth_query_key: '',
  headers: [],
  description: '',
})

const channelFormModel = computed<NotificationChannelFormData>({
  get: () => channelForm,
  set: (value) => Object.assign(channelForm, value),
})

// 加载渠道列表
const loadChannels = async () => {
  if (!channelsRequestGate.isActive()) return
  const requestId = channelsRequestGate.next()
  loading.value = true
  try {
    const data = await fetchNotificationChannels(http)
    if (!channelsRequestGate.isCurrent(requestId)) return
    channels.value = data
  } catch (error: unknown) {
    if (!channelsRequestGate.isCurrent(requestId)) return
    reportError(error, '加载通知渠道失败')
  } finally {
    if (channelsRequestGate.isCurrent(requestId)) {
      loading.value = false
    }
  }
}

// 显示创建对话框
const showCreateDialog = () => {
  invalidateEditRequest()
  invalidateCreateSubmit()
  selectedChannelType.value = ''
  resetChannelForm()
  createDialogVisible.value = true
}

// 重置表单
const resetChannelForm = () => {
  channelForm.channel_name = ''
  channelForm.bot_token = ''
  channelForm.chat_id = ''
  channelForm.nickname = ''
  channelForm.endpoint = ''
  channelForm.device_key = ''
  channelForm.server_url = ''
  channelForm.sound = ''
  channelForm.icon = ''
  channelForm.sc_key = ''
  channelForm.method = 'POST'
  channelForm.format = 'json'
  channelForm.template = ''
  channelForm.query_param = 'q'
  channelForm.auth_type = 'none'
  channelForm.auth_token = ''
  channelForm.auth_user = ''
  channelForm.auth_pass = ''
  channelForm.auth_header_key = ''
  channelForm.auth_query_key = ''
  channelForm.headers = []
  channelForm.description = ''
}

// 显示编辑对话框
const showEditDialog = async (channel: NotificationChannel) => {
  if (!editRequestGate.isActive()) return
  const requestId = editRequestGate.next()
  editingChannel.value = channel
  editLoading.value = true

  try {
    // 根据渠道类型调用对应的查询接口获取详细配置
    const { channel: channelData, config } = await fetchNotificationChannel(
      http,
      channel.channel_type,
      channel.id,
    )
    if (!editRequestGate.isCurrent(requestId)) return

    invalidateEditSubmit()
    resetChannelForm()
    editingChannel.value = channel

    // 填充基本信息
    channelForm.channel_name = channelData.channel_name || ''
    channelForm.description = channelData.description || ''

    if (config) {
      // Telegram
      if (channel.channel_type === 'telegram') {
        channelForm.bot_token = config.bot_token || ''
        channelForm.chat_id = config.chat_id || ''
      }
      // MeoW
      else if (channel.channel_type === 'meow') {
        channelForm.nickname = config.nickname || ''
        channelForm.endpoint = config.endpoint || ''
      }
      // Bark
      else if (channel.channel_type === 'bark') {
        channelForm.device_key = config.device_key || ''
        channelForm.server_url = config.server_url || ''
        channelForm.sound = config.sound || ''
        channelForm.icon = config.icon || ''
      }
      // Server酱
      else if (channel.channel_type === 'serverchan') {
        channelForm.sc_key = config.sc_key || ''
        channelForm.endpoint = config.endpoint || ''
      }
      // Webhook
      else if (channel.channel_type === 'webhook') {
        channelForm.endpoint = config.endpoint || ''
        channelForm.method = config.method || 'POST'
        channelForm.format = config.format || 'json'
        channelForm.template = config.template || ''
        channelForm.query_param = config.query_param || 'q'
        channelForm.auth_type = config.auth_type || 'none'
        channelForm.auth_token = config.auth_token || ''
        channelForm.auth_user = config.auth_user || ''
        channelForm.auth_pass = config.auth_pass || ''
        channelForm.auth_header_key = config.auth_header_key || ''
        channelForm.auth_query_key = config.auth_query_key || ''
        channelForm.headers = webhookHeaderRecordToRows(config.headers)
      }
    }

    editDialogVisible.value = true
  } catch (error: unknown) {
    if (editRequestGate.isCurrent(requestId)) {
      reportError(error, '获取渠道配置失败')
    }
  } finally {
    if (editRequestGate.isCurrent(requestId)) {
      editLoading.value = false
    }
  }
}

const showSaveResult = (result: SettingsSaveResult, successMessage: string) => {
  showOperationResult(result, successMessage, { includeFallbackWithWarnings: false })
}

// 创建渠道
const createChannel = async () => {
  if (creating.value) return
  if (!selectedChannelType.value) return
  if (!channelForm.channel_name) {
    ElMessage.warning('请输入渠道名称')
    return
  }

  // 根据类型验证必填字段
  if (selectedChannelType.value === 'telegram') {
    if (!channelForm.bot_token || !channelForm.chat_id) {
      ElMessage.warning('请填写 Bot Token 和 Chat ID')
      return
    }
  } else if (selectedChannelType.value === 'meow') {
    if (!channelForm.nickname) {
      ElMessage.warning('请填写昵称')
      return
    }
  } else if (selectedChannelType.value === 'bark') {
    if (!channelForm.device_key) {
      ElMessage.warning('请填写设备密钥')
      return
    }
  } else if (selectedChannelType.value === 'serverchan') {
    if (!channelForm.sc_key) {
      ElMessage.warning('请填写 SCKEY')
      return
    }
  } else if (selectedChannelType.value === 'webhook') {
    if (!channelForm.endpoint || !channelForm.method || !channelForm.template) {
      ElMessage.warning('请填写请求地址、请求方法和消息模板')
      return
    }
    if (channelForm.method === 'POST' && !channelForm.format) {
      ElMessage.warning('请选择 POST 数据格式')
      return
    }
  }

  const requestId = createSubmitGate.next()
  const channelType = selectedChannelType.value
  creating.value = true
  try {
    const requestData: NotificationChannelPayload = {
      channel_name: channelForm.channel_name,
    }

    // 根据类型添加配置字段
    if (channelType === 'telegram') {
      requestData.bot_token = channelForm.bot_token
      requestData.chat_id = channelForm.chat_id
    } else if (channelType === 'meow') {
      requestData.nickname = channelForm.nickname
      if (channelForm.endpoint) {
        requestData.endpoint = channelForm.endpoint
      }
    } else if (channelType === 'bark') {
      requestData.device_key = channelForm.device_key
      if (channelForm.server_url) {
        requestData.server_url = channelForm.server_url
      }
      if (channelForm.sound) {
        requestData.sound = channelForm.sound
      }
      if (channelForm.icon) {
        requestData.icon = channelForm.icon
      }
    } else if (channelType === 'serverchan') {
      requestData.sc_key = channelForm.sc_key
      if (channelForm.endpoint) {
        requestData.endpoint = channelForm.endpoint
      }
    } else if (channelType === 'webhook') {
      requestData.endpoint = channelForm.endpoint
      requestData.method = channelForm.method
      requestData.template = channelForm.template
      if (channelForm.method === 'POST') {
        requestData.format = channelForm.format
      }
      if (channelForm.method === 'GET' && channelForm.query_param) {
        requestData.query_param = channelForm.query_param
      }
      if (channelForm.auth_type && channelForm.auth_type !== 'none') {
        requestData.auth_type = channelForm.auth_type
        if (channelForm.auth_type === 'bearer' || channelForm.auth_type === 'query') {
          requestData.auth_token = channelForm.auth_token
          if (channelForm.auth_type === 'query' && channelForm.auth_query_key) {
            requestData.auth_query_key = channelForm.auth_query_key
          }
        } else if (channelForm.auth_type === 'basic') {
          requestData.auth_user = channelForm.auth_user
          requestData.auth_pass = channelForm.auth_pass
        } else if (channelForm.auth_type === 'header') {
          requestData.auth_header_key = channelForm.auth_header_key
          requestData.auth_token = channelForm.auth_token
        }
      }
      const headers = webhookHeaderRowsToRecord(channelForm.headers)
      if (Object.keys(headers).length > 0) {
        requestData.headers = headers
      }
      if (channelForm.description) {
        requestData.description = channelForm.description
      }
    }

    const result = await createNotificationChannel(http, channelType, requestData)
    if (!createSubmitGate.isCurrent(requestId)) return
    showSaveResult(result, '创建成功')
    createDialogVisible.value = false
    loadChannels()
  } catch (error: unknown) {
    if (!createSubmitGate.isCurrent(requestId)) return
    reportError(error, '创建渠道失败')
  } finally {
    if (createSubmitGate.isCurrent(requestId)) {
      creating.value = false
    }
  }
}

// 切换渠道状态
const toggleChannelStatus = async (channel: NotificationChannel) => {
  const channelId = channel.id
  if (!channelsRequestGate.isActive() || isChannelSwitching(channelId)) return
  const targetEnabled = channel.is_enabled
  switchingChannelIds.value.add(channelId)
  try {
    const result = await setNotificationChannelEnabled(http, channelId, targetEnabled)
    if (!channelsRequestGate.isActive()) return
    showSaveResult(result, targetEnabled ? '已启用' : '已禁用')
  } catch (error: unknown) {
    if (!channelsRequestGate.isActive()) return
    // 恢复原状态
    const current = channels.value.find((item) => item.id === channelId)
    if (current) {
      current.is_enabled = !targetEnabled
    }
    reportError(error, '切换渠道状态失败')
  } finally {
    switchingChannelIds.value.delete(channelId)
  }
}

// 更新渠道
const updateChannel = async () => {
  if (updating.value) return
  if (!editingChannel.value || !channelForm.channel_name) {
    ElMessage.warning('请输入渠道名称')
    return
  }

  const requestId = editSubmitGate.next()
  const targetChannelId = editingChannel.value.id
  const isCurrentEditSubmit = () =>
    editSubmitGate.isCurrent(requestId) && editingChannel.value?.id === targetChannelId
  updating.value = true
  try {
    const requestData: NotificationChannelPayload & { channel_id: number } = {
      channel_id: targetChannelId,
      channel_name: channelForm.channel_name,
    }

    const channelType = editingChannel.value.channel_type

    // 根据类型添加配置字段
    if (channelType === 'telegram') {
      if (channelForm.bot_token) requestData.bot_token = channelForm.bot_token
      if (channelForm.chat_id) requestData.chat_id = channelForm.chat_id
    } else if (channelType === 'meow') {
      if (channelForm.nickname) requestData.nickname = channelForm.nickname
      if (channelForm.endpoint) requestData.endpoint = channelForm.endpoint
    } else if (channelType === 'bark') {
      if (channelForm.device_key) requestData.device_key = channelForm.device_key
      if (channelForm.server_url) requestData.server_url = channelForm.server_url
      if (channelForm.sound) requestData.sound = channelForm.sound
      if (channelForm.icon) requestData.icon = channelForm.icon
    } else if (channelType === 'serverchan') {
      if (channelForm.sc_key) requestData.sc_key = channelForm.sc_key
      if (channelForm.endpoint) requestData.endpoint = channelForm.endpoint
    } else if (channelType === 'webhook') {
      if (channelForm.endpoint) requestData.endpoint = channelForm.endpoint
      if (channelForm.method) requestData.method = channelForm.method
      if (channelForm.template) requestData.template = channelForm.template
      if (channelForm.method === 'POST' && channelForm.format) {
        requestData.format = channelForm.format
      }
      if (channelForm.method === 'GET' && channelForm.query_param) {
        requestData.query_param = channelForm.query_param
      }
      if (channelForm.auth_type) {
        requestData.auth_type = channelForm.auth_type
        if (channelForm.auth_type === 'bearer' || channelForm.auth_type === 'query') {
          if (channelForm.auth_token) requestData.auth_token = channelForm.auth_token
          if (channelForm.auth_type === 'query' && channelForm.auth_query_key) {
            requestData.auth_query_key = channelForm.auth_query_key
          }
        } else if (channelForm.auth_type === 'basic') {
          if (channelForm.auth_user) requestData.auth_user = channelForm.auth_user
          if (channelForm.auth_pass) requestData.auth_pass = channelForm.auth_pass
        } else if (channelForm.auth_type === 'header') {
          if (channelForm.auth_header_key) requestData.auth_header_key = channelForm.auth_header_key
          if (channelForm.auth_token) requestData.auth_token = channelForm.auth_token
        }
      }
      requestData.headers = webhookHeaderRowsToRecord(channelForm.headers)
      if (channelForm.description) requestData.description = channelForm.description
    }

    const result = await updateNotificationChannel(http, channelType, requestData)
    if (!isCurrentEditSubmit()) return
    showSaveResult(result, '更新成功')
    editDialogVisible.value = false
    loadChannels()
  } catch (error: unknown) {
    if (!isCurrentEditSubmit()) return
    reportError(error, '更新渠道失败')
  } finally {
    if (isCurrentEditSubmit()) {
      updating.value = false
    }
  }
}

// 测试渠道
const testChannel = async (channel: NotificationChannel) => {
  const channelId = channel.id
  if (!channelsRequestGate.isActive() || isChannelTesting(channelId)) return
  testingChannelIds.value.add(channelId)
  try {
    const result = await testNotificationChannel(http, channelId)
    if (!channelsRequestGate.isActive()) return
    showSaveResult(result, '测试消息已发送，请检查设备')
  } catch (error: unknown) {
    if (!channelsRequestGate.isActive()) return
    reportError(error, '发送通知测试消息失败，请检查渠道配置或查看服务日志')
  } finally {
    testingChannelIds.value.delete(channelId)
  }
}

// 删除渠道
const deleteChannel = async (channel: NotificationChannel) => {
  const channelId = channel.id
  if (!channelsRequestGate.isActive() || isChannelDeleting(channelId)) return
  invalidateEditRequest()
  deletingChannelIds.value.add(channelId)
  try {
    const result = await deleteNotificationChannel(http, channelId)
    if (!channelsRequestGate.isActive()) return
    showSaveResult(result, '删除成功')
    void loadChannels()
  } catch (error: unknown) {
    if (!channelsRequestGate.isActive()) return
    reportError(error, '删除渠道失败')
  } finally {
    deletingChannelIds.value.delete(channelId)
  }
}

// 显示规则对话框
const showRulesDialog = async (channel: NotificationChannel) => {
  if (!channelsRequestGate.isActive()) return
  invalidateEditRequest()
  currentChannel.value = channel
  rulesDialogVisible.value = true
  await loadRules(channel.id)
}

// 加载规则；规则开关按行内 channel_id 提交，只能展示当前渠道的读取结果。
const loadRules = async (channelId: number) => {
  const requestId = rulesRequestGate.next()
  currentRules.value = []
  rulesLoading.value = true
  try {
    const data = await fetchNotificationRules(http, channelId)
    if (!rulesRequestGate.isCurrent(requestId)) return
    currentRules.value = data.map((rule: NotificationRule): RuleWithStatus => ({
      ...rule,
      _updating: false,
    }))
  } catch (error: unknown) {
    if (rulesRequestGate.isCurrent(requestId)) reportError(error, '加载通知规则失败')
  } finally {
    if (rulesRequestGate.isCurrent(requestId)) rulesLoading.value = false
  }
}

// 更新规则
const updateRule = async (rule: RuleWithStatus) => {
  if (!channelsRequestGate.isActive() || rule._updating) return
  const isCurrentRuleContext = () =>
    rulesRequestGate.isActive() &&
    currentChannel.value?.id === rule.channel_id &&
    currentRules.value.includes(rule)
  if (!isCurrentRuleContext()) return
  rule._updating = true
  try {
    const result = await saveNotificationRule(http, {
      channel_id: rule.channel_id,
      event_type: rule.event_type,
      is_enabled: rule.is_enabled,
    })
    if (!isCurrentRuleContext()) return
    rule.updated_at = Math.floor(Date.now() / 1000)
    showSaveResult(result, '更新成功')
  } catch (error: unknown) {
    if (!isCurrentRuleContext()) return
    // 恢复原状态
    rule.is_enabled = !rule.is_enabled
    reportError(error, '更新通知规则失败')
  } finally {
    if (isCurrentRuleContext()) {
      rule._updating = false
    }
  }
}

onMounted(() => {
  loadChannels()
})
</script>

<style scoped>
.notification-page {
  padding: 0;
}

.header-actions {
  display: flex;
  gap: 8px;
}

.empty-state {
  padding: 40px 20px;
  text-align: center;
}

.channels-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(420px, 1fr));
  gap: 16px;
}

.channel-card {
  border-radius: var(--qms-radius-card);
  border: 1px solid var(--qms-border-subtle);
  background: var(--qms-bg-surface);
  box-shadow: var(--qms-shadow-card);
  transition: border-color 0.15s ease;
}

.channel-card:hover {
  border-color: var(--qms-border-strong);
}

.channel-card.channel-disabled {
  opacity: 0.72;
}

.channel-card.channel-disabled .channel-type-badge {
  background: var(--qms-info-soft);
  color: var(--qms-text-muted);
}

.channel-card-header {
  display: flex;
  align-items: center;
  gap: 12px;
  padding-bottom: 12px;
  border-bottom: 1px solid var(--qms-hairline);
}

.channel-type-badge {
  width: 40px;
  height: 40px;
  border-radius: var(--qms-radius-control);
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.channel-type-badge.type-telegram {
  background: var(--qms-brand-soft);
  color: var(--qms-brand);
}

.channel-type-badge.type-meow {
  background: var(--qms-accent-soft);
  color: var(--qms-accent);
}

.channel-type-badge.type-bark {
  background: var(--qms-danger-soft);
  color: var(--qms-danger);
}

.channel-type-badge.type-serverchan {
  background: var(--qms-success-soft);
  color: var(--qms-success);
}

.channel-type-badge.type-webhook {
  background: var(--qms-info-soft);
  color: var(--qms-info);
}

.channel-info {
  flex: 1;
  min-width: 0;
}

.channel-name {
  margin: 0;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.channel-type-label {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
}

.channel-card-body {
  padding: 12px 0;
}

.channel-meta {
  display: flex;
  gap: 16px;
}

.meta-item {
  display: flex;
  align-items: center;
  gap: 4px;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  font-variant-numeric: tabular-nums;
}

.rule-event-cell {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.rule-time,
.rule-time-sub {
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
  font-variant-numeric: tabular-nums;
}

.channel-card-actions {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding-top: 12px;
  border-top: 1px solid var(--qms-hairline);
}

.channel-card-actions__primary,
.channel-card-actions__secondary {
  display: flex;
  align-items: center;
  gap: 8px;
}

.card-tool-trigger {
  display: inline-flex;
}

.channel-card-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.channel-type-selector-wrapper {
  padding: 8px 0;
}

.selector-title {
  margin: 0 0 16px;
  font-size: var(--qms-font-size-body, 14px);
  color: var(--qms-text-secondary);
}

.channel-type-selector {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.channel-type-card {
  width: 100%;
  display: flex;
  align-items: center;
  gap: 16px;
  padding: 14px 16px;
  border-radius: var(--qms-radius-inner);
  border: 1px solid var(--qms-border-subtle);
  cursor: pointer;
  text-align: left;
  font: inherit;
  color: inherit;
  transition:
    border-color 0.15s ease,
    background-color 0.15s ease;
  background: var(--qms-bg-surface);
}

.channel-type-card:hover,
.channel-type-card:focus-visible {
  border-color: var(--qms-brand-border);
  background: var(--qms-bg-subtle);
}

.channel-type-card:focus-visible {
  outline: 2px solid var(--qms-brand);
  outline-offset: 2px;
}

.channel-type-card .channel-type-icon {
  width: 44px;
  height: 44px;
  border-radius: var(--qms-radius-control);
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.channel-type-card.type-telegram .channel-type-icon {
  background: var(--qms-brand-soft);
  color: var(--qms-brand);
}

.channel-type-card.type-meow .channel-type-icon {
  background: var(--qms-accent-soft);
  color: var(--qms-accent);
}

.channel-type-card.type-bark .channel-type-icon {
  background: var(--qms-danger-soft);
  color: var(--qms-danger);
}

.channel-type-card.type-serverchan .channel-type-icon {
  background: var(--qms-success-soft);
  color: var(--qms-success);
}

.channel-type-card.type-webhook .channel-type-icon {
  background: var(--qms-info-soft);
  color: var(--qms-info);
}

.channel-type-info {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
}

.channel-type-card .channel-type-name {
  display: block;
  font-size: var(--qms-font-size-card-title, 15px);
  font-weight: 600;
  color: var(--qms-text-primary);
  margin-bottom: 4px;
}

.channel-type-card .channel-type-desc {
  display: block;
  font-size: var(--qms-font-size-micro, 12px);
  color: var(--qms-text-secondary);
}

@media (max-width: 768px) {
  .header-actions {
    display: flex;
    width: 100%;
    gap: 8px;
  }

  .header-actions :deep(.el-button + .el-button) {
    margin-left: 0;
  }

  .channels-grid {
    grid-template-columns: 1fr;
  }

  .channel-card-header {
    flex-wrap: wrap;
  }

  .channel-card-actions {
    justify-content: space-between;
  }

  .channel-type-card {
    gap: 12px;
    padding: 12px;
  }
}

@media (max-width: 480px) {
  .channel-type-badge {
    width: 36px;
    height: 36px;
  }
}
</style>
