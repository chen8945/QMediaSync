<template>
  <div class="directory-upload-form-page" :class="{ 'is-mobile': checkIsMobile }">
    <PageHeader actions-position="start" actions-layout="stacked">
      <template #actions>
        <el-button type="primary" size="small" link :icon="ArrowLeft" @click="goBack">
          返回目录监控
        </el-button>
      </template>
    </PageHeader>

    <div v-if="loadErrorFeedback" class="load-error-banner">
      <SettingsFeedbackAlert :status="loadErrorFeedback" :closable="false" />
      <div class="load-error-actions">
        <el-button v-if="isEditMode" :loading="loading" @click="reloadRule"> 重新加载 </el-button>
        <el-button @click="goBack">返回目录监控</el-button>
      </div>
    </div>

    <section class="qms-card qms-form-card">
      <el-form
        ref="formRef"
        :model="form"
        :rules="formRules"
        :disabled="formDisabled"
        label-width="160px"
        :label-position="checkIsMobile ? 'top' : 'left'"
        scroll-to-error
        @submit.prevent
      >
        <div class="qms-form-section-title qms-form-section-title--first">基础信息与绑定模式</div>

        <el-form-item label="规则名称" prop="name" :error="fieldErrors.name">
          <el-input
            v-model="form.name"
            placeholder="例如：电影下载目录（留空则按监控路径展示）"
            maxlength="120"
            clearable
            @input="clearFieldError('name')"
          />
        </el-form-item>

        <el-form-item label="启用规则" prop="enabled">
          <el-switch v-model="form.enabled" :active-value="true" :inactive-value="false" />
          <div class="form-tip">关闭后暂停监控该目录，保留规则配置随时可重新开启</div>
        </el-form-item>

        <el-form-item label="运行模式">
          <el-radio-group v-model="bindingMode" @change="handleBindingModeChange">
            <el-radio-button value="bound">绑定已有同步目录</el-radio-button>
            <el-radio-button value="unbound">不绑定（独立监控）</el-radio-button>
          </el-radio-group>
          <div class="form-tip">
            <template v-if="bindingMode === 'bound'">
              绑定模式会自动沿用同步目录的网盘来源、账号与 STRM 输出目录，并限定上传目标在其目录下
            </template>
            <template v-else>
              独立监控无需先建同步目录，可自由选择网盘账号、上传目录及是否生成 STRM
            </template>
          </div>
        </el-form-item>

        <template v-if="bindingMode === 'bound'">
          <el-form-item label="绑定同步目录" prop="sync_path_id" :error="fieldErrors.sync_path_id">
            <el-select
              v-model="form.sync_path_id"
              placeholder="请选择要绑定的同步目录"
              :loading="syncPathsLoading"
              class="full-width-select"
              @change="handleSyncPathChange"
            >
              <el-option
                v-for="item in cloudSyncPaths"
                :key="item.id"
                :label="`#${item.id} · ${sourceTypeMap[item.source_type] || item.source_type} · ${item.remote_path}`"
                :value="item.id"
              />
            </el-select>
            <div v-if="selectedSyncPath" class="bound-summary qms-detail-card">
              <div class="bound-summary__row">
                <span class="bound-summary__label">网盘来源</span>
                <el-tag
                  :type="sourceTypeTagMap[selectedSyncPath.source_type] || 'info'"
                  size="small"
                  effect="light"
                >
                  {{ sourceTypeMap[selectedSyncPath.source_type] || selectedSyncPath.source_type }}
                </el-tag>
              </div>
              <div class="bound-summary__row">
                <span class="bound-summary__label">关联账号</span>
                <span class="bound-summary__value">
                  {{ selectedSyncPath.account_name || `账号 #${selectedSyncPath.account_id}` }}
                </span>
              </div>
              <div class="bound-summary__row">
                <span class="bound-summary__label">远端同步根</span>
                <code class="bound-summary__code qms-mono">{{ selectedSyncPath.remote_path }}</code>
              </div>
              <div class="bound-summary__row">
                <span class="bound-summary__label">STRM 输出目录</span>
                <code class="bound-summary__code qms-mono">{{ selectedSyncPath.local_path }}</code>
              </div>
            </div>
            <div v-else class="form-tip">
              仅支持绑定 115 网盘、百度网盘或 OpenList 类型的同步目录
            </div>
          </el-form-item>
        </template>

        <template v-else>
          <el-form-item label="网盘来源" prop="source_type" :error="fieldErrors.source_type">
            <el-select
              v-model="form.source_type"
              placeholder="请选择网盘来源"
              class="full-width-select"
              @change="handleSourceTypeChange"
            >
              <el-option
                v-for="item in uploadSourceTypeOptions"
                :key="item.value"
                :label="item.label"
                :value="item.value"
              />
            </el-select>
            <div class="form-tip">选择用于接收本地文件上传的目标网盘类型</div>
          </el-form-item>

          <el-form-item label="网盘账号" prop="account_id" :error="fieldErrors.account_id">
            <el-select
              v-model="form.account_id"
              placeholder="请选择网盘账号"
              :loading="accountsLoading"
              :disabled="formDisabled || !form.source_type"
              class="full-width-select"
              @change="handleAccountChange"
            >
              <el-option
                v-for="account in filteredAccounts"
                :key="account.id"
                :label="account.name"
                :value="account.id"
              />
            </el-select>
            <div class="form-tip">请先在「网盘账号」中添加并授权对应类型的账号</div>
          </el-form-item>
        </template>

        <div class="qms-form-section-title">监控与上传目录</div>

        <el-form-item label="本地监控目录" prop="monitor_path" :error="fieldErrors.monitor_path">
          <div class="qms-form-dir-input">
            <el-input
              v-model="form.monitor_path"
              placeholder="点击选择按钮或输入本地待上传目录路径"
              @input="clearFieldError('monitor_path')"
            />
            <el-button type="primary" @click="openDirSelector('monitor')">选择目录</el-button>
          </div>
          <div class="form-tip">不要选择 STRM 输出目录或其子目录，避免生成的 STRM 被重复上传</div>
        </el-form-item>

        <el-form-item
          label="远端上传目录"
          prop="remote_root_path"
          :error="fieldErrors.remote_root_path || fieldErrors.remote_root_id"
        >
          <div class="qms-form-dir-input">
            <el-input
              v-model="form.remote_root_path"
              placeholder="点击选择按钮选择网盘上传目标目录"
              readonly
            />
            <el-button
              type="primary"
              :disabled="formDisabled || !canPickRemoteDir"
              @click="openDirSelector('remote')"
            >
              选择目录
            </el-button>
          </div>
          <div v-if="bindingMode === 'bound' && selectedSyncPath" class="form-tip">
            目标目录必须位于所选同步目录
            <code class="inline-code qms-mono">{{ selectedSyncPath.remote_path }}</code>
            或其子目录下
          </div>
          <div v-else class="form-tip">选择网盘中用于存放上传文件的目标目录</div>
        </el-form-item>

        <div class="qms-form-section-title">STRM 生成与媒体库刷新</div>

        <el-form-item label="上传后生成 STRM" prop="strm_enabled">
          <el-switch v-model="form.strm_enabled" :active-value="true" :inactive-value="false" />
          <div class="form-tip">开启后，文件上传完成会自动在本地生成对应的 STRM 文件</div>
        </el-form-item>

        <template v-if="form.strm_enabled">
          <el-form-item
            label="本地 STRM 输出目录"
            prop="local_strm_path"
            :error="fieldErrors.local_strm_path"
          >
            <div class="qms-form-dir-input">
              <el-input
                v-model="form.local_strm_path"
                :disabled="formDisabled || bindingMode === 'bound'"
                :placeholder="
                  bindingMode === 'bound'
                    ? '选择同步目录后自动填充'
                    : '点击选择按钮或输入本地 STRM 存放目录'
                "
                @input="clearFieldError('local_strm_path')"
              />
              <el-button
                v-if="bindingMode === 'unbound'"
                type="primary"
                @click="openDirSelector('strmLocal')"
              >
                选择目录
              </el-button>
            </div>
            <div class="form-tip">
              {{
                bindingMode === 'bound'
                  ? '已锁定为所绑定同步目录的 STRM 输出目录'
                  : '独立监控开启 STRM 生成时必填，且不能与本地监控目录相同或嵌套'
              }}
            </div>
          </el-form-item>

          <el-form-item label="刷新媒体库" prop="refresh_media_servers">
            <el-switch
              v-model="form.refresh_media_servers"
              :active-value="true"
              :inactive-value="false"
            />
            <div class="form-tip">STRM 生成完成后，自动通知已配置的 Emby / Jellyfin 刷新入库</div>
          </el-form-item>

          <el-form-item
            v-if="bindingMode === 'unbound' || form.custom_strm_config"
            label="STRM 直连地址"
            prop="strm_base_url"
            :error="fieldErrors.strm_base_url"
          >
            <el-input
              v-model="form.strm_base_url"
              placeholder="留空则继承全局 STRM 设置中的地址"
              class="qms-mono"
              @input="clearFieldError('strm_base_url')"
            />
            <div class="form-tip">仅需为该规则使用独立访问地址时填写</div>
          </el-form-item>

          <el-form-item
            v-if="bindingMode === 'unbound' || form.custom_strm_config"
            label="给 STRM 链接添加路径"
            prop="strm_url_path_mode"
            :error="fieldErrors.strm_url_path_mode"
          >
            <el-radio-group v-model="form.strm_url_path_mode">
              <el-radio-button :value="-1">使用默认设置</el-radio-button>
              <el-radio-button :value="1">完整路径</el-radio-button>
              <el-radio-button :value="2">文件名</el-radio-button>
              <el-radio-button :value="3">不添加</el-radio-button>
            </el-radio-group>
          </el-form-item>

          <el-form-item label="自定义 STRM 过滤" prop="custom_strm_config">
            <el-switch
              v-model="form.custom_strm_config"
              :active-value="true"
              :inactive-value="false"
            />
            <div class="form-tip">
              开启后可为本规则单独设置视频/元数据扩展名与排除规则；留空项继续继承默认设置
            </div>
          </el-form-item>

          <template v-if="form.custom_strm_config">
            <el-form-item label="视频扩展名" prop="video_exts" :error="fieldErrors.video_exts">
              <MetadataExtInput
                v-model="form.video_exts"
                placeholder="输入扩展名后按回车添加，留空继承默认设置"
                class="meta-ext-input limited-width-input"
                :disabled="formDisabled"
                clearable
              />
            </el-form-item>

            <el-form-item label="元数据扩展名" prop="meta_exts" :error="fieldErrors.meta_exts">
              <MetadataExtInput
                v-model="form.meta_exts"
                placeholder="输入扩展名后按回车添加，留空继承默认设置"
                class="meta-ext-input limited-width-input"
                :disabled="formDisabled"
                clearable
              />
            </el-form-item>

            <el-form-item label="排除名称" prop="exclude_names" :error="fieldErrors.exclude_names">
              <MetadataExtInput
                v-model="form.exclude_names"
                :autoAddDot="false"
                placeholder="输入文件名或目录名后按回车添加"
                class="meta-ext-input limited-width-input"
                :disabled="formDisabled"
                clearable
              />
            </el-form-item>

            <el-form-item
              label="正则排除名称"
              prop="exclude_name_regexes"
              :error="fieldErrors.exclude_name_regexes"
            >
              <StrmRegexInput
                v-model="form.exclude_name_regexes"
                :disabled="formDisabled"
                clearable
                inherit
                @update:model-value="clearFieldError('exclude_name_regexes')"
              />
            </el-form-item>
          </template>
        </template>

        <div class="qms-form-section-title">监控与上传策略</div>

        <el-form-item label="监控方式" prop="watch_mode" :error="fieldErrors.watch_mode">
          <el-select v-model="form.watch_mode" class="limited-select">
            <el-option label="自动（推荐）" value="auto" />
            <el-option label="实时监听（性能模式）" value="fsnotify" />
            <el-option label="定时巡检（兼容模式）" value="polling" />
          </el-select>
          <div class="form-tip">
            自动模式优先使用系统文件事件实时发现新文件，不支持或受限时自动切换定时巡检
          </div>
        </el-form-item>

        <el-form-item label="递归监控子目录" prop="recursive">
          <el-switch v-model="form.recursive" :active-value="true" :inactive-value="false" />
          <div class="form-tip">开启后同时监控子文件夹内新增的文件，并按原目录结构上传</div>
        </el-form-item>

        <el-form-item label="启动时扫描存量文件" prop="startup_scan_enabled">
          <el-switch
            v-model="form.startup_scan_enabled"
            :active-value="true"
            :inactive-value="false"
          />
          <div class="form-tip">服务启动或规则重载时，自动扫描一次目录内已存在的待上传文件</div>
        </el-form-item>

        <el-form-item label="同时上传元数据" prop="upload_metadata">
          <el-switch v-model="form.upload_metadata" :active-value="true" :inactive-value="false" />
          <div class="form-tip">开启后一并上传字幕、海报、NFO 等元数据文件</div>
        </el-form-item>

        <el-form-item
          label="最小视频大小"
          prop="min_video_size_mib"
          :error="fieldErrors.min_video_size_bytes"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="form.min_video_size_mib"
              :min="-1"
              :max="MAX_SAFE_MIB"
              :step="1"
              :value-on-clear="-1"
              controls-position="right"
              class="setting-number-input qms-tabular"
              @update:model-value="handleMinVideoSizeChange"
            />
            <span class="field-unit">MiB</span>
          </div>
          <div class="form-tip">
            小于该体积的视频将跳过生成 STRM；填 -1 继承全局或同步目录设置，填 0 不限制
            <template v-if="minVideoSizeExactHint">（{{ minVideoSizeExactHint }}）</template>
          </div>
        </el-form-item>

        <el-form-item
          label="遇到同名文件时"
          prop="overwrite_mode"
          :error="fieldErrors.overwrite_mode"
        >
          <el-radio-group v-model="form.overwrite_mode">
            <el-radio-button value="skip_same">跳过</el-radio-button>
            <el-radio-button value="fail_conflict">停止</el-radio-button>
            <el-radio-button value="replace_conflict">覆盖</el-radio-button>
          </el-radio-group>
          <div class="form-help">
            <p>跳过：同名文件一致时直接完成处理，不一致时跳过上传。</p>
            <p>停止：遇到内容不一致的同名文件时停止处理并提示失败。</p>
            <p>覆盖：删除网盘旧文件后重新上传新文件。</p>
          </div>
        </el-form-item>

        <el-form-item
          label="忽略文件规则"
          prop="ignore_patterns"
          :error="fieldErrors.ignore_patterns"
        >
          <MetadataExtInput
            v-model="form.ignore_patterns"
            :autoAddDot="false"
            placeholder="例如：*.tmp、*.part、@eaDir，按回车添加"
            class="meta-ext-input limited-width-input"
            :disabled="formDisabled"
            clearable
          />
          <div class="form-tip">命中忽略规则的文件或临时下载碎片不会触发上传</div>
        </el-form-item>

        <el-form-item
          label="防重缓存时长"
          prop="processed_cache_ttl_seconds"
          :error="fieldErrors.processed_cache_ttl_seconds"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="form.processed_cache_ttl_seconds"
              :min="1"
              :step="60"
              :precision="0"
              :value-on-clear="600"
              controls-position="right"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">秒</span>
          </div>
          <div class="form-tip">在此时长内跳过重复扫描到的相同文件（默认 600 秒）</div>
        </el-form-item>

        <el-form-item label="上传后删除源文件" prop="delete_source_after_success">
          <el-switch
            v-model="form.delete_source_after_success"
            :active-value="true"
            :inactive-value="false"
          />
          <div class="form-help">
            <p>默认关闭。开启后，仅在上传成功（且开启 STRM 时 STRM 生成成功）后删除本地源文件。</p>
            <p>删除源文件后会自动向上清理空子目录，不会删除监控根目录本身。</p>
          </div>
        </el-form-item>
      </el-form>

      <div class="qms-form-footer">
        <span v-if="isDirty" class="qms-form-footer__dirty-hint" aria-live="polite">
          <span class="dirty-dot" aria-hidden="true">●</span>
          <span>有未保存的修改</span>
        </span>
        <el-button @click="goBack">取消</el-button>
        <el-button
          type="primary"
          :icon="Check"
          :loading="saving"
          :disabled="formDisabled || saving"
          @click="handleSubmit"
        >
          {{ isEditMode || hasInvalidRouteId ? '保存修改' : '确定创建' }}
        </el-button>
      </div>
    </section>

    <el-dialog
      v-model="showDirDialog"
      :title="dirDialogTitle"
      width="var(--qms-dialog-width-lg)"
      :close-on-click-modal="false"
      destroy-on-close
    >
      <div class="qms-dir-selector">
        <DirectorySelector
          v-model="tempSelectedDir"
          :root-id="selectorRootId"
          :root-path="selectorRootPath"
          :source-type="selectorSourceType"
          :account-id="selectorAccountId"
          :reset-on-select="false"
          @cancel="showDirDialog = false"
          @select="confirmSelectDir"
        />
      </div>
    </el-dialog>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, reactive, ref, shallowRef, useTemplateRef } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
