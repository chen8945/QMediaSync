<script setup lang="ts">
import { Delete, Plus } from '@element-plus/icons-vue'
import type {
  DirectoryUploadOverwriteMode,
  DirectoryUploadWatchMode,
} from '@/types/directoryUpload'

export interface DirectoryUploadRuleForm {
  clientId: number
  id: number
  autoCreated?: boolean
  enabled: boolean
  monitor_path: string
  remote_root_path: string
  remote_root_id: string
  recursive: boolean
  watch_mode: DirectoryUploadWatchMode
  upload_metadata: boolean
  startup_scan_enabled: boolean
  processed_cache_ttl_seconds: number
  delete_source_after_success: boolean
  overwrite_mode: DirectoryUploadOverwriteMode
  ignore_patterns: string[]
}

export type DirectoryUploadRuleField =
  | 'id'
  | 'monitor_path'
  | 'remote_root_path'
  | 'remote_root_id'
  | 'watch_mode'
  | 'overwrite_mode'
  | 'rules'

export type DirectoryUploadRuleFieldErrors = Partial<Record<DirectoryUploadRuleField, string>>

const props = withDefaults(
  defineProps<{
    enabled: boolean
    rules: DirectoryUploadRuleForm[]
    ruleFieldErrors: Record<number, DirectoryUploadRuleFieldErrors>
    disabled?: boolean
    isMobile?: boolean
  }>(),
  {
    disabled: false,
    isMobile: false,
  },
)

const emit = defineEmits<{
  toggleEnabled: [value: boolean | string | number]
  addRule: []
  removeRule: [clientId: number]
  updateRule: [clientId: number, patch: Partial<DirectoryUploadRuleForm>]
  selectMonitor: [clientId: number]
  selectRemote: [clientId: number]
}>()

const getRuleFieldError = (
  rule: DirectoryUploadRuleForm,
  field: DirectoryUploadRuleField,
): string => props.ruleFieldErrors[rule.clientId]?.[field] || ''

const getRuleGeneralError = (rule: DirectoryUploadRuleForm): string =>
  props.ruleFieldErrors[rule.clientId]?.rules || props.ruleFieldErrors[rule.clientId]?.id || ''
</script>

