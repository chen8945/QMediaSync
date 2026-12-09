import {
  createRouter,
  type RouteLocationGeneric,
  type RouteMeta,
  type RouteRecordRaw,
} from 'vue-router'
import type { Component } from 'vue'
import { createQMediaSyncHashHistory } from './history'
import { createAsyncRouteComponent } from './asyncRoute'
import { useAuthStore } from '@/stores/auth'
import { http } from '@/http/client'
import type { PageMeta } from './pageMeta'

const ConsoleDashboard = createAsyncRouteComponent(
  'ConsoleDashboard',
  () => import('@/views/console/ConsoleDashboard.vue'),
)
const ConsoleMounts = createAsyncRouteComponent(
  'ConsoleMounts',
  () => import('@/views/console/ConsoleMounts.vue'),
)
const ConsoleSync = createAsyncRouteComponent(
  'ConsoleSync',
  () => import('@/views/console/ConsoleSync.vue'),
)
const ConsoleStrm = createAsyncRouteComponent(
  'ConsoleStrm',
  () => import('@/views/console/ConsoleStrm.vue'),
)
const ConsoleScrape = createAsyncRouteComponent(
  'ConsoleScrape',
  () => import('@/views/console/ConsoleScrape.vue'),
)
const ConsoleLogs = createAsyncRouteComponent(
  'ConsoleLogs',
  () => import('@/views/console/ConsoleLogs.vue'),
)
const ConsoleSettings = createAsyncRouteComponent(
  'ConsoleSettings',
  () => import('@/views/console/ConsoleSettings.vue'),
)
const ConsoleAccounts = createAsyncRouteComponent(
  'AppCloudAccounts',
  () => import('@/views/console/ConsoleAccounts.vue'),
)
const ConsoleSyncDirectories = createAsyncRouteComponent(
  'AppSyncDirectories',
  () => import('@/views/console/ConsoleSyncDirectories.vue'),
)
const ConsoleSyncDirectoryForm = createAsyncRouteComponent(
  'AppSyncDirectoryForm',
  () => import('@/views/console/ConsoleSyncDirectoryForm.vue'),
)
const ConsoleSyncRecords = createAsyncRouteComponent(
  'AppSyncRecords',
  () => import('@/views/console/ConsoleSyncRecords.vue'),
)
const ConsoleSyncTaskDetail = createAsyncRouteComponent(
  'AppSyncTaskDetail',
  () => import('@/views/console/ConsoleSyncTaskDetail.vue'),
)
const ConsoleStrmSettings = createAsyncRouteComponent(
  'AppStrmSettings',
  () => import('@/views/console/ConsoleStrmSettings.vue'),
)
const ConsoleScrapePathes = createAsyncRouteComponent(
  'AppScrapePathes',
  () => import('@/views/console/ConsoleScrapePathes.vue'),
)
const ConsoleScrapePathForm = createAsyncRouteComponent(
  'AppScrapePathForm',
  () => import('@/views/console/ConsoleScrapePathForm.vue'),
)
const ConsoleScrapeRecords = createAsyncRouteComponent(
  'AppScrapeRecords',
  () => import('@/views/console/ConsoleScrapeRecords.vue'),
)
const ConsoleTmdbSettings = createAsyncRouteComponent(
  'AppTmdbSettings',
  () => import('@/views/console/ConsoleTmdbSettings.vue'),
)
const ConsoleAiSettings = createAsyncRouteComponent(
  'AppAiSettings',
  () => import('@/views/console/ConsoleAiSettings.vue'),
)
const ConsoleCategoryStrategy = createAsyncRouteComponent(
  'AppCategoryStrategy',
  () => import('@/views/console/ConsoleCategoryStrategy.vue'),
)
const ConsoleUploadQueue = createAsyncRouteComponent(
  'AppUploadQueue',
  () => import('@/views/console/ConsoleUploadQueue.vue'),
)
const ConsoleDownloadQueue = createAsyncRouteComponent(
  'AppDownloadQueue',
  () => import('@/views/console/ConsoleDownloadQueue.vue'),
)
const ConsoleFileManager = createAsyncRouteComponent(
  'AppFileManager',
  () => import('@/views/console/ConsoleFileManager.vue'),
)
const ConsoleBackupSettings = createAsyncRouteComponent(
  'AppBackupSettings',
  () => import('@/views/console/ConsoleBackupSettings.vue'),
)
const ConsoleBackupRecords = createAsyncRouteComponent(
  'AppBackupRecords',
  () => import('@/views/console/ConsoleBackupRecords.vue'),
)
const ConsoleBackupRestore = createAsyncRouteComponent(
  'AppBackupRestore',
  () => import('@/views/console/ConsoleBackupRestore.vue'),
)
const ConsoleDatabaseRepair = createAsyncRouteComponent(
  'AppDatabaseRepair',
  () => import('@/views/console/ConsoleDatabaseRepair.vue'),
)
const ConsoleUserSettings = createAsyncRouteComponent(
  'AppUserSettings',
  () => import('@/views/console/ConsoleUserSettings.vue'),
)
const ConsoleApiKeys = createAsyncRouteComponent(
  'AppApiKeys',
  () => import('@/views/console/ConsoleApiKeys.vue'),
)
const ConsoleSessions = createAsyncRouteComponent(
  'LoginSessions',
  () => import('@/views/console/ConsoleSessions.vue'),
)
const ConsoleNotifications = createAsyncRouteComponent(
  'AppNotificationChannels',
  () => import('@/views/console/ConsoleNotifications.vue'),
)
const ConsoleMediaLibrary = createAsyncRouteComponent(
  'AppMediaLibrarySettings',
  () => import('@/views/console/ConsoleMediaLibrary.vue'),
)
const ConsoleThreads = createAsyncRouteComponent(
  'AppThreadSettings',
  () => import('@/views/console/ConsoleThreads.vue'),
)
const ConsoleLogSettings = createAsyncRouteComponent(
  'AppLogSettings',
  () => import('@/views/console/ConsoleLogSettings.vue'),
)
const ConsoleProxy = createAsyncRouteComponent(
  'AppProxySettings',
  () => import('@/views/console/ConsoleProxy.vue'),
)
const ConsoleUpdate = createAsyncRouteComponent(
  'AppUpdate',
  () => import('@/views/console/ConsoleUpdate.vue'),
)
const AppLogin = createAsyncRouteComponent('AppLogin', () => import('@/views/auth/AppLogin.vue'))

