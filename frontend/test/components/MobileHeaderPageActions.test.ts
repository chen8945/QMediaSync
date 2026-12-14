// @vitest-environment happy-dom
import axios, { type InternalAxiosRequestConfig } from 'axios'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElIcon } from 'element-plus'
import { createPinia } from 'pinia'
import { defineComponent, KeepAlive, nextTick, ref, type Component } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import AppMobileHeader from '@/components/shell/AppMobileHeader.vue'
import { provideMobileHeaderTarget } from '@/composables/useMobileHeaderTarget'
import { provideQuickJumpTrigger } from '@/composables/useQuickJumpTrigger'
import { httpKey } from '@/http/client'
import AppCloudAccounts from '@/views/accounts/AppCloudAccounts.vue'
import AppUploadQueue from '@/views/queues/AppUploadQueue.vue'
import AppScrapePaths from '@/views/scrape/AppScrapePaths.vue'
import AppNotificationChannels from '@/views/settings/AppNotificationChannels.vue'
import AppDirectoryUploads from '@/views/sync/AppDirectoryUploads.vue'
import AppSyncDirectories from '@/views/sync/AppSyncDirectories.vue'
import { createDeferred } from '../support/deferred'

vi.mock('@/composables/useRealtimeEvents', () => ({
  useRealtimeEvent: vi.fn(),
}))

enableAutoUnmount(afterEach)

const StrmResultsDialogStub = defineComponent({
  name: 'StrmResultsDialog',
  props: { modelValue: Boolean },
  emits: ['update:modelValue'],
  template: '<div v-if="modelValue" data-testid="strm-results-dialog-stub" />',
})

const createTestRouter = async (initialPath: string) => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/sync-directories', name: 'sync-directories', component: { template: '<div />' } },
      {
        path: '/sync-directory/add',
        name: 'sync-directory-add',
        component: { template: '<div />' },
      },
      {
        path: '/directory-uploads',
        name: 'directory-uploads',
        component: { template: '<div />' },
      },
      {
        path: '/directory-upload/add',
        name: 'directory-upload-add',
        component: { template: '<div />' },
      },
      { path: '/cloud-accounts', name: 'cloud-accounts', component: { template: '<div />' } },
      { path: '/scrape-pathes', name: 'scrape-pathes', component: { template: '<div />' } },
      { path: '/scrape-path/add', name: 'scrape-path-add', component: { template: '<div />' } },
      {
        path: '/notification-channels',
        name: 'notification-channels',
        component: { template: '<div />' },
      },
      { path: '/upload-queue', name: 'upload-queue', component: { template: '<div />' } },
    ],
  })
  await router.push(initialPath)
  await router.isReady()
  return router
}

const createMockHttp = (
  customHandler?: (config: InternalAxiosRequestConfig) => Promise<unknown> | unknown,
) => {
  const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => {
    const url = config.url ?? ''
    let data: unknown = []
    if (customHandler) {
      const handled = await customHandler(config)
      if (handled !== undefined) {
        data = handled
      }
    }
    if (data === undefined || (Array.isArray(data) && data.length === 0)) {
      if (url.endsWith('/sync/path-list')) {
        data = { list: [], total: 0 }
      } else if (url.endsWith('/directory-uploads')) {
        data = { items: [], total: 0 }
      } else if (url.endsWith('/upload/queue')) {
        data = { list: [], total: 0 }
      } else if (url.endsWith('/upload/queue/status')) {
        data = { pending: 0, uploading: 0, completed: 0, failed: 0, is_paused: false }
      }
    }
    return {
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: { status: 200, message: '', data },
    }
  })
  return { http: axios.create({ adapter }), adapter }
}

