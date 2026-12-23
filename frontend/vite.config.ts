import { availableParallelism } from 'node:os'
import { fileURLToPath, URL } from 'node:url'

import type { Plugin } from 'vite'
import { defineConfig } from 'vitest/config'
import vue from '@vitejs/plugin-vue'
import Components from 'unplugin-vue-components/vite'
import { ElementPlusResolver } from 'unplugin-vue-components/resolvers'

const elementPlusComponentModules: Record<string, string> = {
  ElAside: 'container',
  ElBreadcrumbItem: 'breadcrumb',
  ElCheckboxGroup: 'checkbox',
  ElCollapseItem: 'collapse',
  ElContainer: 'container',
  ElDescriptionsItem: 'descriptions',
  ElDropdownItem: 'dropdown',
  ElDropdownMenu: 'dropdown',
  ElFormItem: 'form',
  ElLoadingDirective: 'loading',
  ElMain: 'container',
  ElMenuItem: 'menu',
  ElOption: 'select',
  ElRadioButton: 'radio',
  ElRadioGroup: 'radio',
  ElSkeletonItem: 'skeleton',
  ElSubMenu: 'menu',
  ElTableColumn: 'table',
}

const elementPlusRuntimeModules: Record<string, string> = {
  ElMessage: 'message',
  ElMessageBox: 'message-box',
  ElNotification: 'notification',
}

const toKebab = (name: string) =>
  name
    .replace(/^El/, '')
    .replace(/([a-z0-9])([A-Z])/g, '$1-$2')
    .toLowerCase()

type ElementPlusResolverItem = {
  type: 'component' | 'directive'
  resolve: (name: string) => unknown | Promise<unknown>
}

const createElementPlusResolver = (importStyle: 'css' | false = 'css') => {
  const resolvers = ElementPlusResolver({
    directives: true,
    importStyle,
  }) as ElementPlusResolverItem[]

  return resolvers.map((resolver) => ({
    type: resolver.type,
    async resolve(name: string) {
      const result = (await resolver.resolve(name)) as
        { name?: string; from?: string; sideEffects?: string | string[] } | undefined

      if (result && result.from === 'element-plus/es' && result.name?.startsWith('El')) {
        const moduleName = elementPlusComponentModules[result.name] ?? toKebab(result.name)
        return {
          ...result,
          from: `element-plus/es/components/${moduleName}/index.mjs`,
        }
      }

      return result
    },
  })) as ReturnType<typeof ElementPlusResolver>
}

const elementPlusRuntimeImportPlugin = (importStyle: boolean): Plugin => ({
  name: 'qms-element-plus-runtime-imports',
  enforce: 'pre',
  transform(code, id) {
    if (!id.includes('/src/') || !/\.(vue|ts)$/.test(id) || !code.includes('element-plus')) {
      return null
    }

    const nextCode = code.replace(
      /import\s*\{([^}]+)\}\s*from\s*['"]element-plus['"]/g,
      (statement, imports: string) => {
        const runtimeImports: string[] = []
        const typeImports: string[] = []
        const passthroughImports: string[] = []

        for (const rawImport of imports.split(',')) {
          const importName = rawImport.trim()

          if (!importName) {
            continue
          }

          if (importName.startsWith('type ')) {
            typeImports.push(importName.replace(/^type\s+/, ''))
            continue
          }

          const moduleName = elementPlusRuntimeModules[importName]
          if (moduleName) {
            runtimeImports.push(
              `import { ${importName} } from 'element-plus/es/components/${moduleName}/index.mjs'`,
            )
            if (importStyle) {
              runtimeImports.push(`import 'element-plus/es/components/${moduleName}/style/css'`)
            }
          } else {
            passthroughImports.push(importName)
          }
        }

        const importsToWrite = [
          ...runtimeImports,
          passthroughImports.length
            ? `import { ${passthroughImports.join(', ')} } from 'element-plus'`
            : '',
          typeImports.length ? `import type { ${typeImports.join(', ')} } from 'element-plus'` : '',
        ].filter(Boolean)

        return importsToWrite.length ? importsToWrite.join('\n') : statement
      },
    )

    return nextCode === code ? null : nextCode
  },
})