import { ArrowLeft, Check } from '@element-plus/icons-vue'
import { accountPublicMessages, listAccounts } from '@/api/accounts'
import {
  createDirectoryUpload,
  directoryUploadPublicMessages,
  getDirectoryUpload,
  updateDirectoryUpload,
  type SaveDirectoryUploadPayload,
} from '@/api/directoryUploads'
import { fetchSyncPaths, type SyncPath } from '@/api/syncPaths'
import MetadataExtInput from '@/components/common/MetadataExtInput.vue'
import PageHeader from '@/components/common/PageHeader.vue'
import SettingsFeedbackAlert from '@/components/common/SettingsFeedbackAlert.vue'
import DirectorySelector from '@/components/files/DirectorySelector.vue'
import StrmRegexInput from '@/components/sync/StrmRegexInput.vue'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import { FETCH_ALL_PAGE_SIZE } from '@/constants/http'
import { useHttpClient } from '@/http/client'
import { extractFieldErrors, parseHttpError, type ParsedHttpError } from '@/http/errors'
import type { CloudAccount } from '@/types/account'
import type {
  DirectoryUploadOverwriteMode,
  DirectoryUploadRule,
  DirectoryUploadSourceType,
  DirectoryUploadWatchMode,
} from '@/types/directoryUpload'
import type { DirInfo } from '@/types/files'
import { navigateBackOrReplace } from '@/utils/navigation'
import { createErrorReporter, showOperationResult } from '@/utils/operationFeedback'
import type { SettingsFeedback } from '@/utils/settingsFeedback'
import { sourceTypeMap, sourceTypeTagMap } from '@/utils/sourceTypeUtils'
import {
  createLosslessMiBBaseline,
  formatExactBytesHint,
  MAX_SAFE_MIB,
  resolveLosslessBytes,
  type LosslessMiBBaseline,
} from '@/utils/fileSizeUtils'
import { strmRegexListError } from '@/utils/strmRegex'

