<template>
  <div class="main-content-container strm-content">
    <PageHeader />

    <!-- 卡片一：STRM 生成默认规则 -->
    <el-form
      ref="defaultsFormRef"
      :model="defaultsData"
      :rules="defaultsFormRules"
      :label-position="checkIsMobile ? 'top' : 'left'"
      scroll-to-error
      class="strm-form"
      @submit.prevent="saveDefaultsConfig"
    >
      <SettingSection
        title="STRM 生成默认规则"
        description="全局默认的 STRM 生成与过滤规则，可在单个同步目录中单独覆盖"
      >
        <SettingRow
          layout="stacked"
          label="STRM 直连地址"
          prop="strm_base_url"
          description="STRM 文件将使用此地址作为基础 URL，通常填写部署 QMediaSync 机器的 IP 和端口（如：http://192.168.1.100:12333），请确保媒体服务器可以访问。"
        >
          <el-input
            v-model="defaultsData.strm_base_url"
            inputmode="url"
            autocomplete="off"
            :spellcheck="false"
            autocapitalize="off"
            autocorrect="off"
            placeholder="http://192.168.1.100:12333"
            :disabled="defaultsBusy"
            class="setting-url-input qms-mono"
            @input="updateStrmExample"
          />
          <template v-if="strmExample" #extra>
            <div class="strm-example-inline">
              <span class="example-label">示例：</span>
              <code class="example-url qms-mono">{{ strmExample }}</code>
            </div>
          </template>
        </SettingRow>

        <SettingRow layout="stacked" label="定时同步表达式" prop="cron" :error="cronError">
          <CronPreviewInput
            v-model="defaultsData.cron"
            placeholder="输入 Cron 表达式，如：0 2 * * *"
            :disabled="defaultsBusy"
            :examples="DEFAULT_CRON_PRESET_EXAMPLES"
            :times="cronTimes"
            :times-loading="cronTimesLoading"
          />
        </SettingRow>

        <SettingRow
          label="最小文件大小"
          prop="min_video_size_mib"
          description="小于此大小的视频文件将不会生成 STRM 文件，设置为 0 表示不限制。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="defaultsData.min_video_size_mib"
              :min="0"
              :max="MAX_SAFE_MIB"
              :step="1"
              controls-position="right"
              placeholder="输入最小文件大小"
              :disabled="defaultsBusy"
              class="setting-number-input qms-tabular"
              @update:model-value="minVideoSizeBaseline.edited = true"
            />
            <span class="field-unit">MB</span>
          </div>
          <template v-if="minVideoSizeExactHint" #extra>
            <p>{{ minVideoSizeExactHint }}</p>
          </template>
        </SettingRow>

        <SettingRow
          layout="stacked"
          label="视频文件扩展名"
          prop="video_ext_arr"
          description="指定需要生成 STRM 文件的视频文件扩展名，如：.mp4、.mkv、.avi、.mov 等。"
        >
          <MetadataExtInput
            v-model="defaultsData.video_ext_arr"
            placeholder="输入扩展名后按回车，支持逗号/分号分隔"
            class="meta-ext-input setting-wide-input"
            :disabled="defaultsBusy"
            clearable
          />
          <template #extra>
            <p>列表为空并保存后使用配置默认扩展名，重新打开时会显示生效列表。</p>
          </template>
        </SettingRow>

        <SettingRow
          layout="stacked"
          label="元数据扩展名"
          prop="meta_ext_arr"
          description="指定需要处理的元数据文件扩展名，如：.jpg、.nfo、.srt、.ass 等。"
        >
          <MetadataExtInput
            v-model="defaultsData.meta_ext_arr"
            placeholder="输入扩展名后按回车，支持逗号/分号分隔"
            class="meta-ext-input setting-wide-input"
            :disabled="defaultsBusy"
            clearable
          />
          <template #extra>
            <p>列表为空并保存后使用配置默认扩展名，重新打开时会显示生效列表。</p>
          </template>
        </SettingRow>

        <SettingRow
          layout="stacked"
          label="排除名称"
          prop="exclude_name_arr"
          description="完整匹配文件名（含扩展名）或目录名，不区分大小写；正则请填写下方“正则排除名称”。"
        >
          <MetadataExtInput
            v-model="defaultsData.exclude_name_arr"
            placeholder="输入名称后按回车添加"
            class="meta-ext-input setting-wide-input"
            :autoAddDot="false"
            :disabled="defaultsBusy"
            clearable
          />
          <template #extra>
            <p>任一排除规则命中即跳过，目录命中时也跳过其下全部内容。</p>
            <p>列表为空时不按名称排除；清空后需保存才会生效。</p>
          </template>
        </SettingRow>

        <SettingRow layout="stacked" label="正则排除名称" prop="exclude_name_regex_arr">
          <StrmRegexInput
            v-model="defaultsData.exclude_name_regex_arr"
            class="setting-wide-input"
            :disabled="defaultsBusy"
            clearable
          />
        </SettingRow>

        <SettingRow label="下载元数据" prop="download_meta">
          <template #description>
            <p>选择“是”时，同步会下载本地缺失且未被排除的元数据文件。</p>
            <p>
              选择“否”时，同步不会下载缺失的元数据，<strong class="emphasis-strong"
                >后续元数据处理也会跳过：已存在的保留，新增的不上传</strong
              >。
            </p>
          </template>
          <el-segmented
            v-model="defaultsData.download_meta"
            :options="YES_NO_OPTIONS"
            :disabled="defaultsBusy"
            class="qms-segmented--natural"
            aria-label="下载元数据"
            @change="changeDownloadMeta"
          />
        </SettingRow>

        <SettingRow
          label="网盘不存在的元数据"
          prop="upload_meta"
          description="排除规则优先：命中的文件或整个目录不生成 STRM、不下载、不上传、不清理本地文件。"
        >
          <el-segmented
            v-model="defaultsData.upload_meta"
            :options="uploadMetaOptions"
            :disabled="defaultsBusy"
            class="qms-segmented--natural"
            aria-label="网盘不存在的元数据"
          />
          <template #extra>
            <p>
              删除：本地存在但网盘不存在时，删除本地文件；保留：不处理本地文件，即使网盘中已经不存在。
            </p>
            <p>
              上传：普通父目录在网盘存在时上传；已删除、移动或改名导致原路径不存在时，删除本地文件。115
              同步只在所属影片、剧名或季目录仍在原位置时补建附属目录，无法确认时保留本地文件。
            </p>
            <details class="setting-details">
              <summary>可补建后上传的附属目录清单</summary>
              <p>
                未命中排除规则时，以下附属目录可补建后上传：
                <template v-for="(dir, index) in STRM_AUXILIARY_META_DIRS" :key="dir"
                  ><template v-if="index > 0">、</template><code>{{ dir }}</code></template
                >
              </p>
            </details>
          </template>
        </SettingRow>

        <SettingRow label="检查元数据修改时间" prop="check_meta_mtime">
          <template #description>
            <p>选择“是”时会比较网盘和本地文件的修改时间：</p>
            <p>1. 网盘文件修改时间比本地文件新，则下载网盘文件替换本地文件；</p>
            <p>2. 网盘文件修改时间比本地文件旧，则上传本地文件到网盘。</p>
          </template>
          <el-segmented
            v-model="defaultsData.check_meta_mtime"
            :options="YES_NO_OPTIONS"
            :disabled="defaultsBusy"
            class="qms-segmented--natural"
            aria-label="检查元数据修改时间"
          />
        </SettingRow>

        <SettingRow
          label="网盘不存在的空目录"
          prop="delete_dir"
          description="同步完成后，删除本地存在但网盘不存在的空目录。"
        >
          <el-segmented
            v-model="defaultsData.delete_dir"
            :options="DELETE_DIR_OPTIONS"
            :disabled="defaultsBusy"
            class="qms-segmented--natural"
            aria-label="网盘不存在的空目录"
          />
        </SettingRow>

        <SettingRow
          label="给 STRM 链接添加路径"
          prop="add_path"
          description="可在 STRM 链接中附加完整原始路径或仅附加文件名，便于排查问题，也可兼容部分播放器。"
        >
          <el-segmented
            v-model="defaultsData.add_path"
            :options="ADD_PATH_OPTIONS"
            :disabled="defaultsBusy"
            class="qms-segmented--natural"
            aria-label="给 STRM 链接添加路径"
            @change="updateStrmExample"
          />
        </SettingRow>

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              type="primary"
              native-type="submit"
              size="large"
              :icon="Check"
              :loading="defaultsSaving"
              :disabled="!defaultsLoaded || defaultsBusy"
              @click.prevent="saveDefaultsConfig"
            >
              保存默认规则
            </el-button>
            <el-button
              v-if="!defaultsLoaded"
              size="large"
              :loading="defaultsLoading"
              @click="loadStrmDefaults"
            >
              重新加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </SettingSection>
    </el-form>

    <SettingsFeedbackAlert
      :status="defaultsLoadError"
      class="strm-status"
      @close="defaultsLoadError = null"
    />

    <!-- 卡片二：STRM 播放与加速（全局生效） -->
    <el-form
      ref="playbackFormRef"
      :model="playbackData"
      :rules="playbackFormRules"
      :label-position="checkIsMobile ? 'top' : 'left'"
      scroll-to-error
      class="strm-form playback-form"
      @submit.prevent="savePlaybackConfig"
    >
      <SettingSection
        title="STRM 播放与加速（全局生效）"
        description="全局控制播放预加载、115 多端播放、本地代理转发与播放链接检查，保存后立即对后续播放请求生效"
      >
        <SettingRow label="启用 STRM 预加载" prop="strm_preload_enabled">
          <template #description>
            <p>
              提前准备播放链接，减少点击播放和接着看下一集时的等待。适用于 Emby 302
              和飞牛影视反代，默认关闭，会增加少量网盘请求。
            </p>
            <p>部分播放器可能无法使用预加载功能。</p>
          </template>
          <el-segmented
            v-model="playbackData.strm_preload_enabled"
            :options="ENABLE_DISABLE_OPTIONS"
            :disabled="playbackBusy"
            class="qms-segmented--natural"
            aria-label="启用 STRM 预加载"
          />
        </SettingRow>

        <SettingRow
          label="启用 115 多端播放"
          prop="multi_playback_enabled"
          description="实验性功能，目前只在部分播放器有效，最多支持两个设备；开启后同文件多 IP 播放仍可能触发 115 风控，请谨慎开启。"
        >
          <el-segmented
            v-model="playbackData.multi_playback_enabled"
            :options="ENABLE_DISABLE_OPTIONS"
            :disabled="playbackBusy || playbackData.local_proxy === 1"
            class="qms-segmented--natural"
            aria-label="启用 115 多端播放"
          />
          <template #extra>
            <p>
              多台设备同时播放同一个 115 文件时，自动在网盘
              <code class="qms-mono">/多端播放</code>
              目录创建临时文件获取直链，临时文件会自动清理。
            </p>
            <p>
              开启下方“启用本地代理播放”后，播放流量经本系统转发，115
              不会感知多端，此开关自动失效并保留原设置；使用 8095 端口（Emby
              代理）播放时仍按本开关执行。
            </p>
          </template>
        </SettingRow>

        <SettingRow
          label="启用本地代理播放"
          prop="local_proxy"
          description="使用 Emby 8096 端口播放时开启后流量经 QMediaSync 代理，可解决部分播放器 UA 不一致导致无法播放的问题。"
        >
          <el-segmented
            v-model="playbackData.local_proxy"
            :options="ENABLE_DISABLE_OPTIONS"
            :disabled="playbackBusy"
            class="qms-segmented--natural"
            aria-label="启用本地代理播放"
          />
          <template #extra>
            <p>
              如果使用本项目的 Emby 代理 8095
              端口播放，除百度网盘外，其他网盘不受此开关影响（等同于关闭）。
            </p>
            <p>
              百度网盘默认不支持 302。如果使用 8095 播放，且播放器不支持百度网盘 302，请开启此开关。
            </p>
          </template>
        </SettingRow>

        <SettingRow
          label="115 播放链接检查"
          prop="url_validity_check_enabled"
          description="播放命中 115 缓存直链时，先检查链接是否仍然有效再返回。关闭后直接使用缓存链接，可减少一次探测请求。"
        >
          <el-switch
            v-model="playbackData.url_validity_check_enabled"
            :active-value="1"
            :inactive-value="0"
            :disabled="playbackBusy"
            aria-label="115 播放链接检查"
          />
        </SettingRow>

        <SettingRow
          label="链接检查超时"
          prop="url_validity_check_timeout_seconds"
          description="115 播放链接检查的总超时时间，范围 1 到 9 秒，默认 3 秒；仅作用于 115 网盘，不影响百度网盘和 OpenList。"
        >
          <div class="setting-number-control">
            <el-input-number
              v-model="playbackData.url_validity_check_timeout_seconds"
              :min="THREAD_LIMITS.urlValidityCheckTimeout.min"
              :max="THREAD_LIMITS.urlValidityCheckTimeout.max"
              :step="1"
              :precision="0"
              controls-position="right"
              :disabled="playbackBusy || playbackData.url_validity_check_enabled !== 1"
              class="setting-number-input qms-tabular"
            />
            <span class="field-unit">秒</span>
          </div>
        </SettingRow>

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              type="primary"
              native-type="submit"
              size="large"
              :icon="Check"
              :loading="playbackSaving"
              :disabled="!playbackLoaded || playbackBusy"
              @click.prevent="savePlaybackConfig"
            >
              保存播放设置
            </el-button>
            <el-button
              v-if="!playbackLoaded"
              size="large"
              :loading="playbackLoading"
              @click="loadPlaybackConfig"
            >
              重新加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </SettingSection>
    </el-form>

    <SettingsFeedbackAlert
      :status="playbackLoadError"
      class="playback-status"
      @close="playbackLoadError = null"
    />

    <SettingsDirtyBar
      :dirty="anyDirty"
      :saving="defaultsSaving || playbackSaving"
      :save-disabled="dirtySaveDisabled"
      :message="dirtyMessage"
      :save-label="dirtySaveLabel"
      @save="saveDirtySections"
      @discard="discardDirtySections"
    />
  </div>
