<template>
  <div class="main-content-container strm-content">
    <PageHeader />

    <!-- STRM 设置表单 -->
    <el-form
      :model="strmData"
      :rules="formRules"
      :label-position="checkIsMobile ? 'top' : 'left'"
      scroll-to-error
      class="strm-form"
      ref="formRef"
    >
      <SettingSection title="过滤规则" description="配置视频与元数据扩展名、最小体积及排除条件">
        <SettingRow
          layout="stacked"
          label="排除名称"
          prop="exclude_name_arr"
          description="完整匹配文件名（含扩展名）或目录名，不区分大小写；正则请填写下方“正则排除名称”。"
        >
          <MetadataExtInput
            v-model="strmData.exclude_name_arr"
            placeholder="输入名称后按回车添加"
            class="meta-ext-input limited-width-input"
            :autoAddDot="false"
            :disabled="strmLoading"
            clearable
          />
          <template #extra>
            <p>任一排除规则命中即跳过，目录命中时也跳过其下全部内容。</p>
            <p>列表为空时不按名称排除；清空后需保存才会生效。</p>
          </template>
        </SettingRow>

        <SettingRow layout="stacked" label="正则排除名称" prop="exclude_name_regex_arr">
          <StrmRegexInput
            v-model="strmData.exclude_name_regex_arr"
            :disabled="strmLoading"
            clearable
          />
        </SettingRow>

        <SettingRow
          layout="stacked"
          label="视频文件扩展名"
          prop="video_ext_arr"
          description="指定需要生成 STRM 文件的视频文件扩展名，如：.mp4、.mkv、.avi、.mov 等。"
        >
          <MetadataExtInput
            v-model="strmData.video_ext_arr"
            placeholder="输入扩展名后按回车添加，也可用逗号或分号分隔"
            class="meta-ext-input limited-width-input"
            :disabled="strmLoading"
            clearable
          />
          <template #extra>
            <p>列表为空并保存后使用配置默认扩展名，重新打开时会显示生效列表。</p>
          </template>
        </SettingRow>

        <SettingRow
          label="最小文件大小"
          prop="min_video_size"
          description="小于此大小的视频文件将不会生成 STRM 文件，设置为 0 表示不限制。"
        >
          <div class="number-field">
            <el-input-number
              v-model="strmData.min_video_size"
              :min="0"
              :step="1"
              :precision="0"
              controls-position="right"
              placeholder="输入最小文件大小"
              :disabled="strmLoading"
              class="compact-number-input qms-tabular"
            />
            <span class="field-unit">MB</span>
          </div>
        </SettingRow>

        <SettingRow
          layout="stacked"
          label="元数据扩展名"
          prop="meta_ext_arr"
          description="指定需要处理的元数据文件扩展名，如：.jpg、.nfo、.srt、.ass 等。"
        >
          <MetadataExtInput
            v-model="strmData.meta_ext_arr"
            placeholder="输入扩展名后按回车添加，也可用逗号或分号分隔"
            class="meta-ext-input limited-width-input"
            :disabled="strmLoading"
            clearable
          />
          <template #extra>
            <p>列表为空并保存后使用配置默认扩展名，重新打开时会显示生效列表。</p>
          </template>
        </SettingRow>
      </SettingSection>

      <SettingSection
        title="定时与访问地址"
        description="配置默认同步周期和 STRM 文件的基础访问地址"
      >
        <SettingRow layout="stacked" label="定时同步表达式" prop="cron" :error="cronError">
          <CronPreviewInput
            v-model="strmData.cron"
            placeholder="输入 Cron 表达式，如：0 2 * * *"
            :disabled="strmLoading"
            input-class="limited-width-input"
            :examples="cronExamples"
            :times="cronTimes"
            :times-loading="cronTimesLoading"
          />
        </SettingRow>

        <SettingRow
          layout="stacked"
          label="STRM 直连地址"
          prop="strm_base_url"
          description="STRM 文件将使用此地址作为基础 URL，通常填写部署 QMediaSync 机器的 IP 和端口（如：http://192.168.1.100:12333），请确保媒体服务器可以访问。"
        >
          <el-input
            v-model="strmData.strm_base_url"
            placeholder="输入 HTTP 地址，如：http://192.168.1.100:8080"
            :disabled="strmLoading"
            @input="updateStrmExample"
            class="limited-width-input qms-mono"
          />
          <template v-if="strmExample" #extra>
            <div class="strm-example-inline">
              <span class="example-label">示例：</span>
              <code class="example-url qms-mono">{{ strmExample }}</code>
              <CopyTextButton
                :text="strmExample"
                label="复制"
                aria-label="复制 STRM 示例地址"
                size="small"
              />
            </div>
          </template>
        </SettingRow>
      </SettingSection>

      <SettingSection
        title="元数据与播放"
        description="控制本地元数据同步策略、路径附带与播放加速行为"
      >
        <SettingRow label="下载元数据" prop="download_meta">
          <template #description>
            <p>选择“是”时，同步会下载本地缺失且未被排除的元数据文件。</p>
            <p>
              选择“否”时，同步不会下载缺失的元数据，<strong class="emphasis-strong"
                >后续元数据处理也会跳过：已存在的保留，新增的不上传</strong
              >。
            </p>
          </template>
          <el-radio-group v-model="strmData.download_meta" @change="changeDownloadMeta">
            <el-radio-button :value="1">是</el-radio-button>
            <el-radio-button :value="0">否</el-radio-button>
          </el-radio-group>
        </SettingRow>

        <SettingRow
          label="网盘不存在的元数据"
          prop="upload_meta"
          description="排除规则优先：命中的文件或整个目录不生成 STRM、不下载、不上传、不清理本地文件。"
        >
          <el-radio-group v-model="strmData.upload_meta">
            <el-radio-button :value="2" :disabled="strmData.download_meta === 0"
              >删除</el-radio-button
            >
            <el-radio-button :value="1" :disabled="strmData.download_meta === 0"
              >上传</el-radio-button
            >
            <el-radio-button :value="0">保留</el-radio-button>
          </el-radio-group>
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
                <code>extrafanart</code
                >、<code>exfanarts</code>、<code>extrafanarts</code>、<code>extras</code>、<code>specials</code>、<code>shorts</code>、<code>scenes</code>、<code>featurettes</code>、<code
                  >behind the scenes</code
                >、<code>trailers</code>、<code>interviews</code>、<code>subs</code>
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
          <el-radio-group v-model="strmData.check_meta_mtime">
            <el-radio-button :value="1">是</el-radio-button>
            <el-radio-button :value="0">否</el-radio-button>
          </el-radio-group>
        </SettingRow>

        <SettingRow
          label="网盘不存在的空目录"
          prop="delete_dir"
          description="同步完成后，删除本地存在但网盘不存在的空目录。"
        >
          <el-radio-group v-model="strmData.delete_dir">
            <el-radio-button :value="1">删除</el-radio-button>
            <el-radio-button :value="0">不删除</el-radio-button>
          </el-radio-group>
        </SettingRow>

        <SettingRow
          label="给 STRM 链接添加路径"
          prop="add_path"
          description="可在 STRM 链接中附加完整原始路径或仅附加文件名，便于排查问题，也可兼容部分播放器。"
        >
          <el-radio-group v-model="strmData.add_path" @change="updateStrmExample">
            <el-radio-button :value="1">完整路径</el-radio-button>
            <el-radio-button :value="2">文件名</el-radio-button>
            <el-radio-button :value="3">不添加</el-radio-button>
          </el-radio-group>
        </SettingRow>

        <SettingRow label="启用 STRM 预加载" prop="strm_preload_enabled">
          <template #description>
            <p>
              提前准备播放链接，减少点击播放和接着看下一集时的等待。适用于 Emby 302
              和飞牛影视反代，默认关闭，会增加少量网盘请求。
            </p>
            <p>部分播放器可能无法使用预加载功能。</p>
          </template>
          <el-radio-group v-model="strmData.strm_preload_enabled" :disabled="strmLoading">
            <el-radio-button :value="1">启用</el-radio-button>
            <el-radio-button :value="0">关闭</el-radio-button>
          </el-radio-group>
        </SettingRow>

        <SettingRow
          label="启用 115 多端播放"
          prop="multi_playback_enabled"
          description="实验性功能，目前只在部分播放器有效，最多支持两个设备；开启后同文件多 IP 播放仍可能触发 115 风控，请谨慎开启。"
        >
          <el-radio-group
            v-model="strmData.multi_playback_enabled"
            :disabled="strmLoading || strmData.local_proxy === 1"
          >
            <el-radio-button :value="1">启用</el-radio-button>
            <el-radio-button :value="0">关闭</el-radio-button>
          </el-radio-group>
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
          <el-radio-group v-model="strmData.local_proxy">
            <el-radio-button :value="1">启用</el-radio-button>
            <el-radio-button :value="0">关闭</el-radio-button>
          </el-radio-group>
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

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              type="primary"
              @click="saveStrmConfig"
              :loading="strmLoading"
              :disabled="!strmConfigLoaded"
              size="large"
              :icon="Check"
            >
              保存 STRM 配置
            </el-button>
            <el-button v-if="!strmConfigLoaded" :loading="strmLoading" @click="loadStrmConfig">
              重新加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </SettingSection>

      <!-- STRM 配置状态显示 -->
      <SettingsFeedbackAlert :status="strmStatus" class="strm-status" @close="strmStatus = null" />

      <SettingSection
        class="strm-webhook-section"
        title="STRM Webhook"
        description="外部自动化触发 STRM 同步的实验性能力"
      >
        <div class="webhook-notice-body">
          <el-alert
            type="warning"
            show-icon
            :closable="false"
            class="webhook-warning"
            title="STRM Webhook 仍处于测试阶段"
            description="当前仅支持 115 网盘，接口字段和处理行为后续可能调整。请求字段、示例和边界说明请查看正式文档，建议先在少量目录验证后再接入自动化流程。"
          />
        </div>
      </SettingSection>
    </el-form>

    <SettingsDirtyBar
      :dirty="isDirty"
      :saving="strmLoading"
      :save-disabled="!strmConfigLoaded"
      save-label="保存 STRM 配置"
      @save="saveStrmConfig"
      @discard="discardStrmChanges"
    />
  </div>
