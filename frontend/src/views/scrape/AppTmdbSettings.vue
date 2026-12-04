<template>
  <div class="main-content-container tmdb-settings-container">
    <PageHeader />

    <section class="qms-card tmdb-card">
      <el-form
        :model="formData"
        :label-position="checkIsMobile ? 'top' : 'left'"
        :label-width="120"
        class="tmdb-form"
      >
        <el-form-item label="启用代理" prop="tmdbEnableProxy">
          <el-switch
            v-model="formData.tmdbEnableProxy"
            active-text="启用"
            inactive-text="禁用"
            :disabled="loading"
          />
          <div class="form-help">如果当前环境可以直连 https://api.tmdb.org，请保持关闭</div>
        </el-form-item>

        <el-form-item label="TMDB 接口地址" prop="tmdbUrl">
          <el-input
            v-model="formData.tmdbUrl"
            placeholder="留空使用默认值：https://api.tmdb.org"
            :disabled="loading"
            maxlength="255"
          />
          <div class="form-help">可填写镜像地址，不确定时可以留空</div>
        </el-form-item>

        <el-form-item label="TMDB 图片地址" prop="tmdbImageUrl">
          <el-input
            v-model="formData.tmdbImageUrl"
            placeholder="留空使用默认值：https://image.tmdb.org"
            :disabled="loading"
            maxlength="255"
          />
          <div class="form-help">可填写镜像地址，不确定时可以留空</div>
        </el-form-item>

        <el-form-item label="TMDB 密钥" prop="tmdbApiKey">
          <el-input
            v-model="formData.tmdbApiKey"
            placeholder="系统已内置默认 Key，留空也可使用；填写自己的更稳定"
            type="password"
            :disabled="loading"
            show-password
            maxlength="255"
          />
          <div class="form-help">TMDB API Key，用于刮削元数据；不确定时可以留空</div>
        </el-form-item>

        <el-form-item label="fanart.tv API Key" prop="fanartApiKey">
          <el-input
            v-model="formData.fanartApiKey"
            placeholder="系统已内置默认 Key，留空也可使用；填写自己的更稳定"
            type="password"
            :disabled="loading"
            show-password
            maxlength="255"
          />
          <div class="form-help">fanart.tv API Key，用于刮削艺术图；不确定时可以留空</div>
        </el-form-item>

        <el-form-item label="首选元数据语言" prop="tmdbLanguage">
          <el-radio-group v-model="formData.tmdbLanguage" :disabled="loading" size="large">
            <el-radio-button value="zh-CN">中文</el-radio-button>
            <el-radio-button value="en-US">英文</el-radio-button>
          </el-radio-group>
          <div class="form-help">如果首选语言没有数据，则获取英文数据</div>
        </el-form-item>
        <el-form-item label="首选图片语言" prop="tmdbImageLanguage">
          <el-radio-group v-model="formData.tmdbImageLanguage" :disabled="loading" size="large">
            <el-radio-button value="zh-CN">中文</el-radio-button>
            <el-radio-button value="en-US">英文</el-radio-button>
          </el-radio-group>
          <div class="form-help">如果首选语言没有数据，则获取英文图片</div>
        </el-form-item>

        <ResponsiveActionBar :is-mobile="checkIsMobile" class="settings-action-bar">
          <template #actions>
            <el-button
              type="primary"
              @click="testConnection"
              :loading="testing"
              size="large"
              :icon="Refresh"
            >
              测试连通性
            </el-button>
            <el-button
              type="success"
              @click="saveSettings"
              :loading="loading"
              :disabled="loading || !settingsLoaded"
              size="large"
              :icon="Check"
            >
              保存设置
            </el-button>
            <el-button v-if="!settingsLoaded" :loading="loading" @click="fetchTmdbSettings">
              重试加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </el-form>
    </section>

    <!-- 保存状态显示 -->
    <SettingsFeedbackAlert
      v-if="saveStatus"
      ref="saveFeedbackRef"
      :status="saveStatus"
      class="save-status"
      @close="clearSaveStatus"
    />

    <!-- 测试状态显示 -->
    <SettingsFeedbackAlert
      v-if="testStatus"
      ref="testFeedbackRef"
      :status="testStatus"
      class="test-status"
      @close="clearTestStatus"
    />

    <div class="security-content">
      <div class="warning-section">
        <el-alert title="使用提示" type="warning" :closable="false" show-icon>
          <template #default>
            如果不了解如何设置，请全部留空，系统会使用默认配置。默认配置可能需要代理才能访问。<br />
            如果 TMDB 无法直接访问，请开启代理，并确认代理配置正确。<br />
          </template>
        </el-alert>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { reactive, ref, onMounted, onBeforeUnmount } from 'vue'