</template>

<script setup lang="ts">
import { useHttpClient } from '@/http/client'
import { Check } from '@element-plus/icons-vue'
import { computed, nextTick, onMounted, reactive, ref, useTemplateRef } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useCronPreview } from '@/composables/useCronPreview'
import { useDeviceType } from '@/composables/useDeviceType'
import { useScopedSettingsFeedback } from '@/composables/useScopedSettingsFeedback'
import { cloneSettingsValue, useSettingsDirty } from '@/composables/useSettingsDirty'
import { THREAD_LIMITS } from '@/constants/validation'
import PageHeader from '@/components/common/PageHeader.vue'
import CronPreviewInput, {
  DEFAULT_CRON_PRESET_EXAMPLES,
} from '@/components/common/CronPreviewInput.vue'
import MetadataExtInput from '@/components/common/MetadataExtInput.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert from '@/components/common/SettingsFeedbackAlert.vue'
import type { SettingsFeedback } from '@/utils/settingsFeedback'
import StrmRegexInput from '@/components/sync/StrmRegexInput.vue'
import {
  BYTES_PER_MIB,
  createLosslessMiBBaseline,
  formatExactBytesHint,
  MAX_SAFE_MIB,
  resolveLosslessBytes,
  type LosslessMiBBaseline,
} from '@/utils/fileSizeUtils'
import { strmRegexListError } from '@/utils/strmRegex'
import { buildStrmExampleUrl, STRM_AUXILIARY_META_DIRS } from '@/utils/strmExampleUtils'
import { validateIntegerRange } from '@/utils/formValidation'
import { parseHttpError } from '@/http/errors'
import {
  fetchPlaybackSettings,
  fetchStrmDefaults,
  savePlaybackSettings,
  saveStrmDefaults,
  strmRegexValidationIssue,
  systemSettingsPublicMessages,
  type PlaybackSettings,
  type SaveStrmDefaultsPayload,
} from '@/api/systemSettings'

