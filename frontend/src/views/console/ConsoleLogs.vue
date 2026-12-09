<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { fetchLogSnapshot } from '@/api/logs'
import { parseHttpError } from '@/http/errors'
import ConsoleEmpty from '@/components/console/ConsoleEmpty.vue'
import AppLogViewer from '@/components/log/AppLogViewer.vue'

type Entry = { level: string; time: string; msg: string }
const entries = ref<Entry[]>([])
const filter = ref<'all' | 'info' | 'warn' | 'error'>('all')
const files = ['app.log', '115.log', 'openlist.log', 'emby.log']
const viewerOpen = ref(false)
const viewerPath = ref('app.log')
const viewerRealTime = ref(true)

const openViewer = (path: string, realTime: boolean) => {
  viewerPath.value = path
  viewerRealTime.value = realTime
  viewerOpen.value = true
}

const load = async () => {
  try {
    const data = await fetchLogSnapshot('app.log', -1, 100)
    entries.value = data.entries.map((entry) => ({
      level: entry.level,
      time: entry.timestamp.slice(11, 23) || entry.timestamp,
      msg: entry.message,
    }))
  } catch (error) {
    console.error('加载日志失败：', parseHttpError(error).diagnostics)
  }
}

onMounted(() => void load())

const visibleEntries = computed(() =>
  filter.value === 'all'
    ? entries.value
    : entries.value.filter((item) => item.level === filter.value),
)
const countOf = (level: string) => entries.value.filter((item) => item.level === level).length
</script>

<template>
  <div class="console-page-head">
    <div class="console-page-title">
      <h1>日志</h1>
      <p>查看实时事件流、级别分布与历史日志文件</p>
    </div>
    <div class="console-actions">
      <button class="console-btn" type="button" @click="load">刷新</button>
      <button class="console-btn" type="button" @click="openViewer('app.log', false)">
        完整日志
      </button>
      <button class="console-btn" type="button" @click="openViewer('app.log', true)">实时流</button>
      <a class="console-btn primary" href="/api/logs/download?path=app.log">导出日志</a>
    </div>
  </div>

  <section class="console-stats">
    <div class="console-card console-stat">
      <div class="console-stat-k">当前载入</div>
      <div class="console-stat-v">{{ entries.length }}</div>
      <div class="console-stat-s">app.log 最近条目</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">错误</div>
      <div class="console-stat-v">{{ countOf('error') }}</div>
      <div class="console-stat-s">ERROR</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">警告</div>
      <div class="console-stat-v">{{ countOf('warn') }}</div>
      <div class="console-stat-s">WARN</div>
    </div>
    <div class="console-card console-stat">
      <div class="console-stat-k">信息</div>
      <div class="console-stat-v">{{ countOf('info') }}</div>
      <div class="console-stat-s">INFO</div>
    </div>
  </section>

  <section class="console-mid-grid console-mid-grid--compact">
    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">日志快照</div>
          <div class="console-panel-sub">app.log · 最近 100 条快照，非实时流</div>
        </div>
        <div class="console-filter-chips">
          <button
            type="button"
            class="console-filter-chip"
            :class="{ active: filter === 'all' }"
            @click="filter = 'all'"
          >
            全部
          </button>
          <button
            type="button"
            class="console-filter-chip"
            :class="{ active: filter === 'info' }"
            @click="filter = 'info'"
          >
            信息
          </button>
          <button
            type="button"
            class="console-filter-chip"
            :class="{ active: filter === 'warn' }"
            @click="filter = 'warn'"
          >
            警告
          </button>
          <button
            type="button"
            class="console-filter-chip"
            :class="{ active: filter === 'error' }"
            @click="filter = 'error'"
          >
            错误
          </button>
        </div>
      </div>
      <div class="console-log-body" style="overflow: auto">
        <ConsoleEmpty v-if="!visibleEntries.length" text="暂无日志" />
        <div v-for="(entry, index) in visibleEntries" :key="index" class="console-log-line">
          <span class="console-log-time">{{ entry.time }}</span>
          <span class="console-log-level" :class="entry.level">{{
            entry.level.toUpperCase()
          }}</span>
          <span class="console-log-scope">app.log</span>
          <span class="console-log-msg">{{ entry.msg }}</span>
        </div>
      </div>
    </div>

    <div class="console-card console-panel">
      <div class="console-panel-head">
        <div>
          <div class="console-panel-title">级别分布</div>
          <div class="console-panel-sub">当前载入条目</div>
        </div>
      </div>
      <div class="console-side-block">
        <div class="console-dist-row">
          <span class="console-dist-name">INFO</span
          ><span class="console-dist-bar"
            ><i
              :style="{
                width: `${entries.length ? (countOf('info') / entries.length) * 100 : 0}%`,
              }" /></span
          ><span class="console-dist-val">{{ countOf('info') }}</span>
        </div>
        <div class="console-dist-row">
          <span class="console-dist-name">DEBUG</span
          ><span class="console-dist-bar"
            ><i
              :style="{
                width: `${entries.length ? (countOf('debug') / entries.length) * 100 : 0}%`,
              }" /></span
          ><span class="console-dist-val">{{ countOf('debug') }}</span>
        </div>
        <div class="console-dist-row">
          <span class="console-dist-name">WARN</span
          ><span class="console-dist-bar"
            ><i
              :style="{
                width: `${entries.length ? (countOf('warn') / entries.length) * 100 : 0}%`,
              }" /></span
          ><span class="console-dist-val">{{ countOf('warn') }}</span>
        </div>
        <div class="console-dist-row">
          <span class="console-dist-name">ERROR</span
          ><span class="console-dist-bar"
            ><i
              :style="{
                width: `${entries.length ? (countOf('error') / entries.length) * 100 : 0}%`,
              }" /></span
          ><span class="console-dist-val">{{ countOf('error') }}</span>
        </div>
      </div>
      <div class="console-side-block">
        <div class="console-side-title">
          <span>日志文件</span><b>{{ files.length }} 个</b>
        </div>
        <a
          v-for="file in files"
          :key="file"
          class="console-file-row"
          :href="`/api/logs/download?path=${file}`"
        >
          {{ file }}<b>下载</b>
        </a>
      </div>
    </div>
  </section>

  <section class="console-card console-panel console-log-panel">
    <div class="console-panel-head">
      <div>
        <div class="console-panel-title">审计说明</div>
        <div class="console-panel-sub">日志来自服务端真实文件</div>
      </div>
    </div>
    <div class="console-empty">
      此页展示 app.log 最近 100
      条快照，可按级别筛选；需要实时推送请点右上角「实时流」，需要查看全部内容请点「完整日志」或下载日志文件。
    </div>
  </section>

  <el-dialog
    v-model="viewerOpen"
    width="min(1100px, 94vw)"
    top="5vh"
    destroy-on-close
    class="console-log-viewer-dialog"
  >
    <template #header>
      <span>{{ viewerRealTime ? '实时日志流' : '完整日志' }} · {{ viewerPath }}</span>
    </template>
    <AppLogViewer
      v-if="viewerOpen"
      :log-path="viewerPath"
      :is-real-time="viewerRealTime"
      height="calc(76vh - 120px)"
    />
  </el-dialog>
</template>