</template>

<script setup lang="ts">
import { useHttpClient } from '@/http/client'
import { Check } from '@element-plus/icons-vue'
import { onBeforeUnmount, onMounted, reactive, ref, watch, useTemplateRef } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { useDeviceType } from '@/composables/useDeviceType'
import { cloneSettingsValue, useSettingsDirty } from '@/composables/useSettingsDirty'
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import PageHeader from '@/components/common/PageHeader.vue'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import CronPreviewInput from '@/components/common/CronPreviewInput.vue'
import MetadataExtInput from '@/components/common/MetadataExtInput.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert, {
  type SettingsFeedback,
} from '@/components/common/SettingsFeedbackAlert.vue'
import StrmRegexInput from '@/components/sync/StrmRegexInput.vue'
import { strmRegexListError } from '@/utils/strmRegex'
import { parseHttpError } from '@/http/errors'
import {
  fetchStrmSettings,
  saveStrmSettings,
  fetchCronTimes,
  strmRegexValidationIssue,
  systemSettingsPublicMessages,
  type StrmSettings,
} from '@/api/systemSettings'

const { isMobile: checkIsMobile } = useDeviceType()
const http = useHttpClient()

// 表单引用
const formRef = useTemplateRef<FormInstance>('formRef')

// STRM 配置相关状态
const strmLoading = ref(false)
const strmConfigLoaded = ref(false)
const strmStatus = ref<SettingsFeedback | null>(null)
const strmExample = ref('')