const YES_NO_OPTIONS = [
  { label: '是', value: 1 },
  { label: '否', value: 0 },
]

const DELETE_DIR_OPTIONS = [
  { label: '删除', value: 1 },
  { label: '不删除', value: 0 },
]

const ADD_PATH_OPTIONS = [
  { label: '完整路径', value: 1 },
  { label: '文件名', value: 2 },
  { label: '不添加', value: 3 },
]

const ENABLE_DISABLE_OPTIONS = [
  { label: '启用', value: 1 },
  { label: '关闭', value: 0 },
]

const uploadMetaOptions = computed(() => [
  { label: '删除', value: 2, disabled: defaultsData.download_meta === 0 },
  { label: '上传', value: 1, disabled: defaultsData.download_meta === 0 },
  { label: '保留', value: 0 },
])

type StrmDefaultsFormModel = Omit<
  SaveStrmDefaultsPayload,
  'local_proxy' | 'min_video_size_bytes'
> & {
  min_video_size_mib: number | null
}

interface StrmDefaultsDirtySnapshot {
  form: StrmDefaultsFormModel
  minVideoSizeBytes: number | null
}

interface PlaybackFormModel {
  local_proxy: 0 | 1
  multi_playback_enabled: 0 | 1
  strm_preload_enabled: 0 | 1
  url_validity_check_enabled: 0 | 1
  url_validity_check_timeout_seconds: number | null
}

