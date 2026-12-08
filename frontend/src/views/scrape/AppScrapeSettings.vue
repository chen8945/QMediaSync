<script setup lang="ts">
import { computed, onActivated, onMounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { fetchNetworkSettings } from '@/api/proxySettings'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useDeviceType } from '@/composables/useDeviceType'
import { useHttpClient } from '@/http/client'
import PageHeader from '@/components/common/PageHeader.vue'
import AppTmdbSettings from './tabs/AppTmdbSettings.vue'
import AppAiSettings from './tabs/AppAiSettings.vue'

type ScrapeSettingsTab = 'tmdb' | 'ai'
type ProxyHintState = 'unknown' | 'configured' | 'empty'

const tabOptions: Array<{ label: string; value: ScrapeSettingsTab }> = [
  { label: 'TMDB / 刮削源', value: 'tmdb' },
  { label: 'AI 识别', value: 'ai' },
]

const isScrapeSettingsTab = (value: string | number | boolean): value is ScrapeSettingsTab =>
  value === 'tmdb' || value === 'ai'

const route = useRoute()
const router = useRouter()
const http = useHttpClient()
const { isMobile } = useDeviceType()
const proxyRequestGate = useActiveRequestGate()

const proxyState = ref<ProxyHintState>('unknown')
const outboundProxyUrl = ref('')

const activeTab = computed<ScrapeSettingsTab>(() => {
  const hash = route.hash.replace(/^#/, '')
  return isScrapeSettingsTab(hash) ? hash : 'tmdb'
})

const visited = reactive(new Set<ScrapeSettingsTab>())
watch(activeTab, (tab) => visited.add(tab), { immediate: true })

const selectTab = (tab: string | number | boolean) => {
  if (isScrapeSettingsTab(tab)) {
    void router.replace({ path: route.path, query: route.query, hash: `#${tab}` })
  }
}

const loadProxyHint = async () => {
  if (!proxyRequestGate.isActive()) return
  const requestId = proxyRequestGate.next()
  try {
    const network = await fetchNetworkSettings(http)
    if (!proxyRequestGate.isCurrent(requestId)) return
    const proxyUrl = (network.outbound_proxy_url || network.http_proxy || '').trim()
    outboundProxyUrl.value = proxyUrl
    proxyState.value = proxyUrl ? 'configured' : 'empty'
  } catch {
    // 代理状态提示为辅助信息，读取失败时静默回退到静态引导，不打断刮削配置。
    if (!proxyRequestGate.isCurrent(requestId)) return
    if (proxyState.value === 'unknown') {
      outboundProxyUrl.value = ''
    }
  }
}

onMounted(() => {
  void loadProxyHint()
})

onActivated(() => {
  void loadProxyHint()
})
</script>

<template>
  <div class="main-content-container scrape-settings-content">
    <PageHeader>
      <template #actions>
        <el-segmented
          class="scrape-settings-tabs qms-segmented--natural"
          :model-value="activeTab"
          :options="tabOptions"
          :size="isMobile ? 'small' : 'default'"
          :block="isMobile"
          aria-label="刮削设置分组"
          @change="selectTab"
        />
      </template>
    </PageHeader>

    <div class="scrape-proxy-hint qms-card-sm" role="status" aria-live="polite">
      <div class="scrape-proxy-hint__main">
        <el-tag
          v-if="proxyState === 'configured'"
          type="success"
          size="small"
          effect="light"
          class="scrape-proxy-hint__tag"
        >
          已配置系统代理
        </el-tag>
        <el-tag
          v-else-if="proxyState === 'empty'"
          type="info"
          size="small"
          effect="light"
          class="scrape-proxy-hint__tag"
        >
          未配置系统代理
        </el-tag>
        <span v-if="proxyState === 'configured'" class="scrape-proxy-hint__text">
          当前出站代理
          <code class="scrape-proxy-hint__url qms-mono">{{ outboundProxyUrl }}</code>
          ，TMDB 与 AI 识别均可在下方按需开启使用。
        </span>
        <span v-else-if="proxyState === 'empty'" class="scrape-proxy-hint__text">
          当前默认直连访问；如 TMDB 或 AI 接口需要代理，请先在网络代理中配置。
        </span>
        <span v-else class="scrape-proxy-hint__text">
          TMDB 与 AI 识别共用系统出站代理，可按需在下方开启使用。
        </span>
      </div>
      <router-link to="/settings/operations#network" class="scrape-proxy-hint__link">
        {{ proxyState === 'configured' ? '调整网络代理' : '前往网络代理配置' }}
      </router-link>
    </div>

    <div class="scrape-settings-panels">
      <div v-if="visited.has('tmdb')" v-show="activeTab === 'tmdb'" class="settings-tab-panel">
        <AppTmdbSettings :embedded="true" :active="activeTab === 'tmdb'" />
      </div>
      <div v-if="visited.has('ai')" v-show="activeTab === 'ai'" class="settings-tab-panel">
        <AppAiSettings :embedded="true" :active="activeTab === 'ai'" />
      </div>
    </div>
  </div>
</template>

<style scoped>
.scrape-settings-content,
.scrape-settings-panels,
.settings-tab-panel {
  min-width: 0;
}

.scrape-proxy-hint {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px 16px;
  margin-bottom: 16px;
  padding: 10px 14px;
  font-size: var(--qms-font-size-sub, 13px);
  color: var(--qms-text-secondary);
}

.scrape-proxy-hint__main {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  min-width: 0;
  flex: 1 1 260px;
}

.scrape-proxy-hint__tag {
  flex-shrink: 0;
}

.scrape-proxy-hint__text {
  line-height: 1.5;
  overflow-wrap: anywhere;
}

.scrape-proxy-hint__url {
  padding: 1px 6px;
  border-radius: 5px;
  background: var(--qms-bg-grouped);
  border: 1px solid var(--qms-border-subtle);
  color: var(--qms-text-primary);
  font-size: var(--qms-font-size-caption, 12px);
}

.scrape-proxy-hint__link {
  flex-shrink: 0;
  color: var(--qms-brand);
  font-weight: 500;
  text-decoration: none;
  white-space: nowrap;
}

.scrape-proxy-hint__link:hover,
.scrape-proxy-hint__link:focus-visible {
  text-decoration: underline;
}

@media (max-width: 768px) {
  .scrape-settings-content :deep(.scrape-settings-tabs) {
    width: 100%;
  }

  .scrape-proxy-hint {
    margin-bottom: 12px;
    padding: 10px 12px;
    gap: 6px 12px;
  }
}
</style>
