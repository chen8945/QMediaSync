<template>
  <div class="main-content-container api-keys-container">
    <PanelHeaderWrapper
      :embedded="embedded"
      title="API Key"
      description="管理供外部客户端或脚本调用的接口访问密钥"
    >
      <template #actions>
        <div class="action-bar qms-btn-stack-reset">
          <el-button
            :size="isMobile ? 'small' : 'default'"
            :icon="Refresh"
            :loading="loading"
            @click="loadKeys()"
          >
            刷新
          </el-button>
          <el-button
            type="primary"
            :size="isMobile ? 'small' : 'default'"
            :icon="Plus"
            @click="openCreateDialog"
          >
            生成 API Key
          </el-button>
        </div>
      </template>
    </PanelHeaderWrapper>

    <el-alert type="info" :closable="false" show-icon class="api-keys-alert">
      <template #title>
        API Key 认证已启用，推荐在请求头中使用 X-API-Key，也可以在 URL 中追加 api_key 参数
      </template>
      <p class="alert-tip">完整密钥仅在创建时显示一次，请妥善保存</p>
    </el-alert>

    <section class="qms-card table-card">
      <el-table
        class="qms-table"
        :data="apiKeys"
        v-loading="loading"
        stripe
        :show-header="!isMobile"
        style="width: 100%"
        empty-text="暂无 API Key"
      >
        <template v-if="!isMobile">
          <el-table-column prop="name" label="名称" min-width="120" />
          <el-table-column prop="key_prefix" label="API Key 前缀" width="150">
            <template #default="{ row, $index }">
              <el-tag v-if="$index >= 0" type="info" class="qms-mono">{{ row.key_prefix }}</el-tag>
            </template>
          </el-table-column>
          <el-table-column prop="is_active" label="状态" width="128">
            <template #default="{ row, $index }">
              <el-switch
                v-if="$index >= 0"
                :model-value="row.is_active"
                :loading="isRowUpdating(row.id)"
                :disabled="isRowDeleting(row.id)"
                :aria-label="`启用 API Key ${row.name || row.key_prefix}`"
                active-text="启用"
                inactive-text="停用"
                @change="toggleStatus(row, Boolean($event))"
              />
            </template>
          </el-table-column>
          <el-table-column label="最后使用" min-width="168">
            <template #default="{ row, $index }">
              <span v-if="$index >= 0" class="qms-tabular">{{
                formatUnixDateTime(row.last_used_at)
              }}</span>
            </template>
          </el-table-column>
          <el-table-column label="创建时间" min-width="168">
            <template #default="{ row, $index }">
              <span v-if="$index >= 0" class="qms-tabular">{{
                formatUnixDateTime(row.created_at)
              }}</span>
            </template>
          </el-table-column>
        </template>
        <el-table-column v-else label="API Key" min-width="0" class-name="api-key-mobile-column">
          <template #default="{ row, $index }">
            <div v-if="$index >= 0" class="api-key-mobile-row">
              <div class="api-key-mobile-row__head">
                <div class="api-key-mobile-row__identity">
                  <span v-if="row.name" class="api-key-mobile-row__name">{{ row.name }}</span>
                  <el-tag type="info" size="small" class="qms-mono">{{ row.key_prefix }}</el-tag>
                </div>
                <el-switch
                  :model-value="row.is_active"
                  :loading="isRowUpdating(row.id)"
                  :disabled="isRowDeleting(row.id)"
                  :aria-label="`启用 API Key ${row.name || row.key_prefix}`"
                  size="small"
                  @change="toggleStatus(row, Boolean($event))"
                />
              </div>
              <div class="api-key-mobile-row__meta qms-tabular">
                <span>最后使用：{{ formatUnixDateTime(row.last_used_at) }}</span>
                <span>创建：{{ formatUnixDateTime(row.created_at) }}</span>
              </div>
            </div>
          </template>
        </el-table-column>
        <el-table-column
          label="操作"
          :width="isMobile ? 72 : 104"
          :fixed="isMobile ? false : 'right'"
          :align="isMobile ? 'right' : 'left'"
        >
          <template #default="{ row, $index }">
            <InlineConfirmPopover
              v-if="$index >= 0"
              :title="`确认删除“${row.name}”吗？`"
              :description="`前缀 ${row.key_prefix}，删除后无法恢复`"
              confirm-text="删除"
              confirm-type="danger"
              :placement="isMobile ? 'top-end' : 'left'"
              :disabled="isRowDeleting(row.id)"
              :loading="isRowDeleting(row.id)"
              @confirm="deleteKey(row)"
            >
              <template #reference>
                <el-button
                  class="api-key-row-delete-btn"
                  type="danger"
                  size="small"
                  link
                  :icon="Delete"
                  :loading="isRowDeleting(row.id)"
                  :disabled="isRowDeleting(row.id)"
                >
                  删除
                </el-button>
              </template>
            </InlineConfirmPopover>
          </template>
        </el-table-column>
        <template #empty>
          <el-empty description="暂无 API Key" :image-size="72">
            <el-button type="primary" size="small" :icon="Plus" @click="openCreateDialog">
              生成 API Key
            </el-button>
          </el-empty>
        </template>
      </el-table>
    </section>

    <el-dialog
      v-model="createDialogVisible"
      title="生成 API Key"
      width="var(--qms-dialog-width-sm)"
      :close-on-click-modal="false"
      :close-on-press-escape="!creating"
      :show-close="!creating"
      :before-close="handleCreateDialogBeforeClose"
    >
      <el-form
        :model="createForm"
        :label-position="isMobile ? 'top' : 'left'"
        :label-width="isMobile ? 'auto' : '100px'"
        @submit.prevent="createKey"
      >
        <el-form-item label="名称" required>
          <el-input
            v-model="createForm.name"
            placeholder="用于区分用途的名称，例如：CI 脚本"
            maxlength="60"
            show-word-limit
          />
        </el-form-item>
      </el-form>

      <template #footer>
        <el-button :disabled="creating" @click="closeCreateDialog">取消</el-button>
        <el-button type="primary" :loading="creating" :disabled="creating" @click="createKey">
          生成
        </el-button>
      </template>
    </el-dialog>

    <el-dialog
      v-model="createdKeyDialogVisible"
      title="请立即保存新密钥"
      width="var(--qms-dialog-width-md)"
      :close-on-click-modal="false"
      :close-on-press-escape="false"
      :show-close="false"
      @closed="createdKey = null"
    >
      <el-alert type="warning" show-icon :closable="false" class="created-warning">
        <template #title> 只会显示一次，关闭后无法再次查看完整密钥 </template>
        <p class="alert-tip">
          推荐：X-API-Key: YOUR_API_KEY；兼容：/api/user/info?api_key=YOUR_API_KEY
        </p>
      </el-alert>

      <div class="created-key-box" v-if="createdKey">
        <div class="key-row">
          <span class="key-label">完整密钥</span>
          <div class="key-value">
            <el-input
              v-model="createdKey.key"
              readonly
              autocomplete="off"
              :spellcheck="false"
              aria-label="新生成的 API Key"
              class="qms-mono key-value-input"
            />
            <CopyTextButton
              :text="createdKey.key"
              icon-only
              type="default"
              :link="false"
              size="default"
              aria-label="复制 API Key"
            />
          </div>
        </div>
        <div class="key-meta">
          <span>名称：{{ createdKey.name }}</span>
          <span
            >前缀：<span class="qms-mono">{{ createdKey.key_prefix }}</span></span
          >
          <span class="qms-tabular">创建时间：{{ formatUnixDateTime(createdKey.created_at) }}</span>
        </div>
      </div>

      <template #footer>
        <el-button type="primary" @click="createdKeyDialogVisible = false">
          我已妥善保存
        </el-button>
      </template>
    </el-dialog>
  </div>