const { isMounted, isActive, close, notify } = useScopedSettingsFeedback([
  'strm-defaults',
  'strm-playback',
])
const { isMobile: checkIsMobile } = useDeviceType()
const http = useHttpClient()

const defaultsFormRef = useTemplateRef<FormInstance>('defaultsFormRef')
const playbackFormRef = useTemplateRef<FormInstance>('playbackFormRef')
const defaultsRequestGate = useActiveRequestGate()
const playbackRequestGate = useActiveRequestGate()

// 卡片一：STRM 生成默认规则
const defaultsLoading = ref(false)
const defaultsSaving = ref(false)
const defaultsLoaded = ref(false)
const defaultsLoadError = ref<SettingsFeedback | null>(null)
const strmExample = ref('')
const defaultsBusy = computed(() => defaultsLoading.value || defaultsSaving.value)

const defaultStrmDefaults: StrmDefaultsFormModel = {
  video_ext_arr: ['.mp4', '.mkv', '.avi', '.mov', '.wmv', '.flv', '.webm', '.m4v', '.3gp', '.ts'],
  min_video_size_mib: 100,
  meta_ext_arr: ['.jpg', '.jpeg', '.png', '.webp', '.nfo', '.srt', '.ass', '.svg', '.sup', '.lrc'],
  cron: '30 * * * *',
  strm_base_url: '',
  upload_meta: 0,
  download_meta: 1,
  delete_dir: 0,
  exclude_name_arr: [],
  exclude_name_regex_arr: [],
  add_path: 3,
  check_meta_mtime: 0,
}

