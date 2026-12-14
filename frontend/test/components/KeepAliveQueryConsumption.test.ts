// @vitest-environment happy-dom
import axios, { type InternalAxiosRequestConfig } from 'axios'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { createPinia } from 'pinia'
import { defineComponent, h, KeepAlive, ref } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { resetRelativeTimeNowForTest } from '@/composables/useRelativeTimeNow'
import { httpKey } from '@/http/client'
import AppCloudAccounts from '@/views/accounts/AppCloudAccounts.vue'
import AppBackupRecords from '@/views/backup/AppBackupRecords.vue'
import AppDownloadQueue from '@/views/queues/AppDownloadQueue.vue'
import AppUploadQueue from '@/views/queues/AppUploadQueue.vue'
import AppScrapeRecords from '@/views/scrape/AppScrapeRecords.vue'
import AppSyncRecords from '@/views/sync/AppSyncRecords.vue'

vi.mock('@/composables/useRealtimeEvents', () => ({
  useRealtimeEvent: vi.fn(() => ({ unsubscribe: vi.fn() })),
}))

enableAutoUnmount(afterEach)

const ok = (data: unknown) => ({ status: 200, data: { status: 200, data } })

describe('KeepAlive 白名单 route.query.status 消费与剥离', () => {
  beforeEach(() => {
    window.sessionStorage.clear()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    vi.spyOn(console, 'error').mockImplementation(() => undefined)
  })

  afterEach(() => {
    resetRelativeTimeNowForTest()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('AppCloudAccounts 在挂载与重激活时消费 ?status=unauthorized 并剥离 query，忽略非法值', async () => {
    const nowMs = Date.UTC(2026, 11, 14, 10, 0, 0)
    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => ({
      config,
      status: 200,
      statusText: '',
      headers: {},
      data: ok([
        {
          id: 1,
          source_type: '115',
          name: '已授权账号',
          user_id: 'u1',
          username: 'user1',
          base_url: '',
          created_at: nowMs,
          authorized: true,
        },
        {
          id: 2,
          source_type: '115',
          name: '未授权账号',
          user_id: '',
          username: '',
          base_url: '',
          created_at: nowMs,
          authorized: false,
        },
      ]).data,
    }))

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/accounts', name: 'accounts', component: { template: '<div />' } }],
    })
    await router.push('/accounts?status=unauthorized&keep=1')
    await router.isReady()

    const wrapper = mount(AppCloudAccounts, {
      global: {
        plugins: [router, ElementPlus],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: { template: '<header><slot name="actions" /><slot name="stats" /></header>' },
          PageStats: true,
          PageFooterTips: true,
          AccountFormDialog: true,
          V115AuthorizationDialog: true,
          V115AuthorizationChangeDialog: true,
        },
      },
    })
    await flushPromises()

    expect(router.currentRoute.value.query).toEqual({ keep: '1' })
    expect(wrapper.text()).toContain('未授权账号')
    expect(wrapper.text()).not.toContain('已授权账号')

    await router.push('/accounts?status=invalid_xss')
    await flushPromises()
    expect(router.currentRoute.value.query).toEqual({ status: 'invalid_xss' })
    expect(wrapper.text()).toContain('未授权账号')
  })

  it.each([
    {
      name: 'AppUploadQueue',
      component: AppUploadQueue,
      path: '/upload-queue',
      listUrl: '/api/upload/queue',
    },
    {
      name: 'AppDownloadQueue',
      component: AppDownloadQueue,
      path: '/download-queue',
      listUrl: '/api/download/queue',
    },
  ])(
    '$name 在 KeepAlive 首次挂载与再次激活时消费 ?status=failed、复位页码并剥离 query',
    async ({ component, path, listUrl }) => {
      const requests: InternalAxiosRequestConfig[] = []
      const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => {
        requests.push(config)
        const isStatus = config.url?.endsWith('/status')
        return {
          config,
          status: 200,
          statusText: '',
          headers: {},
          data: ok(
            isStatus
              ? { running: true, pending: 0, processing: 0, completed: 0, failed: 1, total: 1 }
              : {
                  list: [],
                  total: 0,
                  queue_status: {
                    running: true,
                    pending: 0,
                    processing: 0,
                    completed: 0,
                    failed: 1,
                    total: 1,
                  },
                },
          ).data,
        }
      })

      const router = createRouter({
        history: createMemoryHistory(),
        routes: [
          { path, name: path.slice(1), component: { template: '<div />' } },
          { path: '/other', name: 'other', component: { template: '<div />' } },
        ],
      })
      await router.push(`${path}?status=failed`)
      await router.isReady()

      const active = ref(true)
      const Host = defineComponent({
        setup: () => () => h(KeepAlive, () => (active.value ? h(component) : h('div'))),
      })

      mount(Host, {
        global: {
          plugins: [createPinia(), router, ElementPlus],
          provide: { [httpKey]: axios.create({ adapter }) },
          stubs: {
            PageHeader: { template: '<header><slot name="actions" /></header>' },
          },
        },
      })
      await flushPromises()

      expect(router.currentRoute.value.query).toEqual({})
      const listCalls = () => requests.filter((req) => req.url === listUrl)
      expect(listCalls()).toHaveLength(1)
      expect(listCalls().at(-1)?.params).toEqual({ page: 1, page_size: 20, status: 3 })

      // 失活并模拟切到其他页，再带 ?status=completed 重激活
      active.value = false
      await flushPromises()
      await router.push(`${path}?status=completed`)
      active.value = true
      await flushPromises()

      expect(router.currentRoute.value.query).toEqual({})
      expect(listCalls()).toHaveLength(2)
      expect(listCalls().at(-1)?.params).toEqual({ page: 1, page_size: 20, status: 2 })
    },
  )

  it('AppSyncRecords 在 KeepAlive 激活时消费 ?status=failed、复位页码并展示相对时间', async () => {
    const nowMs = Date.UTC(2026, 11, 14, 10, 0, 0)
    vi.useFakeTimers()
    vi.setSystemTime(nowMs)

    const requests: InternalAxiosRequestConfig[] = []
    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => {
      requests.push(config)
      return {
        config,
        status: 200,
        statusText: '',
        headers: {},
        data: ok({
          records: [
            {
              id: 11,
              created_at: nowMs - 10 * 60 * 1000,
              finish_at: nowMs - 5 * 60 * 1000,
              status: 3,
              sub_status: 0,
              total: 10,
              new_strm: 0,
              local_path: '/local/a',
              remote_path: '/remote/a',
            },
            {
              id: 12,
              created_at: nowMs - 20 * 60 * 1000,
              finish_at: nowMs - 15 * 60 * 1000,
              status: 2,
              sub_status: 0,
              total: 10,
              new_strm: 10,
              local_path: '/local/b',
              remote_path: '/remote/b',
            },
          ],
          total: 2,
        }).data,
      }
    })

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/sync-records', name: 'sync-records', component: { template: '<div />' } }],
    })
    await router.push('/sync-records?status=failed')
    await router.isReady()

    const active = ref(true)
    const Host = defineComponent({
      setup: () => () => h(KeepAlive, () => (active.value ? h(AppSyncRecords) : h('div'))),
    })

    const wrapper = mount(Host, {
      global: {
        plugins: [createPinia(), router, ElementPlus],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: { template: '<header />' },
        },
      },
    })
    await flushPromises()

    expect(router.currentRoute.value.query).toEqual({})
    expect(requests).toHaveLength(1)
    expect(requests.at(-1)?.params).toEqual({ page: 1, page_size: 20 })
    expect(wrapper.text()).toContain('#11')
    expect(wrapper.text()).not.toContain('#12')
    expect(wrapper.text()).toContain('10 分钟前')

    active.value = false
    await flushPromises()
    await router.push('/sync-records?status=completed')
    active.value = true
    await flushPromises()

    expect(router.currentRoute.value.query).toEqual({})
    expect(requests).toHaveLength(2)
    expect(wrapper.text()).toContain('#12')
    expect(wrapper.text()).not.toContain('#11')
  })

  it('AppScrapeRecords 在 KeepAlive 挂载与重激活时单次消费 ?status=failed 映射并剥离 query', async () => {
    const requests: InternalAxiosRequestConfig[] = []
    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => {
      requests.push(config)
      return {
        config,
        status: 200,
        statusText: '',
        headers: {},
        data: ok({ list: [], total: 0 }).data,
      }
    })

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/scrape-records', name: 'scrape-records', component: { template: '<div />' } },
      ],
    })
    await router.push('/scrape-records?status=failed')
    await router.isReady()

    const active = ref(true)
    const Host = defineComponent({
      setup: () => () => h(KeepAlive, () => (active.value ? h(AppScrapeRecords) : h('div'))),
    })

    mount(Host, {
      global: {
        plugins: [createPinia(), router, ElementPlus],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: { template: '<header />' },
        },
      },
    })
    await flushPromises()

    expect(router.currentRoute.value.query).toEqual({})
    expect(requests).toHaveLength(1)
    expect(requests.at(-1)?.params).toEqual({
      page: 1,
      page_size: 20,
      status: 'scrape_failed',
    })

    active.value = false
    await flushPromises()
    await router.push('/scrape-records?status=rename_failed')
    active.value = true
    await flushPromises()

    expect(router.currentRoute.value.query).toEqual({})
    expect(requests).toHaveLength(2)
    expect(requests.at(-1)?.params).toEqual({
      page: 1,
      page_size: 20,
      status: 'rename_failed',
    })
  })

  it('AppBackupRecords 消费 ?status=failed、剥离 query 并渲染相对时间', async () => {
    const nowMs = Date.UTC(2026, 11, 14, 10, 0, 0)
    vi.useFakeTimers()
    vi.setSystemTime(nowMs)

    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => ({
      config,
      status: 200,
      statusText: '',
      headers: {},
      data: ok({
        list: [
          {
            id: 21,
            status: 'failed',
            backup_type: 'auto',
            created_at: nowMs - 30 * 60 * 1000,
            duration_ms: 1200,
            file_size: 0,
            file_status: 'missing',
            file_path: '',
            created_reason: 'disk full',
          },
          {
            id: 22,
            status: 'completed',
            backup_type: 'manual',
            created_at: nowMs - 60 * 60 * 1000,
            duration_ms: 800,
            file_size: 1024,
            file_status: 'available',
            file_path: '/backups/ok.zip',
            created_reason: 'manual',
          },
        ],
        total: 2,
      }).data,
    }))

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/database/backup/records',
          name: 'database-backup-records',
          component: { template: '<div />' },
        },
      ],
    })
    await router.push('/database/backup/records?status=failed')
    await router.isReady()

    const wrapper = mount(AppBackupRecords, {
      global: {
        plugins: [createPinia(), router, ElementPlus],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: { template: '<header />' },
        },
      },
    })
    await flushPromises()

    expect(router.currentRoute.value.query).toEqual({})
    expect(wrapper.text()).toContain('#21')
    expect(wrapper.text()).not.toContain('#22')
    expect(wrapper.text()).toContain('30 分钟前')
  })
})