declare module 'vue-router' {
  interface RouteMeta {
    title: string
    requiresAuth: boolean
    parent?: string
    icon?: string
    showInMenu?: boolean
    page?: PageMeta
    layout?: 'console'
  }
}

const consoleMeta = (title: string, page: PageMeta, icon: string, parent?: string): RouteMeta => ({
  title,
  page: { title, ...page },
  requiresAuth: true,
  parent,
  icon,
  showInMenu: false,
  layout: 'console',
})

const consoleRoute = (
  path: string,
  name: string,
  component: Component,
  title: string,
  description: string,
  icon: string,
  variant: PageMeta['variant'] = 'management',
  parent?: string,
): RouteRecordRaw => ({
  path,
  name,
  component,
  meta: consoleMeta(title, { description, icon, variant }, icon, parent),
})

const routes: RouteRecordRaw[] = [
  {
    path: '/login',
    name: 'login',
    component: AppLogin,
    meta: { title: '登录', requiresAuth: false, showInMenu: false },
  },
  {
    path: '/',
    name: 'home',
    component: ConsoleDashboard,
    meta: consoleMeta(
      '首页',
      { title: '控制台', description: '系统运行状态监控与管理', icon: 'House' },
      'House',
    ),
  },
  consoleRoute(
    '/mounts',
    'console-mounts',
    ConsoleMounts,
    '挂载源',
    '管理网盘授权、OpenList 与本地挂载目录',
    'Cloudy',
  ),
  consoleRoute(
    '/sync-tasks',
    'console-sync',
    ConsoleSync,
    '同步任务',
    '查看同步记录、队列状态与执行进度',
    'Refresh',
  ),
  consoleRoute(
    '/strm',
    'console-strm',
    ConsoleStrm,
    'STRM 管理',
    '管理 STRM 生成结果、直链状态与后处理配置',
    'DocumentCopy',
  ),
  consoleRoute(
    '/scrape-tasks',
    'console-scrape',
    ConsoleScrape,
    '刮削任务',
    '管理影视元数据刮削、命名模板与匹配结果',
    'MagicStick',
  ),
  consoleRoute(
    '/logs',
    'console-logs',
    ConsoleLogs,
    '日志',
    '查看实时事件流、级别分布与历史日志文件',
    'Document',
  ),
  consoleRoute(
    '/settings/overview',
    'console-settings',
    ConsoleSettings,
    '系统设置',
    '查看服务参数、日志策略与线程配置',
    'Setting',
    'settings',
  ),

  // 二级业务页面：保留原路径，组件已迁入 console 外壳，内部跳转与操作逻辑保持不变。
  consoleRoute(
    '/accounts',
    'accounts',
    ConsoleAccounts,
    '网盘账号',
    '管理网盘账号授权与绑定',
    'Cloudy',
  ),
  {
    path: '/sync',
    name: 'sync',
    redirect: '/sync-directories',
    meta: { title: 'STRM 同步', requiresAuth: true, icon: 'DocumentCopy', layout: 'console' },
  },
  consoleRoute(
    '/sync-directories',
    'sync-directories',
    ConsoleSyncDirectories,
    'STRM 同步目录',
    '管理云盘与本地目录的同步配置',
    'FolderOpened',
    'management',
    'sync',
  ),
  consoleRoute(
    '/sync-directory/add',
    'sync-directory-add',
    ConsoleSyncDirectoryForm,
    '添加同步目录',
    '配置云盘或本地目录的同步规则',
    'Folder',
    'detail',
    'sync',
  ),
  consoleRoute(
    '/sync-directory/edit/:id',
    'sync-directory-edit',
    ConsoleSyncDirectoryForm,
    '编辑同步目录',
    '配置云盘或本地目录的同步规则',
    'Folder',
    'detail',
    'sync',
  ),
  consoleRoute(
    '/sync-records',
    'sync-records',
    ConsoleSyncRecords,
    'STRM 同步记录',
    '只会保留 7 天的记录，每天 0 点会删除 7 天前的所有记录',
    'List',
    'compact',
    'sync',
  ),
  consoleRoute(
    '/sync-records/:id',
    'sync-task-detail',
    ConsoleSyncTaskDetail,
    '同步任务详情',
    '查看同步任务的执行情况和详细信息',
    'List',
    'detail',
    'sync',
  ),
  consoleRoute(
    '/settings/strm',
    'settings-strm',
    ConsoleStrmSettings,
    'STRM 设置',
    '配置 STRM 文件生成、同步和 Webhook 行为',
    'Setting',
    'settings',
    'sync',
  ),

  {
    path: '/scrape',
    name: 'scrape',
    redirect: '/scrape-pathes',
    meta: { title: '刮削 & 整理', requiresAuth: true, icon: 'Film', layout: 'console' },
  },
  consoleRoute(
    '/scrape-pathes',
    'scrape-pathes',
    ConsoleScrapePathes,
    '刮削目录',
    '管理媒体文件的刮削和整理规则',
    'FolderOpened',
    'management',
    'scrape',
  ),
  consoleRoute(
    '/scrape-path/add',
    'scrape-path-add',
    ConsoleScrapePathForm,
    '添加刮削目录',
    '配置媒体文件的刮削和整理规则',
    'Folder',
    'detail',
    'scrape',
  ),
  consoleRoute(
    '/scrape-path/edit/:id',
    'scrape-path-edit',
    ConsoleScrapePathForm,
    '编辑刮削目录',
    '配置媒体文件的刮削和整理规则',
    'Folder',
    'detail',
    'scrape',
  ),
  consoleRoute(
    '/scrape-records',
    'scrape-records',
    ConsoleScrapeRecords,
    '刮削记录',
    '查看媒体文件的刮削和整理记录',
    'List',
    'compact',
    'scrape',
  ),
  consoleRoute(
    '/settings/tmdb',
    'settings-tmdb',
    ConsoleTmdbSettings,
    '刮削设置',
    '配置 TMDB 和 fanart.tv 的媒体数据服务',
    'Film',
    'settings',
    'scrape',
  ),
  consoleRoute(
    '/settings/ai',
    'settings-ai',
    ConsoleAiSettings,
    'AI 识别设置',
    '配置 AI 识别服务和模型参数',
    'View',
    'settings',
    'scrape',
  ),
  consoleRoute(
    '/settings/category-strategy',
    'settings-category-strategy',
    ConsoleCategoryStrategy,
    '二级分类设置',
    '配置电影和电视剧的二级分类规则',
    'Operation',
    'settings',
    'scrape',
  ),

  {
    path: '/transfer',
    name: 'transfer',
    redirect: '/upload-queue',
    meta: { title: '上传下载', requiresAuth: true, icon: 'Download', layout: 'console' },
  },
  consoleRoute(
    '/upload-queue',
    'upload-queue',
    ConsoleUploadQueue,
    '上传队列',
    '查看上传任务和处理进度',
    'Upload',
    'compact',
    'transfer',
  ),
  consoleRoute(
    '/download-queue',
    'download-queue',
    ConsoleDownloadQueue,
    '下载队列',
    '查看下载任务和处理进度',
    'Download',
    'compact',
    'transfer',
  ),
  consoleRoute(
    '/file-manager',
    'file-manager',
    ConsoleFileManager,
    '网盘文件管理',
    '浏览和管理媒体文件，支持 STRM 生成与文件操作',
    'Folder',
    'management',
  ),

  {
    path: '/database',
    name: 'database',
    redirect: '/database/backup/settings',
    meta: { title: '备份管理', requiresAuth: true, icon: 'DataAnalysis', layout: 'console' },
  },
  consoleRoute(
    '/database/backup/settings',
    'database-backup-settings',
    ConsoleBackupSettings,
    '备份设置',
    '配置数据库自动备份策略',
    'Tools',
    'settings',
    'database',
  ),
  consoleRoute(
    '/database/backup/records',
    'database-backup-records',
    ConsoleBackupRecords,
    '备份记录',
    '查看数据库备份任务的执行记录',
    'List',
    'compact',
    'database',
  ),
  consoleRoute(
    '/database/backup/restore',
    'database-backup-restore',
    ConsoleBackupRestore,
    '备份恢复',
    '从备份文件恢复数据库',
    'RefreshLeft',
    'detail',
    'database',
  ),
  consoleRoute(
    '/database/repair',
    'database-repair',
    ConsoleDatabaseRepair,
    '数据库修复',
    '补齐缺失表结构并检查主键序列',
    'DataLine',
    'settings',
    'database',
  ),

  consoleRoute(
    '/settings/user',
    'settings-user',
    ConsoleUserSettings,
    '用户管理',
    '管理用户资料和安全设置',
    'UserFilled',
    'settings',
    'settings',
  ),
  consoleRoute(
    '/settings/api-keys',
    'settings-api-keys',
    ConsoleApiKeys,
    'API Key',
    '管理用于外部调用的 API Key',
    'Key',
    'settings',
    'settings',
  ),
  consoleRoute(
    '/settings/sessions',
    'settings-sessions',
    ConsoleSessions,
    '登录设备',
    '查看和撤销已登录的设备',
    'Monitor',
    'settings',
    'settings',
  ),
  consoleRoute(
    '/settings/notification',
    'settings-notification',
    ConsoleNotifications,
    '通知管理',
    '管理系统通知渠道和推送规则',
    'Promotion',
    'management',
    'settings',
  ),
  consoleRoute(
    '/settings/media-library',
    'settings-media-library',
    ConsoleMediaLibrary,
    '媒体库',
    '配置 Emby、Jellyfin 和飞牛影视',
    'VideoPlay',
    'settings',
    'settings',
  ),
  consoleRoute(
    '/settings/threads',
    'settings-threads',
    ConsoleThreads,
    '接口速率',
    '调整下载、网盘接口和 OpenList 的请求速率',
    'Operation',
    'settings',
    'settings',
  ),
  consoleRoute(
    '/settings/log',
    'settings-log',
    ConsoleLogSettings,
    '日志设置',
    '配置日志等级和日志文件保留策略',
    'List',
    'settings',
    'settings',
  ),
  consoleRoute(
    '/settings/proxy',
    'settings-proxy',
    ConsoleProxy,
    '网络代理',
    '配置访问外部服务时使用的网络代理',
    'Link',
    'settings',
    'settings',
  ),
  consoleRoute(
    '/settings/update',
    'settings-update',
    ConsoleUpdate,
    '版本更新',
    '检查版本、查看更新说明并执行升级',
    'Upload',
    'settings',
    'settings',
  ),

  ...(['emby', 'jellyfin', 'fnos-proxy'] as const).map((product) => ({
    path: `/settings/${product}`,
    name: `settings-${product}`,
    redirect: (to: RouteLocationGeneric) => ({
      path: '/settings/media-library',
      query: to.query,
      hash: product === 'fnos-proxy' ? '#fnos' : `#${product}`,
    }),
    meta: { title: '媒体库', requiresAuth: true, showInMenu: false, layout: 'console' as const },
  })),
  { path: '/proxy', redirect: '/settings/proxy' },
  { path: '/settings/database-repair', redirect: '/database/repair' },
  { path: '/console', redirect: '/' },
  { path: '/console/:pathMatch(.*)*', redirect: '/' },
  { path: '/:pathMatch(.*)*', redirect: '/' },
]

const router = createRouter({
  history: createQMediaSyncHashHistory(),
  routes,
})

router.beforeEach(async (to) => {
  const authStore = useAuthStore()

  if (!authStore.hasInitialized && authStore.authStatus === 'checking') {
    await authStore.bootstrapAuth(http)
  }

  if (to.meta.requiresAuth && !authStore.isAuthenticated) {
    return { name: 'login', query: { redirect: to.fullPath }, replace: true }
  }

  if (to.name === 'login' && authStore.isAuthenticated) {
    return { name: 'home', replace: true }
  }

  return true
})

router.afterEach((to, _from, failure) => {
  if (!failure && to.meta.title) {
    document.title = `${to.meta.title} - QMediaSync`
  }
})

export default router