const defaultsData = reactive<StrmDefaultsFormModel>({
  ...defaultStrmDefaults,
  video_ext_arr: [...defaultStrmDefaults.video_ext_arr],
  meta_ext_arr: [...defaultStrmDefaults.meta_ext_arr],
  exclude_name_arr: [...defaultStrmDefaults.exclude_name_arr],
  exclude_name_regex_arr: [...defaultStrmDefaults.exclude_name_regex_arr],
})

const minVideoSizeBaseline = reactive<LosslessMiBBaseline>(
  createLosslessMiBBaseline(100 * BYTES_PER_MIB),
)
const minVideoSizeExactHint = computed(() => formatExactBytesHint(minVideoSizeBaseline))

const {
  cronTimes,
  cronTimesLoading,
  cronError,
  refresh: loadCronTimes,
} = useCronPreview({
  http,
  expression: () => defaultsData.cron,
  enabled: defaultsLoaded,
  debounceMs: 300,
  trim: false,
  fallbackMessage: '查询 Cron 执行时间失败，请稍后重试',
})

const defaultsDirty = useSettingsDirty<StrmDefaultsDirtySnapshot>(
  () => ({
    form: { ...defaultsData },
    minVideoSizeBytes: resolveLosslessBytes(minVideoSizeBaseline, defaultsData.min_video_size_mib),
  }),
  {
    restore(snapshot) {
      Object.assign(defaultsData, snapshot.form)
      minVideoSizeBaseline.edited = false
    },
  },
)

// 卡片二：STRM 播放与加速（全局生效）
const playbackLoading = ref(false)
const playbackSaving = ref(false)
const playbackLoaded = ref(false)
const playbackLoadError = ref<SettingsFeedback | null>(null)
const playbackBusy = computed(() => playbackLoading.value || playbackSaving.value)

const defaultPlaybackData: PlaybackFormModel = {
  local_proxy: 0,
  multi_playback_enabled: 0,
  strm_preload_enabled: 0,
  url_validity_check_enabled: 1,
  url_validity_check_timeout_seconds: 3,
}

const playbackData = reactive<PlaybackFormModel>({ ...defaultPlaybackData })
const playbackDirty = useSettingsDirty(playbackData)

// 合并脏状态提示条
const anyDirty = computed(() => defaultsDirty.isDirty.value || playbackDirty.isDirty.value)
const dirtySaveDisabled = computed(() => {
  if (defaultsDirty.isDirty.value && (!defaultsLoaded.value || defaultsBusy.value)) return true
  if (playbackDirty.isDirty.value && (!playbackLoaded.value || playbackBusy.value)) return true
  return false
})
const dirtyMessage = computed(() => {
  if (defaultsDirty.isDirty.value && playbackDirty.isDirty.value) {
    return 'STRM 默认规则与播放设置均有未保存的更改'
  }
  if (defaultsDirty.isDirty.value) {
    return 'STRM 生成默认规则有未保存的更改'
  }
  return 'STRM 播放与加速设置有未保存的更改'
})
const dirtySaveLabel = computed(() => {
  if (defaultsDirty.isDirty.value && playbackDirty.isDirty.value) return '保存全部更改'
  if (defaultsDirty.isDirty.value) return '保存默认规则'
  return '保存播放设置'
})

