<template>
  <div class="notification-page">
    <PageHeader>
      <template v-if="!mobileHeaderTarget" #actions>
        <div class="header-actions">
          <ResponsiveIconButton
            :icon="Refresh"
            label="刷新"
            :is-mobile="checkIsMobile"
            :loading="loading"
            @click="refreshChannels"
          />
          <ResponsiveIconButton
            type="primary"
            :icon="Plus"
            label="添加渠道"
            :is-mobile="checkIsMobile"
            @click="showCreateDialog"
          />
        </div>
      </template>
    </PageHeader>

    <Teleport v-if="mobileHeaderTarget" :to="mobileHeaderTarget">
      <button
        type="button"
        class="qms-mobile-header-action qms-mobile-header-action--icon-only"
        aria-label="刷新"
        :disabled="loading"
        :aria-busy="loading || undefined"
        @click="refreshChannels"
      >
        <el-icon :size="15" :class="{ 'is-loading': loading }" aria-hidden="true">
          <Refresh />
        </el-icon>
      </button>
      <button
        type="button"
        class="qms-mobile-header-action qms-mobile-header-action--icon-only qms-mobile-header-action--primary"
        aria-label="添加渠道"
        @click="showCreateDialog"
      >
        <el-icon :size="15" aria-hidden="true">
          <Plus />
        </el-icon>
      </button>
    </Teleport>

    <div class="main-content-container">
      <ListStateBlock
        v-if="loading && channels.length === 0"
        loading
        loading-text="加载通知渠道中…"
      />

      <div v-else-if="channels.length === 0" class="qms-card empty-state">
        <el-empty description="暂无通知渠道" :image-size="80">
          <template #image>
            <el-icon :size="64" color="var(--el-text-color-placeholder)"><Bell /></el-icon>
          </template>
          <el-button type="primary" :icon="Plus" @click="showCreateDialog">
            添加第一个渠道
          </el-button>
        </el-empty>
      </div>

      <TransitionGroup
        v-else
        :name="cardListTransitionEnabled ? 'qms-card-list' : undefined"
        :css="cardListTransitionEnabled"
        tag="div"
        class="qms-card-grid"
        v-loading="loading"
      >
        <EntityCard
          v-for="channel in channels"
          :key="channel.id"
          :status-tone="channel.is_enabled ? 'running' : 'idle'"
          footer-single-primary
          class="channel-card"
          :class="{ 'channel-disabled': !channel.is_enabled }"
        >
          <template #header>
            <div class="channel-card-header">
              <div class="channel-type-badge" :class="`type-${channel.channel_type}`">
                <el-icon :size="20" aria-hidden="true">
                  <component :is="getChannelIcon(channel.channel_type)" />
                </el-icon>
              </div>
              <div class="channel-info">
                <h2 class="channel-name">{{ channel.channel_name }}</h2>
                <span class="channel-type-label">
                  {{ getChannelTypeName(channel.channel_type) }}
                </span>
              </div>
              <el-switch
                v-model="channel.is_enabled"
                :aria-label="
                  channel.channel_name ? `启用通知渠道：${channel.channel_name}` : '启用通知渠道'
                "
                :loading="switchingPending.isPending(channel.id)"
                @change="toggleChannelStatus(channel)"
              />
            </div>
          </template>

          <div class="channel-meta">
            <span class="meta-item qms-tabular">
              <el-icon aria-hidden="true"><Clock /></el-icon>
              {{ formatDateTime(channel.created_at) }}
            </span>
          </div>

          <template #footer>
            <div class="qms-entity-card__footer-primary">
              <el-button
                size="small"
                type="primary"
                plain
                :icon="Promotion"
                :loading="testingPending.isPending(channel.id)"
                @click="testChannel(channel)"
              >
                测试
              </el-button>
            </div>
            <div class="qms-entity-card__footer-secondary">
              <el-tooltip
                content="编辑渠道"
                placement="top"
                popper-class="qms-contained-tooltip"
                :popper-options="{ strategy: 'fixed' }"
              >
                <el-button
                  class="qms-card-tool"
                  circle
                  :icon="Edit"
                  :loading="editingPending.isPending(channel.id)"
                  aria-label="编辑渠道"
                  @click="showEditDialog(channel)"
                />
              </el-tooltip>
              <el-tooltip
                content="通知规则"
                placement="top"
                popper-class="qms-contained-tooltip"
                :popper-options="{ strategy: 'fixed' }"
              >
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
                description="此操作将同时删除所有相关配置和规则"
                confirm-text="删除"
                confirm-type="danger"
                placement="top-end"
                :loading="deletingPending.isPending(channel.id)"
                :disabled="deletingPending.isPending(channel.id)"
                @confirm="deleteChannel(channel)"
              >
                <template #reference="{ open }">
                  <span class="card-tool-trigger">
                    <el-tooltip
                      :disabled="open"
                      content="删除渠道"
                      placement="top"
                      popper-class="qms-contained-tooltip"
                      :popper-options="{ strategy: 'fixed' }"
                    >
                      <el-button
                        class="qms-card-tool qms-card-tool--danger"
                        circle
                        :icon="Delete"
                        :loading="deletingPending.isPending(channel.id)"
                        :disabled="deletingPending.isPending(channel.id)"
                        aria-label="删除渠道"
                      />
                    </el-tooltip>
                  </span>
                </template>
              </InlineConfirmPopover>
            </div>
          </template>
        </EntityCard>
      </TransitionGroup>
    </div>

    <!-- 创建渠道对话框 -->
    <el-dialog
      v-model="createDialogVisible"
      title="添加通知渠道"
      width="var(--qms-dialog-width-lg)"
      :close-on-click-modal="false"
      :close-on-press-escape="!creating"
      :show-close="!creating"
      :before-close="handleCreateDialogBeforeClose"
      top="5dvh"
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
            <span class="channel-type-icon" aria-hidden="true">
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
      <div v-else>
        <div class="channel-form-toolbar">
          <el-button
            size="small"
            :disabled="creating"
            :icon="Back"
            @click="resetSelectedChannelType"
          >
            重新选择类型
          </el-button>
        </div>
        <el-form
          ref="createFormRef"
          :model="channelForm"
          :rules="createChannelRules"
          :label-position="checkIsMobile ? 'top' : 'left'"
          :label-width="checkIsMobile ? 'auto' : '120px'"
          @submit.prevent="createChannel"
        >
          <NotificationChannelFormFields
            v-model="channelFormModel"
            :channel-type="selectedChannelType"
          />
          <button type="submit" class="qms-sr-only" tabindex="-1" aria-hidden="true" />
        </el-form>
      </div>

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
      width="var(--qms-dialog-width-lg)"
      :close-on-click-modal="false"
      :before-close="handleRulesDialogBeforeClose"
      top="5dvh"
      @close="rulesRequestGate.invalidate"
    >
      <el-table
        class="qms-table"
        :data="currentRules"
        row-key="event_type"
        empty-text=""
        v-loading="rulesLoading"
        style="width: 100%"
      >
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
              :loading="row._updating"
              @change="updateRule(row)"
            />
          </template>
        </el-table-column>
        <template #empty>
          <el-empty
            v-if="!rulesLoading"
            class="qms-compact-empty"
            :description="rulesLoadFailed ? '加载通知规则失败' : '暂无通知规则'"
            :image-size="60"
          />
        </template>
      </el-table>

      <template #footer>
        <el-button @click="closeRulesDialog">关闭</el-button>
      </template>
    </el-dialog>

    <!-- 编辑渠道对话框 -->
    <el-dialog
      v-model="editDialogVisible"
      :title="`编辑渠道 - ${editingChannel?.channel_name}`"
      width="var(--qms-dialog-width-lg)"
      :close-on-click-modal="false"
      :close-on-press-escape="!updating"
      :show-close="!updating"
      :before-close="handleEditDialogBeforeClose"
      top="5dvh"
    >
      <el-form
        ref="editFormRef"
        :model="channelForm"
        :rules="editChannelRules"
        :label-position="checkIsMobile ? 'top' : 'left'"
        :label-width="checkIsMobile ? 'auto' : '120px'"
        @submit.prevent="updateChannel"
      >
        <NotificationChannelFormFields
          v-model="channelFormModel"
          :channel-type="editingChannel?.channel_type ?? ''"
          mode="edit"
        />
        <button type="submit" class="qms-sr-only" tabindex="-1" aria-hidden="true" />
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
import {
  computed,
  nextTick,
  onMounted,
  reactive,
  ref,
  useTemplateRef,
  watch,
  type Component,
} from 'vue'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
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
import { useHttpClient } from '@/http/client'
import { createErrorReporter, showOperationResult } from '@/utils/operationFeedback'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'
import { usePendingKeys } from '@/composables/usePendingKeys'
import EntityCard from '@/components/common/EntityCard.vue'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import ListStateBlock from '@/components/common/ListStateBlock.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveIconButton from '@/components/common/ResponsiveIconButton.vue'
import NotificationChannelFormFields, {
  type NotificationChannelFormData,
} from '@/components/notification/NotificationChannelFormFields.vue'
import { useDeviceType } from '@/composables/useDeviceType'
import { useMobileHeaderAction } from '@/composables/useMobileHeaderTarget'
import { formatDateTime } from '@/utils/timeUtils'
import {
  getChannelTypeName,
  getEventTypeName,
  webhookHeaderRecordToRows,
  webhookHeaderRowsToRecord,
  type NotificationChannel,
  type NotificationConfig,
  type NotificationRule,
  type ChannelType,
} from '@/utils/notificationUtils'