type BindingMode = 'bound' | 'unbound'
type DirTarget = 'monitor' | 'remote' | 'strmLocal'

const uploadSourceTypeOptions: Array<{ label: string; value: DirectoryUploadSourceType }> = [
  { label: '115 网盘', value: '115' },
  { label: '百度网盘', value: 'baidupan' },
  { label: 'OpenList', value: 'openlist' },
]

const http = useHttpClient()
const route = useRoute()
const router = useRouter()
const { isMobile: checkIsMobile } = useDeviceType()

const ruleGate = useActiveRequestGate()
const accountsGate = useActiveRequestGate()
const syncPathsGate = useActiveRequestGate()

const parseRouteIdParam = (raw: unknown): { hasParam: boolean; id: number } => {
  const first = Array.isArray(raw)
    ? raw.find((item) => typeof item === 'string' && item.trim() !== '')
    : raw
  if (typeof first !== 'string' || first.trim() === '') {
    return { hasParam: false, id: 0 }
  }
  const parsed = Number(first)
  return { hasParam: true, id: Number.isInteger(parsed) && parsed > 0 ? parsed : 0 }
}

const initialRouteId = parseRouteIdParam(route.params.id)
const routeId = computed(() => parseRouteIdParam(route.params.id).id)
const isEditMode = computed(() => routeId.value > 0)
const hasInvalidRouteId = computed(() => {
  const parsed = parseRouteIdParam(route.params.id)
  return parsed.hasParam && parsed.id === 0
})