const defaultsFormRules: FormRules = {
  exclude_name_regex_arr: [
    {
      validator: (_rule, value: string[], callback) => {
        const error = strmRegexListError(value)
        callback(error ? new Error(error) : undefined)
      },
      trigger: 'change',
    },
  ],
  min_video_size_mib: [
    { required: true, message: '请输入最小文件大小', trigger: 'blur' },
    {
      validator: (_rule, value: unknown, callback) => {
        if (
          resolveLosslessBytes(minVideoSizeBaseline, typeof value === 'number' ? value : null) ===
          null
        ) {
          callback(new Error('文件大小必须是大于等于 0 的有效数字'))
        } else {
          callback()
        }
      },
      trigger: ['blur', 'change'],
    },
  ],
  cron: [{ required: true, message: '请输入定时同步表达式', trigger: 'blur' }],
  strm_base_url: [
    { required: true, message: '请输入 STRM 直连地址', trigger: 'blur' },
    {
      pattern: /^https?:\/\/.+/,
      message: '请输入有效的 HTTP 或 HTTPS 地址',
      trigger: 'blur',
    },
  ],
}

const validateValidityCheckTimeout = (value: unknown): string | null =>
  validateIntegerRange(
    value,
    THREAD_LIMITS.urlValidityCheckTimeout.min,
    THREAD_LIMITS.urlValidityCheckTimeout.max,
    '链接检查超时',
  )

const playbackFormRules: FormRules = {
  url_validity_check_timeout_seconds: [
    {
      validator: (_rule, value: unknown, callback) => {
        const error = validateValidityCheckTimeout(value)
        callback(error ? new Error(error) : undefined)
      },
      trigger: ['blur', 'change'],
    },
  ],
}

const focusFirstInvalidField = async (formInstance: FormInstance | null) => {
  await nextTick()
  const root = formInstance?.$el as HTMLElement | undefined
  if (!root) return
  const target = root.querySelector<HTMLElement>(
    '.el-form-item.is-error input:not([disabled]):not([type="hidden"]), .el-form-item.is-error textarea:not([disabled]), .el-form-item.is-error [tabindex]:not([tabindex="-1"]), .el-form-item.is-error button:not([disabled])',
  )
  target?.focus?.()
}

const updateStrmExample = () => {
  strmExample.value = buildStrmExampleUrl(defaultsData.strm_base_url, defaultsData.add_path)
}

const changeDownloadMeta = () => {
  if (defaultsData.download_meta === 0) {
    defaultsData.upload_meta = 0
  }
}

const discardDefaultsChanges = () => {
  if (!defaultsDirty.discard()) return
  updateStrmExample()
  defaultsFormRef.value?.clearValidate()
}

const discardPlaybackChanges = () => {
  if (!playbackDirty.discard()) return
  playbackFormRef.value?.clearValidate()
}

const discardDirtySections = () => {
  if (defaultsDirty.isDirty.value) discardDefaultsChanges()
  if (playbackDirty.isDirty.value) discardPlaybackChanges()
}

const saveDefaultsConfig = async (): Promise<boolean> => {
  if (!defaultsLoaded.value || defaultsBusy.value || !defaultsFormRef.value) return false

  try {
    await defaultsFormRef.value.validate()
  } catch {
    void focusFirstInvalidField(defaultsFormRef.value)
    return false
  }
  if (!isActive()) return false
  close('strm-defaults')

  try {
    defaultsSaving.value = true
    const minVideoSizeBytes = resolveLosslessBytes(
      minVideoSizeBaseline,
      defaultsData.min_video_size_mib,
    )
    if (minVideoSizeBytes === null) return false
    const snapshot = cloneSettingsValue(defaultsData)
    const payload: SaveStrmDefaultsPayload = {
      video_ext_arr: snapshot.video_ext_arr,
      min_video_size_bytes: minVideoSizeBytes,
      meta_ext_arr: snapshot.meta_ext_arr,
      cron: snapshot.cron,
      strm_base_url: snapshot.strm_base_url,
      upload_meta: snapshot.upload_meta,
      download_meta: snapshot.download_meta,
      delete_dir: snapshot.delete_dir,
      exclude_name_arr: snapshot.exclude_name_arr,
      exclude_name_regex_arr: snapshot.exclude_name_regex_arr,
      add_path: snapshot.add_path,
      check_meta_mtime: snapshot.check_meta_mtime,
    }
    const result = await saveStrmDefaults(http, payload)
    if (!isActive()) return false
    const persistedBytes =
      typeof result.data?.min_video_size_bytes === 'number'
        ? result.data.min_video_size_bytes
        : minVideoSizeBytes
    Object.assign(minVideoSizeBaseline, createLosslessMiBBaseline(persistedBytes))
    defaultsData.min_video_size_mib = minVideoSizeBaseline.displayMiB
    defaultsDirty.markSaved({
      form: {
        ...snapshot,
        min_video_size_mib: minVideoSizeBaseline.displayMiB,
      },
      minVideoSizeBytes: minVideoSizeBaseline.rawBytes,
    })
    notify(
      {
        title: result.warnings.length ? 'STRM 默认规则已保存，尚未完全生效' : 'STRM 默认规则已保存',
        type: result.warnings.length ? 'warning' : 'success',
        description: [
          result.message?.trim(),
          ...result.warnings,
          'STRM 后处理从下一批任务起使用新规则，完整同步在本轮结束前继续使用原规则。',
        ]
          .filter(Boolean)
          .join('；'),
      },
      { scope: 'strm-defaults' },
    )
    return true
  } catch (error) {
    if (!isActive()) return false
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存 STRM 默认规则失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return false
    console.error('保存 STRM 默认规则失败：', parsed.diagnostics)
    const issue = strmRegexValidationIssue(parsed)
    notify(
      {
        title: '保存 STRM 默认规则失败',
        type: 'error',
        description: issue
          ? `正则排除名称第 ${issue.position} 条：${issue.reason === 'empty' ? '正则表达式不能为空' : '正则表达式无效，请检查 Go 正则语法'}`
          : parsed.message,
      },
      { scope: 'strm-defaults' },
    )
    return false
  } finally {
    if (isMounted()) defaultsSaving.value = false
  }
}