const isAppShellSource = (id: string) => id.includes('/src/App.vue') || id.endsWith('/src/main.ts')

const isStaticallyImportedByAppShell = (
  id: string,
  getModuleInfo: (id: string) => { importers: readonly string[] } | null,
) => {
  const pending = [id]
  const visited = new Set<string>()

  while (pending.length) {
    const current = pending.pop()
    if (!current || visited.has(current)) {
      continue
    }
    visited.add(current)

    const normalizedCurrent = current.split('\\').join('/')
    if (isAppShellSource(normalizedCurrent)) {
      return true
    }

    for (const importer of getModuleInfo(current)?.importers ?? []) {
      pending.push(importer)
    }
  }

  return false
}

const domUtilsTestFiles = [
  'test/unit/appearance.test.ts',
  'test/utils/axios-csrf.test.ts',
  'test/utils/clipboard.test.ts',
  'test/utils/documentTitle.test.ts',
  'test/utils/fileDownload.test.ts',
  'test/utils/fileIconUtils.test.ts',
  'test/utils/homeLayoutPrefs.test.ts',
  'test/utils/quickJumpSettings.test.ts',
  'test/utils/settingFocus.test.ts',
  'test/utils/settingsFeedback.test.ts',
  'test/utils/taskToastPrefs.test.ts',
  'test/utils/v115AuthorizationSession.test.ts',
]

const nodeTestIncludes = [
  'test/unit/**/*.test.ts',
  'test/utils/**/*.test.ts',
  'test/composables/active-request-gate.test.ts',
  'test/composables/stable-list.test.ts',
  'test/composables/useDelayedFlag.test.ts',
  'test/composables/useDialogSubmitGuard.test.ts',
  'test/composables/useLogBuffer.test.ts',
  'test/composables/usePendingKeys.test.ts',
  'test/composables/useQueueMutations.test.ts',
  'test/composables/useStatusFilter.test.ts',
  'test/composables/useSyncDirectorySave.test.ts',
  'test/composables/useV115AppIdSearch.test.ts',
]

// 含文件级 vi.mock 或强依赖模块首次初始化单例状态的测试保留隔离执行，其余共享 worker 复用模块图。
const isolatedDomTestFiles = [
  'test/components/AnnouncementCard.test.ts',
  'test/components/AppHome.test.ts',
  'test/components/AppLogViewer.test.ts',
  'test/components/AppLoginInitialSetup.test.ts',
  'test/components/AppMediaLibrarySettings.test.ts',
  'test/components/AppScrapePaths.test.ts',
  'test/components/AppScrapeRecords.errors.test.ts',
  'test/components/AppStrmSettings.test.ts',
  'test/components/AppSyncDirectories.errors.test.ts',
  'test/components/AppSyncTaskDetail.scan-result.test.ts',
  'test/components/DirectoryOperations.test.ts',
  'test/components/FileAndSyncPages.errors.test.ts',
  'test/components/KeepAliveQueryConsumption.test.ts',
  'test/components/MobileHeaderPageActions.test.ts',
  'test/components/QueueRequests.test.ts',
  'test/components/QueueTableBehavior.test.ts',
  'test/components/QueueTotals.test.ts',
  'test/components/StrmResultsDialog.test.ts',
  'test/components/SyncTaskFailures.test.ts',
  'test/components/UserSettings.test.ts',
  'test/components/cloud-auth/V115AuthorizationDialog.test.ts',
  'test/components/common/CopyTextButton.test.ts',
  'test/composables/useDeviceType.test.ts',
  'test/composables/useLogScroll.test.ts',
  'test/composables/useMediaLibrarySyncStatus.test.ts',
  'test/composables/useRealtimeEvents.test.ts',
  'test/composables/useSyncTaskStream.test.ts',
  'test/composables/useUpdateProgressPolling.test.ts',
]

