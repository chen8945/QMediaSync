<template>
  <div class="main-content-container tmdb-settings-container">
    <PageHeader v-if="!embedded" />

    <el-form :model="formData" scroll-to-error class="tmdb-form" @submit.prevent="saveSettings">
      <SettingSection
        title="接口与凭据"
        description="配置 TMDB 与 fanart.tv 的代理、镜像地址和访问密钥"
      >
        <SettingRow
          label="启用代理"
          prop="tmdbEnableProxy"
          description="如果当前环境可以直连 https://api.tmdb.org，请保持关闭"
        >
          <el-switch v-model="formData.tmdbEnableProxy" aria-label="启用代理" :disabled="loading" />
          <template #extra>
            <p class="proxy-hint-extra">
              如需配置或调整系统出站代理，可前往
              <router-link to="/settings/operations#network">系统运维 → 网络代理</router-link>
            </p>
          </template>
        </SettingRow>

        <SettingRow
          label="TMDB 接口地址"
          prop="tmdbUrl"
          description="可填写镜像地址，留空使用默认值 https://api.tmdb.org"
        >
          <el-input
            v-model="formData.tmdbUrl"
            inputmode="url"
            autocomplete="off"
            :spellcheck="false"
            autocapitalize="off"
            autocorrect="off"
            placeholder="https://api.tmdb.org"
            :disabled="loading"
            maxlength="255"
            class="setting-url-input qms-mono"
          />
        </SettingRow>

        <SettingRow
          label="TMDB 图片地址"
          prop="tmdbImageUrl"
          description="可填写镜像地址，留空使用默认值 https://image.tmdb.org"
        >
          <el-input
            v-model="formData.tmdbImageUrl"
            inputmode="url"
            autocomplete="off"
            :spellcheck="false"
            autocapitalize="off"
            autocorrect="off"
            placeholder="https://image.tmdb.org"
            :disabled="loading"
            maxlength="255"
            class="setting-url-input qms-mono"
          />
        </SettingRow>

        <SettingRow
          label="TMDB 密钥"
          prop="tmdbApiKey"
          description="TMDB API Key，用于刮削元数据；系统已内置默认 Key，留空可用，填写自己的更稳定"
        >
          <el-input
            v-model="formData.tmdbApiKey"
            placeholder="留空使用内置默认 Key"
            type="password"
            autocomplete="new-password"
            :spellcheck="false"
            autocapitalize="off"
            autocorrect="off"
            :disabled="loading"
            show-password
            maxlength="255"
            class="setting-text-input qms-mono"
          />
        </SettingRow>

        <SettingRow
          label="fanart.tv API Key"
          prop="fanartApiKey"
          description="fanart.tv API Key，用于刮削艺术图；系统已内置默认 Key，留空可用，填写自己的更稳定"
        >
          <el-input
            v-model="formData.fanartApiKey"
            placeholder="留空使用内置默认 Key"
            type="password"
            autocomplete="new-password"
            :spellcheck="false"
            autocapitalize="off"
            autocorrect="off"
            :disabled="loading"
            show-password
            maxlength="255"
            class="setting-text-input qms-mono"
          />
        </SettingRow>
      </SettingSection>

      <SettingSection title="首选语言" description="刮削元数据和图片时优先使用的语言">
        <SettingRow
          label="首选元数据语言"
          prop="tmdbLanguage"
          description="如果首选语言没有数据，则获取英文数据"
        >
          <el-segmented
            v-model="formData.tmdbLanguage"
            :options="TMDB_LANGUAGE_OPTIONS"
            :disabled="loading"
            class="qms-segmented--natural"
            aria-label="首选元数据语言"
          />
        </SettingRow>

        <SettingRow
          label="首选图片语言"
          prop="tmdbImageLanguage"
          description="如果首选语言没有数据，则获取英文图片"
        >
          <el-segmented
            v-model="formData.tmdbImageLanguage"
            :options="TMDB_LANGUAGE_OPTIONS"
            :disabled="loading"
            class="qms-segmented--natural"
            aria-label="首选图片语言"
          />
        </SettingRow>

        <ResponsiveActionBar :is-mobile="checkIsMobile" embedded>
          <template #actions>
            <el-button
              type="primary"
              native-type="submit"
              size="large"
              :loading="loading"
              :disabled="loading || testing || !settingsLoaded"
              :icon="Check"
              @click.prevent="saveSettings"
            >
              保存设置
            </el-button>
            <el-button
              size="large"
              :loading="testing"
              :disabled="loading || testing"
              :icon="Refresh"
              @click="testConnection"
            >
              测试连通性
            </el-button>
            <el-button
              v-if="!settingsLoaded"
              size="large"
              :loading="loading"
              :disabled="testing"
              @click="fetchTmdbSettings"
            >
              重试加载
            </el-button>
          </template>
        </ResponsiveActionBar>
      </SettingSection>
    </el-form>

    <!-- 初始读取失败状态显示 -->
    <SettingsFeedbackAlert
      :status="loadError"
      class="save-status qms-settings-save-status"
      @close="loadError = null"
    />

    <div class="security-content">
      <div class="warning-section">
        <el-alert title="使用提示" type="info" :closable="false" show-icon>
          <template #default>
            如果不了解如何设置，请全部留空，系统会使用默认配置。默认配置可能需要代理才能访问。<br />
            如果 TMDB 无法直接访问，请开启代理，并确认代理配置正确
          </template>
        </el-alert>
      </div>
    </div>

    <SettingsDirtyBar
      :dirty="isDirty"
      :saving="loading"
      :save-disabled="!settingsLoaded || testing"
      @save="saveSettings"
      @discard="discard"
    />
  </div>
