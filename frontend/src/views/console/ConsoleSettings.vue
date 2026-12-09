<script setup lang="ts">
import { inject, onMounted, reactive, ref } from 'vue'
import {
  fetchLogSettings,
  fetchStrmSettings,
  fetchThreadSettings,
  saveLogSettings,
  saveStrmSettings,
  saveThreadSettings,
  type LogSettingsResponse,
  type StrmSettings,
  type ThreadSettings,
} from '@/api/systemSettings'
import { fetchSystemVersion, type SystemVersion } from '@/api/systemInfo'
import { useHttpClient } from '@/http/client'
import { parseHttpError } from '@/http/errors'
import type { LogLevel } from '@/types/log'
import { consoleQueueStatsKey } from '@/components/console/context'
import type { QueueStats } from '@/api/dashboard'

const http = useHttpClient()
const queueStats = inject(consoleQueueStatsKey, ref<QueueStats | null>(null))
const configOnlyItems = [
  'emby302.insecure_skip_verify · 是否跳过 302 出站证书校验',
  'emby302.images_original · 是否请求海报/背景原图',
  'httpHost / httpsHost · HTTP 与 HTTPS 监听地址',
  'trustedOrigins · 受信任来源列表',
  'cacheSize · 内存缓存大小',
  'authServer / newAuthServer · 授权服务地址',
  'baiDuPanAppId · 百度网盘应用 ID',
  '启动参数 -fnos · 飞牛环境识别',
]
const logSettings = ref<LogSettingsResponse | null>(null)
const version = ref<SystemVersion | null>(null)
const threadDraft = reactive<ThreadSettings>({} as ThreadSettings)
const logDraft = reactive({
  level: 'info' as LogLevel,
  maxSizeMB: 10,
  maxBackups: 5,
  maxAgeDays: 30,
})
const strmDraft = reactive<StrmSettings>({} as StrmSettings)
const saving = ref(false)
const saveState = ref('')

const load = async () => {
  const [threadResult, logResult, strmResult, versionResult] = await Promise.allSettled([
    fetchThreadSettings(http),
    fetchLogSettings(http),
    fetchStrmSettings(http),
    fetchSystemVersion(http),
  ])
  if (threadResult.status === 'fulfilled') Object.assign(threadDraft, threadResult.value)
  else console.error('加载线程配置失败：', parseHttpError(threadResult.reason).diagnostics)
  if (logResult.status === 'fulfilled') {
    logSettings.value = logResult.value
    Object.assign(logDraft, {
      level: logResult.value.level as LogLevel,
      maxSizeMB: logResult.value.maxSizeMB,
      maxBackups: logResult.value.maxBackups,
      maxAgeDays: logResult.value.maxAgeDays,
    })
  }
  if (strmResult.status === 'fulfilled') Object.assign(strmDraft, strmResult.value)
  if (versionResult.status === 'fulfilled') version.value = versionResult.value
}

const save = async () => {
  saving.value = true
  saveState.value = ''
  const results = await Promise.allSettled([
    saveThreadSettings(http, { ...threadDraft }),
    saveLogSettings(http, { ...logDraft }),
    saveStrmSettings(http, { ...strmDraft }),
  ])
  const messages = results.map((result) =>
    result.status === 'fulfilled'
      ? result.value.message || '保存成功'
      : `保存失败：${parseHttpError(result.reason).message}`,
  )
  const warnings = results.flatMap((result) =>
    result.status === 'fulfilled' ? result.value.warnings : [],
  )
  saveState.value = [...messages, ...warnings].join(' · ')
  await load()
  saving.value = false
}

const toggleStrm = (key: 'strm_preload_enabled' | 'multi_playback_enabled') => {
  strmDraft[key] = strmDraft[key] ? 0 : 1
}

onMounted(() => void load())
</script>

