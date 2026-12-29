import { createRouter, type RouteLocationGeneric, type RouteRecordRaw } from 'vue-router'
import LoginRouteLoading from '@/components/auth/LoginRouteLoading.vue'
import { createQMediaSyncHashHistory } from './history'
import { createAsyncRouteComponent } from './asyncRoute'
import { useAuthStore } from '@/stores/auth'
import { http } from '@/http/client'
import {
  clearActiveTaskTitleCount,
  isAuthIsolatedRoute,
  setRouteDocumentTitle,
} from '@/utils/documentTitle'
import { closeRegisteredSettingsNotifications } from '@/utils/settingsFeedbackRegistry'
import type { PageMeta } from './pageMeta'

const AppHome = createAsyncRouteComponent('AppHome', () => import('@/views/dashboard/AppHome.vue'))
const AppLogin = createAsyncRouteComponent('AppLogin', () => import('@/views/auth/AppLogin.vue'), {
  loadingComponent: LoginRouteLoading,
})
const AppAccountSecuritySettings = createAsyncRouteComponent(
  'AppAccountSecuritySettings',
  () => import('@/views/settings/AppAccountSecuritySettings.vue'),
)
const AppStrmSettings = createAsyncRouteComponent(
  'AppStrmSettings',
  () => import('@/views/sync/AppStrmSettings.vue'),
)
const AppMediaLibrarySettings = createAsyncRouteComponent(
  'AppMediaLibrarySettings',
  () => import('@/views/settings/AppMediaLibrarySettings.vue'),
)
const AppSyncRecords = createAsyncRouteComponent(
  'AppSyncRecords',
  () => import('@/views/sync/AppSyncRecords.vue'),
)
const AppSyncTaskDetail = createAsyncRouteComponent(
  'AppSyncTaskDetail',
  () => import('@/views/sync/AppSyncTaskDetail.vue'),
)
const AppSyncDirectories = createAsyncRouteComponent(
  'AppSyncDirectories',
  () => import('@/views/sync/AppSyncDirectories.vue'),
)
const AppSyncDirectoryForm = createAsyncRouteComponent(
  'AppSyncDirectoryForm',
  () => import('@/views/sync/AppSyncDirectoryForm.vue'),
)
const AppDirectoryUploads = createAsyncRouteComponent(
  'AppDirectoryUploads',
  () => import('@/views/sync/AppDirectoryUploads.vue'),
)
const AppDirectoryUploadForm = createAsyncRouteComponent(
  'AppDirectoryUploadForm',
  () => import('@/views/sync/AppDirectoryUploadForm.vue'),
)
const AppCloudAccounts = createAsyncRouteComponent(
  'AppCloudAccounts',
  () => import('@/views/accounts/AppCloudAccounts.vue'),
)
const AppConcurrencySettings = createAsyncRouteComponent(
  'AppConcurrencySettings',
  () => import('@/views/settings/AppConcurrencySettings.vue'),
)
const AppSystemOperationsSettings = createAsyncRouteComponent(
  'AppSystemOperationsSettings',
  () => import('@/views/settings/AppSystemOperationsSettings.vue'),
)
const AppUpdate = createAsyncRouteComponent(
  'AppUpdate',
  () => import('@/views/settings/AppUpdate.vue'),
)
const AppScrapeSettings = createAsyncRouteComponent(
  'AppScrapeSettings',
  () => import('@/views/scrape/AppScrapeSettings.vue'),
)
const AppCategoryStrategy = createAsyncRouteComponent(
  'AppCategoryStrategy',
  () => import('@/views/scrape/AppCategoryStrategy.vue'),
)
const AppScrapePaths = createAsyncRouteComponent(
  'AppScrapePaths',
  () => import('@/views/scrape/AppScrapePaths.vue'),
)
const AppScrapePathForm = createAsyncRouteComponent(
  'AppScrapePathForm',
  () => import('@/views/scrape/AppScrapePathForm.vue'),
)
const AppScrapeRecords = createAsyncRouteComponent(
  'AppScrapeRecords',
  () => import('@/views/scrape/AppScrapeRecords.vue'),
)
const AppUploadQueue = createAsyncRouteComponent(
  'AppUploadQueue',
  () => import('@/views/queues/AppUploadQueue.vue'),
)
const AppDownloadQueue = createAsyncRouteComponent(
  'AppDownloadQueue',
  () => import('@/views/queues/AppDownloadQueue.vue'),
)
const AppNotificationChannels = createAsyncRouteComponent(
  'AppNotificationChannels',
  () => import('@/views/settings/AppNotificationChannels.vue'),
)
const AppFileManager = createAsyncRouteComponent(
  'AppFileManager',
  () => import('@/views/files/AppFileManager.vue'),
)
const AppBackupSettings = createAsyncRouteComponent(
  'AppBackupSettings',
  () => import('@/views/backup/AppBackupSettings.vue'),
)
const AppBackupRecords = createAsyncRouteComponent(
  'AppBackupRecords',
  () => import('@/views/backup/AppBackupRecords.vue'),
)
const AppBackupRestore = createAsyncRouteComponent(
  'AppBackupRestore',
  () => import('@/views/backup/AppBackupRestore.vue'),
)
const AppDatabaseRepair = createAsyncRouteComponent(
  'AppDatabaseRepair',
  () => import('@/views/backup/AppDatabaseRepair.vue'),
)