// https://vite.dev/config/
export default defineConfig(({ mode }) => ({
  plugins: [
    vue(),
    elementPlusRuntimeImportPlugin(mode !== 'test'),
    Components({
      dts: false,
      resolvers: createElementPlusResolver(mode === 'test' ? false : 'css'),
    }),
  ],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  server: {
    proxy: {
      '/api': {
        target: 'http://localhost:12333',
        changeOrigin: true,
        ws: false,
      },
    },
  },
  // 测试时内联 Element Plus，让真实表单校验使用 Vite 的 CJS 默认导出互操作。
  environments:
    mode === 'test'
      ? {
          client: {
            resolve: {
              noExternal: ['element-plus'],
            },
          },
        }
      : undefined,
  test: {
    pool: 'threads',
    maxWorkers: Math.min(6, Math.max(1, Math.floor(availableParallelism() / 2))),
    projects: [
      {
        extends: true,
        test: {
          name: 'node',
          environment: 'node',
          isolate: false,
          include: nodeTestIncludes,
          exclude: domUtilsTestFiles,
        },
      },
      {
        extends: true,
        test: {
          name: 'dom-isolated',
          environment: 'happy-dom',
          isolate: true,
          include: isolatedDomTestFiles,
        },
      },
      {
        extends: true,
        test: {
          name: 'dom',
          environment: 'happy-dom',
          isolate: false,
          setupFiles: ['test/support/domSetup.ts'],
          include: ['test/*.test.ts', 'test/!(unit|utils)/**/*.test.ts', ...domUtilsTestFiles],
          exclude: [
            ...nodeTestIncludes.filter((path) => !path.includes('*')),
            ...isolatedDomTestFiles,
          ],
        },
      },
    ],
  },
  build: {
    chunkSizeWarningLimit: 700,
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            {
              name: 'vendor-vue',
              test: /[\\/]node_modules[\\/](?:vue|@vue|pinia)[\\/]/,
              priority: 100,
            },
            {
              name: 'vendor-router',
              test: /[\\/]node_modules[\\/]vue-router[\\/]/,
              priority: 90,
            },
            {
              name: 'vendor-http',
              test: /[\\/]node_modules[\\/]axios[\\/]/,
              priority: 85,
            },
            {
              name: 'vendor-markdown',
              test: /[\\/]node_modules[\\/]markdown-it[\\/]/,
              priority: 80,
            },
            {
              name: 'vendor-dompurify',
              test: /[\\/]node_modules[\\/]dompurify[\\/]/,
              priority: 80,
            },
            {
              name: 'vendor-qrcode',
              test: /[\\/]node_modules[\\/]qrcode[\\/]/,
              priority: 80,
            },
            {
              name: 'vendor-element-core',
              tags: ['$initial'],
              test: /[\\/]node_modules[\\/](?:element-plus|@element-plus)[\\/]/,
              priority: 70,
            },
            {
              name: 'vendor-element-feedback',
              test: /[\\/]node_modules[\\/]element-plus[\\/]es[\\/]components[\\/](?:loading|empty|text|divider|tag|card|breadcrumb|breadcrumb-item|skeleton|skeleton-item|alert|notification|dialog|overlay|focus-trap|teleport)[\\/]/,
              priority: 65,
            },
            {
              name: 'vendor-element-form',
              test: /[\\/]node_modules[\\/](?:element-plus[\\/]es[\\/]components[\\/](?:form|form-item|select|option|input|input-number|radio|radio-group|radio-button|checkbox|checkbox-group|switch|slider|segmented|collapse|collapse-item|collapse-transition|descriptions|descriptions-item|popover|upload|image|message-box|dropdown|dropdown-item|dropdown-menu|scrollbar|popper|tooltip|progress|roving-focus-group|collection)|async-validator|lodash-es|lodash-unified|@ctrl[\\/]tinycolor|dayjs|@popperjs[\\/]core|@vueuse[\\/]core)[\\/]/,
              priority: 60,
              minSize: 15_000,
            },
            {
              name: 'vendor-element-table',
              test: /[\\/]node_modules[\\/]element-plus[\\/]es[\\/]components[\\/](?:table|table-column|pagination)[\\/]/,
              priority: 50,
              minSize: 15_000,
            },
            {
              name: 'app-http',
              tags: ['$initial'],
              test: /[\\/]src[\\/](?:constants[\\/](?:http|layout)\.ts|http[\\/](?:authInvalidation|envelope|errors)\.ts|api[\\/](?:auth|response)\.ts|stores[\\/]pageState\.ts|utils[\\/](?:documentTitle|taskToastPrefs|timeUtils)\.ts|composables[\\/](?:realtimeSources|useBackupDialogSignal|useQuickJumpTrigger|useRuntimeLogDialog)\.ts)$/,
              includeDependenciesRecursively: false,
              priority: 25,
            },
            {
              name: 'backup',
              test: /[\\/]src[\\/](?:stores|api)[\\/]backup\.ts$/,
              includeDependenciesRecursively: false,
              priority: 22,
            },
            {
              debugName: 'app-shared',
              name(moduleId, ctx) {
                const normalized = moduleId.split('\\').join('/')
                if (
                  !/\/src\/(?:api\/(?!backup\.ts$)|constants\/|utils\/|composables\/(?:useActiveRequestGate|useBackgroundRefresh|useDelayedFlag|useDialogSubmitGuard|useDirectoryOperationRefresh|useOperationContext|usePageScrollRestore|usePendingKeys|useRelativeTimeNow|useScopedSettingsFeedback|useStableList|useStatusFilter|useVersion|useVirtualTooltip)\.ts|components\/common\/(?:CopyTextButton|EntityCard|ListStateBlock|PageFooterTips|PageHeader|PageStats|ResponsiveActionBar|SettingsDirtyBar|SettingsFeedbackAlert)\.vue)/.test(
                    normalized,
                  )
                ) {
                  return null
                }
                if (isStaticallyImportedByAppShell(moduleId, (id) => ctx.getModuleInfo(id))) {
                  return null
                }
                return 'app-shared'
              },
              includeDependenciesRecursively: false,
              minShareCount: 2,
              minSize: 15_000,
              priority: 20,
            },
            {
              debugName: 'app-shared-form',
              // InlineConfirmPopover 依赖 vendor-element-form 的 ElPopover，不能合入 app-shared（会污染首页），
              // 也不应留在本组（会令 app-shared-table 耦合 33KB 表单包），由 Rolldown 独立拆为轻量共享分包。
              name(moduleId, ctx) {
                const normalized = moduleId.split('\\').join('/')
                if (
                  !/\/src\/(?:components\/common\/(?:CronPreviewInput|CronSelector|MetadataExtInput|SettingsTabShell)\.vue|components\/sync\/(?:DirectoryRelationDialog|StrmRegexInput)\.vue|components\/files\/(?:BrowseSortControl|DirectorySelector|TreeNode)\.vue|composables\/(?:useBrowseSort|useCronPreview|useDirectoryRelationDialog|useHashTabs|useSettingsDirty)\.ts)/.test(
                    normalized,
                  )
                ) {
                  return null
                }
                if (isStaticallyImportedByAppShell(moduleId, (id) => ctx.getModuleInfo(id))) {
                  return null
                }
                return 'app-shared-form'
              },
              includeDependenciesRecursively: false,
              minShareCount: 2,
              priority: 18,
            },
            {
              debugName: 'app-shared-table',
              name(moduleId, ctx) {
                const normalized = moduleId.split('\\').join('/')
                if (
                  !/\/src\/(?:components\/common\/(?:ResponsivePagination|VirtualCellTooltip)\.vue|components\/records\/|components\/queue\/|composables\/(?:useQueueMutations|useResponsiveRecordTable|useTransferQueuePage)\.ts)/.test(
                    normalized,
                  )
                ) {
                  return null
                }
                if (isStaticallyImportedByAppShell(moduleId, (id) => ctx.getModuleInfo(id))) {
                  return null
                }
                return 'app-shared-table'
              },
              includeDependenciesRecursively: false,
              minShareCount: 2,
              priority: 16,
            },
          ],
        },
      },
    },
  },
}))