const formRef = useTemplateRef<FormInstance>('formRef')
const loading = ref(initialRouteId.id > 0)
const saving = ref(false)
const ruleLoaded = shallowRef(initialRouteId.id === 0)
const loadError = shallowRef(
  initialRouteId.hasParam && initialRouteId.id === 0
    ? '无效的目录监控规则 ID，请返回目录监控列表重试'
    : '',
)

const syncPaths = ref<SyncPath[]>([])
const syncPathsLoading = ref(false)
const accounts = ref<CloudAccount[]>([])
const accountsLoading = ref(false)

const bindingMode = ref<BindingMode>('unbound')
const fieldErrors = ref<Record<string, string>>({})

const form = reactive({
  sync_path_id: undefined as number | undefined,
  source_type: '115' as DirectoryUploadSourceType | '',
  account_id: undefined as number | undefined,
  name: '',
  enabled: true,
  monitor_path: '',
  remote_root_path: '',
  remote_root_id: '',
  recursive: true,
  upload_metadata: false,
  watch_mode: 'auto' as DirectoryUploadWatchMode,
  startup_scan_enabled: true,
  processed_cache_ttl_seconds: 600,
  delete_source_after_success: false,
  ignore_patterns: [] as string[],
  overwrite_mode: 'skip_same' as DirectoryUploadOverwriteMode,
  strm_enabled: true,
  local_strm_path: '',
  custom_strm_config: false,
  strm_base_url: '',
  strm_url_path_mode: -1 as -1 | 1 | 2 | 3,
  video_exts: [] as string[],
  meta_exts: [] as string[],
  exclude_names: [] as string[],
  exclude_name_regexes: [] as string[],
  min_video_size_mib: -1,
  refresh_media_servers: true,
})

const minVideoSizeBaseline = reactive<LosslessMiBBaseline>(
  createLosslessMiBBaseline(null, { inheritValue: -1 }),
)
const minVideoSizeExactHint = computed(() => formatExactBytesHint(minVideoSizeBaseline))

