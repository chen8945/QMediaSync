<template>
  <div class="backup-restore-container">
    <PageHeader />

    <div class="restore-notices">
      <el-alert
        title="警告：数据库恢复操作将覆盖当前业务数据，本实例的备份历史保留，请谨慎操作！"
        description="提示：恢复结束后服务保持暂停，需重启应用服务后重新登录；支持的运行方式可在结果弹窗中点击“重启服务”。"
        type="error"
        show-icon
        :closable="false"
      />

      <ul class="qms-grouped-list restore-tips-list">
        <li class="qms-grouped-row restore-tips-row">
          <span class="restore-tips-text">
            重要提示：当前备份与恢复功能仍在完善，建议同时使用外部方式备份重要数据；后续将持续完善。
          </span>
        </li>
        <li class="qms-grouped-row restore-tips-row">
          <span class="restore-tips-text">
            恢复说明：仅支持不超过 1 GB 的
            <code class="qms-mono">.zip</code> 备份。迁移时请一并保留原
            <code class="qms-mono">config/</code>（尤其是
            <code class="qms-mono">encryption.key</code>），否则两步验证密钥将无法使用。
          </span>
        </li>
      </ul>
    </div>

    <div class="restore-source-bar">
      <el-segmented
        v-model="activeSource"
        :options="restoreSourceOptions"
        :disabled="restoreDisabled"
        :size="isMobile ? 'small' : 'default'"
        aria-label="选择备份来源"
      />
    </div>

    <BackupFileList
      v-if="activeSource === 'server'"
      :disabled="restoreDisabled"
      @restore="restoreServerFile"
    />

    <section v-else class="qms-card restore-upload-card">
      <p class="upload-retention-note">
        上传校验通过后，文件将保存到服务器备份目录。后续数据库恢复成功或失败都会保留，可在“本地备份”中再次选择，无需重复上传。
      </p>
      <el-upload
        ref="uploadRef"
        action="#"
        :auto-upload="false"
        :limit="1"
        accept=".zip"
        :show-file-list="false"
        :on-change="handleFileChange"
        :on-remove="handleFileRemove"
        :on-exceed="handleExceed"
        :disabled="restoreStarting || backupStore.isRunning || backupStore.restartRequired"
        drag
      >
        <el-icon class="el-icon--upload"><UploadFilled /></el-icon>
        <div class="el-upload__text">将备份文件拖到此处，或<em>点击选择文件</em></div>
        <template #tip>
          <div class="el-upload__tip">只支持 .zip 文件，且不超过 1 GB</div>
        </template>
      </el-upload>

      <div class="action-buttons">
        <el-button
          type="warning"
          :size="isMobile ? 'small' : 'default'"
          :icon="CircleCheck"
          :loading="restoreStarting"
          :disabled="!selectedFile || backupStore.isRunning || backupStore.restartRequired"
          @click="startRestore()"
        >
          开始恢复
        </el-button>
        <el-button
          :size="isMobile ? 'small' : 'default'"
          :disabled="
            !selectedFile || restoreStarting || backupStore.isRunning || backupStore.restartRequired
          "
          @click="clearFile"
        >
          清除
        </el-button>
      </div>

      <div v-if="selectedFile" class="file-info qms-detail-card">
        <el-descriptions
          class="file-info-descriptions"
          :column="isMobile ? 1 : 2"
          direction="vertical"
          size="small"
        >
          <el-descriptions-item label="文件名">
            <span class="qms-mono file-info__value--long">{{ selectedFile.name }}</span>
          </el-descriptions-item>
          <el-descriptions-item label="文件大小">
            <span class="qms-tabular">{{ formatFileSize(selectedFile.size) }}</span>
          </el-descriptions-item>
          <el-descriptions-item label="文件类型"> ZIP 压缩 </el-descriptions-item>
          <el-descriptions-item label="最后修改">
            <span class="qms-tabular">{{ formatDateTime(selectedFile.lastModified / 1000) }}</span>
          </el-descriptions-item>
        </el-descriptions>
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, useTemplateRef } from 'vue'
import { UploadFilled, CircleCheck } from '@element-plus/icons-vue'
import { ElMessage, type UploadFile, type UploadInstance } from 'element-plus'
import { useHttpClient } from '@/http/client'
import * as backupAPI from '@/api/backup'
import { confirmDatabaseRestore } from '@/components/backup/backupRestoreConfirm'
import { notifyHttpError } from '@/utils/httpErrorNotification'
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'
import { showOperationResult } from '@/utils/operationFeedback'
import { useBackupStore } from '@/stores/backup'
import { formatFileSize } from '@/utils/fileSizeUtils'
import { formatDateTime } from '@/utils/timeUtils'
import { useDeviceType } from '@/composables/useDeviceType'
import PageHeader from '@/components/common/PageHeader.vue'
import BackupFileList from '@/components/backup/BackupFileList.vue'

const http = useHttpClient()
const backupStore = useBackupStore()
const { isMobile } = useDeviceType()

const uploadRef = useTemplateRef<UploadInstance>('uploadRef')
const selectedFile = ref<File | null>(null)
const restoreStarting = ref(false)
const activeSource = shallowRef<'server' | 'upload'>('server')
const restoreSourceOptions = [
  { label: '本地备份', value: 'server' },
  { label: '上传备份', value: 'upload' },
]
const restoreDisabled = computed(
  () => restoreStarting.value || backupStore.isRunning || backupStore.restartRequired,
)
let mounted = true

onBeforeUnmount(() => {
  mounted = false
})

