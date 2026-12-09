<script setup lang="ts">
import { computed, onMounted, onUnmounted, provide, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import {
  ArrowDown,
  ArrowRight,
  Bell,
  Cloudy,
  DataAnalysis,
  Document,
  DocumentCopy,
  Download,
  Folder,
  House,
  MagicStick,
  Moon,
  MoreFilled,
  Refresh,
  Search,
  Setting,
  Sunny,
} from '@element-plus/icons-vue'

import '@/assets/console.css'
import appIcon from '@/assets/app-icon.png'
import { useHttpClient } from '@/http/client'
import { useQueueStats } from '@/composables/useQueueStats'
import { useAuthStore } from '@/stores/auth'
import { consoleQueueStatsKey } from './context'

const route = useRoute()
const router = useRouter()
const http = useHttpClient()
const authStore = useAuthStore()

const readStoredTheme = (): 'dark' | 'light' => {
  try {
    return localStorage.getItem('qms-console-theme') === 'light' ? 'light' : 'dark'
  } catch {
    return 'dark'
  }
}

const theme = ref<'dark' | 'light'>(readStoredTheme())

const readStoredLite = (): boolean => {
  try {
    return localStorage.getItem('qms-console-lite') === 'on'
  } catch {
    return false
  }
}

const liteMode = ref(readStoredLite())
watch(liteMode, (value) => {
  try {
    localStorage.setItem('qms-console-lite', value ? 'on' : 'off')
  } catch {
    // 存储不可用时仅保留内存中的选择
  }
})

watch(theme, (value) => {
  document.body.dataset.theme = value
  try {
    localStorage.setItem('qms-console-theme', value)
  } catch {
    // 存储不可用时仅保留内存中的主题选择
  }
})

const { queueStats } = useQueueStats()
provide(consoleQueueStatsKey, queueStats)

const apiPillText = computed(() => {
  if (!queueStats.value) return '115 状态加载中'
  if (queueStats.value.is_throttled) {
    const remaining = queueStats.value.throttled_remaining_time || '等待恢复'
    return `115 限流 · ${remaining}`
  }
  return `115 正常 · QPS ${queueStats.value.qps_count}`
})

const avatarText = computed(() => {
  const name = authStore.user?.username || 'admin'
  return name.slice(0, 1).toUpperCase()
})

const activeKey = computed(() => {
  if (route.path === '/mounts' || route.path.startsWith('/accounts')) return 'mounts'
  if (
    route.path === '/sync-tasks' ||
    route.path.startsWith('/sync') ||
    route.path.startsWith('/settings/strm')
  )
    return 'sync'
  if (route.path === '/strm') return 'strm'
  if (
    route.path === '/scrape-tasks' ||
    route.path.startsWith('/scrape') ||
    route.path.startsWith('/settings/tmdb') ||
    route.path.startsWith('/settings/ai') ||
    route.path.startsWith('/settings/category-strategy')
  )
    return 'scrape'
  if (route.path === '/logs' || route.path.startsWith('/settings/log')) return 'logs'
  if (route.path.startsWith('/database')) return 'backup'
  if (route.path.startsWith('/file-manager')) return 'files'
  if (route.path.startsWith('/upload-queue') || route.path.startsWith('/download-queue'))
    return 'queues'
  if (route.path.startsWith('/settings')) return 'settings'
  return 'dashboard'
})

const navItems = [
  { key: 'dashboard', label: '仪表盘', icon: House, to: '/' },
  { key: 'mounts', label: '挂载源', icon: Cloudy, to: '/mounts' },
  { key: 'sync', label: '同步任务', icon: Refresh, to: '/sync-tasks' },
  { key: 'strm', label: 'STRM 管理', icon: DocumentCopy, to: '/strm' },
  { key: 'scrape', label: '刮削任务', icon: MagicStick, to: '/scrape-tasks' },
  { key: 'files', label: '文件管理', icon: Folder, to: '/file-manager' },
  { key: 'queues', label: '上传下载', icon: Download, to: '/upload-queue' },
  { key: 'logs', label: '日志', icon: Document, to: '/logs' },
  { key: 'settings', label: '系统设置', icon: Setting, to: '/settings/overview' },
  { key: 'backup', label: '备份管理', icon: DataAnalysis, to: '/database/backup/settings' },
] as const

type NavSubItem = { label: string; to: string }

// 二级入口统一在这里维护：桌面侧栏展开，移动端「更多」抽屉分组展示。
const subNavItems: Record<string, NavSubItem[]> = {
  mounts: [{ label: '网盘账号', to: '/accounts' }],
  sync: [
    { label: '同步目录', to: '/sync-directories' },
    { label: '同步记录', to: '/sync-records' },
    { label: 'STRM 设置', to: '/settings/strm' },
  ],
  scrape: [
    { label: '刮削目录', to: '/scrape-pathes' },
    { label: '刮削记录', to: '/scrape-records' },
    { label: '刮削设置', to: '/settings/tmdb' },
    { label: 'AI 识别设置', to: '/settings/ai' },
    { label: '二级分类', to: '/settings/category-strategy' },
  ],
  queues: [
    { label: '上传队列', to: '/upload-queue' },
    { label: '下载队列', to: '/download-queue' },
  ],
  settings: [
    { label: '用户管理', to: '/settings/user' },
    { label: 'API Key', to: '/settings/api-keys' },
    { label: '登录设备', to: '/settings/sessions' },
    { label: '通知管理', to: '/settings/notification' },
    { label: '媒体库 / 反代', to: '/settings/media-library' },
    { label: '接口速率', to: '/settings/threads' },
    { label: '日志设置', to: '/settings/log' },
    { label: '网络代理', to: '/settings/proxy' },
    { label: '版本更新', to: '/settings/update' },
  ],
  backup: [
    { label: '备份设置', to: '/database/backup/settings' },
    { label: '备份记录', to: '/database/backup/records' },
    { label: '备份恢复', to: '/database/backup/restore' },
    { label: '数据库修复', to: '/database/repair' },
  ],
}

const navGroups = [
  { label: '工作台', items: navItems.slice(0, 1) },
  { label: '资源管理', items: navItems.slice(1, 7) },
  { label: '系统', items: navItems.slice(7) },
]

const expandedGroups = ref<Set<string>>(new Set())
const toggleGroup = (key: string) => {
  const next = new Set(expandedGroups.value)
  if (next.has(key)) next.delete(key)
  else next.add(key)
  expandedGroups.value = next
}
const isGroupOpen = (key: string) => expandedGroups.value.has(key)

const mobileNavItems = navItems.filter((item) =>
  ['dashboard', 'mounts', 'sync', 'logs', 'settings'].includes(item.key),
)
const mobileMoreItems = navItems.filter(
  (item) => !['dashboard', 'mounts', 'sync', 'logs', 'settings'].includes(item.key),
)
const mobileSections = [
  { title: '系统设置', items: subNavItems.settings },
  { title: '备份与数据库', items: subNavItems.backup },
  { title: '挂载源', items: subNavItems.mounts },
  { title: '同步与 STRM', items: subNavItems.sync },
  { title: '刮削与整理', items: subNavItems.scrape },
  {
    title: '其他入口',
    items: mobileMoreItems.map((item) => ({ label: item.label, to: item.to })),
  },
]
const mobileMoreOpen = ref(false)

watch(
  () => route.path,
  (path) => {
    mobileMoreOpen.value = false
    const next = new Set(expandedGroups.value)
    Object.entries(subNavItems).forEach(([key, items]) => {
      if (items.some((item) => path === item.to || path.startsWith(`${item.to}/`))) next.add(key)
    })
    expandedGroups.value = next
  },
  { immediate: true },
)

onMounted(() => {
  document.body.classList.add('qms-console-active')
  document.body.dataset.theme = theme.value
})

onUnmounted(() => {
  document.body.classList.remove('qms-console-active')
  delete document.body.dataset.theme
})

const handleLogout = async () => {
  await authStore.logoutWithServer(http)
  await router.replace('/login')
}
</script>

<template>
  <div class="console-app" :data-theme="theme" :data-decor="liteMode ? 'off' : 'on'">
    <div class="console-shell">
      <aside class="console-sidebar">
        <div class="console-brand">
          <div class="console-brand-mark">
            <img class="console-brand-icon" :src="appIcon" alt="QMediaSync" />
          </div>
          <div>
            <div class="console-brand-name">QMediaSync</div>
            <div class="console-brand-sub">MEDIA SYNC CONSOLE</div>
          </div>
        </div>

        <template v-for="group in navGroups" :key="group.label">
          <div class="console-nav-label">{{ group.label }}</div>
          <template v-for="item in group.items" :key="item.key">
            <div class="console-nav-row">
              <RouterLink
                class="console-nav-item"
                :class="{ active: activeKey === item.key }"
                :to="item.to"
              >
                <component :is="item.icon" />
                <span>{{ item.label }}</span>
              </RouterLink>
              <button
                v-if="subNavItems[item.key]?.length"
                class="console-nav-toggle"
                type="button"
                :aria-label="`${isGroupOpen(item.key) ? '收起' : '展开'}${item.label}二级菜单`"
                :aria-expanded="isGroupOpen(item.key)"
                @click="toggleGroup(item.key)"
              >
                <component :is="isGroupOpen(item.key) ? ArrowDown : ArrowRight" />
              </button>
            </div>
            <div
              v-if="subNavItems[item.key]?.length && isGroupOpen(item.key)"
              class="console-nav-sub"
            >
              <RouterLink
                v-for="sub in subNavItems[item.key]"
                :key="sub.to"
                :to="sub.to"
                :class="{ active: route.path === sub.to }"
              >
                {{ sub.label }}
              </RouterLink>
            </div>
          </template>
        </template>

        <div class="console-spacer" />

        <div class="console-system-card">
          <div class="console-system-title">
            <span>系统资源</span>
            <span class="console-online-dot">服务正常</span>
          </div>
          <div class="console-meter">
            <div class="console-meter-head">
              <span>控制台</span><b>{{ liteMode ? '轻量模式' : '标准模式' }}</b>
            </div>
            <div class="console-meter-track">
              <div class="console-meter-fill green" style="width: 32%" />
            </div>
          </div>
          <div class="console-meter">
            <div class="console-meter-head">
              <span>主题</span><b>{{ theme === 'dark' ? '深色' : '浅色' }}</b>
            </div>
            <div class="console-meter-track">
              <div class="console-meter-fill" style="width: 64%" />
            </div>
          </div>
        </div>

        <div class="console-sidebar-footer"><span>v0.15.21</span><span>API 直连</span></div>
      </aside>

      <main class="console-main">
        <header class="console-topbar">
          <div class="console-breadcrumb">
            控制台<span>/</span><strong>{{ route.meta.title || '仪表盘' }}</strong>
          </div>
          <div class="console-search">
            <component :is="Search" />
            搜索任务、挂载源、媒体文件…
            <kbd>Ctrl K</kbd>
          </div>
          <div class="console-top-actions">
            <button
              class="console-icon-btn"
              type="button"
              :aria-label="liteMode ? '关闭轻量模式' : '开启轻量模式'"
              :aria-pressed="liteMode"
              @click="liteMode = !liteMode"
            >
              <component :is="MagicStick" />
            </button>
            <div class="console-theme-switch" role="group" aria-label="切换深浅主题">
              <button
                class="console-theme-btn sun"
                type="button"
                aria-label="浅色主题"
                @click="theme = 'light'"
              >
                <component :is="Sunny" />
              </button>
              <button
                class="console-theme-btn moon"
                type="button"
                aria-label="深色主题"
                @click="theme = 'dark'"
              >
                <component :is="Moon" />
              </button>
            </div>
            <div class="console-api-pill" :class="{ throttled: queueStats?.is_throttled }">
              {{ apiPillText }}
            </div>
            <div class="console-live">实时连接</div>
            <button class="console-icon-btn" type="button" aria-label="通知">
              <component :is="Bell" />
            </button>
            <div class="console-user">
              <div class="console-avatar">{{ avatarText }}</div>
              <div>
                <div class="console-user-name">{{ authStore.user?.username || 'admin' }}</div>
                <button class="console-user-role" type="button" @click="handleLogout">
                  退出登录
                </button>
              </div>
            </div>
          </div>
        </header>

        <div class="console-content">
          <RouterView />
        </div>
      </main>
    </div>

    <nav class="console-mobile-nav" aria-label="移动端导航">
      <RouterLink
        v-for="item in mobileNavItems"
        :key="item.key"
        :to="item.to"
        :class="{ active: activeKey === item.key }"
      >
        <component :is="item.icon" />
        <span>{{ item.label }}</span>
      </RouterLink>
      <button
        class="console-mobile-more"
        type="button"
        aria-label="更多入口"
        @click="mobileMoreOpen = true"
      >
        <MoreFilled />
        <span>更多</span>
      </button>
    </nav>

    <el-drawer
      v-model="mobileMoreOpen"
      class="console-mobile-more-drawer"
      direction="btt"
      size="50%"
      :with-header="false"
    >
      <div class="console-mobile-more-title">全部入口</div>
      <div class="console-mobile-more-sections">
        <section
          v-for="section in mobileSections"
          :key="section.title"
          class="console-mobile-more-section"
        >
          <div class="console-mobile-more-section-title">{{ section.title }}</div>
          <div class="console-mobile-more-grid">
            <RouterLink
              v-for="item in section.items"
              :key="item.to"
              class="console-mobile-more-item"
              :class="{ active: route.path === item.to }"
              :to="item.to"
              @click="mobileMoreOpen = false"
            >
              <span>{{ item.label }}</span>
            </RouterLink>
          </div>
        </section>
      </div>
    </el-drawer>
  </div>
</template>