const formDirty = useSettingsDirty(
  () => ({
    bindingMode: bindingMode.value,
    ...form,
  }),
  {
    normalize: (value) => ({
      bindingMode: value.bindingMode,
      sync_path_id: value.bindingMode === 'bound' ? (value.sync_path_id ?? null) : null,
      source_type: value.source_type,
      account_id: value.account_id ?? null,
      name: value.name.trim(),
      enabled: value.enabled,
      monitor_path: value.monitor_path.trim(),
      remote_root_path: value.remote_root_path,
      remote_root_id: value.remote_root_id.trim(),
      recursive: value.recursive,
      upload_metadata: value.upload_metadata,
      watch_mode: value.watch_mode,
      startup_scan_enabled: value.startup_scan_enabled,
      processed_cache_ttl_seconds: Number(value.processed_cache_ttl_seconds) || 0,
      delete_source_after_success: value.delete_source_after_success,
      ignore_patterns: [...value.ignore_patterns],
      overwrite_mode: value.overwrite_mode,
      strm_enabled: value.strm_enabled,
      local_strm_path: value.local_strm_path.trim(),
      custom_strm_config: value.custom_strm_config,
      strm_base_url: value.strm_base_url.trim(),
      strm_url_path_mode: value.strm_url_path_mode,
      video_exts: [...value.video_exts],
      meta_exts: [...value.meta_exts],
      exclude_names: [...value.exclude_names],
      exclude_name_regexes: [...value.exclude_name_regexes],
      min_video_size_mib: value.min_video_size_mib,
      refresh_media_servers: value.refresh_media_servers,
    }),
  },
)
const isDirty = computed(
  () =>
    formDirty.isDirty.value ||
    (formDirty.hasSnapshot.value &&
      minVideoSizeBaseline.edited &&
      resolveLosslessBytes(minVideoSizeBaseline, form.min_video_size_mib) !==
        minVideoSizeBaseline.rawBytes),
)

const reportAccountsError = createErrorReporter(accountPublicMessages, {
  isActive: () => accountsGate.isActive(),
})

const focusFirstInvalidField = async () => {
  await nextTick()
  const root = formRef.value?.$el as HTMLElement | undefined
  if (!root) return
  const target = root.querySelector<HTMLElement>(
    '.el-form-item.is-error input:not([disabled]):not([type="hidden"]), .el-form-item.is-error textarea:not([disabled]), .el-form-item.is-error [tabindex]:not([tabindex="-1"]), .el-form-item.is-error button:not([disabled])',
  )
  target?.focus?.()
}

const handleMinVideoSizeChange = () => {
  minVideoSizeBaseline.edited = true
  clearFieldError('min_video_size_bytes')
}

const formDisabled = computed(
  () => loading.value || hasInvalidRouteId.value || (isEditMode.value && !ruleLoaded.value),
)

const loadErrorFeedback = computed<SettingsFeedback | null>(() =>
  loadError.value
    ? {
        type: 'error',
        title: '加载目录监控规则失败',
        description: loadError.value,
      }
    : null,
)

const cloudSyncPaths = computed(() =>
  syncPaths.value.filter((item) => item.source_type !== 'local'),
)

const selectedSyncPath = computed<SyncPath | undefined>(() => {
  if (!form.sync_path_id) return undefined
  return cloudSyncPaths.value.find((item) => item.id === form.sync_path_id)
})

const filteredAccounts = computed(() => {
  if (!form.source_type) return []
  return accounts.value.filter((item) => item.source_type === form.source_type)
})

const canPickRemoteDir = computed(() => {
  if (bindingMode.value === 'bound') {
    return Boolean(selectedSyncPath.value)
  }
  return Boolean(form.source_type && form.account_id)
})

// 目录选择器状态
const showDirDialog = ref(false)
const dirTarget = ref<DirTarget>('monitor')
const tempSelectedDir = ref<DirInfo | null>(null)
const selectorSourceType = ref('local')
const selectorAccountId = ref(0)
const selectorRootId = ref('')
const selectorRootPath = ref('')

const dirDialogTitle = computed(() => {
  switch (dirTarget.value) {
    case 'monitor':
      return '选择本地监控目录'
    case 'remote':
      return '选择远端上传目录'
    default:
      return '选择本地 STRM 输出目录'
  }
})

const clearFieldError = (field: string) => {
  if (fieldErrors.value[field]) {
    const next = { ...fieldErrors.value }
    delete next[field]
    fieldErrors.value = next
  }
}

const parseJsonStringArray = (raw?: string): string[] => {
  if (!raw) return []
  const trimmed = raw.trim()
  if (!trimmed) return []
  try {
    const parsed = JSON.parse(trimmed)
    if (Array.isArray(parsed)) {
      return parsed.filter((item): item is string => typeof item === 'string')
    }
  } catch {
    // 忽略无法解析的历史内容，按空数组处理。
  }
  return []
}

const normalizeRemotePath = (value: string): string => {
  if (!value.trim()) return ''
  let normalized = value.replace(/\\/g, '/').replace(/\/+/g, '/')
  if (!normalized.startsWith('/')) normalized = `/${normalized}`
  if (normalized.length > 1) normalized = normalized.replace(/\/+$/, '')
  return normalized
}

const isRemotePathWithin = (child: string, parent: string): boolean => {
  const c = normalizeRemotePath(child)
  const p = normalizeRemotePath(parent)
  if (!c || !p) return false
  if (p === '/') return c.startsWith('/')
  return c === p || c.startsWith(`${p}/`)
}