// Cron 下次执行时间相关状态
const cronTimes = ref<(string | number)[]>([])
const cronTimesLoading = ref(false)
const cronError = ref('')
let pageActive = true
const cronRequestGate = createActiveRequestGate(() => pageActive)
let cronTimer: ReturnType<typeof setTimeout> | undefined

const cronExamples = [
  { expr: '0 0 * * *', desc: '每天 0 点执行' },
  { expr: '0 */6 * * *', desc: '每 6 小时执行一次' },
  { expr: '0 2 * * *', desc: '每天凌晨 2 点执行' },
  { expr: '0 0 * * 0', desc: '每周日 0 点执行' },
] as const

// 默认 STRM 配置
const defaultStrmData: StrmSettings = {
  video_ext_arr: ['.mp4', '.mkv', '.avi', '.mov', '.wmv', '.flv', '.webm', '.m4v', '.3gp', '.ts'],
  min_video_size: 50, // 默认 50 MB
  meta_ext_arr: ['.jpg', '.jpeg', '.png', '.webp', '.nfo', '.srt', '.ass', '.svg', '.sup', '.lrc'],
  cron: '30 * * * *',
  strm_base_url: '',
  upload_meta: 0, // 默认保留
  download_meta: 1, // 默认下载元数据
  delete_dir: 0, // 默认不删除
  strm_preload_enabled: 0,
  multi_playback_enabled: 0,
  local_proxy: 0, // 是否启用本地代理
  exclude_name_arr: [], // 排除名称列表，默认为空
  exclude_name_regex_arr: [],
  add_path: 3, // 默认不添加路径
  check_meta_mtime: 0, // 检查元数据的修改时间
}