const savePlaybackConfig = async (): Promise<boolean> => {
  if (!playbackLoaded.value || playbackBusy.value || !playbackFormRef.value) return false

  const timeoutError = validateValidityCheckTimeout(playbackData.url_validity_check_timeout_seconds)
  if (timeoutError) {
    await playbackFormRef.value.validate().catch(() => false)
    void focusFirstInvalidField(playbackFormRef.value)
    notify(
      {
        title: '保存播放设置失败',
        type: 'error',
        description: timeoutError,
      },
      { scope: 'strm-playback' },
    )
    return false
  }

  try {
    await playbackFormRef.value.validate()
  } catch {
    void focusFirstInvalidField(playbackFormRef.value)
    return false
  }
  if (!isActive()) return false
  close('strm-playback')

  try {
    playbackSaving.value = true
    const payload: PlaybackSettings = {
      local_proxy: playbackData.local_proxy,
      multi_playback_enabled: playbackData.multi_playback_enabled,
      strm_preload_enabled: playbackData.strm_preload_enabled,
      url_validity_check_enabled: playbackData.url_validity_check_enabled,
      url_validity_check_timeout_seconds: playbackData.url_validity_check_timeout_seconds as number,
    }
    const savedSnapshot = cloneSettingsValue(playbackData)
    const result = await savePlaybackSettings(http, payload)
    if (!isActive()) return false
    playbackDirty.markSaved(savedSnapshot)
    notify(
      {
        title: result.warnings.length ? '播放设置已保存，尚未完全生效' : '播放设置已保存',
        type: result.warnings.length ? 'warning' : 'success',
        description: [
          result.message?.trim(),
          ...result.warnings,
          '设置已全局生效，将用于后续播放请求。',
        ]
          .filter(Boolean)
          .join('；'),
      },
      { scope: 'strm-playback' },
    )
    return true
  } catch (error) {
    if (!isActive()) return false
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存播放设置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return false
    console.error('保存播放设置失败：', parsed.diagnostics)
    notify(
      {
        title: '保存播放设置失败',
        type: 'error',
        description: parsed.message,
      },
      { scope: 'strm-playback' },
    )
    return false
  } finally {
    if (isMounted()) playbackSaving.value = false
  }
}

const saveDirtySections = async () => {
  if (defaultsDirty.isDirty.value) {
    await saveDefaultsConfig()
  }
  if (playbackDirty.isDirty.value) {
    await savePlaybackConfig()
  }
}