const formRules: FormRules = {
  sync_path_id: [
    {
      validator: (_rule, value: unknown, callback) => {
        if (bindingMode.value === 'bound' && (!value || Number(value) <= 0)) {
          callback(new Error('请选择要绑定的同步目录'))
          return
        }
        callback()
      },
      trigger: 'change',
    },
  ],
  source_type: [
    {
      validator: (_rule, value: string, callback) => {
        if (bindingMode.value === 'unbound' && !value) {
          callback(new Error('请选择网盘来源'))
          return
        }
        callback()
      },
      trigger: 'change',
    },
  ],
  account_id: [
    {
      validator: (_rule, value: unknown, callback) => {
        if (bindingMode.value === 'unbound' && (!value || Number(value) <= 0)) {
          callback(new Error('请选择网盘账号'))
          return
        }
        callback()
      },
      trigger: 'change',
    },
  ],
  monitor_path: [{ required: true, message: '请选择或填写本地监控目录', trigger: 'blur' }],
  remote_root_path: [
    {
      required: true,
      validator: (_rule, value: string, callback) => {
        if (!value || !value.trim()) {
          callback(new Error('请选择远端上传目录'))
          return
        }
        callback()
      },
      trigger: 'blur',
    },
  ],
  local_strm_path: [
    {
      validator: (_rule, value: string, callback) => {
        if (bindingMode.value === 'unbound' && form.strm_enabled && !value?.trim()) {
          callback(new Error('独立监控开启 STRM 生成时必须填写本地 STRM 输出目录'))
          return
        }
        callback()
      },
      trigger: 'blur',
    },
  ],
  strm_base_url: [
    {
      validator: (_rule, value: string, callback) => {
        const trimmed = value?.trim()
        if (trimmed && !/^https?:\/\/.+/.test(trimmed)) {
          callback(new Error('请输入有效的 HTTP 或 HTTPS 地址'))
          return
        }
        callback()
      },
      trigger: 'blur',
    },
  ],
  exclude_name_regexes: [
    {
      validator: (_rule, value: string[], callback) => {
        const error = strmRegexListError(value)
        callback(error ? new Error(error) : undefined)
      },
      trigger: 'change',
    },
  ],
  min_video_size_mib: [
    {
      validator: (_rule, value: unknown, callback) => {
        if (value === -1) {
          callback()
          return
        }
        if (
          typeof value !== 'number' ||
          resolveLosslessBytes(minVideoSizeBaseline, value) === null
        ) {
          callback(new Error('请填写 -1（继承设置）或大于等于 0 的有效数字'))
          return
        }
        callback()
      },
      trigger: ['blur', 'change'],
    },
  ],
}

const applySyncPathToForm = (syncPath: SyncPath, resetRemoteIfOutside = true) => {
  const previousSourceType = form.source_type
  const previousAccountId = form.account_id
  const nextSourceType = (syncPath.source_type as DirectoryUploadSourceType) || ''
  const nextAccountId = syncPath.account_id
  const sourceOrAccountChanged =
    previousSourceType !== nextSourceType || previousAccountId !== nextAccountId

  form.source_type = nextSourceType
  form.account_id = nextAccountId
  form.local_strm_path = syncPath.local_path
  clearFieldError('source_type')
  clearFieldError('account_id')
  clearFieldError('local_strm_path')

  if (
    resetRemoteIfOutside &&
    (sourceOrAccountChanged ||
      !form.remote_root_path.trim() ||
      (nextSourceType === '115' && !form.remote_root_id.trim()) ||
      !isRemotePathWithin(form.remote_root_path, syncPath.remote_path))
  ) {
    form.remote_root_path = syncPath.remote_path
    form.remote_root_id = syncPath.base_cid
    clearFieldError('remote_root_path')
    clearFieldError('remote_root_id')
  }
}

const handleBindingModeChange = (mode: string | number | boolean | undefined) => {
  fieldErrors.value = {}
  showDirDialog.value = false
  if (mode === 'bound') {
    if (selectedSyncPath.value) {
      applySyncPathToForm(selectedSyncPath.value, true)
    }
  } else {
    form.sync_path_id = undefined
    if (!form.source_type) {
      form.source_type = '115'
    }
    if (accounts.value.length === 0) {
      void loadAccounts()
    }
  }
}

const handleSyncPathChange = (syncPathId: number) => {
  clearFieldError('sync_path_id')
  showDirDialog.value = false
  const found = cloudSyncPaths.value.find((item) => item.id === syncPathId)
  if (found) {
    applySyncPathToForm(found, true)
  }
}

const handleSourceTypeChange = () => {
  clearFieldError('source_type')
  clearFieldError('account_id')
  clearFieldError('remote_root_path')
  clearFieldError('remote_root_id')
  form.account_id = undefined
  form.remote_root_path = ''
  form.remote_root_id = ''
  showDirDialog.value = false
  if (accounts.value.length === 0) {
    void loadAccounts()
  }
}

const handleAccountChange = () => {
  clearFieldError('account_id')
  clearFieldError('remote_root_path')
  clearFieldError('remote_root_id')
  form.remote_root_path = ''
  form.remote_root_id = ''
  showDirDialog.value = false
}

const openDirSelector = (target: DirTarget) => {
  dirTarget.value = target
  tempSelectedDir.value = null
  if (target === 'monitor' || target === 'strmLocal') {
    selectorSourceType.value = 'local'
    selectorAccountId.value = 0
    selectorRootId.value = ''
    selectorRootPath.value = ''
  } else if (bindingMode.value === 'bound' && selectedSyncPath.value) {
    selectorSourceType.value = selectedSyncPath.value.source_type
    selectorAccountId.value = selectedSyncPath.value.account_id
    selectorRootId.value = selectedSyncPath.value.base_cid || ''
    selectorRootPath.value = selectedSyncPath.value.remote_path || ''
  } else {
    selectorSourceType.value = form.source_type
    selectorAccountId.value = Number(form.account_id) || 0
    selectorRootId.value = ''
    selectorRootPath.value = ''
  }
  showDirDialog.value = true
}

const confirmSelectDir = () => {
  if (!showDirDialog.value || !tempSelectedDir.value) return
  const selected = tempSelectedDir.value
  if (dirTarget.value === 'monitor') {
    form.monitor_path = selected.path || selected.name
    clearFieldError('monitor_path')
  } else if (dirTarget.value === 'strmLocal') {
    form.local_strm_path = selected.path || selected.name
    clearFieldError('local_strm_path')
  } else {
    form.remote_root_id = selected.id
    form.remote_root_path = selected.path || selected.name
    clearFieldError('remote_root_path')
    clearFieldError('remote_root_id')
  }
  showDirDialog.value = false
  tempSelectedDir.value = null
}

const toFieldErrorMap = (parsed: ParsedHttpError): Record<string, string> => {
  const result: Record<string, string> = {}
  for (const item of extractFieldErrors(parsed)) {
    const normalizedField = item.field.replace(/\[\d+\]$/, '')
    if (!result[normalizedField]) {
      result[normalizedField] = item.message
    }
  }
  return result
}

