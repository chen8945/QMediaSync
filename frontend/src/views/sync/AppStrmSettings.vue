<template>
  <div class="main-content-container strm-content">
    <PageHeader />

    <!-- STRM 设置卡片 -->
    <el-form
      :model="strmData"
      :rules="formRules"
      :label-position="checkIsMobile ? 'top' : 'left'"
      :label-width="180"
      class="strm-form"
      ref="formRef"
    >
      <section class="qms-card strm-section-card">
        <header class="strm-section-header">
          <h2 class="strm-section-title">过滤规则</h2>
          <p class="strm-section-subtitle">配置视频与元数据扩展名、最小体积及排除条件</p>
        </header>

        <!-- 排除名称 -->
        <el-form-item label="排除名称" prop="exclude_name_arr">
          <MetadataExtInput
            v-model="strmData.exclude_name_arr"
            placeholder="输入名称后按回车添加"
            class="meta-ext-input limited-width-input"
            :autoAddDot="false"
            :disabled="strmLoading"
            clearable
          />
          <div class="form-help">
            <p>完整匹配文件名（含扩展名）或目录名，不区分大小写；正则请填写下方“正则排除名称”。</p>
            <p>任一排除规则命中即跳过，目录命中时也跳过其下全部内容。</p>
            <p>列表为空时不按名称排除；清空后需保存才会生效。</p>
          </div>
        </el-form-item>
        <el-form-item label="正则排除名称" prop="exclude_name_regex_arr">
          <StrmRegexInput
            v-model="strmData.exclude_name_regex_arr"
            :disabled="strmLoading"
            clearable
          />
        </el-form-item>
        <!-- 视频文件扩展名 -->
        <el-form-item label="视频文件扩展名" prop="video_ext_arr">
          <MetadataExtInput
            v-model="strmData.video_ext_arr"
            placeholder="输入扩展名后按回车添加，也可用逗号或分号分隔"
            class="meta-ext-input limited-width-input"
            :disabled="strmLoading"
            clearable
          />
          <div class="form-help">
            <p>指定需要生成 STRM 文件的视频文件扩展名，如：.mp4、.mkv、.avi、.mov 等</p>
            <p>列表为空并保存后使用配置默认扩展名，重新打开时会显示生效列表。</p>
          </div>
        </el-form-item>

        <!-- 最小文件大小 -->
        <el-form-item label="最小文件大小 (MB)" prop="min_video_size">
          <el-input-number
            v-model="strmData.min_video_size"
            :min="0"
            :step="1"
            :precision="0"
            placeholder="输入最小文件大小"
            :disabled="strmLoading"
            class="limited-width-input"
          />
          <div class="form-help">
            <p>小于此大小的视频文件将不会生成 STRM 文件，单位为 MB。设置为 0 表示不限制文件大小</p>
          </div>
        </el-form-item>

        <!-- 元数据扩展名 -->
        <el-form-item label="元数据扩展名" prop="meta_ext_arr">
          <MetadataExtInput
            v-model="strmData.meta_ext_arr"
            placeholder="输入扩展名后按回车添加，也可用逗号或分号分隔"
            class="meta-ext-input limited-width-input"
            :disabled="strmLoading"
            clearable
          />
          <div class="form-help">
            <p>指定需要处理的元数据文件扩展名，如：.jpg、.nfo、.srt、.ass 等</p>
            <p>列表为空并保存后使用配置默认扩展名，重新打开时会显示生效列表。</p>
          </div>
        </el-form-item>
      </section>

      <section class="qms-card strm-section-card">
        <header class="strm-section-header">
          <h2 class="strm-section-title">定时与访问地址</h2>
          <p class="strm-section-subtitle">配置默认同步周期和 STRM 文件的基础访问地址</p>
        </header>

        <!-- 定时同步表达式 -->
        <el-form-item label="定时同步表达式" prop="cron" :error="cronError">
          <el-input
            v-model="strmData.cron"
            placeholder="输入 Cron 表达式，如：0 2 * * *"
            :disabled="strmLoading"
            class="limited-width-input"
          />
          <div class="form-help">
            <p><strong>常用示例：</strong></p>
            <ul class="cron-examples">
              <li v-for="item in cronExamples" :key="item.expr" class="cron-example-item">
                <code class="qms-mono">{{ item.expr }}</code>
                <span>- {{ item.desc }}</span>
                <CopyTextButton
                  :text="item.expr"
                  label="复制"
                  :aria-label="`复制 Cron 示例 ${item.expr}`"
                  size="small"
                />
              </li>
            </ul>

            <!-- 下次执行时间显示 -->
            <div v-if="cronTimes.length > 0" class="cron-next-times">
              <p><strong>下 5 次执行时间：</strong></p>
              <div v-loading="cronTimesLoading" class="cron-times-list">
                <div v-for="(time, index) in cronTimes" :key="index" class="cron-time-item">
                  <el-tag type="info" size="small" class="qms-tabular">{{ time }}</el-tag>
                </div>
              </div>
            </div>
          </div>
        </el-form-item>

        <!-- STRM 直连地址 -->
        <el-form-item label="STRM 直连地址" prop="strm_base_url">
          <el-input
            v-model="strmData.strm_base_url"
            placeholder="输入 HTTP 地址，如：http://192.168.1.100:8080"
            :disabled="strmLoading"
            @input="updateStrmExample"
            class="limited-width-input"
          />
          <div v-if="strmExample" class="strm-example-inline">
            <span class="example-label">示例：</span>
            <code class="example-url qms-mono">{{ strmExample }}</code>
            <CopyTextButton
              :text="strmExample"
              label="复制"
              aria-label="复制 STRM 示例地址"
              size="small"
            />
          </div>
          <div class="form-help">
            <p>STRM 文件将使用此地址作为基础 URL，请确保媒体服务器可以访问此地址</p>
            <p>通常填写部署 QMediaSync 机器的 IP 和端口，如：http://192.168.1.100:12333</p>
          </div>
        </el-form-item>
      </section>

      <section class="qms-card strm-section-card">
        <header class="strm-section-header">
          <h2 class="strm-section-title">元数据与播放</h2>
          <p class="strm-section-subtitle">控制本地元数据同步策略、路径附带与播放加速行为</p>
        </header>

        <el-form-item label="下载元数据" prop="download_meta">
          <el-radio-group v-model="strmData.download_meta" @change="changeDownloadMeta">
            <el-radio-button :value="1">是</el-radio-button>
            <el-radio-button :value="0">否</el-radio-button>
          </el-radio-group>
          <div class="form-help">
            <p>选择“是”时，同步会下载本地缺失且未被排除的元数据文件</p>
            <p>
              选择“否”时，同步不会下载缺失的元数据，<strong class="emphasis-strong"
                >后续元数据处理也会跳过：已存在的保留，新增的不上传</strong
              >
            </p>
          </div>
        </el-form-item>

        <!-- 同步完是否上传网盘不存在的元数据 -->
        <el-form-item label="网盘不存在的元数据" prop="upload_meta">
          <el-radio-group v-model="strmData.upload_meta">
            <el-radio-button :value="2" :disabled="strmData.download_meta === 0"
              >删除</el-radio-button
            >
            <el-radio-button :value="1" :disabled="strmData.download_meta === 0"
              >上传</el-radio-button
            >
            <el-radio-button :value="0">保留</el-radio-button>
          </el-radio-group>
          <div class="form-help">
            <p>排除规则优先：命中的文件或整个目录不生成 STRM、不下载、不上传、不清理本地文件。</p>
            <p>删除：本地存在但网盘不存在时，删除本地文件</p>
            <p>
              上传：普通父目录在网盘存在时上传；已删除、移动或改名导致原路径不存在时，删除本地文件。
            </p>
            <p>
              未命中排除规则时，以下附属目录可补建后上传：
              <code>extrafanart</code
              >、<code>exfanarts</code>、<code>extrafanarts</code>、<code>extras</code>、<code>specials</code>、<code>shorts</code>、<code>scenes</code>、<code>featurettes</code>、<code
                >behind the scenes</code
              >、<code>trailers</code>、<code>interviews</code>、<code>subs</code>
            </p>
            <p>
              115 同步只在所属影片、剧名或季目录仍在原位置时补建附属目录，无法确认时保留本地文件。
            </p>
            <p>保留：不处理本地文件，即使网盘中已经不存在</p>
          </div>
        </el-form-item>
        <el-form-item label="检查元数据修改时间" prop="check_meta_mtime">
          <el-radio-group v-model="strmData.check_meta_mtime">
            <el-radio-button :value="1">是</el-radio-button>
            <el-radio-button :value="0">否</el-radio-button>
          </el-radio-group>
          <div class="form-help">
            <p>
              选择“是”时会比较网盘和本地文件的修改时间：<br />
              &nbsp;&nbsp;&nbsp;&nbsp;1. 网盘文件修改时间比本地文件新，则下载网盘文件替换本地文件<br />
              &nbsp;&nbsp;&nbsp;&nbsp;2. 网盘文件修改时间比本地文件旧，则上传本地文件到网盘
            </p>
          </div>
        </el-form-item>
        <!-- 同步完是否删除网盘不存在的空目录 -->
        <el-form-item label="网盘不存在的空目录" prop="delete_dir">
          <el-radio-group v-model="strmData.delete_dir">
            <el-radio-button :value="1">删除</el-radio-button>
            <el-radio-button :value="0">不删除</el-radio-button>
          </el-radio-group>
          <div class="form-help">
            <p>同步完成后，删除本地存在但网盘不存在的空目录</p>
          </div>
        </el-form-item>

        <el-form-item label="给 STRM 链接添加路径" prop="add_path">
          <el-radio-group v-model="strmData.add_path" @change="updateStrmExample">
            <el-radio-button :value="1">完整路径</el-radio-button>
            <el-radio-button :value="2">文件名</el-radio-button>
            <el-radio-button :value="3">不添加</el-radio-button>
          </el-radio-group>
          <div class="form-help">
            <p>可在 STRM 链接中附加完整原始路径或仅附加文件名，便于排查问题，也可兼容部分播放器</p>
          </div>
        </el-form-item>

        <el-form-item label="启用 STRM 预加载" prop="strm_preload_enabled">
          <el-radio-group v-model="strmData.strm_preload_enabled" :disabled="strmLoading">
            <el-radio-button :value="1">启用</el-radio-button>
            <el-radio-button :value="0">关闭</el-radio-button>
          </el-radio-group>
          <div class="form-help">
            <p>
              提前准备播放链接，减少点击播放和接着看下一集时的等待。适用于 Emby 302
              和飞牛影视反代，默认关闭，会增加少量网盘请求。
            </p>
            <p>部分播放器可能无法使用预加载功能。</p>
          </div>
        </el-form-item>

        <el-form-item label="启用 115 多端播放" prop="multi_playback_enabled">
          <el-radio-group
            v-model="strmData.multi_playback_enabled"
            :disabled="strmLoading || strmData.local_proxy === 1"
          >
            <el-radio-button :value="1">启用</el-radio-button>
            <el-radio-button :value="0">关闭</el-radio-button>
          </el-radio-group>
          <div class="form-help">
            <p>该功能目前仅为实验性功能，目前只在部分播放器有效，解决方法还没找到，请谨慎开启。</p>
            <p>
              用于解决 115 对同一文件多端同时播放的限制，但是最多只支持两个设备；开启后同文件多 IP
              播放仍可能触发 115 风控，请谨慎开启。
            </p>
            <p>
              多台设备同时播放同一个 115 文件时，自动在网盘 /多端播放
              目录创建临时文件获取直链，临时文件会自动清理。
            </p>
            <p>
              开启下方"启用本地代理播放"后，播放流量经本系统转发，115
              不会感知多端，此开关自动失效并保留原设置；使用 8095 端口（Emby
              代理）播放时仍按本开关执行。
            </p>
          </div>
        </el-form-item>

        <el-form-item label="启用本地代理播放" prop="local_proxy">
          <el-radio-group v-model="strmData.local_proxy">
            <el-radio-button :value="1">启用</el-radio-button>
            <el-radio-button :value="0">关闭</el-radio-button>
          </el-radio-group>
          <div class="form-help">
            <p>
              如果使用本项目的 Emby 代理 8095
              端口播放，除百度网盘外，其他网盘不受此开关影响（等同于关闭）。
            </p>
            <p>
              如果使用 Emby 8096 端口播放，开启后流量会经过 QMediaSync 代理，可解决部分播放器因 UA
              不一致导致无法播放的问题。
            </p>
            <p>
              百度网盘默认不支持 302。如果使用 8095 播放，且播放器不支持百度网盘 302，请开启此开关。
            </p>
          </div>
        </el-form-item>
      </section>

      <!-- 保存和重置按钮 -->
      <div class="strm-actions">
        <el-button
          type="success"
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
      </div>

      <!-- STRM 配置状态显示 -->
      <el-alert
        v-if="strmStatus"
        ref="feedbackRef"
        :title="strmStatus.title"
        :type="strmStatus.type"
        :description="strmStatus.description"
        :closable="true"
        @close="strmStatus = null"
        show-icon
        class="strm-status"
      />

      <section class="qms-card strm-section-card">
        <header class="strm-section-header">
          <h2 class="strm-section-title">STRM Webhook</h2>
          <p class="strm-section-subtitle">外部自动化触发 STRM 同步的实验性能力</p>
        </header>
        <el-alert
          type="warning"
          show-icon
          :closable="false"
          class="webhook-warning"
          title="STRM Webhook 仍处于测试阶段"
          description="当前仅支持 115 网盘，接口字段和处理行为后续可能调整。请求字段、示例和边界说明请查看正式文档，建议先在少量目录验证后再接入自动化流程。"
        />
      </section>
    </el-form>
  </div>