</template>

<script setup lang="ts">
import { reactive, ref, onMounted } from 'vue'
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
import { useScopedSettingsFeedback } from '@/composables/useScopedSettingsFeedback'
import { useSettingsDirty } from '@/composables/useSettingsDirty'
import PageHeader from '@/components/common/PageHeader.vue'
import ResponsiveActionBar from '@/components/common/ResponsiveActionBar.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import SettingSection from '@/components/common/SettingSection.vue'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert from '@/components/common/SettingsFeedbackAlert.vue'
import { buildSettingsSaveFeedback, type SettingsFeedback } from '@/utils/settingsFeedback'

const TMDB_LANGUAGE_OPTIONS = [
  { label: '中文', value: 'zh-CN' },
  { label: '英文', value: 'en-US' },
]

const props = withDefaults(
  defineProps<{
    embedded?: boolean
    active?: boolean
  }>(),
  {
    embedded: false,
    active: true,
  },
)

interface TmdbSettings {
  tmdbUrl: string
  tmdbImageUrl: string
  tmdbEnableProxy: boolean
  tmdbApiKey: string
  tmdbAccessToken: string
  fanartApiKey: string
  tmdbLanguage: string
  tmdbImageLanguage: string
}

const saveScope = 'tmdb-settings:save'
const testScope = 'tmdb-settings:test'
const { isMounted, close, notify } = useScopedSettingsFeedback([saveScope, testScope], {
  isActive: () => props.active,
})
const http = useHttpClient()
const { isMobile: checkIsMobile } = useDeviceType()
const loading = ref(false)
const settingsLoaded = ref(false)
const testing = ref(false)
const loadError = ref<SettingsFeedback | null>(null)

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
})
const { isDirty, markSaved, reset: resetDirty, discard } = useSettingsDirty(formData)

// 页面挂载时获取当前设置
onMounted(async () => {
  await fetchTmdbSettings()
})

