<template>
  <div class="main-content-container api-keys-container">
    <PageHeader>
      <template #actions>
        <div class="action-bar">
          <el-button type="primary" :icon="Plus" @click="openCreateDialog">
            生成 API Key
          </el-button>
          <el-button :icon="Refresh" @click="loadKeys()" :loading="loading"> 刷新 </el-button>
        </div>
      </template>
    </PageHeader>

    <el-alert type="info" :closable="false" show-icon class="api-keys-alert">
      <template #title>
        API Key 认证已启用，推荐在请求头中使用 X-API-Key，也可以在 URL 中追加 api_key 参数。
      </template>
      <p class="alert-tip">完整密钥仅在创建时显示一次，请妥善保存。</p>
    </el-alert>

    <section class="qms-card table-card">
      <el-table
        class="qms-table"
        :data="apiKeys"
        v-loading="loading"
        stripe
        style="width: 100%"
        empty-text="暂无 API Key"
      >
        <el-table-column prop="name" label="名称" min-width="80" />
        <el-table-column prop="key_prefix" label="API Key 前缀" width="160">
          <template #default="{ row }">
            <el-tag type="info" class="qms-mono">{{ row.key_prefix }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="is_active" label="状态" width="200">
          <template #default="{ row }">
            <el-switch
              :model-value="row.is_active"
              :loading="row._updating"
              :disabled="isRowDeleteBusy(row.id)"
              :aria-label="`启用 API Key ${row.name || row.key_prefix}`"
              active-text="启用"
              inactive-text="停用"
              @change="toggleStatus(row, Boolean($event))"
            />
          </template>
        </el-table-column>
        <el-table-column label="最后使用" min-width="200">
          <template #default="{ row }">
            <span class="qms-tabular">{{ formatDateSafe(row.last_used_at) }}</span>
          </template>
        </el-table-column>
        <el-table-column label="创建时间" min-width="200">
          <template #default="{ row }">
            <span class="qms-tabular">{{ formatDateSafe(row.created_at) }}</span>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="140" :fixed="isMobile ? false : 'right'">
          <template #default="{ row }">
            <el-button
              type="danger"
              size="small"
              :icon="Delete"
              :loading="isRowDeleting(row.id)"
              :disabled="isRowDeleteBusy(row.id)"
              @click="confirmDelete(row)"
            >
              删除
            </el-button>
          </template>
        </el-table-column>
      </el-table>
    </section>
  </div>

  <el-dialog
    v-model="createDialogVisible"
    title="生成 API Key"
    :width="isMobile ? '90%' : '480px'"
    :close-on-click-modal="false"
  >
    <el-form :model="createForm" :label-position="isMobile ? 'top' : 'left'" label-width="100px">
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
      <el-button @click="createDialogVisible = false">取消</el-button>
      <el-button type="primary" :loading="creating" @click="createKey"> 生成 </el-button>
    </template>
  </el-dialog>

  <el-dialog
    v-model="createdKeyDialogVisible"
    title="请立即保存新密钥"
    :width="isMobile ? '90%' : '520px'"
    :close-on-click-modal="false"
    :close-on-press-escape="false"
  >
    <el-alert type="warning" show-icon :closable="false" class="created-warning">
      <template #title> 只会显示一次，关闭后无法再次查看完整密钥。 </template>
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
            aria-label="新生成的 API Key"
            class="qms-mono"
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
        <span>前缀：{{ createdKey.key_prefix }}</span>
        <span>创建时间：{{ formatDateTime(createdKey.created_at) }}</span>
      </div>
    </div>

    <template #footer>
      <el-button type="primary" @click="createdKeyDialogVisible = false"> 我已妥善保存 </el-button>
    </template>
  </el-dialog>
</template>

<script setup lang="ts">
import { onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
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
import { showOperationResult } from '@/utils/operationFeedback'
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'
import { formatDateTime } from '@/utils/timeUtils'
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import PageHeader from '@/components/common/PageHeader.vue'
import CopyTextButton from '@/components/common/CopyTextButton.vue'

type ApiKeyItem = ApiKey & { _updating?: boolean }

const http = useHttpClient()
const apiKeys = ref<ApiKeyItem[]>([])
const loading = ref(false)
const createDialogVisible = ref(false)
const createdKeyDialogVisible = ref(false)
const createForm = reactive({ name: '' })
const creating = ref(false)
const createdKey = ref<CreatedApiKey | null>(null)
const confirmingDeleteIds = ref(new Set<number>())
const deletingIds = ref(new Set<number>())
const { isMobile } = useDeviceType()
let mounted = true
const keysRequestGate = createActiveRequestGate(() => mounted)

const isRowDeleting = (id: number) => deletingIds.value.has(id)
const isRowDeleteBusy = (id: number) =>
  deletingIds.value.has(id) || confirmingDeleteIds.value.has(id)

onBeforeUnmount(() => {
  mounted = false
  keysRequestGate.invalidate()
})

const formatDateSafe = (value?: number | null) => {
  return formatDateTime(value || 0)
}

const loadKeys = async (refreshAfterSuccess = false) => {
  const requestId = keysRequestGate.next()
  loading.value = true
  try {
    const items = await fetchApiKeys(http)
    if (!keysRequestGate.isCurrent(requestId)) return
    apiKeys.value = items.map((item) => ({ ...item, _updating: false }))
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
  createForm.name = ''
  createDialogVisible.value = true
}

const createKey = async () => {
  if (!createForm.name.trim()) {
    ElMessage.warning('请输入 API Key 名称')
    return
  }
  try {
    creating.value = true
    const result = await createApiKey(http, createForm.name.trim())
    createdKey.value = result.data
    createDialogVisible.value = false
    createdKeyDialogVisible.value = true
    showOperationResult(result, 'API Key 创建成功')
    await loadKeys(true)
  } catch (error) {
    notifyHttpError(error, '创建 API Key 失败', {
      fallbackMessage: '创建 API Key 失败',
      publicMessages: apiKeyPublicMessages,
    })
  } finally {
    creating.value = false
  }
}

const toggleStatus = async (row: ApiKeyItem, isActive: boolean) => {
  if (row._updating || isRowDeleteBusy(row.id)) return
  const original = row.is_active
  row.is_active = isActive
  row._updating = true
  try {
    const result = await updateApiKeyStatus(http, row.id, isActive)
    showOperationResult(result, isActive ? '已启用' : '已禁用')
    // 刷新时间等可能变化；回读失败不撤销已经成功的状态更新。
    await loadKeys(true)
  } catch (error) {
    row.is_active = original
    notifyHttpError(error, '更新 API Key 状态失败', {
      fallbackMessage: '更新 API Key 状态失败',
      publicMessages: apiKeyPublicMessages,
    })
  } finally {
    row._updating = false
  }
}

const confirmDelete = async (row: ApiKey) => {
  if (isRowDeleteBusy(row.id)) return
  confirmingDeleteIds.value.add(row.id)
  try {
    await ElMessageBox.confirm(
      `确认删除“${row.name}”（前缀 ${row.key_prefix}）吗？删除后无法恢复。`,
      '删除确认',
      {
        type: 'warning',
        confirmButtonText: '删除',
        cancelButtonText: '取消',
      },
    )

    confirmingDeleteIds.value.delete(row.id)
    deletingIds.value.add(row.id)

    const result = await deleteApiKey(http, row.id)
    if (!mounted) return
    showOperationResult(result, '删除成功')
    await loadKeys(true)
  } catch (error) {
    if (mounted && !isMessageBoxCancelError(error)) {
      notifyHttpError(error, '删除 API Key 失败', {
        fallbackMessage: '删除 API Key 失败',
        publicMessages: apiKeyPublicMessages,
      })
    }
  } finally {
    confirmingDeleteIds.value.delete(row.id)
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

.action-bar :deep(.el-button + .el-button) {
  margin-left: 0;
}

.alert-tip {
  margin: 4px 0 0;
  color: var(--qms-text-secondary);
  font-size: 13px;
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
}

.key-meta {
  display: flex;
  gap: 16px;
  flex-wrap: wrap;
  color: var(--qms-text-secondary);
  font-size: 13px;
  font-variant-numeric: tabular-nums;
}
</style>