</template>

<script setup lang="ts">
import { defineComponent, h, onMounted, reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { Plus, Refresh, Delete } from '@element-plus/icons-vue'
import { useHttpClient } from '@/http/client'
import {
  apiKeyPublicMessages,
  createApiKey,
  deleteApiKey,
  fetchApiKeys,
  updateApiKeyStatus,
  type ApiKey,
  type CreatedApiKey,
} from '@/api/apiKeys'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { createErrorReporter, showOperationResult } from '@/utils/operationFeedback'
import { formatUnixDateTime } from '@/utils/timeUtils'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import CopyTextButton from '@/components/common/CopyTextButton.vue'

const PanelHeaderWrapper = defineComponent({
  name: 'ApiKeysPanelHeaderWrapper',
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
const apiKeys = ref<ApiKey[]>([])
const loading = ref(false)
const createDialogVisible = ref(false)
const createdKeyDialogVisible = ref(false)
const createForm = reactive({ name: '' })
const creating = ref(false)
const createdKey = ref<CreatedApiKey | null>(null)
const updatingIds = ref(new Set<number>())
const deletingIds = ref(new Set<number>())
const { isMobile } = useDeviceType()
const keysRequestGate = useActiveRequestGate()
const createSubmitGate = useActiveRequestGate({ isActive: () => createDialogVisible.value })
const reportError = createErrorReporter(apiKeyPublicMessages)
const { handleBeforeClose: handleCreateDialogBeforeClose, createCancelHandler } =
  useDialogSubmitGuard(creating)
const closeCreateDialog = createCancelHandler(() => {
  createDialogVisible.value = false
})

const invalidateCreateSubmit = () => {
  createSubmitGate.invalidate()
  creating.value = false
}

const isRowUpdating = (id: number) => updatingIds.value.has(id)
const isRowDeleting = (id: number) => deletingIds.value.has(id)

watch(
  createDialogVisible,
  (visible) => {
    if (!visible) invalidateCreateSubmit()
  },
  { flush: 'sync' },
)

const loadKeys = async (refreshAfterSuccess = false) => {
  if (!keysRequestGate.isActive()) return
  const requestId = keysRequestGate.next()
  loading.value = true
  try {
    const items = await fetchApiKeys(http)
    if (!keysRequestGate.isCurrent(requestId)) return
    apiKeys.value = items
  } catch (error) {
    if (!keysRequestGate.isCurrent(requestId)) return
    const messagePrefix = refreshAfterSuccess ? '操作已成功，但刷新 API Key 列表失败' : undefined
    notifyHttpError(error, '加载 API Key 列表失败', {
      fallbackMessage: messagePrefix ?? '加载 API Key 列表失败',
      publicMessages: apiKeyPublicMessages,
      messagePrefix,
    })
  } finally {
    if (keysRequestGate.isCurrent(requestId)) {
      loading.value = false
    }
  }
}

const openCreateDialog = () => {
  invalidateCreateSubmit()
  createForm.name = ''
  createDialogVisible.value = true
}

const createKey = async () => {
  if (creating.value) return
  const name = createForm.name.trim()
  if (!name) {
    ElMessage.warning('请输入 API Key 名称')
    return
  }
  const requestId = createSubmitGate.next()
  try {
    creating.value = true
    const result = await createApiKey(http, name)
    if (!createSubmitGate.isCurrent(requestId)) return
    creating.value = false
    createdKey.value = result.data
    createDialogVisible.value = false
    createdKeyDialogVisible.value = true
    showOperationResult(result, 'API Key 创建成功')
    await loadKeys(true)
  } catch (error) {
    if (!createSubmitGate.isCurrent(requestId)) return
    reportError(error, '创建 API Key 失败')
  } finally {
    if (createSubmitGate.isCurrent(requestId)) {
      creating.value = false
    }
  }
}

const toggleStatus = async (row: ApiKey, isActive: boolean) => {
  const rowId = row.id
  if (!keysRequestGate.isActive() || isRowUpdating(rowId) || isRowDeleting(rowId)) return
  const original = row.is_active
  row.is_active = isActive
  updatingIds.value.add(rowId)
  try {
    const result = await updateApiKeyStatus(http, rowId, isActive)
    if (!keysRequestGate.isActive()) return
    showOperationResult(result, isActive ? '已启用' : '已禁用')
    // 刷新时间等可能变化；回读失败不撤销已经成功的状态更新。
    await loadKeys(true)
  } catch (error) {
    if (!keysRequestGate.isActive()) return
    const currentRow = apiKeys.value.find((item) => item.id === rowId)
    if (currentRow) {
      currentRow.is_active = original
    }
    reportError(error, '更新 API Key 状态失败')
  } finally {
    updatingIds.value.delete(rowId)
  }
}

const deleteKey = async (row: ApiKey) => {
  if (isRowDeleting(row.id)) return
  deletingIds.value.add(row.id)
  try {
    const result = await deleteApiKey(http, row.id)
    if (!keysRequestGate.isActive()) return
    showOperationResult(result, '删除成功')
    await loadKeys(true)
  } catch (error) {
    if (keysRequestGate.isActive()) {
      reportError(error, '删除 API Key 失败')
    }
  } finally {
    deletingIds.value.delete(row.id)
  }
}

onMounted(() => {
  loadKeys()
})
</script>

<style scoped>
.api-keys-container {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.api-keys-container :deep(.qms-page-header) {
  margin-bottom: 0;
}

.api-keys-alert {
  border-radius: var(--qms-radius-inner);
}

.table-card {
  overflow: hidden;
}

.action-bar {
  display: flex;
  gap: 10px;
  flex-wrap: wrap;
}

.alert-tip {
  margin: 4px 0 0;
  color: var(--qms-text-secondary);
  font-size: var(--qms-font-size-sub, 13px);
  overflow-wrap: anywhere;
  word-break: break-word;
}

.api-key-mobile-row {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
  padding: 2px 0;
}

.api-key-mobile-row__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  min-width: 0;
}

.api-key-mobile-row__identity {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  min-width: 0;
  flex: 1 1 auto;
}

.api-key-mobile-row__name {
  font-size: var(--qms-font-size-body, 13.5px);
  font-weight: 600;
  color: var(--qms-text-primary);
  overflow-wrap: anywhere;
  word-break: break-word;
}

.api-key-mobile-row__meta {
  display: flex;
  flex-wrap: wrap;
  gap: 2px 12px;
  font-size: var(--qms-font-size-micro, 11.5px);
  line-height: 1.45;
  color: var(--qms-text-secondary);
}

.created-warning {
  margin-bottom: 12px;
  border-radius: var(--qms-radius-control);
}

.created-key-box {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.key-row {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.key-label {
  font-weight: 600;
  color: var(--qms-text-primary);
}

.key-value {
  display: flex;
  gap: 10px;
  align-items: center;
  min-width: 0;
}

.key-value-input {
  flex: 1 1 auto;
  min-width: 0;
}

.api-key-row-delete-btn {
  min-height: 32px;
}

@media (pointer: coarse) {
  .api-key-row-delete-btn {
    min-height: 44px;
  }
}

.key-meta {
  display: flex;
  gap: 16px;
  flex-wrap: wrap;
  color: var(--qms-text-secondary);
  font-size: var(--qms-font-size-sub, 13px);
  font-variant-numeric: tabular-nums;
}

.api-keys-container :deep(.embedded-panel-header) {
  margin-bottom: 10px;
}

@media (max-width: 768px) {
  .api-keys-container {
    gap: 12px;
  }

  .action-bar {
    gap: 8px;
  }
}
</style>