<template>
  <div class="console-page-head">
    <div class="console-page-title">
      <h1>系统设置</h1>
      <p>查看服务参数、日志策略与线程配置</p>
    </div>
    <div class="console-actions">
      <button class="console-btn" type="button" @click="load">刷新</button>
      <RouterLink class="console-btn" to="/settings/user">用户设置</RouterLink>
      <button class="console-btn primary" type="button" :disabled="saving" @click="save">
        {{ saving ? '保存中…' : '保存设置' }}
      </button>
    </div>
  </div>

  <section class="console-stats">
    <div class="console-card console-stat">
      <div class="console-stat-k">服务状态</div>
      <div class="console-stat-v" style="font-size: 22px">
        {{ queueStats?.is_throttled ? '限流中' : '正常' }}
      </div>
      <div class="console-stat-s">来自 115 队列状态</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">当前版本</div>
      <div class="console-stat-v" style="font-size: 22px">{{ version?.version || '—' }}</div>
      <div class="console-stat-s">服务端版本接口</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">日志级别</div>
      <div class="console-stat-v" style="font-size: 22px">{{ logSettings?.level || '—' }}</div>
      <div class="console-stat-s">AppLogger 级别</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">接口模式</div>
      <div class="console-stat-v" style="font-size: 22px">API 直连</div>
      <div class="console-stat-s">新前端无独立后端</div>
    </div>
  </section>

  <section class="console-mid-grid console-mid-grid--compact">
    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">基础配置</div>
          <div class="console-panel-sub">直接保存到现有设置接口</div>
        </div>
        <RouterLink class="console-link" to="/settings/threads">更多 ›</RouterLink>
      </div>
      <div class="console-setting-row">
        <div>
          <div class="console-setting-label">文件详情并发</div>
          <div class="console-setting-desc">115 file_detail_threads</div>
        </div>
        <input
          class="console-input"
          type="number"
          min="1"
          v-model.number="threadDraft.file_detail_threads"
        />
        <div class="console-switch" />
      </div>
      <div class="console-setting-row">
        <div>
          <div class="console-setting-label">下载线程</div>
          <div class="console-setting-desc">download_threads</div>
        </div>
        <input
          class="console-input"
          type="number"
          min="1"
          v-model.number="threadDraft.download_threads"
        />
        <div class="console-switch" />
      </div>
      <div class="console-setting-row">
        <div>
          <div class="console-setting-label">OpenList 并发</div>
          <div class="console-setting-desc">openlist_qps</div>
        </div>
        <input
          class="console-input"
          type="number"
          min="2"
          v-model.number="threadDraft.openlist_qps"
        />
        <div class="console-switch" />
      </div>
      <div class="console-setting-row">
        <div>
          <div class="console-setting-label">日志级别</div>
          <div class="console-setting-desc">AppLogger 输出级别</div>
        </div>
        <select class="console-select" v-model="logDraft.level">
          <option v-for="level in logSettings?.levels ?? []" :key="level" :value="level">
            {{ level }}
          </option>
        </select>
        <div class="console-switch" />
      </div>
      <div class="console-setting-row">
        <div>
          <div class="console-setting-label">日志保留</div>
          <div class="console-setting-desc">MB / 份 / 天</div>
        </div>
        <div style="display: flex; gap: 6px">
          <input class="console-input" type="number" min="1" v-model.number="logDraft.maxSizeMB" />
          <input class="console-input" type="number" min="1" v-model.number="logDraft.maxBackups" />
          <input class="console-input" type="number" min="1" v-model.number="logDraft.maxAgeDays" />
        </div>
        <div class="console-switch" />
      </div>
      <div class="console-setting-row">
        <div>
          <div class="console-setting-label">STRM 预加载</div>
          <div class="console-setting-desc">提前准备播放链接</div>
        </div>
        <div class="console-field">{{ strmDraft.strm_preload_enabled ? '启用' : '关闭' }}</div>
        <button
          type="button"
          class="console-switch"
          :class="{ off: !strmDraft.strm_preload_enabled }"
          aria-label="切换 STRM 预加载"
          @click="toggleStrm('strm_preload_enabled')"
        />
      </div>
      <div class="console-setting-row">
        <div>
          <div class="console-setting-label">多端播放</div>
          <div class="console-setting-desc">生成播放副本</div>
        </div>
        <div class="console-field">{{ strmDraft.multi_playback_enabled ? '启用' : '关闭' }}</div>
        <button
          type="button"
          class="console-switch"
          :class="{ off: !strmDraft.multi_playback_enabled }"
          aria-label="切换多端播放"
          @click="toggleStrm('multi_playback_enabled')"
        />
      </div>
    </div>

    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">运行信息</div>
          <div class="console-panel-sub">来自服务端 API</div>
        </div>
      </div>
      <div class="console-side-block">
        <div class="console-mini-stat">
          <span>总请求</span><b>{{ queueStats?.total_requests ?? '—' }}</b>
        </div>
        <div class="console-mini-stat">
          <span>平均响应</span><b>{{ queueStats?.avg_response_time_ms ?? '—' }} ms</b>
        </div>
        <div class="console-mini-stat">
          <span>限流次数</span><b>{{ queueStats?.throttled_count ?? '—' }}</b>
        </div>
        <div class="console-mini-stat">
          <span>当前 QPS</span><b>{{ queueStats?.qps_count ?? '—' }}</b>
        </div>
      </div>
      <div class="console-side-block">
        <div class="console-side-title">
          <span>可选日志级别</span><b>{{ logSettings?.levels?.length ?? 0 }} 项</b>
        </div>
        <div
          class="console-field"
          v-for="level in logSettings?.levels ?? []"
          :key="level"
          style="margin-bottom: 8px"
        >
          {{ level }}
        </div>
      </div>
      <div class="console-side-block console-side-actions">
        <RouterLink class="console-btn" to="/settings/log">日志设置</RouterLink>
        <RouterLink class="console-btn" to="/settings/media-library">媒体库 / 反代</RouterLink>
        <RouterLink class="console-btn" to="/settings/api-keys">API Key</RouterLink>
        <RouterLink class="console-btn" to="/settings/notification">通知管理</RouterLink>
        <RouterLink class="console-btn" to="/settings/update">版本更新</RouterLink>
      </div>
    </div>
  </section>

  <section class="console-card console-panel console-save-panel">
    <div class="console-panel-head">
      <div>
        <div class="console-panel-title">保存状态</div>
        <div class="console-panel-sub">最近一次保存结果</div>
      </div>
    </div>
    <div class="console-empty">
      {{ saveState || '尚未修改配置；修改后点击右上角「保存设置」。' }}
    </div>
    <details class="console-side-block config-only-details">
      <summary>仅配置文件可修改的项目（config.yaml / 启动参数）</summary>
      <div class="config-only-list">
        <span v-for="item in configOnlyItems" :key="item" class="config-only-item">{{ item }}</span>
      </div>
    </details>
  </section>
</template>