const strmData = reactive<StrmSettings>({ ...defaultStrmData })
const { isDirty, markSaved, reset: resetDirty, discard } = useSettingsDirty(strmData)

const discardStrmChanges = () => {
  if (!discard()) return
  updateStrmExample()
  formRef.value?.clearValidate()
}

// 表单验证规则
const formRules: FormRules = {
  exclude_name_regex_arr: [
    {
      validator: (rule, value: string[], callback) => {
        const error = strmRegexListError(value)
        callback(error ? new Error(error) : undefined)
      },
      trigger: 'change',
    },
  ],
  min_video_size: [
    { required: true, message: '请输入最小文件大小', trigger: 'blur' },
    {
      validator: (rule, value, callback) => {
        if (value < 0) {
          callback(new Error('文件大小不能小于 0'))
        } else {
          callback()
        }
      },
      trigger: 'blur',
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

// 更新 STRM 示例
const updateStrmExample = () => {
  if (strmData.strm_base_url) {
    // 生成示例 STRM 文件内容
    const baseUrl = strmData.strm_base_url.replace(/\/$/, '') // 移除末尾斜杠
    strmExample.value = `${baseUrl}/115/url/video.mp4?pickcode=d6tkyd62bmngxx5bg&userid=5323423`
    if (strmData.add_path === 1) {
      strmExample.value += '&path=Media%2F电影%2F华语电影%2F让子弹飞%2F让子弹飞.mp4'
    } else if (strmData.add_path === 2) {
      strmExample.value += '&path=让子弹飞.mp4'
    }
  } else {
    strmExample.value = ''
  }
}

// 保存 STRM 配置
const saveStrmConfig = async () => {
  if (!strmConfigLoaded.value || strmLoading.value) return
  // 验证表单
  if (!formRef.value) return

  try {
    await formRef.value.validate()
  } catch {
    return
  }

  try {
    strmLoading.value = true
    strmStatus.value = null

    const savedSnapshot = cloneSettingsValue(strmData)
    const result = await saveStrmSettings(http, strmData)
    markSaved(savedSnapshot)
    strmStatus.value = {
      title: result.warnings.length ? 'STRM 配置已保存，尚未完全生效' : 'STRM 配置已保存',
      type: result.warnings.length ? 'warning' : 'success',
      description: [
        result.message?.trim(),
        ...result.warnings,
        '配置已保存；STRM 后处理从下一小批任务起使用新配置，完整同步在本轮结束前继续使用原配置；播放设置用于后续播放请求。',
      ]
        .filter(Boolean)
        .join('；'),
    }
  } catch (error) {
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存 STRM 配置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('保存 STRM 配置失败：', parsed.diagnostics)
    const issue = strmRegexValidationIssue(parsed)
    strmStatus.value = {
      title: '保存 STRM 配置失败',
      type: 'error',
      description: issue
        ? `正则排除名称第 ${issue.position} 条：${issue.reason === 'empty' ? '正则表达式不能为空' : '正则表达式无效，请检查 Go 正则语法'}`
        : parsed.message,
    }
  } finally {
    strmLoading.value = false
  }
}

// 加载 STRM 配置
const loadStrmConfig = async () => {
  if (strmLoading.value) return
  strmStatus.value = null
  try {
    strmLoading.value = true
    const config = await fetchStrmSettings(http)

    if (config) {
      strmData.video_ext_arr = config.video_ext_arr
      strmData.min_video_size = config.min_video_size
      strmData.meta_ext_arr = config.meta_ext_arr
      strmData.cron = config.cron
      strmData.strm_base_url = config.strm_base_url
      strmData.download_meta = config.download_meta
      strmData.upload_meta = config.upload_meta
      strmData.delete_dir = config.delete_dir
      strmData.strm_preload_enabled = config.strm_preload_enabled ?? 0
      strmData.multi_playback_enabled = config.multi_playback_enabled ?? 0
      strmData.local_proxy = config.local_proxy
      strmData.exclude_name_arr = config.exclude_name_arr
      strmData.exclude_name_regex_arr = config.exclude_name_regex_arr || []
      strmData.add_path = config.add_path
      strmData.check_meta_mtime = config.check_meta_mtime

      // 更新示例
      updateStrmExample()

      strmConfigLoaded.value = true
      markSaved()
      void loadCronTimes()
    }
  } catch (error) {
    if (!strmConfigLoaded.value) resetDirty()
    const parsed = parseHttpError(error, {
      fallbackMessage: '加载 STRM 配置失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('加载 STRM 配置失败：', parsed.diagnostics)
    strmStatus.value = {
      title: '加载 STRM 配置失败',
      type: 'error',
      description: parsed.message,
      reveal: false,
    }
  } finally {
    strmLoading.value = false
  }
}

// 查询 Cron 下次执行时间
const loadCronTimes = async () => {
  if (!pageActive) return
  clearTimeout(cronTimer)
  const requestId = cronRequestGate.next()
  cronError.value = ''
  if (!strmData.cron.trim()) {
    cronTimes.value = []
    cronTimesLoading.value = false
    return
  }

  try {
    cronTimesLoading.value = true
    const times = await fetchCronTimes(http, strmData.cron)
    if (!cronRequestGate.isCurrent(requestId)) return
    cronTimes.value = times
  } catch (error) {
    if (!cronRequestGate.isCurrent(requestId)) return
    cronTimes.value = []
    const parsed = parseHttpError(error, {
      fallbackMessage: '查询 Cron 执行时间失败，请稍后重试',
      publicMessages: systemSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('查询 Cron 执行时间失败：', parsed.diagnostics)
    cronError.value = parsed.message
  } finally {
    if (cronRequestGate.isCurrent(requestId)) cronTimesLoading.value = false
  }
}

const changeDownloadMeta = () => {
  if (strmData.download_meta === 0) {
    strmData.upload_meta = 0
  }
}

// 监听 Cron 表达式变化
watch(
  () => strmData.cron,
  (newCron) => {
    cronRequestGate.invalidate()
    clearTimeout(cronTimer)
    cronTimes.value = []
    cronError.value = ''
    cronTimesLoading.value = false
    if (strmConfigLoaded.value && newCron.trim())
      cronTimer = setTimeout(() => void loadCronTimes(), 300)
  },
  { flush: 'sync' },
)

onMounted(() => {
  loadStrmConfig()
})

onBeforeUnmount(() => {
  pageActive = false
  cronRequestGate.invalidate()
  clearTimeout(cronTimer)
})
</script>

<style scoped>
.strm-content {
  max-width: 860px;
  min-width: 0;
}

.strm-form :deep(.strm-regex-input .el-tag) {
  background: var(--qms-brand-soft);
  color: var(--qms-brand);
}

.number-field {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.compact-number-input {
  width: 150px;
}

.field-unit {
  font-size: 13px;
  color: var(--qms-text-secondary);
  flex-shrink: 0;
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
  font-size: 12px;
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
  font-size: 12.5px;
}

.example-label {
  color: var(--qms-text-secondary);
  font-weight: 500;
}

.example-url {
  padding: 2px 8px;
  border-radius: 6px;
  border: 1px solid var(--qms-border-subtle);
  background: var(--qms-bg-surface);
  color: var(--qms-brand);
  word-break: break-all;
}

.strm-status {
  margin-top: 16px;
}

.strm-webhook-section {
  margin-top: 20px;
}

.webhook-notice-body {
  padding: 16px 20px;
}

.webhook-warning {
  border-radius: var(--qms-radius-inner);
}

@media (max-width: 640px) {
  .number-field {
    width: 100%;
  }

  .compact-number-input {
    flex: 1;
    width: auto;
  }

  .webhook-notice-body {
    padding: 14px 16px;
  }
}
</style>