</template>

<script setup lang="ts">
import { useHttpClient } from '@/http/client'
import { Check } from '@element-plus/icons-vue'
import { onBeforeUnmount, onMounted, reactive, ref, watch, useTemplateRef } from 'vue'
import type { FormInstance, FormRules } from 'element-plus'
import { useDeviceType } from '@/composables/useDeviceType'
import { useFeedbackScroll } from '@/composables/useFeedbackScroll'
import { createActiveRequestGate } from '@/composables/useActiveRequestGate'
import PageHeader from '@/components/common/PageHeader.vue'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import MetadataExtInput from '@/components/common/MetadataExtInput.vue'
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

interface StrmStatus {
  title: string
  type: 'success' | 'warning' | 'error' | 'info'
  description: string
}
const { isMobile: checkIsMobile } = useDeviceType()
const http = useHttpClient()

// 表单引用
const formRef = useTemplateRef<FormInstance>('formRef')

// STRM 配置相关状态
const strmLoading = ref(false)
const strmConfigLoaded = ref(false)
const strmStatus = ref<StrmStatus | null>(null)
const { feedbackRef, revealFeedback } = useFeedbackScroll(strmStatus)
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

    const result = await saveStrmSettings(http, strmData)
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
    void revealFeedback()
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
      void loadCronTimes()
    }
  } catch (error) {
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
.strm-form {
  display: flex;
  flex-direction: column;
  gap: 20px;
}

.strm-section-card {
  padding: 20px 24px;
}

.strm-section-header {
  margin-bottom: 18px;
  padding-bottom: 12px;
  border-bottom: 1px solid var(--qms-hairline);
}

.strm-section-title {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
  color: var(--qms-text-primary);
  line-height: 1.4;
}

.strm-section-subtitle {
  margin: 3px 0 0;
  font-size: 12.5px;
  color: var(--qms-text-secondary);
}

.strm-section-card :deep(.el-form-item:last-child) {
  margin-bottom: 0;
}

.emphasis-strong {
  color: var(--qms-text-primary);
  font-weight: 600;
}

.cron-examples {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin: 8px 0;
  padding-left: 18px;
}

.cron-example-item {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  color: var(--qms-text-secondary);
}

.cron-example-item code {
  padding: 2px 6px;
  border-radius: 6px;
  background: var(--qms-code-bg);
  color: var(--qms-brand);
}

.cron-next-times {
  margin-top: 12px;
  padding-top: 10px;
  border-top: 1px dashed var(--qms-border-subtle);
}

.cron-times-list {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 8px;
}

.strm-example-inline {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  margin-top: 8px;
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

.strm-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px;
}

.strm-status,
.webhook-warning {
  border-radius: var(--qms-radius-inner);
}

@media (max-width: 768px) {
  .strm-section-card {
    padding: 16px;
    border-radius: var(--qms-radius-inner);
  }
}
</style>