interface RuleWithStatus extends NotificationRule {
  _updating: boolean
}

const SAVE_RESULT_OPTIONS = { includeFallbackWithWarnings: false } as const

const createDefaultChannelForm = (): NotificationChannelFormData => ({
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

const channelTypes: ReadonlyArray<{
  value: ChannelType
  label: string
  icon: Component
  description: string
}> = [
  {
    value: 'telegram',
    label: 'Telegram',
    icon: Position,
    description: 'Telegram Bot 推送',
  },
  {
    value: 'meow',
    label: 'MeoW',
    icon: ChatDotRound,
    description: 'MeoW 推送服务',
  },
  {
    value: 'bark',
    label: 'Bark',
    icon: Apple,
    description: 'iOS Bark 推送',
  },
  {
    value: 'serverchan',
    label: 'Server酱',
    icon: Cellphone,
    description: '微信推送服务',
  },
  {
    value: 'webhook',
    label: 'Webhook',
    icon: Link,
    description: '自定义 Webhook 推送',
  },
]

const channelIconMap = Object.fromEntries(
  channelTypes.map((item) => [item.value, item.icon]),
) as Record<ChannelType, Component>

const getChannelIcon = (type: ChannelType): Component => channelIconMap[type] || Link

const buildChannelPayload = (
  channelType: ChannelType,
  form: NotificationChannelFormData,
  mode: 'create' | 'update',
): NotificationChannelPayload => {
  const payload: NotificationChannelPayload = {
    channel_name: form.channel_name,
  }
  const isCreate = mode === 'create'

  switch (channelType) {
    case 'telegram':
      if (isCreate || form.bot_token) payload.bot_token = form.bot_token
      if (isCreate || form.chat_id) payload.chat_id = form.chat_id
      break
    case 'meow':
      if (isCreate || form.nickname) payload.nickname = form.nickname
      if (form.endpoint) payload.endpoint = form.endpoint
      break
    case 'bark':
      if (isCreate || form.device_key) payload.device_key = form.device_key
      if (form.server_url) payload.server_url = form.server_url
      if (form.sound) payload.sound = form.sound
      if (form.icon) payload.icon = form.icon
      break
    case 'serverchan':
      if (isCreate || form.sc_key) payload.sc_key = form.sc_key
      if (form.endpoint) payload.endpoint = form.endpoint
      break
    case 'webhook': {
      if (isCreate || form.endpoint) payload.endpoint = form.endpoint
      if (isCreate || form.method) payload.method = form.method
      if (isCreate || form.template) payload.template = form.template
      if (form.method === 'POST' && (isCreate || form.format)) {
        payload.format = form.format
      }
      if (form.method === 'GET' && form.query_param) {
        payload.query_param = form.query_param
      }
      if (form.auth_type && (!isCreate || form.auth_type !== 'none')) {
        payload.auth_type = form.auth_type
        if (form.auth_type === 'bearer' || form.auth_type === 'query') {
          if (isCreate || form.auth_token) payload.auth_token = form.auth_token
          if (form.auth_type === 'query' && form.auth_query_key) {
            payload.auth_query_key = form.auth_query_key
          }
        } else if (form.auth_type === 'basic') {
          if (isCreate || form.auth_user) payload.auth_user = form.auth_user
          if (isCreate || form.auth_pass) payload.auth_pass = form.auth_pass
        } else if (form.auth_type === 'header') {
          if (isCreate || form.auth_header_key) payload.auth_header_key = form.auth_header_key
          if (isCreate || form.auth_token) payload.auth_token = form.auth_token
        }
      }
      const headers = webhookHeaderRowsToRecord(form.headers)
      if (!isCreate || Object.keys(headers).length > 0) {
        payload.headers = headers
      }
      if (form.description) payload.description = form.description
      break
    }
  }

  return payload
}

const { isMobile: checkIsMobile } = useDeviceType()
const { mobileHeaderTarget } = useMobileHeaderAction()
const http = useHttpClient()
const reportError = createErrorReporter(notificationPublicMessages)

const loading = ref(false)
const creating = ref(false)
const updating = ref(false)
const hasLoadedChannels = ref(false)
const cardListTransitionEnabled = ref(false)
const channels = ref<NotificationChannel[]>([])
const switchingPending = usePendingKeys<number>()
const testingPending = usePendingKeys<number>()
const deletingPending = usePendingKeys<number>()
const editingPending = usePendingKeys<number>()
const createDialogVisible = ref(false)
const editDialogVisible = ref(false)
const rulesDialogVisible = ref(false)
const selectedChannelType = ref<ChannelType | ''>('')
const editingChannel = ref<NotificationChannel | null>(null)
const currentChannel = ref<NotificationChannel | null>(null)
const currentRules = ref<RuleWithStatus[]>([])
const rulesLoading = ref(false)
const rulesLoadFailed = ref(false)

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

const invalidateEditRequest = () => {
  editRequestGate.invalidate()
}
const invalidateCreateSubmit = () => {
  createSubmitGate.invalidate()
  creating.value = false
}
const invalidateEditSubmit = () => {
  editSubmitGate.invalidate()
  updating.value = false
}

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

const {
  handleBeforeClose: handleCreateDialogBeforeClose,
  createCancelHandler: createCreateCancelHandler,
} = useDialogSubmitGuard(creating)
const closeCreateDialog = createCreateCancelHandler(() => {
  createDialogVisible.value = false
})

const resetSelectedChannelType = () => {
  if (creating.value) return
  selectedChannelType.value = ''
}

const {
  handleBeforeClose: handleEditDialogBeforeClose,
  createCancelHandler: createEditCancelHandler,
} = useDialogSubmitGuard(updating)
const closeEditDialog = createEditCancelHandler(() => {
  editDialogVisible.value = false
})

const channelForm = reactive<NotificationChannelFormData>(createDefaultChannelForm())

const channelFormModel = computed<NotificationChannelFormData>({
  get: () => channelForm,
  set: (value) => Object.assign(channelForm, value),
})

const resetChannelForm = () => {
  Object.assign(channelForm, createDefaultChannelForm())
}

const applyChannelConfigToForm = (channelType: ChannelType, config: NotificationConfig) => {
  switch (channelType) {
    case 'telegram':
      channelForm.bot_token = config.bot_token || ''
      channelForm.chat_id = config.chat_id || ''
      break
    case 'meow':
      channelForm.nickname = config.nickname || ''
      channelForm.endpoint = config.endpoint || ''
      break
    case 'bark':
      channelForm.device_key = config.device_key || ''
      channelForm.server_url = config.server_url || ''
      channelForm.sound = config.sound || ''
      channelForm.icon = config.icon || ''
      break
    case 'serverchan':
      channelForm.sc_key = config.sc_key || ''
      channelForm.endpoint = config.endpoint || ''
      break
    case 'webhook':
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
      break
  }
}

const loadChannels = async (options?: { suppressTransition?: boolean }) => {
  if (!channelsRequestGate.isActive()) return
  const requestId = channelsRequestGate.next()
  const suppressTransition = Boolean(options?.suppressTransition) || !hasLoadedChannels.value
  if (suppressTransition) {
    cardListTransitionEnabled.value = false
  }
  loading.value = true
  try {
    const data = await fetchNotificationChannels(http)
    if (!channelsRequestGate.isCurrent(requestId)) return
    channels.value = data
    hasLoadedChannels.value = true
    if (suppressTransition) {
      await nextTick()
      if (channelsRequestGate.isCurrent(requestId)) {
        cardListTransitionEnabled.value = true
      }
    }
  } catch (error: unknown) {
    if (!channelsRequestGate.isCurrent(requestId)) return
    reportError(error, '加载通知渠道失败')
  } finally {
    if (channelsRequestGate.isCurrent(requestId)) {
      loading.value = false
    }
  }
}

const refreshChannels = () => {
  void loadChannels({ suppressTransition: true })
}

const showCreateDialog = () => {
  invalidateEditRequest()
  invalidateCreateSubmit()
  selectedChannelType.value = ''
  resetChannelForm()
  createDialogVisible.value = true
}

const showEditDialog = async (channel: NotificationChannel) => {
  if (!editRequestGate.isActive()) return
  await editingPending.run(channel.id, async () => {
    const requestId = editRequestGate.next()
    editingChannel.value = channel

    try {
      const { channel: channelData, config } = await fetchNotificationChannel(
        http,
        channel.channel_type,
        channel.id,
      )
      if (!editRequestGate.isCurrent(requestId)) return

      invalidateEditSubmit()
      resetChannelForm()
      editingChannel.value = channel

      channelForm.channel_name = channelData.channel_name || ''
      channelForm.description = channelData.description || ''
      if (config) {
        applyChannelConfigToForm(channel.channel_type, config)
      }

      editDialogVisible.value = true
    } catch (error: unknown) {
      if (editRequestGate.isCurrent(requestId)) {
        reportError(error, '获取渠道配置失败')
      }
    }
  })
}

const createFormRef = useTemplateRef<FormInstance>('createFormRef')
const editFormRef = useTemplateRef<FormInstance>('editFormRef')
const rulesUpdating = computed(() => currentRules.value.some((row) => Boolean(row._updating)))
const {
  handleBeforeClose: handleRulesDialogBeforeClose,
  createCancelHandler: createRulesDialogCancelHandler,
} = useDialogSubmitGuard(rulesUpdating)
const closeRulesDialog = createRulesDialogCancelHandler(() => {
  rulesDialogVisible.value = false
})

const buildChannelFormRules = (type: string): FormRules => {
  const rules: FormRules = {
    channel_name: [{ required: true, message: '请输入渠道名称', trigger: 'blur' }],
  }
  if (type === 'telegram') {
    rules.bot_token = [{ required: true, message: '请填写 Bot Token', trigger: 'blur' }]
    rules.chat_id = [{ required: true, message: '请填写 Chat ID', trigger: 'blur' }]
  } else if (type === 'meow') {
    rules.nickname = [{ required: true, message: '请填写昵称', trigger: 'blur' }]
  } else if (type === 'bark') {
    rules.device_key = [{ required: true, message: '请填写设备密钥', trigger: 'blur' }]
  } else if (type === 'serverchan') {
    rules.sc_key = [{ required: true, message: '请填写 SCKEY', trigger: 'blur' }]
  } else if (type === 'webhook') {
    rules.endpoint = [{ required: true, message: '请填写请求地址', trigger: 'blur' }]
    rules.method = [{ required: true, message: '请选择请求方法', trigger: 'change' }]
    rules.template = [{ required: true, message: '请填写消息模板', trigger: 'blur' }]
  }
  return rules
}

const createChannelRules = computed(() => buildChannelFormRules(selectedChannelType.value))
const editChannelRules: FormRules = {
  channel_name: [{ required: true, message: '请输入渠道名称', trigger: 'blur' }],
}

const createChannel = async () => {
  if (creating.value) return
  if (!selectedChannelType.value) return
  creating.value = true
  let requestId: number | null = null
  try {
    if (createFormRef.value) {
      const valid = await createFormRef.value.validate().catch(() => false)
      if (!valid) return
    }
    if (!channelForm.channel_name) {
      ElMessage.warning('请输入渠道名称')
      return
    }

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

    requestId = createSubmitGate.next()
    const channelType = selectedChannelType.value
    const requestData = buildChannelPayload(channelType, channelForm, 'create')
    const result = await createNotificationChannel(http, channelType, requestData)
    if (!createSubmitGate.isCurrent(requestId)) return
    showOperationResult(result, '创建成功', SAVE_RESULT_OPTIONS)
    createDialogVisible.value = false
    void loadChannels()
  } catch (error: unknown) {
    if (requestId === null || !createSubmitGate.isCurrent(requestId)) return
    reportError(error, '创建渠道失败')
  } finally {
    if (requestId === null || createSubmitGate.isCurrent(requestId)) {
      creating.value = false
    }
  }
}

const toggleChannelStatus = async (channel: NotificationChannel) => {
  const channelId = channel.id
  if (!channelsRequestGate.isActive()) return
  const targetEnabled = channel.is_enabled
  await switchingPending.run(channelId, async () => {
    try {
      const result = await setNotificationChannelEnabled(http, channelId, targetEnabled)
      if (!channelsRequestGate.isActive()) return
      showOperationResult(result, targetEnabled ? '已启用' : '已禁用', SAVE_RESULT_OPTIONS)
    } catch (error: unknown) {
      if (!channelsRequestGate.isActive()) return
      const current = channels.value.find((item) => item.id === channelId)
      if (current) {
        current.is_enabled = !targetEnabled
      }
      reportError(error, '切换渠道状态失败')
    }
  })
}

const updateChannel = async () => {
  if (updating.value) return
  updating.value = true
  let requestId: number | null = null
  let targetChannelId: number | null = null
  const isCurrentEditSubmit = () =>
    requestId !== null &&
    editSubmitGate.isCurrent(requestId) &&
    editingChannel.value?.id === targetChannelId
  try {
    if (editFormRef.value) {
      const valid = await editFormRef.value.validate().catch(() => false)
      if (!valid) return
    }
    if (!editingChannel.value || !channelForm.channel_name) {
      ElMessage.warning('请输入渠道名称')
      return
    }

    requestId = editSubmitGate.next()
    targetChannelId = editingChannel.value.id
    const channelType = editingChannel.value.channel_type
    const requestData: NotificationChannelPayload & { channel_id: number } = {
      channel_id: targetChannelId,
      ...buildChannelPayload(channelType, channelForm, 'update'),
    }

    const result = await updateNotificationChannel(http, channelType, requestData)
    if (!isCurrentEditSubmit()) return
    showOperationResult(result, '更新成功', SAVE_RESULT_OPTIONS)
    editDialogVisible.value = false
    void loadChannels()
  } catch (error: unknown) {
    if (!isCurrentEditSubmit()) return
    reportError(error, '更新渠道失败')
  } finally {
    if (requestId === null || isCurrentEditSubmit()) {
      updating.value = false
    }
  }
}

const testChannel = async (channel: NotificationChannel) => {
  const channelId = channel.id
  if (!channelsRequestGate.isActive()) return
  await testingPending.run(channelId, async () => {
    try {
      const result = await testNotificationChannel(http, channelId)
      if (!channelsRequestGate.isActive()) return
      showOperationResult(result, '测试消息已发送，请检查设备', SAVE_RESULT_OPTIONS)
    } catch (error: unknown) {
      if (!channelsRequestGate.isActive()) return
      reportError(error, '发送通知测试消息失败，请检查渠道配置或查看服务日志')
    }
  })
}

const deleteChannel = async (channel: NotificationChannel) => {
  const channelId = channel.id
  if (!channelsRequestGate.isActive()) return
  await deletingPending.run(channelId, async () => {
    invalidateEditRequest()
    try {
      const result = await deleteNotificationChannel(http, channelId)
      if (!channelsRequestGate.isActive()) return
      showOperationResult(result, '删除成功', SAVE_RESULT_OPTIONS)
      void loadChannels()
    } catch (error: unknown) {
      if (!channelsRequestGate.isActive()) return
      reportError(error, '删除渠道失败')
    }
  })
}

const showRulesDialog = async (channel: NotificationChannel) => {
  if (!channelsRequestGate.isActive()) return
  invalidateEditRequest()
  currentChannel.value = channel
  rulesDialogVisible.value = true
  await loadRules(channel.id)
}

// 规则开关按行内 channel_id 提交，只能展示当前渠道的读取结果。
const loadRules = async (channelId: number) => {
  const requestId = rulesRequestGate.next()
  currentRules.value = []
  rulesLoadFailed.value = false
  rulesLoading.value = true
  try {
    const data = await fetchNotificationRules(http, channelId)
    if (!rulesRequestGate.isCurrent(requestId)) return
    currentRules.value = data.map((rule: NotificationRule): RuleWithStatus => ({
      ...rule,
      _updating: false,
    }))
  } catch (error: unknown) {
    if (rulesRequestGate.isCurrent(requestId)) {
      rulesLoadFailed.value = true
      reportError(error, '加载通知规则失败')
    }
  } finally {
    if (rulesRequestGate.isCurrent(requestId)) rulesLoading.value = false
  }
}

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
    rule.updated_at = Date.now()
    showOperationResult(result, '更新成功', SAVE_RESULT_OPTIONS)
  } catch (error: unknown) {
    if (!isCurrentRuleContext()) return
    rule.is_enabled = !rule.is_enabled
    reportError(error, '更新通知规则失败')
  } finally {
    if (isCurrentRuleContext()) {
      rule._updating = false
    }
  }
}

onMounted(() => {
  void loadChannels()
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

.channel-card.channel-disabled {
  opacity: 0.72;
}

.channel-card.channel-disabled .channel-type-badge {
  background: var(--qms-info-soft);
  color: var(--qms-text-muted);
}

.channel-card-header {
  width: 100%;
  display: flex;
  align-items: center;
  gap: 12px;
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

.card-tool-trigger {
  display: inline-flex;
}

.channel-form-toolbar {
  margin-bottom: 16px;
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
  user-select: none;
  touch-action: manipulation;
  text-align: left;
  font: inherit;
  color: inherit;
  transition:
    border-color var(--qms-duration-fast) var(--qms-ease-out),
    background-color var(--qms-duration-fast) var(--qms-ease-out);
  background: var(--qms-bg-surface);
}

@media (hover: hover) {
  .channel-type-card:hover {
    border-color: var(--qms-brand-border);
    background: var(--qms-bg-subtle);
  }
}

.channel-type-card:focus-visible {
  border-color: var(--qms-brand-border);
  background: var(--qms-bg-subtle);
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

  .channel-card-header {
    flex-wrap: wrap;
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