const handleFileChange = (uploadFile: UploadFile) => {
  const file = uploadFile.raw
  if (!file) {
    return
  }

  const isValidFormat = file.name.toLowerCase().endsWith('.zip')

  if (!isValidFormat) {
    ElMessage.error('只支持 .zip 格式的文件')
    uploadRef.value?.clearFiles()
    return
  }

  const maxSize = 1073741824
  if (file.size > maxSize) {
    ElMessage.error('文件大小不能超过 1 GB')
    uploadRef.value?.clearFiles()
    return
  }

  selectedFile.value = file
  ElMessage.success('文件已选择')
}

const handleExceed = (files: File[]) => {
  if (files.length > 0) {
    ElMessage.warning('每次只能上传一个备份文件')
  }
}

const resetSelectedFile = () => {
  selectedFile.value = null
  uploadRef.value?.clearFiles()
}

const handleFileRemove = () => {
  resetSelectedFile()
}

const clearFile = () => {
  resetSelectedFile()
  ElMessage.info('已清除选择的文件')
}

const restoreServerFile = (file: backupAPI.BackupFile) => startRestore(file)

const startRestore = async (serverFile?: backupAPI.BackupFile) => {
  if (!mounted) return
  const uploadFile = selectedFile.value
  if (restoreDisabled.value || (!serverFile && !uploadFile)) return
  restoreStarting.value = true

  try {
    await confirmDatabaseRestore({
      title: '危险操作确认',
      confirmButtonClass: 'el-button--danger',
    })
    if (!mounted) return

    const result = serverFile
      ? await backupAPI.restoreBackup(http, { file_name: serverFile.file_name })
      : await backupAPI.uploadAndRestoreBackup(http, uploadFile!)
    backupStore.startProgressPolling('restore', http, result.data?.restore_receipt)
    if (!mounted) return
    showOperationResult(result, '恢复任务已启动', { includeFallbackWithWarnings: false })
    if (!serverFile) clearFile()
  } catch (error: unknown) {
    if (!mounted || isMessageBoxCancelError(error)) return
    notifyHttpError(error, '启动恢复任务失败', {
      fallbackMessage: '启动恢复任务失败',
      publicMessages: backupAPI.backupPublicMessages,
    })
  } finally {
    if (mounted) {
      restoreStarting.value = false
    }
  }
}
</script>

<style scoped>
.restore-notices {
  display: flex;
  flex-direction: column;
  gap: 10px;
  margin-bottom: 16px;
}

.restore-tips-list {
  margin: 0;
  padding: 0;
  list-style: none;
  border: 1px solid var(--qms-border-subtle);
}

.restore-tips-row {
  justify-content: flex-start;
  line-height: 1.55;
  color: var(--qms-text-secondary);
  font-size: var(--qms-font-size-caption, 12.5px);
}

.restore-tips-text {
  min-width: 0;
  overflow-wrap: anywhere;
}

.restore-tips-text code {
  padding: 1px 5px;
  border-radius: 5px;
  background: var(--qms-code-bg);
  color: var(--qms-text-primary);
  font-size: 12px;
}

.restore-source-bar {
  margin-bottom: 14px;
}

.restore-upload-card {
  padding: 20px 24px 24px;
}

.action-buttons {
  margin-top: 18px;
  display: flex;
  gap: 10px;
}

.action-buttons :deep(.el-button + .el-button) {
  margin-left: 0;
}

.file-info {
  margin-top: 18px;
  min-width: 0;
}

.file-info-descriptions :deep(.el-descriptions__body) {
  background: transparent;
}

.file-info-descriptions :deep(.el-descriptions__table) {
  width: 100%;
  table-layout: fixed;
  border-collapse: separate;
  border-spacing: 0;
}

.file-info-descriptions
  :deep(
    .el-descriptions__body .el-descriptions__table .el-descriptions__label.el-descriptions__cell
  ) {
  padding: 6px 12px 2px 0;
  border: 0;
  background: transparent;
  color: var(--qms-text-secondary);
  font-size: var(--qms-font-size-micro, 12px);
  font-weight: 400;
}

.file-info-descriptions
  :deep(
    .el-descriptions__body .el-descriptions__table .el-descriptions__content.el-descriptions__cell
  ) {
  padding: 0 12px 10px 0;
  border: 0;
  background: transparent;
  color: var(--qms-text-primary);
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 500;
  overflow-wrap: anywhere;
  word-break: break-word;
}

.file-info__value--long {
  word-break: break-all;
}

.upload-retention-note {
  margin: 0 0 14px;
  font-size: var(--qms-font-size-sub, 13px);
  line-height: 1.55;
  color: var(--qms-text-secondary);
}

:deep(.el-upload-dragger) {
  padding: 36px 24px;
  border-radius: var(--qms-radius-inner);
  background: var(--qms-bg-grouped);
  border-color: var(--qms-border-default);
}

@media (max-width: 768px) {
  .restore-upload-card {
    padding: 14px 16px;
  }

  :deep(.el-upload-dragger) {
    padding: 20px 16px;
  }

  .action-buttons {
    flex-wrap: wrap;
    gap: 8px;
  }

  .action-buttons .el-button {
    flex: 1 1 0;
  }

  .file-info-descriptions
    :deep(
      .el-descriptions__body .el-descriptions__table .el-descriptions__label.el-descriptions__cell
    ),
  .file-info-descriptions
    :deep(
      .el-descriptions__body .el-descriptions__table .el-descriptions__content.el-descriptions__cell
    ) {
    padding-right: 0;
  }
}
</style>