const applyRuleToForm = (rule: DirectoryUploadRule) => {
  const hasSyncPath = typeof rule.sync_path_id === 'number' && rule.sync_path_id > 0
  bindingMode.value = hasSyncPath ? 'bound' : 'unbound'
  form.sync_path_id = hasSyncPath ? (rule.sync_path_id ?? undefined) : undefined
  form.source_type = (rule.source_type as DirectoryUploadSourceType) || '115'
  form.account_id = rule.account_id > 0 ? rule.account_id : undefined
  form.name = rule.name || ''
  form.enabled = rule.enabled !== false
  form.monitor_path = rule.monitor_path || ''
  form.remote_root_path = rule.remote_root_path || ''
  form.remote_root_id = rule.remote_root_id || ''
  form.recursive = rule.recursive !== false
  form.upload_metadata = rule.upload_metadata === true
  form.watch_mode = rule.watch_mode || 'auto'
  form.startup_scan_enabled = rule.startup_scan_enabled !== false
  form.processed_cache_ttl_seconds =
    typeof rule.processed_cache_ttl_seconds === 'number' ? rule.processed_cache_ttl_seconds : 600
  form.delete_source_after_success = rule.delete_source_after_success === true
  form.ignore_patterns = Array.isArray(rule.ignore_patterns) ? [...rule.ignore_patterns] : []
  form.overwrite_mode = rule.overwrite_mode || 'skip_same'
  form.strm_enabled = rule.strm_enabled !== false
  form.local_strm_path = rule.local_strm_path || ''
  form.custom_strm_config = rule.custom_strm_config === true
  form.strm_base_url = rule.strm_base_url || ''
  form.strm_url_path_mode = rule.strm_url_path_mode ?? -1
  form.video_exts = parseJsonStringArray(rule.video_exts_json)
  form.meta_exts = parseJsonStringArray(rule.meta_exts_json)
  form.exclude_names = parseJsonStringArray(rule.exclude_names_json)
  form.exclude_name_regexes = parseJsonStringArray(rule.exclude_name_regexes_json)
  Object.assign(
    minVideoSizeBaseline,
    createLosslessMiBBaseline(rule.min_video_size_bytes, { inheritValue: -1 }),
  )
  form.min_video_size_mib = minVideoSizeBaseline.displayMiB
  form.refresh_media_servers = rule.refresh_media_servers !== false
  if (bindingMode.value === 'bound' && selectedSyncPath.value) {
    applySyncPathToForm(selectedSyncPath.value, false)
  }
}

const buildPayload = (): SaveDirectoryUploadPayload => {
  const isBound = bindingMode.value === 'bound'
  const syncPath = isBound ? selectedSyncPath.value : undefined
  const includeStrmUrlConfig = form.strm_enabled && (!isBound || form.custom_strm_config)
  const includeCustomStrmFilters = form.strm_enabled && form.custom_strm_config
  return {
    sync_path_id: isBound ? (form.sync_path_id ?? null) : null,
    account_id: isBound ? (syncPath?.account_id ?? form.account_id ?? 0) : (form.account_id ?? 0),
    name: form.name.trim(),
    source_type: isBound
      ? (syncPath?.source_type as DirectoryUploadSourceType) || form.source_type
      : form.source_type,
    enabled: form.enabled,
    monitor_path: form.monitor_path.trim(),
    remote_root_path: form.remote_root_path,
    remote_root_id: form.remote_root_id.trim(),
    recursive: form.recursive,
    upload_metadata: form.upload_metadata,
    watch_mode: form.watch_mode,
    startup_scan_enabled: form.startup_scan_enabled,
    processed_cache_ttl_seconds: Number(form.processed_cache_ttl_seconds) || 0,
    delete_source_after_success: form.delete_source_after_success,
    ignore_patterns: [...form.ignore_patterns],
    overwrite_mode: form.overwrite_mode,
    strm_enabled: form.strm_enabled,
    local_strm_path: isBound
      ? (syncPath?.local_path ?? form.local_strm_path.trim())
      : form.local_strm_path.trim(),
    custom_strm_config: includeCustomStrmFilters,
    strm_base_url: includeStrmUrlConfig ? form.strm_base_url.trim() : '',
    strm_url_path_mode: includeStrmUrlConfig ? form.strm_url_path_mode : -1,
    video_exts: includeCustomStrmFilters ? [...form.video_exts] : [],
    meta_exts: includeCustomStrmFilters ? [...form.meta_exts] : [],
    exclude_names: includeCustomStrmFilters ? [...form.exclude_names] : [],
    exclude_name_regexes: includeCustomStrmFilters ? [...form.exclude_name_regexes] : [],
    min_video_size_bytes:
      form.min_video_size_mib < 0
        ? null
        : resolveLosslessBytes(minVideoSizeBaseline, form.min_video_size_mib),
    refresh_media_servers: form.refresh_media_servers,
  }
}

const loadSyncPaths = async () => {
  if (!syncPathsGate.isActive()) return
  const requestId = syncPathsGate.next()
  syncPathsLoading.value = true
  try {
    const data = await fetchSyncPaths(http, { page: 1, page_size: FETCH_ALL_PAGE_SIZE })
    if (!syncPathsGate.isCurrent(requestId)) return
    syncPaths.value = data.list
    if (bindingMode.value === 'bound' && form.sync_path_id) {
      const matched = cloudSyncPaths.value.find((item) => item.id === form.sync_path_id)
      if (matched) {
        applySyncPathToForm(matched, !isEditMode.value)
      }
    }
  } catch (error) {
    if (!syncPathsGate.isCurrent(requestId)) return
    const parsed = parseHttpError(error, { fallbackMessage: '加载同步目录列表失败' })
    if (parsed.shouldNotify) {
      console.error('加载同步目录列表失败：', parsed.diagnostics)
    }
  } finally {
    if (syncPathsGate.isCurrent(requestId)) {
      syncPathsLoading.value = false
    }
  }
}