import { Check, Refresh } from '@element-plus/icons-vue'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import {
  fetchTmdbSettings as getTmdbSettings,
  saveTmdbSettings,
  testTmdbConnection,
  scrapeSettingsPublicMessages,
} from '@/api/scrapeSettings'
import { useDeviceType } from '@/composables/useDeviceType'
import { useFeedbackScroll } from '@/composables/useFeedbackScroll'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingsFeedbackAlert, {
  type SettingsFeedback,
} from '@/components/common/SettingsFeedbackAlert.vue'

interface TmdbSettings {
  tmdbUrl: string
  tmdbImageUrl: string
  tmdbEnableProxy: boolean
  tmdbApiKey: string
  tmdbAccessToken: string
  fanartApiKey: string
  tmdbLanguage: string
  tmdbImageLanguage: string
  local_max_threads: number
}

const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()
const loading = ref(false)
const settingsLoaded = ref(false)
const testing = ref(false)
const saveStatus = ref<SettingsFeedback | null>(null)
const testStatus = ref<SettingsFeedback | null>(null)
const { feedbackRef: saveFeedbackRef, revealFeedback: revealSaveFeedback } =
  useFeedbackScroll(saveStatus)
const { feedbackRef: testFeedbackRef, revealFeedback: revealTestFeedback } =
  useFeedbackScroll(testStatus)
let saveStatusTimer: ReturnType<typeof setTimeout> | undefined
let testStatusTimer: ReturnType<typeof setTimeout> | undefined

const clearSaveStatusTimer = () => {
  clearTimeout(saveStatusTimer)
  saveStatusTimer = undefined
}

const clearTestStatusTimer = () => {
  clearTimeout(testStatusTimer)
  testStatusTimer = undefined
}

const clearSaveStatus = () => {
  clearSaveStatusTimer()
  saveStatus.value = null
}

const clearTestStatus = () => {
  clearTestStatusTimer()
  testStatus.value = null
}

onBeforeUnmount(() => {
  clearSaveStatusTimer()
  clearTestStatusTimer()
})

// 表单数据
const formData = reactive<TmdbSettings>({
  tmdbUrl: '',
  tmdbImageUrl: '',
  tmdbEnableProxy: false,
  tmdbApiKey: '',
  tmdbAccessToken: '',
  fanartApiKey: '',
  tmdbLanguage: 'zh-CN',
  tmdbImageLanguage: 'en-US',
  local_max_threads: 5,
})

// 页面挂载时获取当前设置
onMounted(async () => {
  await fetchTmdbSettings()
})

