<script setup lang="ts">
import { onMounted, onUnmounted, shallowRef, watch } from 'vue'
import { Refresh } from '@element-plus/icons-vue'
import { fetchBackupFiles, type BackupFile } from '@/api/backup'
import MiddleTruncateText from '@/components/common/MiddleTruncateText.vue'
import ResponsiveRecordTable from '@/components/records/ResponsiveRecordTable.vue'
import { useDeviceType } from '@/composables/useDeviceType'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import type { RecordAction, RecordActionPayload, RecordColumn } from '@/types/recordTable'
import { formatFileSize } from '@/utils/fileSizeUtils'
import { formatDateTime } from '@/utils/timeUtils'

const props = defineProps<{ disabled: boolean }>()
const emit = defineEmits<{ restore: [file: BackupFile] }>()
const http = useHttpClient()
const { isMobile } = useDeviceType()
const files = shallowRef<BackupFile[]>([])
const directory = shallowRef('')
const loading = shallowRef(false)
const loadError = shallowRef('')
let active = true
let loaded = false

const columns: RecordColumn<BackupFile>[] = [
  { key: 'file_name', label: '文件名', priority: 'primary', minWidth: 240 },
  { key: 'file_size', label: '文件大小', priority: 'primary', width: 120 },
  { key: 'modified_at', label: '修改时间', priority: 'primary', width: 180 },
]
const actions: RecordAction<BackupFile>[] = [
  {
    key: 'restore',
    label: '恢复',
    type: 'warning',
    disabled: () => props.disabled || loading.value,
  },
]
const getRowKey = (file: BackupFile) => file.file_name

const loadFiles = async () => {
  if (loading.value || props.disabled) return
  loading.value = true
  loadError.value = ''
  try {
    const result = await fetchBackupFiles(http)
    if (!active || props.disabled) return
    directory.value = result.directory
    files.value = result.files
    loaded = true
  } catch (error) {
    if (!active || props.disabled) return
    const parsed = parseHttpError(error, { fallbackMessage: '加载服务器备份文件失败' })
    if (parsed.shouldNotify) loadError.value = parsed.message
  } finally {
    if (active) loading.value = false
  }
}

const handleAction = ({ actionKey, row }: RecordActionPayload<BackupFile>) => {
  if (actionKey === 'restore' && !props.disabled && !loading.value) emit('restore', row)
}

watch(
  () => props.disabled,
  (disabled, previousDisabled) => {
    if (previousDisabled && !disabled && !loaded) {
      void loadFiles()
    }
  },
)

onMounted(loadFiles)
onUnmounted(() => {
  active = false
})
</script>

<template>
  <div class="backup-file-list">
    <div class="file-list-header qms-card-sm">
      <div class="file-list-toolbar">
        <span v-if="directory" class="backup-directory">
          备份目录：<el-tooltip
            :content="directory"
            placement="top"
            popper-class="qms-contained-tooltip"
            :popper-options="{ strategy: 'fixed' }"
          >
            <span class="qms-mono qms-path-truncate backup-directory-path"
              ><bdi dir="ltr">{{ directory }}</bdi></span
            >
          </el-tooltip>
        </span>
        <el-button
          size="small"
          class="backup-refresh-btn"
          :icon="Refresh"
          :loading="loading"
          :disabled="disabled"
          @click="loadFiles"
        >
          刷新文件列表
        </el-button>
      </div>
      <p class="file-list-notice">
        列表仅表示文件存在，每次恢复时会校验所选备份。上传或手动放入目录的文件不参与自动清理，需自行删除
      </p>
    </div>
    <el-alert
      v-if="loadError"
      :title="loadError"
      type="error"
      :closable="false"
      class="file-list-error"
    />
    <ResponsiveRecordTable
      :rows="files"
      :columns="columns"
      :actions="actions"
      :row-key="getRowKey"
      :loading="loading"
      :is-mobile="isMobile"
      :empty-text="loadError ? '文件列表暂不可用，请刷新重试' : '备份目录中暂无 ZIP 文件'"
      @action="handleAction"
    >
      <template #empty>
        <el-empty
          :description="loadError ? '文件列表暂不可用，请刷新重试' : '备份目录中暂无 ZIP 文件'"
          :image-size="56"
        >
          <el-button size="small" :icon="Refresh" :loading="loading" @click="loadFiles">
            刷新文件列表
          </el-button>
        </el-empty>
      </template>
      <template #cell-file_name="{ row }">
        <el-tooltip
          :content="row.file_name"
          placement="top"
          popper-class="qms-contained-tooltip"
          :popper-options="{ strategy: 'fixed' }"
        >
          <MiddleTruncateText class="qms-mono backup-file-name" :text="row.file_name" />
        </el-tooltip>
      </template>
      <template #cell-file_size="{ row }">
        <span class="qms-tabular">{{ formatFileSize(row.file_size) }}</span>
      </template>
      <template #cell-modified_at="{ row }">
        <span class="qms-tabular">{{ formatDateTime(row.modified_at) }}</span>
      </template>
    </ResponsiveRecordTable>
  </div>
</template>

<style scoped>
.backup-file-list {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.file-list-header {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 12px 16px;
}

.file-list-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px 12px;
}

.backup-directory {
  display: inline-flex;
  align-items: center;
  min-width: 0;
  max-width: 100%;
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary);
}

.backup-directory-path {
  display: inline-block;
  max-width: min(420px, 65vw);
  color: var(--qms-text-primary);
  font-size: var(--qms-font-size-caption, 12.5px);
}

.backup-refresh-btn {
  min-height: 32px;
}

.file-list-notice {
  margin: 0;
  font-size: var(--qms-font-size-caption, 12.5px);
  color: var(--qms-text-secondary);
  line-height: 1.55;
}

.file-list-error {
  margin: 0;
}

.backup-file-name {
  font-size: var(--qms-font-size-caption, 12.5px);
}

@media (max-width: 768px) {
  .file-list-header {
    padding: 10px 12px;
  }

  .backup-refresh-btn {
    min-height: 44px;
  }
}
</style>