// 获取 TMDB 设置
async function fetchTmdbSettings() {
  if (loading.value || testing.value) return
  try {
    loading.value = true
    loadError.value = null
    close(saveScope)
    const settings = await getTmdbSettings(http)
    if (!isMounted()) return

    formData.tmdbUrl = settings.tmdb_url || ''
    formData.tmdbImageUrl = settings.tmdb_image_url || ''
    formData.tmdbEnableProxy = settings.tmdb_enable_proxy || false
    formData.tmdbApiKey = settings.tmdb_api_key || ''
    formData.tmdbAccessToken = settings.tmdb_access_token || ''
    formData.fanartApiKey = settings.fanart_api_key || ''
    formData.tmdbLanguage = settings.tmdb_language || 'zh-CN'
    formData.tmdbImageLanguage = settings.tmdb_image_language || 'en-US'
    settingsLoaded.value = true
    markSaved()
  } catch (error) {
    if (!isMounted()) return
    resetDirty()
    const parsed = parseHttpError(error, {
      fallbackMessage: '获取刮削设置失败，请稍后重试',
      publicMessages: scrapeSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('获取 TMDB 设置失败：', parsed.diagnostics)
    loadError.value = {
      title: '获取设置失败',
      type: 'error',
      description: parsed.message,
    }
  } finally {
    if (isMounted()) loading.value = false
  }
}

// 保存 TMDB 设置
async function saveSettings() {
  if (!settingsLoaded.value || loading.value || testing.value) return
  try {
    loading.value = true
    loadError.value = null
    close(saveScope)

    const payload = {
      tmdb_url: formData.tmdbUrl,
      tmdb_image_url: formData.tmdbImageUrl,
      tmdb_enable_proxy: formData.tmdbEnableProxy,
      tmdb_api_key: formData.tmdbApiKey,
      tmdb_access_token: formData.tmdbAccessToken,
      fanart_api_key: formData.fanartApiKey,
      tmdb_language: formData.tmdbLanguage,
      tmdb_image_language: formData.tmdbImageLanguage,
    }

    const savedForm = { ...formData }
    const result = await saveTmdbSettings(http, payload)
    if (!isMounted()) return
    markSaved(savedForm)

    notify(
      buildSettingsSaveFeedback(result, {
        successTitle: '保存成功',
        fallbackMessage: '刮削设置已成功保存',
      }),
      { scope: saveScope },
    )
  } catch (error) {
    if (!isMounted()) return
    const parsed = parseHttpError(error, {
      fallbackMessage: '保存刮削设置失败，请稍后重试',
      publicMessages: scrapeSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('保存 TMDB 设置失败：', parsed.diagnostics)
    notify({ title: '保存失败', type: 'error', description: parsed.message }, { scope: saveScope })
  } finally {
    if (isMounted()) loading.value = false
  }
}

// 测试 TMDB 连通性
async function testConnection() {
  if (loading.value || testing.value) return
  try {
    testing.value = true
    close(testScope)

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
    if (!isMounted()) return

    // 根据接口返回结果显示不同的状态
    if (connected.data) {
      notify(
        buildSettingsSaveFeedback(connected, {
          successTitle: '连接成功',
          warningTitle: '连接成功',
          fallbackMessage: 'TMDB 连通性测试成功',
        }),
        { scope: testScope },
      )
    } else {
      notify(
        {
          title: '连接失败',
          type: 'error',
          description: [
            connected.message?.trim() || 'TMDB 连通性测试失败，请检查设置',
            ...connected.warnings,
          ].join('；'),
        },
        { scope: testScope },
      )
      return
    }
  } catch (error) {
    if (!isMounted()) return
    const parsed = parseHttpError(error, {
      fallbackMessage: '测试 TMDB 连通性失败，请稍后重试',
      publicMessages: scrapeSettingsPublicMessages,
    })
    if (!parsed.shouldNotify) return
    console.error('测试 TMDB 连通性失败：', parsed.diagnostics)
    notify({ title: '测试失败', type: 'error', description: parsed.message }, { scope: testScope })
  } finally {
    if (isMounted()) testing.value = false
  }
}
</script>

<style scoped>
.tmdb-form {
  margin: 0;
}

.security-content {
  margin-top: 20px;
}

.proxy-hint-extra {
  margin: 0;
}
</style>