// 获取 TMDB 设置
async function fetchTmdbSettings() {
  if (loading.value) return
  try {
    loading.value = true
    clearSaveStatus()
    const settings = await getTmdbSettings(http)

    formData.tmdbUrl = settings.tmdb_url || ''
    formData.tmdbImageUrl = settings.tmdb_image_url || ''
    formData.tmdbEnableProxy = settings.tmdb_enable_proxy || false
    formData.tmdbApiKey = settings.tmdb_api_key || ''
    formData.tmdbAccessToken = settings.tmdb_access_token || ''
    formData.fanartApiKey = settings.fanart_api_key || ''
    formData.tmdbLanguage = settings.tmdb_language || 'zh-CN'
    formData.tmdbImageLanguage = settings.tmdb_image_language || 'en-US'
    formData.local_max_threads = settings.local_max_threads || 5
    settingsLoaded.value = true
  } catch (error) {
    const parsed = parseHttpError(error, {
      fallbackMessage: '获取刮削设置失败，请稍后重试',
      publicMessages: scrapeSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('获取 TMDB 设置失败：', parsed.diagnostics)
    saveStatus.value = { title: '获取设置失败', type: 'error', description: parsed.message }
  } finally {
    loading.value = false
  }
}

// 保存 TMDB 设置
async function saveSettings() {
  if (!settingsLoaded.value || loading.value) return
  try {
    loading.value = true
    clearSaveStatus()

    const payload = {
      tmdb_url: formData.tmdbUrl,
      tmdb_image_url: formData.tmdbImageUrl,
      tmdb_enable_proxy: formData.tmdbEnableProxy,
      tmdb_api_key: formData.tmdbApiKey,
      tmdb_access_token: formData.tmdbAccessToken,
      fanart_api_key: formData.fanartApiKey,
      tmdb_language: formData.tmdbLanguage,
      tmdb_image_language: formData.tmdbImageLanguage,
      local_max_threads: formData.local_max_threads,
    }
    if (!formData.tmdbApiKey) {
      payload.local_max_threads = 5
    }

    const result = await saveTmdbSettings(http, payload)

    saveStatus.value = {
      title: result.warnings.length ? '设置已保存，尚未完全生效' : '保存成功',
      type: result.warnings.length ? 'warning' : 'success',
      description: result.warnings.length
        ? [result.message?.trim(), ...result.warnings].filter(Boolean).join('；')
        : result.message?.trim() || '刮削设置已成功保存',
    }

    const status = saveStatus.value
    clearSaveStatusTimer()
    saveStatusTimer = setTimeout(() => {
      if (saveStatus.value === status) saveStatus.value = null
      saveStatusTimer = undefined
    }, 3000)
  } catch (error) {
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存刮削设置失败，请稍后重试',
      publicMessages: scrapeSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('保存 TMDB 设置失败：', parsed.diagnostics)
    saveStatus.value = { title: '保存失败', type: 'error', description: parsed.message }
  } finally {
    loading.value = false
    void revealSaveFeedback()
  }
}

// 测试 TMDB 连通性
async function testConnection() {
  try {
    testing.value = true
    clearTestStatus()

    const payload = {
      tmdb_url: formData.tmdbUrl,
      tmdb_image_url: formData.tmdbImageUrl,
      tmdb_enable_proxy: formData.tmdbEnableProxy,
      tmdb_api_key: formData.tmdbApiKey,
      tmdb_access_token: formData.tmdbAccessToken,
      tmdb_language: formData.tmdbLanguage,
      tmdb_image_language: formData.tmdbImageLanguage,
    }

    const connected = await testTmdbConnection(http, payload)

    // 根据接口返回结果显示不同的状态
    if (connected.data) {
      testStatus.value = {
        title: '连接成功',
        type: connected.warnings.length ? 'warning' : 'success',
        description: connected.warnings.length
          ? [connected.message?.trim(), ...connected.warnings].filter(Boolean).join('；')
          : connected.message?.trim() || 'TMDB 连通性测试成功',
      }
    } else {
      testStatus.value = {
        title: '连接失败',
        type: 'error',
        description: [
          connected.message?.trim() || 'TMDB 连通性测试失败，请检查设置',
          ...connected.warnings,
        ].join('；'),
      }
      return
    }

    const status = testStatus.value
    clearTestStatusTimer()
    testStatusTimer = setTimeout(() => {
      if (testStatus.value === status) testStatus.value = null
      testStatusTimer = undefined
    }, 5000)
  } catch (error) {
    const parsed = parseHttpError(error, {
      fallbackMessage: '测试 TMDB 连通性失败，请稍后重试',
      publicMessages: scrapeSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('测试 TMDB 连通性失败：', parsed.diagnostics)
    testStatus.value = { title: '测试失败', type: 'error', description: parsed.message }
  } finally {
    testing.value = false
    void revealTestFeedback()
  }
}
</script>

<style scoped>
.tmdb-settings-container {
  max-width: 820px;
}

.tmdb-card {
  padding: 20px 24px;
}

.tmdb-form {
  margin: 0;
}

.form-help {
  color: var(--qms-text-secondary);
  font-size: 12.5px;
  margin-top: 6px;
  line-height: 1.5;
}

.settings-action-bar {
  margin-top: 24px;
  padding: 0;
  border: 0;
  border-radius: 0;
  background: transparent;
  box-shadow: none;
}

.save-status,
.test-status {
  margin-top: 16px;
}

.security-content {
  margin-top: 20px;
}

.warning-section :deep(.el-alert) {
  border-radius: var(--qms-radius-inner);
}

@media (max-width: 768px) {
  .tmdb-card {
    padding: 16px;
    border-radius: var(--qms-radius-inner);
  }
}
</style>