const loadAccounts = async () => {
  if (!accountsGate.isActive()) return
  const requestId = accountsGate.next()
  accountsLoading.value = true
  try {
    const data = await listAccounts(http)
    if (!accountsGate.isCurrent(requestId)) return
    accounts.value = data
  } catch (error) {
    if (!accountsGate.isCurrent(requestId)) return
    reportAccountsError(error, '加载网盘账号列表失败')
  } finally {
    if (accountsGate.isCurrent(requestId)) {
      accountsLoading.value = false
    }
  }
}

const loadRule = async (id: number) => {
  if (!ruleGate.isActive()) return
  const requestId = ruleGate.next()
  formDirty.reset()
  loading.value = true
  loadError.value = ''
  ruleLoaded.value = false
  try {
    const rule = await getDirectoryUpload(http, id)
    if (!ruleGate.isCurrent(requestId)) return
    applyRuleToForm(rule)
    ruleLoaded.value = true
    formDirty.markSaved()
  } catch (error) {
    if (!ruleGate.isCurrent(requestId)) return
    formDirty.reset()
    const parsed = parseHttpError(error, {
      fallbackMessage: '加载目录监控规则失败',
      publicMessages: directoryUploadPublicMessages,
    })
    if (parsed.shouldNotify) {
      loadError.value = parsed.message
      console.error('加载目录监控规则失败：', parsed.diagnostics)
    }
  } finally {
    if (ruleGate.isCurrent(requestId)) {
      loading.value = false
    }
  }
}

const reloadRule = () => {
  if (routeId.value > 0) {
    void loadRule(routeId.value)
  }
}

const goBack = () => {
  void navigateBackOrReplace(router, { name: 'directory-uploads' })
}

const handleSubmit = async () => {
  if (!ruleGate.isActive() || !formRef.value || formDisabled.value || saving.value) return
  fieldErrors.value = {}
  try {
    await formRef.value.validate()
  } catch {
    void focusFirstInvalidField()
    return
  }

  if (bindingMode.value === 'bound' && selectedSyncPath.value) {
    if (!isRemotePathWithin(form.remote_root_path, selectedSyncPath.value.remote_path)) {
      fieldErrors.value = {
        remote_root_path: `远端上传目录必须位于 ${selectedSyncPath.value.remote_path} 下`,
      }
      ElMessage.error(fieldErrors.value.remote_root_path)
      return
    }
  }

  if (form.source_type === '115' && !form.remote_root_id.trim()) {
    fieldErrors.value = { remote_root_id: '请通过目录选择器选择 115 远端上传目录' }
    ElMessage.error(fieldErrors.value.remote_root_id)
    return
  }

  saving.value = true
  try {
    const payload = buildPayload()
    const result = isEditMode.value
      ? await updateDirectoryUpload(http, routeId.value, payload)
      : await createDirectoryUpload(http, payload)
    if (!ruleGate.isActive()) return
    formDirty.markSaved()
    showOperationResult(result, isEditMode.value ? '目录监控规则已更新' : '目录监控规则已创建', {
      includeFallbackWithWarnings: false,
    })
    void router.replace({ name: 'directory-uploads' })
  } catch (error) {
    if (!ruleGate.isActive()) return
    const parsed = parseHttpError(error, {
      fallbackMessage: isEditMode.value ? '更新目录监控规则失败' : '创建目录监控规则失败',
      publicMessages: directoryUploadPublicMessages,
    })
    if (!parsed.shouldNotify) return
    fieldErrors.value = toFieldErrorMap(parsed)
    console.error('保存目录监控规则失败：', parsed.diagnostics)
    ElMessage.error(parsed.message)
  } finally {
    if (ruleGate.isActive()) {
      saving.value = false
    }
  }
}

onMounted(async () => {
  if (hasInvalidRouteId.value) {
    formDirty.reset()
    return
  }
  if (isEditMode.value) {
    await Promise.all([loadSyncPaths(), loadAccounts(), loadRule(routeId.value)])
    if (ruleGate.isActive() && ruleLoaded.value) {
      formDirty.markSaved()
    }
    return
  }

  const querySyncPathId = Number(route.query.sync_path_id)
  if (Number.isInteger(querySyncPathId) && querySyncPathId > 0) {
    bindingMode.value = 'bound'
    form.sync_path_id = querySyncPathId
  }
  await Promise.all([loadSyncPaths(), loadAccounts()])
  if (ruleGate.isActive()) {
    formDirty.markSaved()
  }
})
</script>

<style scoped>
.directory-upload-form-page {
  width: 100%;
  min-width: 0;
}

.dirty-dot {
  color: var(--qms-status-waiting);
  font-size: 10px;
  line-height: 1;
}

.load-error-banner {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 10px;
  margin-top: 12px;
}

.load-error-banner :deep(.qms-settings-feedback-alert) {
  width: 100%;
}

.load-error-actions {
  display: flex;
  gap: 8px;
}

.load-error-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.full-width-select {
  width: 100%;
  max-width: 560px;
}

.limited-select {
  width: 260px;
  max-width: 100%;
}

.bound-summary {
  width: 100%;
  max-width: 560px;
  margin-top: 10px;
  padding: 10px 14px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.bound-summary__row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  font-size: var(--qms-font-size-caption, 12.5px);
}

.bound-summary__label {
  color: var(--qms-text-secondary);
  flex-shrink: 0;
}

.bound-summary__value {
  color: var(--qms-text-primary);
  text-align: right;
  word-break: break-word;
}

.bound-summary__code {
  color: var(--qms-text-primary);
  background: var(--qms-bg-surface);
  padding: 1px 6px;
  border-radius: 5px;
  border: 1px solid var(--qms-border-subtle);
  word-break: break-all;
}

.inline-code {
  padding: 1px 5px;
  border-radius: 5px;
  background: var(--qms-code-bg);
  color: var(--qms-text-primary);
  font-size: var(--qms-font-size-micro, 12px);
}

@media (max-width: 768px) {
  .bound-summary__row {
    flex-direction: column;
    align-items: flex-start;
    gap: 2px;
  }
}
</style>