const mountInShell = async (
  PageComponent: Component,
  options: {
    routePath: string
    title: string
    http?: ReturnType<typeof createMockHttp>['http']
    stubs?: Record<string, unknown>
  },
) => {
  const router = await createTestRouter(options.routePath)
  const pushSpy = vi.spyOn(router, 'push')
  const active = ref<'page' | 'other'>('page')
  const showMobileHeader = ref(true)
  const quickJumpEnabled = ref(true)
  const OtherPage = defineComponent({
    name: 'OtherPage',
    template: '<div class="other-page" />',
  })

  const ShellHost = defineComponent({
    components: { AppMobileHeader, PageComponent, OtherPage, KeepAlive },
    setup() {
      provideMobileHeaderTarget()
      provideQuickJumpTrigger(vi.fn(), quickJumpEnabled)
      return { active, showMobileHeader, title: options.title }
    },
    template: `
      <div>
        <AppMobileHeader
          v-if="showMobileHeader"
          :title="title"
          username="admin"
          :is-menu-open="false"
        />
        <KeepAlive>
          <PageComponent v-if="active === 'page'" />
          <OtherPage v-else />
        </KeepAlive>
      </div>
    `,
  })

  vi.stubGlobal('innerWidth', 375)
  const mock = options.http ? { http: options.http } : createMockHttp()
  const wrapper = mount(ShellHost, {
    attachTo: document.body,
    global: {
      plugins: [createPinia(), router, ElementPlus],
      provide: {
        [httpKey]: mock.http,
      },
      stubs: {
        transition: false,
        StrmResultsDialog: StrmResultsDialogStub,
        ...options.stubs,
      },
    },
  })
  await flushPromises()
  return { wrapper, active, showMobileHeader, pushSpy }
}

const switchViewport = async (
  showMobileHeader: { value: boolean },
  width: number,
  showHeader: boolean,
) => {
  vi.stubGlobal('innerWidth', width)
  window.dispatchEvent(new Event('resize'))
  showMobileHeader.value = showHeader
  await nextTick()
  await flushPromises()
}