<template>
  <div class="form-section-title">目录监控上传</div>
  <el-form-item label="目录监控上传">
    <el-switch
      :model-value="enabled"
      :active-value="true"
      :inactive-value="false"
      :disabled="disabled"
      @change="emit('toggleEnabled', $event)"
    />
    <div class="form-tip">开启后会监控本地目录，将新视频上传到当前 115 同步目录下</div>
  </el-form-item>

  <div v-if="enabled" class="directory-upload-rules" :class="{ 'is-mobile': isMobile }">
    <div v-for="(rule, index) in rules" :key="rule.clientId" class="directory-upload-rule">
      <div class="directory-upload-rule__header">
        <span class="directory-upload-rule__title">监控目录 {{ index + 1 }}</span>
        <div class="directory-upload-rule__actions">
          <el-switch
            :model-value="rule.enabled"
            :active-value="true"
            :inactive-value="false"
            :disabled="disabled"
            :aria-label="`启用监控目录 ${index + 1}`"
            @update:model-value="emit('updateRule', rule.clientId, { enabled: Boolean($event) })"
          />
          <el-button
            type="danger"
            plain
            :icon="Delete"
            :disabled="disabled"
            @click="emit('removeRule', rule.clientId)"
          >
            删除
          </el-button>
        </div>
      </div>

      <el-alert
        v-if="getRuleGeneralError(rule)"
        :title="getRuleGeneralError(rule)"
        type="error"
        show-icon
        :closable="false"
        class="directory-upload-rule__error"
      />

      <el-form-item
        :label="`监控目录 ${index + 1}`"
        :error="getRuleFieldError(rule, 'monitor_path')"
      >
        <div class="pan-dir-input">
          <el-input
            :model-value="rule.monitor_path"
            placeholder="请选择需要监控上传的本地目录"
            :disabled="disabled || !rule.enabled"
            readonly
          />
          <el-button
            type="primary"
            :disabled="disabled || !rule.enabled"
            @click="emit('selectMonitor', rule.clientId)"
          >
            选择目录
          </el-button>
        </div>
        <div class="form-tip">不要选择 STRM 存放目录，避免生成的 STRM 被再次上传</div>
      </el-form-item>

      <el-form-item
        :label="`目标目录 ${index + 1}`"
        :error="getRuleFieldError(rule, 'remote_root_path')"
      >
        <div class="pan-dir-input">
          <el-input
            :model-value="rule.remote_root_path"
            placeholder="请选择要保存到 115 网盘的目录"
            :disabled="disabled || !rule.enabled"
            readonly
          />
          <el-button
            type="primary"
            :disabled="disabled || !rule.enabled"
            @click="emit('selectRemote', rule.clientId)"
          >
            选择目录
          </el-button>
        </div>
        <div class="form-help">
          <p>
            例如当前同步目录的远端路径是 <code>/电影</code>，这里可以选 <code>/电影/新片</code>。
          </p>
          <p>不要选 <code>/电视剧</code> 这类不在当前同步目录里的位置。</p>
        </div>
        <div v-if="getRuleFieldError(rule, 'remote_root_id')" class="form-tip form-error">
          {{ getRuleFieldError(rule, 'remote_root_id') }}
        </div>
      </el-form-item>

      <el-form-item label="监控模式" :error="getRuleFieldError(rule, 'watch_mode')">
        <el-select
          :model-value="rule.watch_mode"
          :disabled="disabled || !rule.enabled"
          @update:model-value="
            emit('updateRule', rule.clientId, {
              watch_mode: $event as DirectoryUploadWatchMode,
            })
          "
        >
          <el-option label="自动（推荐）" value="auto" />
          <el-option label="性能模式" value="fsnotify" />
          <el-option label="兼容模式" value="polling" />
        </el-select>
        <div class="form-tip">
          自动（推荐）会先用性能模式尽快发现新文件，发现不到时再用兼容模式定期查漏
        </div>
      </el-form-item>

      <el-form-item label="上传元数据">
        <el-switch
          :model-value="rule.upload_metadata"
          :active-value="true"
          :inactive-value="false"
          :disabled="disabled || !rule.enabled"
          @update:model-value="
            emit('updateRule', rule.clientId, { upload_metadata: Boolean($event) })
          "
        />
        <div class="form-tip">开启后会同时上传当前同步目录配置中的元数据扩展名文件</div>
      </el-form-item>

      <el-form-item label="遇到同名文件时" :error="getRuleFieldError(rule, 'overwrite_mode')">
        <el-radio-group
          :model-value="rule.overwrite_mode"
          :disabled="disabled || !rule.enabled"
          @update:model-value="
            emit('updateRule', rule.clientId, {
              overwrite_mode: $event as DirectoryUploadOverwriteMode,
            })
          "
        >
          <el-radio-button value="skip_same">跳过</el-radio-button>
          <el-radio-button value="fail_conflict">停止</el-radio-button>
          <el-radio-button value="replace_conflict">覆盖</el-radio-button>
        </el-radio-group>
        <div class="form-help">
          <p>跳过：同名文件大小和 SHA1 一致时直接生成 STRM；不一致时不上传。</p>
          <p>停止：同名但大小或 SHA1 不一致时停止处理。</p>
          <p>覆盖：同名但大小或 SHA1 不一致时先删除网盘旧文件，再上传新文件。</p>
        </div>
      </el-form-item>

      <el-form-item label="上传后删除源文件">
        <el-switch
          :model-value="rule.delete_source_after_success"
          :active-value="true"
          :inactive-value="false"
          :disabled="disabled || !rule.enabled"
          @update:model-value="
            emit('updateRule', rule.clientId, { delete_source_after_success: Boolean($event) })
          "
        />
        <div class="form-help">
          <p>默认关闭。开启后，仅在上传成功且 STRM 生成成功后删除源文件。</p>
          <p>删除源文件后会向上清理空目录，但不会删除监控根目录。</p>
        </div>
      </el-form-item>
    </div>

    <el-button type="primary" plain :icon="Plus" :disabled="disabled" @click="emit('addRule')">
      添加监控目录
    </el-button>
  </div>
</template>

<style scoped>
.form-section-title {
  margin: 22px 0 14px;
  padding-top: 16px;
  border-top: 1px solid var(--qms-hairline);
  font-size: 13px;
  font-weight: 600;
  color: var(--qms-text-secondary);
  letter-spacing: 0.01em;
}

.form-tip {
  font-size: 12px;
  color: var(--qms-text-secondary);
  margin-top: 4px;
}

.form-error {
  color: var(--qms-danger);
}

.form-help {
  font-size: 12px;
  color: var(--qms-text-secondary);
  margin-top: 8px;
  line-height: 1.6;
}

.form-help p {
  margin: 4px 0;
}

.directory-upload-rules {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.directory-upload-rule {
  padding: 14px;
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-inner);
  background: var(--qms-bg-grouped);
}

.directory-upload-rule__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 12px;
}

.directory-upload-rule__title {
  font-size: 14px;
  font-weight: 600;
  color: var(--qms-text-primary);
}

.directory-upload-rule__actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.directory-upload-rule__error {
  margin-bottom: 12px;
}

.pan-dir-input {
  display: flex;
  gap: 8px;
  align-items: flex-start;
  width: 100%;
}

.pan-dir-input .el-input {
  flex: 1;
}

.directory-upload-rules.is-mobile .pan-dir-input {
  flex-direction: column;
}

.directory-upload-rules.is-mobile .pan-dir-input .el-button {
  width: 100%;
}

.directory-upload-rules.is-mobile .directory-upload-rule__header {
  align-items: flex-start;
  flex-direction: column;
}

.directory-upload-rules.is-mobile .directory-upload-rule__actions {
  width: 100%;
  justify-content: space-between;
}
</style>