// 定义路由元信息类型
declare module 'vue-router' {
  interface RouteMeta {
    title: string
    requiresAuth: boolean
    parent?: string
    icon?: string
    showInMenu?: boolean
    page?: PageMeta
  }
}

const routes: RouteRecordRaw[] = [
  {
    path: '/login',
    name: 'login',
    component: AppLogin,
    meta: {
      title: '登录',
      requiresAuth: false,
      showInMenu: false,
    },
  },
  {
    path: '/',
    name: 'home',
    component: AppHome,
    meta: {
      title: '仪表盘',
      page: {
        title: '仪表盘',
        description: '查看系统运行状态与 115 接口负载',
        icon: 'House',
        variant: 'management',
      },
      requiresAuth: true,
      icon: 'House',
      showInMenu: true,
    },
  },
  {
    path: '/accounts',
    name: 'accounts',
    component: AppCloudAccounts,
    meta: {
      title: '网盘账号',
      page: {
        description: '绑定与管理云盘账号授权',
        icon: 'Cloudy',
        variant: 'management',
      },
      requiresAuth: true,
      icon: 'Cloudy',
      showInMenu: true,
    },
  },
  {
    path: '/sync',
    name: 'sync',
    redirect: '/sync-directories',
    meta: {
      title: 'STRM 同步',
      requiresAuth: true,
      icon: 'DocumentCopy',
      showInMenu: true,
    },
  },
  {
    path: '/sync-directories',
    name: 'sync-directories',
    component: AppSyncDirectories,
    meta: {
      title: '同步目录',
      page: {
        description: '设置云盘与本地的 STRM 同步任务',
        icon: 'FolderOpened',
        variant: 'management',
      },
      requiresAuth: true,
      parent: 'sync',
      icon: 'FolderOpened',
      showInMenu: true,
    },
  },
  {
    path: '/sync-directory/add',
    name: 'sync-directory-add',
    component: AppSyncDirectoryForm,
    meta: {
      title: '添加同步目录',
      page: {
        description: '设置云盘或本地目录的同步规则',
        icon: 'Folder',
        variant: 'detail',
      },
      requiresAuth: true,
      parent: 'sync',
      showInMenu: false,
    },
  },
  {
    path: '/sync-directory/edit/:id',
    name: 'sync-directory-edit',
    component: AppSyncDirectoryForm,
    meta: {
      title: '编辑同步目录',
      page: {
        description: '调整云盘或本地目录的同步规则',
        icon: 'Folder',
        variant: 'detail',
      },
      requiresAuth: true,
      parent: 'sync',
      showInMenu: false,
    },
  },
  {
    path: '/sync-records',
    name: 'sync-records',
    component: AppSyncRecords,
    meta: {
      title: '同步记录',
      page: {
        description: '保留最近 7 天记录，每日 0 点自动清理',
        icon: 'List',
        variant: 'compact',
      },
      requiresAuth: true,
      parent: 'sync',
      icon: 'List',
      showInMenu: true,
    },
  },
  {
    path: '/sync-records/:id',
    name: 'sync-task-detail',
    component: AppSyncTaskDetail,
    meta: {
      title: '同步任务详情',
      page: {
        description: '查看同步任务的执行日志与处理明细',
        icon: 'List',
        variant: 'detail',
      },
      requiresAuth: true,
      parent: 'sync',
      showInMenu: false,
    },
  },
  {
    path: '/directory-uploads',
    name: 'directory-uploads',
    component: AppDirectoryUploads,
    meta: {
      title: '目录监控',
      page: {
        description: '监控本地目录新增文件并自动上传与生成 STRM',
        icon: 'Upload',
        variant: 'management',
      },
      requiresAuth: true,
      parent: 'sync',
      icon: 'Upload',
      showInMenu: true,
    },
  },
  {
    path: '/directory-upload/add',
    name: 'directory-upload-add',
    component: AppDirectoryUploadForm,
    meta: {
      title: '添加目录监控',
      page: {
        description: '配置本地目录监控上传与 STRM 生成规则',
        icon: 'Folder',
        variant: 'detail',
      },
      requiresAuth: true,
      parent: 'sync',
      showInMenu: false,
    },
  },
  {
    path: '/directory-upload/edit/:id',
    name: 'directory-upload-edit',
    component: AppDirectoryUploadForm,
    meta: {
      title: '编辑目录监控',
      page: {
        description: '调整本地目录监控上传与 STRM 生成规则',
        icon: 'Folder',
        variant: 'detail',
      },
      requiresAuth: true,
      parent: 'sync',
      showInMenu: false,
    },
  },
  {
    path: '/settings/strm',
    name: 'settings-strm',
    component: AppStrmSettings,
    meta: {
      title: 'STRM 设置',
      page: {
        description: '配置过滤规则、定时计划与播放策略',
        icon: 'Setting',
        variant: 'settings',
      },
      requiresAuth: true,
      parent: 'sync',
      icon: 'Setting',
      showInMenu: true,
    },
  },
  {
    path: '/scrape',
    name: 'scrape',
    redirect: '/scrape-paths',
    meta: {
      title: '刮削整理',
      requiresAuth: true,
      icon: 'Film',
      showInMenu: true,
    },
  },
  {
    path: '/scrape-paths',
    name: 'scrape-paths',
    component: AppScrapePaths,
    meta: {
      title: '刮削目录',
      page: {
        description: '设置媒体文件的刮削与整理目录',
        icon: 'FolderOpened',
        variant: 'management',
      },
      requiresAuth: true,
      parent: 'scrape',
      icon: 'FolderOpened',
      showInMenu: true,
    },
  },
  {
    path: '/scrape-pathes',
    redirect: (to: RouteLocationGeneric) => ({
      path: '/scrape-paths',
      query: to.query,
      hash: to.hash,
    }),
  },
  {
    path: '/scrape-path/add',
    name: 'scrape-path-add',
    component: AppScrapePathForm,
    meta: {
      title: '添加刮削目录',
      page: {
        description: '配置媒体文件的刮削和整理规则',
        icon: 'Folder',
        variant: 'detail',
      },
      requiresAuth: true,
      parent: 'scrape',
      showInMenu: false,
    },
  },
  {
    path: '/scrape-path/edit/:id',
    name: 'scrape-path-edit',
    component: AppScrapePathForm,
    meta: {
      title: '编辑刮削目录',
      page: {
        description: '配置媒体文件的刮削和整理规则',
        icon: 'Folder',
        variant: 'detail',
      },
      requiresAuth: true,
      parent: 'scrape',
      showInMenu: false,
    },
  },
  {
    path: '/scrape-records',
    name: 'scrape-records',
    component: AppScrapeRecords,
    meta: {
      title: '刮削记录',
      page: {
        description: '查看媒体文件的刮削和整理记录',
        icon: 'List',
        variant: 'compact',
      },
      requiresAuth: true,
      parent: 'scrape',
      icon: 'List',
      showInMenu: true,
    },
  },
  {
    path: '/settings/scrape',
    name: 'settings-scrape',
    component: AppScrapeSettings,
    meta: {
      title: '刮削设置',
      page: {
        description: '配置 TMDB、fanart.tv 与 AI 识别服务参数',
        icon: 'Film',
        variant: 'settings',
      },
      requiresAuth: true,
      parent: 'scrape',
      icon: 'Film',
      showInMenu: true,
    },
  },
  ...(['tmdb', 'ai'] as const).map((tab) => ({
    path: `/settings/${tab}`,
    name: `settings-${tab}`,
    redirect: (to: RouteLocationGeneric) => ({
      path: '/settings/scrape',
      query: to.query,
      hash: `#${tab}`,
    }),
    meta: { title: '刮削设置', requiresAuth: true, showInMenu: false },
  })),
  {
    path: '/settings/category-strategy',
    name: 'settings-category-strategy',
    component: AppCategoryStrategy,
    meta: {
      title: '二级分类设置',
      page: {
        description: '配置电影和电视剧的二级分类规则',
        icon: 'Operation',
        variant: 'settings',
      },
      requiresAuth: true,
      parent: 'scrape',
      icon: 'Operation',
      showInMenu: true,
    },
  },

  {
    path: '/transfer',
    name: 'transfer',
    redirect: '/upload-queue',
    meta: {
      title: '上传下载',
      requiresAuth: true,
      icon: 'Download',
      showInMenu: true,
    },
  },
  {
    path: '/upload-queue',
    name: 'upload-queue',
    component: AppUploadQueue,
    meta: {
      title: '上传队列',
      page: {
        description: '同步与刮削产生的上传任务，每日 1 点清理 7 天前记录',
        icon: 'Upload',
        variant: 'compact',
      },
      requiresAuth: true,
      parent: 'transfer',
      icon: 'Upload',
      showInMenu: true,
    },
  },
  {
    path: '/download-queue',
    name: 'download-queue',
    component: AppDownloadQueue,
    meta: {
      title: '下载队列',
      page: {
        description: '同步产生的元数据下载任务',
        icon: 'Download',
        variant: 'compact',
      },
      requiresAuth: true,
      parent: 'transfer',
      icon: 'Download',
      showInMenu: true,
    },
  },
  {
    path: '/file-manager',
    name: 'file-manager',
    component: AppFileManager,
    meta: {
      title: '网盘文件',
      page: {
        description: '浏览网盘目录，快速生成 STRM 或整理文件',
        icon: 'Folder',
        variant: 'management',
      },
      requiresAuth: true,
      icon: 'Folder',
      showInMenu: true,
    },
  },
  {
    path: '/database',
    name: 'database',
    redirect: '/database/backup/settings',
    meta: {
      title: '备份与恢复',
      requiresAuth: true,
      icon: 'DataAnalysis',
      showInMenu: true,
    },
  },
  {
    path: '/database/backup/settings',
    name: 'database-backup-settings',
    component: AppBackupSettings,
    meta: {
      title: '备份设置',
      page: {
        description: '配置数据库自动备份策略',
        icon: 'Tools',
        variant: 'settings',
      },
      requiresAuth: true,
      parent: 'database',
      icon: 'Tools',
      showInMenu: true,
    },
  },
  {
    path: '/database/backup/records',
    name: 'database-backup-records',
    component: AppBackupRecords,
    meta: {
      title: '备份记录',
      page: {
        description: '查看数据库备份任务的执行记录',
        icon: 'List',
        variant: 'compact',
      },
      requiresAuth: true,
      parent: 'database',
      icon: 'List',
      showInMenu: true,
    },
  },
  {
    path: '/database/backup/restore',
    name: 'database-backup-restore',
    component: AppBackupRestore,
    meta: {
      title: '备份恢复',
      page: {
        description: '从备份文件恢复数据库',
        icon: 'RefreshLeft',
        variant: 'detail',
      },
      requiresAuth: true,
      parent: 'database',
      icon: 'RefreshLeft',
      showInMenu: true,
    },
  },
  {
    path: '/database/repair',
    name: 'database-repair',
    component: AppDatabaseRepair,
    meta: {
      title: '数据库修复',
      page: {
        description: '补齐缺失表结构并检查主键序列',
        icon: 'DataLine',
        variant: 'settings',
      },
      requiresAuth: true,
      parent: 'database',
      icon: 'DataLine',
      showInMenu: true,
    },
  },
  {
    path: '/settings',
    name: 'settings',
    redirect: '/settings/account-security',
    meta: {
      title: '系统设置',
      requiresAuth: true,
      icon: 'Setting',
      showInMenu: true,
    },
  },
  {
    path: '/settings/account-security',
    name: 'settings-account-security',
    component: AppAccountSecuritySettings,
    meta: {
      title: '账号与安全',
      page: {
        description: '管理管理员凭据、登录设备、API Key 与访问代理安全',
        icon: 'UserFilled',
        variant: 'settings',
      },
      requiresAuth: true,
      parent: 'settings',
      icon: 'UserFilled',
      showInMenu: true,
    },
  },
  ...(
    [
      ['user', 'security'],
      ['sessions', 'sessions'],
      ['api-keys', 'api-keys'],
    ] as const
  ).map(([segment, hash]) => ({
    path: `/settings/${segment}`,
    name: `settings-${segment}`,
    redirect: (to: RouteLocationGeneric) => ({
      path: '/settings/account-security',
      query: to.query,
      hash: `#${hash}`,
    }),
    meta: { title: '账号与安全', requiresAuth: true, showInMenu: false },
  })),
  {
    path: '/settings/media-library',
    name: 'settings-media-library',
    component: AppMediaLibrarySettings,
    meta: {
      title: '媒体库',
      page: {
        description: '连接 Emby、Jellyfin 或飞牛影视，同步后自动刷新入库',
        icon: 'VideoPlay',
        variant: 'settings',
      },
      requiresAuth: true,
      parent: 'settings',
      icon: 'VideoPlay',
      showInMenu: true,
    },
  },
  ...(['emby', 'jellyfin', 'fnos-proxy'] as const).map((product) => ({
    path: `/settings/${product}`,
    name: `settings-${product}`,
    redirect: (to: RouteLocationGeneric) => ({
      path: '/settings/media-library',
      query: to.query,
      hash: product === 'fnos-proxy' ? '#fnos' : `#${product}`,
    }),
    meta: { title: '媒体库', requiresAuth: true, showInMenu: false },
  })),
  {
    path: '/settings/transfer-providers',
    name: 'settings-transfer-providers',
    component: AppConcurrencySettings,
    meta: {
      title: '并发与限流',
      page: {
        description: '配置下载上传并发与各网盘接口请求限流策略',
        icon: 'Operation',
        variant: 'settings',
      },
      requiresAuth: true,
      parent: 'settings',
      icon: 'Operation',
      showInMenu: true,
    },
  },
  {
    path: '/settings/threads',
    name: 'settings-threads',
    redirect: (to: RouteLocationGeneric) => ({
      path: '/settings/transfer-providers',
      query: to.query,
      hash: to.hash,
    }),
    meta: { title: '并发与限流', requiresAuth: true, showInMenu: false },
  },
  {
    path: '/settings/notification',
    name: 'settings-notification',
    component: AppNotificationChannels,
    meta: {
      title: '通知渠道',
      page: {
        description: '配置系统通知渠道和推送规则',
        icon: 'Promotion',
        variant: 'management',
      },
      requiresAuth: true,
      parent: 'settings',
      icon: 'Promotion',
      showInMenu: true,
    },
  },
  {
    path: '/settings/operations',
    name: 'settings-operations',
    component: AppSystemOperationsSettings,
    meta: {
      title: '系统运维',
      page: {
        description: '管理网络代理、日志策略与外观主题',
        icon: 'Tools',
        variant: 'settings',
      },
      requiresAuth: true,
      parent: 'settings',
      icon: 'Tools',
      showInMenu: true,
    },
  },
  ...(
    [
      ['proxy', 'network'],
      ['log', 'log'],
      ['appearance', 'appearance'],
    ] as const
  ).map(([segment, hash]) => ({
    path: `/settings/${segment}`,
    name: `settings-${segment}`,
    redirect: (to: RouteLocationGeneric) => ({
      path: '/settings/operations',
      query: to.query,
      hash: `#${hash}`,
    }),
    meta: { title: '系统运维', requiresAuth: true, showInMenu: false },
  })),
  {
    path: '/update',
    name: 'update',
    component: AppUpdate,
    meta: {
      title: '版本更新',
      page: {
        description: '检查系统版本更新与在线升级',
        icon: 'Refresh',
        variant: 'management',
      },
      requiresAuth: true,
      icon: 'Refresh',
      showInMenu: true,
    },
  },
  // 旧路径重定向：保持外部书签、历史记录和旧文档链接可用
  {
    path: '/settings/update',
    redirect: (to: RouteLocationGeneric) => ({
      path: '/update',
      query: to.query,
    }),
  },
  {
    path: '/proxy',
    redirect: (to: RouteLocationGeneric) => ({
      path: '/settings/operations',
      query: to.query,
      hash: '#network',
    }),
  },
  {
    path: '/settings/database-repair',
    redirect: (to: RouteLocationGeneric) => ({
      path: '/database/repair',
      query: to.query,
      hash: to.hash,
    }),
  },
  // 未知路径统一回首页，由首页的 requiresAuth 继续走鉴权守卫
  {
    path: '/:pathMatch(.*)*',
    redirect: '/',
  },
]

const router = createRouter({
  history: createQMediaSyncHashHistory(),
  routes,
})

// 路由守卫
router.beforeEach(async (to) => {
  const authStore = useAuthStore()

  if (!authStore.hasInitialized && authStore.authStatus === 'checking') {
    await authStore.bootstrapAuth(http)
  }

  if (to.meta.requiresAuth && !authStore.isAuthenticated) {
    return {
      name: 'login',
      query: { redirect: to.fullPath },
      replace: true,
    }
  }

  if (to.name === 'login' && authStore.isAuthenticated) {
    return { name: 'home', replace: true }
  }

  return true
})

router.afterEach((to, from, failure) => {
  if (!failure) {
    if (to.fullPath !== from.fullPath) {
      closeRegisteredSettingsNotifications()
    }
    if (isAuthIsolatedRoute(to.name)) {
      clearActiveTaskTitleCount()
    }
    if (to.meta.title) {
      setRouteDocumentTitle(to.meta.title)
    }
  }
})

export default router