describe('移动端顶栏动作统一集成验证', () => {
  beforeEach(() => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined)
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
    document.body.innerHTML = ''
  })

  it('AppSyncDirectories: 移动端隐藏页头按钮区并将 STRM 结果与主色新增图标传送到顶栏，支持 KeepAlive 与桌面回退', async () => {
    const { wrapper, active, showMobileHeader, pushSpy } = await mountInShell(AppSyncDirectories, {
      routePath: '/sync-directories',
      title: '同步目录',
    })

    const pageHeader = wrapper.get('[data-testid="page-header"]')
    expect(pageHeader.classes()).not.toContain('qms-page-header--with-actions')
    expect(pageHeader.classes()).toContain('qms-page-header--with-stats')
    expect(pageHeader.find('.header-actions').exists()).toBe(false)

    const rightLabels = wrapper
      .findAll('.right-section button')
      .map((btn) => btn.attributes('aria-label'))
    expect(rightLabels).toEqual([
      '快速跳转与设置搜索',
      '查看 STRM 后处理结果',
      '添加同步目录',
      '打开用户菜单',
    ])

    const listBtn = wrapper.get('.mobile-header-actions button[aria-label="查看 STRM 后处理结果"]')
    const addBtn = wrapper.get('.mobile-header-actions button[aria-label="添加同步目录"]')
    expect(listBtn.classes()).toContain('qms-mobile-header-action--icon-only')
    expect(listBtn.classes()).not.toContain('qms-mobile-header-action--primary')
    expect(listBtn.getComponent(ElIcon).props('size')).toBe(15)
    expect(addBtn.classes()).toContain('qms-mobile-header-action--icon-only')
    expect(addBtn.classes()).toContain('qms-mobile-header-action--primary')
    expect(addBtn.getComponent(ElIcon).props('size')).toBe(15)

    await addBtn.trigger('click')
    expect(pushSpy).toHaveBeenCalledWith({ name: 'sync-directory-add' })

    await listBtn.trigger('click')
    await vi.dynamicImportSettled()
    await flushPromises()
    expect(wrapper.find('[data-testid="strm-results-dialog-stub"]').exists()).toBe(true)

    active.value = 'other'
    await nextTick()
    expect(wrapper.findAll('.mobile-header-actions button.qms-mobile-header-action')).toHaveLength(
      1,
    )

    active.value = 'page'
    await nextTick()
    expect(wrapper.findAll('.mobile-header-actions button.qms-mobile-header-action')).toHaveLength(
      3,
    )

    await switchViewport(showMobileHeader, 1280, false)
    const desktopHeader = wrapper.get('[data-testid="page-header"]')
    expect(desktopHeader.classes()).toContain('qms-page-header--with-actions')
    expect(desktopHeader.find('.header-actions').exists()).toBe(true)
    expect(desktopHeader.text()).toContain('添加同步目录')
  })

  it('AppDirectoryUploads: 移动端移除孤立正文按钮与文字胶囊，将 STRM 结果与主色新建图标传送到顶栏', async () => {
    const { wrapper, showMobileHeader, pushSpy } = await mountInShell(AppDirectoryUploads, {
      routePath: '/directory-uploads',
      title: '目录监控',
    })

    const pageHeader = wrapper.get('[data-testid="page-header"]')
    expect(pageHeader.classes()).not.toContain('qms-page-header--with-actions')
    expect(pageHeader.find('.header-actions').exists()).toBe(false)

    const listBtn = wrapper.get('.mobile-header-actions button[aria-label="查看 STRM 后处理结果"]')
    const addBtn = wrapper.get('.mobile-header-actions button[aria-label="新建目录监控"]')
    expect(listBtn.classes()).toContain('qms-mobile-header-action--icon-only')
    expect(listBtn.text().trim()).toBe('')
    expect(listBtn.getComponent(ElIcon).props('size')).toBe(15)
    expect(addBtn.classes()).toContain('qms-mobile-header-action--icon-only')
    expect(addBtn.classes()).toContain('qms-mobile-header-action--primary')
    expect(addBtn.text().trim()).toBe('')
    expect(addBtn.getComponent(ElIcon).props('size')).toBe(15)

    await addBtn.trigger('click')
    expect(pushSpy).toHaveBeenCalledWith({ name: 'directory-upload-add' })

    await listBtn.trigger('click')
    await vi.dynamicImportSettled()
    await flushPromises()
    expect(wrapper.find('[data-testid="strm-results-dialog-stub"]').exists()).toBe(true)

    await switchViewport(showMobileHeader, 1280, false)
    const desktopHeader = wrapper.get('[data-testid="page-header"]')
    expect(desktopHeader.classes()).toContain('qms-page-header--with-actions')
    expect(desktopHeader.text()).toContain('新建目录监控')
  })

  it('AppCloudAccounts: 移动端隐藏页头按钮区并将主色添加账号图标传送到顶栏', async () => {
    const { wrapper, showMobileHeader } = await mountInShell(AppCloudAccounts, {
      routePath: '/cloud-accounts',
      title: '网盘账号',
      stubs: {
        V115AuthorizationDialog: true,
        V115AuthorizationChangeDialog: true,
      },
    })

    const pageHeader = wrapper.get('[data-testid="page-header"]')
    expect(pageHeader.classes()).not.toContain('qms-page-header--with-actions')
    expect(pageHeader.find('.header-actions').exists()).toBe(false)

    const addBtn = wrapper.get('.mobile-header-actions button[aria-label="添加账号"]')
    expect(addBtn.classes()).toContain('qms-mobile-header-action--icon-only')
    expect(addBtn.classes()).toContain('qms-mobile-header-action--primary')
    expect(addBtn.text().trim()).toBe('')
    expect(addBtn.getComponent(ElIcon).props('size')).toBe(15)

    await addBtn.trigger('click')
    await nextTick()
    expect(document.body.textContent).toContain('添加账号')

    await switchViewport(showMobileHeader, 1280, false)
    const desktopHeader = wrapper.get('[data-testid="page-header"]')
    expect(desktopHeader.classes()).toContain('qms-page-header--with-actions')
    expect(desktopHeader.text()).toContain('添加账号')
  })

  it('AppScrapePaths: 移动端隐藏页头按钮区并将主色添加刮削目录图标传送到顶栏', async () => {
    const { wrapper, showMobileHeader, pushSpy } = await mountInShell(AppScrapePaths, {
      routePath: '/scrape-pathes',
      title: '刮削目录',
    })

    const pageHeader = wrapper.get('[data-testid="page-header"]')
    expect(pageHeader.classes()).not.toContain('qms-page-header--with-actions')
    expect(pageHeader.find('.header-actions').exists()).toBe(false)

    const addBtn = wrapper.get('.mobile-header-actions button[aria-label="添加刮削目录"]')
    expect(addBtn.classes()).toContain('qms-mobile-header-action--icon-only')
    expect(addBtn.classes()).toContain('qms-mobile-header-action--primary')
    expect(addBtn.text().trim()).toBe('')
    expect(addBtn.getComponent(ElIcon).props('size')).toBe(15)

    await addBtn.trigger('click')
    expect(pushSpy).toHaveBeenCalledWith('/scrape-path/add')

    await switchViewport(showMobileHeader, 1280, false)
    const desktopHeader = wrapper.get('[data-testid="page-header"]')
    expect(desktopHeader.classes()).toContain('qms-page-header--with-actions')
    expect(desktopHeader.text()).toContain('添加刮削目录')
  })

  it('AppNotificationChannels: 移动端折叠整块 PageHeader，将刷新与主色添加渠道图标传送到顶栏并保留加载态守卫', async () => {
    let channelReads = 0
    const pendingReload = createDeferred<unknown[]>()
    const { http } = createMockHttp((config) => {
      if (config.url?.endsWith('/channels')) {
        channelReads += 1
        if (channelReads === 2) {
          return pendingReload.promise
        }
        return []
      }
      return undefined
    })

    const { wrapper, showMobileHeader } = await mountInShell(AppNotificationChannels, {
      routePath: '/notification-channels',
      title: '通知渠道',
      http,
    })

    const pageHeader = wrapper.get('[data-testid="page-header"]')
    expect(pageHeader.classes()).not.toContain('qms-page-header--with-aside')
    expect(pageHeader.classes()).not.toContain('qms-page-header--with-actions')
    expect(pageHeader.find('.header-actions').exists()).toBe(false)

    const refreshBtn = wrapper.get('.mobile-header-actions button[aria-label="刷新"]')
    const addBtn = wrapper.get('.mobile-header-actions button[aria-label="添加渠道"]')
    expect(refreshBtn.classes()).toContain('qms-mobile-header-action--icon-only')
    expect(refreshBtn.classes()).not.toContain('qms-mobile-header-action--primary')
    expect(refreshBtn.getComponent(ElIcon).props('size')).toBe(15)
    expect(addBtn.classes()).toContain('qms-mobile-header-action--icon-only')
    expect(addBtn.classes()).toContain('qms-mobile-header-action--primary')
    expect(addBtn.getComponent(ElIcon).props('size')).toBe(15)

    await refreshBtn.trigger('click')
    await nextTick()
    expect(refreshBtn.attributes('disabled')).toBeDefined()
    expect(refreshBtn.attributes('aria-busy')).toBe('true')
    pendingReload.resolve([])
    await flushPromises()
    expect(refreshBtn.attributes('disabled')).toBeUndefined()

    await addBtn.trigger('click')
    await nextTick()
    expect(document.body.textContent).toContain('添加通知渠道')

    await switchViewport(showMobileHeader, 1280, false)
    const desktopHeader = wrapper.get('[data-testid="page-header"]')
    expect(desktopHeader.classes()).toContain('qms-page-header--with-aside')
    expect(desktopHeader.classes()).toContain('qms-page-header--with-actions')
    expect(desktopHeader.text()).toContain('添加渠道')
  })

  it('AppUploadQueue: 移动端隐藏 TransferQueueToolbar #header-actions 并折叠 PageHeader，将 STRM 结果图标传送到顶栏', async () => {
    const { wrapper, active, showMobileHeader } = await mountInShell(AppUploadQueue, {
      routePath: '/upload-queue',
      title: '上传队列',
    })

    const pageHeader = wrapper.get('[data-testid="page-header"]')
    expect(pageHeader.classes()).not.toContain('qms-page-header--with-aside')
    expect(pageHeader.classes()).not.toContain('qms-page-header--with-actions')

    const listBtn = wrapper.get('.mobile-header-actions button[aria-label="查看 STRM 后处理结果"]')
    expect(listBtn.classes()).toContain('qms-mobile-header-action--icon-only')
    expect(listBtn.classes()).not.toContain('qms-mobile-header-action--primary')
    expect(listBtn.text().trim()).toBe('')
    expect(listBtn.getComponent(ElIcon).props('size')).toBe(15)

    await listBtn.trigger('click')
    await vi.dynamicImportSettled()
    await flushPromises()
    expect(wrapper.find('[data-testid="strm-results-dialog-stub"]').exists()).toBe(true)

    active.value = 'other'
    await nextTick()
    expect(wrapper.findAll('.mobile-header-actions button.qms-mobile-header-action')).toHaveLength(
      1,
    )

    active.value = 'page'
    await nextTick()
    expect(wrapper.findAll('.mobile-header-actions button.qms-mobile-header-action')).toHaveLength(
      2,
    )

    await switchViewport(showMobileHeader, 1280, false)
    const desktopHeader = wrapper.get('[data-testid="page-header"]')
    expect(desktopHeader.classes()).toContain('qms-page-header--with-aside')
    expect(desktopHeader.classes()).toContain('qms-page-header--with-actions')
    expect(desktopHeader.find('button[aria-label="查看 STRM 后处理结果"]').exists()).toBe(true)
  })
})