const loadStrmDefaults = async () => {
  if (defaultsBusy.value || !defaultsRequestGate.isActive()) return
  const requestId = defaultsRequestGate.next()
  defaultsLoadError.value = null
  try {
    defaultsLoading.value = true
    const config = await fetchStrmDefaults(http)
    if (!defaultsRequestGate.isCurrent(requestId)) return

    defaultsData.video_ext_arr = Array.isArray(config.video_ext_arr)
      ? [...config.video_ext_arr]
      : []
    Object.assign(minVideoSizeBaseline, createLosslessMiBBaseline(config.min_video_size_bytes ?? 0))
    defaultsData.min_video_size_mib = minVideoSizeBaseline.displayMiB
    defaultsData.meta_ext_arr = Array.isArray(config.meta_ext_arr) ? [...config.meta_ext_arr] : []
    defaultsData.cron = config.cron ?? ''
    defaultsData.strm_base_url = config.strm_base_url ?? ''
    defaultsData.download_meta = config.download_meta ?? 1
    defaultsData.upload_meta = config.upload_meta ?? 0
    defaultsData.delete_dir = config.delete_dir ?? 0
    defaultsData.exclude_name_arr = Array.isArray(config.exclude_name_arr)
      ? [...config.exclude_name_arr]
      : []
    defaultsData.exclude_name_regex_arr = Array.isArray(config.exclude_name_regex_arr)
      ? [...config.exclude_name_regex_arr]
      : []
    defaultsData.add_path = config.add_path ?? 3
    defaultsData.check_meta_mtime = config.check_meta_mtime ?? 0

    updateStrmExample()
    defaultsLoaded.value = true
    defaultsDirty.markSaved()
    void loadCronTimes()
  } catch (error) {
    if (!defaultsRequestGate.isCurrent(requestId)) return
    if (!defaultsLoaded.value) defaultsDirty.reset()
    const parsed = parseHttpError(error, {
      fallbackMessage: '加载 STRM 默认规则失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('加载 STRM 默认规则失败：', parsed.diagnostics)
    if (!defaultsLoaded.value) {
      defaultsLoadError.value = {
        title: '加载 STRM 默认规则失败',
        type: 'error',
        description: parsed.message,
      }
    }
  } finally {
    if (defaultsRequestGate.isCurrent(requestId)) {
      defaultsLoading.value = false
    }
  }
}

const loadPlaybackConfig = async () => {
  if (playbackBusy.value || !playbackRequestGate.isActive()) return
  const requestId = playbackRequestGate.next()
  playbackLoadError.value = null
  try {
    playbackLoading.value = true
    const config = await fetchPlaybackSettings(http)
    if (!playbackRequestGate.isCurrent(requestId)) return

    playbackData.local_proxy = config.local_proxy === 1 ? 1 : 0
    playbackData.multi_playback_enabled = config.multi_playback_enabled === 1 ? 1 : 0
    playbackData.strm_preload_enabled = config.strm_preload_enabled === 1 ? 1 : 0
    playbackData.url_validity_check_enabled = config.url_validity_check_enabled === 0 ? 0 : 1
    playbackData.url_validity_check_timeout_seconds =
      typeof config.url_validity_check_timeout_seconds === 'number' &&
      Number.isInteger(config.url_validity_check_timeout_seconds) &&
      config.url_validity_check_timeout_seconds >= THREAD_LIMITS.urlValidityCheckTimeout.min &&
      config.url_validity_check_timeout_seconds <= THREAD_LIMITS.urlValidityCheckTimeout.max
        ? config.url_validity_check_timeout_seconds
        : 3

    playbackLoaded.value = true
    playbackDirty.markSaved()
  } catch (error) {
    if (!playbackRequestGate.isCurrent(requestId)) return
    if (!playbackLoaded.value) playbackDirty.reset()
    const parsed = parseHttpError(error, {
      fallbackMessage: '加载播放与加速设置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('加载播放与加速设置失败：', parsed.diagnostics)
    if (!playbackLoaded.value) {
      playbackLoadError.value = {
        title: '加载播放与加速设置失败',
        type: 'error',
        description: parsed.message,
      }
    }
  } finally {
    if (playbackRequestGate.isCurrent(requestId)) {
      playbackLoading.value = false
    }
  }
}

onMounted(() => {
  void Promise.all([loadStrmDefaults(), loadPlaybackConfig()])
})
</script>

<style scoped>
.strm-content {
  min-width: 0;
}

.playback-form {
  margin-top: 24px;
}

.strm-form :deep(.strm-regex-input .el-tag) {
  background: var(--qms-brand-soft);
  color: var(--qms-brand);
}

.emphasis-strong {
  color: var(--qms-text-primary);
  font-weight: 600;
}

.setting-details {
  margin-top: 6px;
}

.setting-details summary {
  cursor: pointer;
  color: var(--qms-brand);
  font-weight: 500;
}

.setting-details p {
  margin-top: 6px;
}

.strm-form :deep(.qms-setting-row__extra code:not(.example-url)) {
  padding: 1px 5px;
  border-radius: 5px;
  background: var(--qms-code-bg);
  color: var(--qms-text-primary);
  font-size: var(--qms-font-size-micro, 12px);
}

.strm-example-inline {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  border-radius: var(--qms-radius-control);
  border: 1px solid var(--qms-border-subtle);
  background: var(--qms-bg-grouped);
  font-size: var(--qms-font-size-caption, 12.5px);
}

.strm-status,
.playback-status {
  margin-top: 16px;
}
</style>
