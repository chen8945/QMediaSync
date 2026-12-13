// @vitest-environment happy-dom
import axios from 'axios'
import { createMemoryHistory, createRouter } from 'vue-router'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElNotification } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppScrapeSettings from '@/views/scrape/AppScrapeSettings.vue'
import { httpKey } from '@/http/client'
import { closeSettingsNotification } from '@/utils/settingsFeedback'

const defaultTmdbData = {
  tmdb_url: 'https://tmdb.example.com',
  tmdb_image_url: 'https://images.example.com',
  tmdb_enable_proxy: false,
  tmdb_api_key: '',
  tmdb_access_token: '',
  fanart_api_key: '',
  tmdb_language: 'zh-CN',
  tmdb_image_language: 'en-US',
}

const defaultAiData = {
  enable_ai: 'assist',
  ai_protocol: 'openai_chat',
  ai_enable_proxy: false,
  ai_base_url: '',
  ai_api_key: '',
  ai_model_name: '',
  ai_prompt: '',
  ai_timeout_seconds: 60,
}

const defaultNetworkData = (outboundProxyUrl = '') => ({
  outbound_proxy_url: outboundProxyUrl,
  http_proxy: outboundProxyUrl,
  credentials_masked: false,
  github_mirror_url: '',
  builtin_github_mirror_url: 'https://gh.llkk.cc',
  active_github_channel: {
    mode: 'direct',
    label: '直连 GitHub',
  },
})

const mountScrapeSettings = async (
  initialPath = '/settings/scrape',
  options: {
    outboundProxyUrl?: string
    failNetwork?: boolean
    stubChildren?: boolean
  } = {},
) => {
  const adapter = vi.fn(async (config) => {
    if (config.url?.endsWith('/setting/network')) {
      if (options.failNetwork) {
        return {
          config,
          status: 500,
          statusText: 'Internal Server Error',
          headers: {},
          data: { status: 500, message: 'network unavailable', data: null },
        }
      }
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, message: '', data: defaultNetworkData(options.outboundProxyUrl) },
      }
    }
    if (config.url?.endsWith('/scrape/tmdb')) {
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, message: '', data: defaultTmdbData },
      }
    }
    if (config.url?.endsWith('/scrape/ai-settings')) {
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, message: '', data: defaultAiData },
      }
    }
    return {
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: { status: 200, message: '', data: null },
    }
  })

  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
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
        },
      },
      {
        path: '/settings/operations',
        name: 'settings-operations',
        component: { template: '<div />' },
      },
    ],
  })
  await router.push(initialPath)
  await router.isReady()

  const wrapper = mount(AppScrapeSettings, {
    global: {
      plugins: [router],
      provide: { [httpKey]: axios.create({ adapter }) },
      stubs: options.stubChildren
        ? {
            AppTmdbSettings: {
              props: ['embedded', 'active'],
              template: '<div data-panel="tmdb" :data-active="String(active)" />',
            },
            AppAiSettings: {
              props: ['embedded', 'active'],
              template: '<div data-panel="ai" :data-active="String(active)" />',
            },
          }
        : undefined,
    },
  })
  await flushPromises()
  return { wrapper, router, adapter }
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.spyOn(ElNotification, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => {
  closeSettingsNotification()
  vi.restoreAllMocks()
})

describe('AppScrapeSettings 双 Tab 容器', () => {
  it('默认及未知 hash 落回 #tmdb，懒挂载并保持单一 h1 与 query 参数', async () => {
    const { wrapper, router } = await mountScrapeSettings('/settings/scrape?from=guide#unknown')

    expect(wrapper.findAll('h1')).toHaveLength(1)
    expect(wrapper.find('.tmdb-settings-container').exists()).toBe(true)
    expect(wrapper.find('.ai-settings-container').exists()).toBe(false)

    // 修改 TMDB 草稿后切至 AI Tab 再切回，草稿不丢失且仍仅有一个 h1
    const tmdbUrlInput = wrapper
      .findAll('.el-form-item')
      .find((item) => item.find('.el-form-item__label').text() === 'TMDB 接口地址')!
      .get('input')
    await tmdbUrlInput.setValue('https://draft-tmdb.example.com')

    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text() === 'AI 识别')!
      .get('input')
      .setValue(true)
    await flushPromises()

    expect(router.currentRoute.value.hash).toBe('#ai')
    expect(router.currentRoute.value.query).toEqual({ from: 'guide' })
    expect(wrapper.find('.ai-settings-container').exists()).toBe(true)
    expect(wrapper.findAll('h1')).toHaveLength(1)

    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text() === 'TMDB / 刮削源')!
      .get('input')
      .setValue(true)
    await flushPromises()

    expect(router.currentRoute.value.hash).toBe('#tmdb')
    expect(router.currentRoute.value.query).toEqual({ from: 'guide' })
    expect((tmdbUrlInput.element as HTMLInputElement).value).toBe('https://draft-tmdb.example.com')
    expect(wrapper.findAll('h1')).toHaveLength(1)
  })

  it('展示已配置与未配置系统代理状态，并提供 /settings/operations#network 快捷跳转', async () => {
    const configured = await mountScrapeSettings('/settings/scrape#ai', {
      outboundProxyUrl: 'http://127.0.0.1:7890',
      stubChildren: true,
    })
    expect(configured.wrapper.get('.scrape-proxy-hint').text()).toContain('已配置系统代理')
    expect(configured.wrapper.get('.scrape-proxy-hint').text()).toContain('http://127.0.0.1:7890')
    expect(configured.wrapper.get('.scrape-proxy-hint__link').attributes('href')).toBe(
      '/settings/operations#network',
    )
    expect(configured.wrapper.get('[data-panel="ai"]').attributes('data-active')).toBe('true')

    const unconfigured = await mountScrapeSettings('/settings/scrape#tmdb', {
      outboundProxyUrl: '',
      stubChildren: true,
    })
    expect(unconfigured.wrapper.get('.scrape-proxy-hint').text()).toContain('未配置系统代理')
    expect(unconfigured.wrapper.get('.scrape-proxy-hint__link').attributes('href')).toBe(
      '/settings/operations#network',
    )

    const fallback = await mountScrapeSettings('/settings/scrape#tmdb', {
      failNetwork: true,
      stubChildren: true,
    })
    expect(fallback.wrapper.get('.scrape-proxy-hint').text()).toContain('系统出站代理')
    expect(fallback.wrapper.get('.scrape-proxy-hint__link').attributes('href')).toBe(
      '/settings/operations#network',
    )
    expect(ElNotification.error).not.toHaveBeenCalled()
  })

  it('切换 Tab 时自动关闭已切出面板的作用域通知', async () => {
    const { wrapper } = await mountScrapeSettings('/settings/scrape#tmdb')
    const saveButton = wrapper.findAll('button').find((btn) => btn.text() === '保存设置')!
    await saveButton.trigger('click')
    await flushPromises()
    expect(ElNotification.success).toHaveBeenCalledTimes(1)
    const handle = vi.mocked(ElNotification.success).mock.results[0]!.value as {
      close: ReturnType<typeof vi.fn>
    }

    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text() === 'AI 识别')!
      .get('input')
      .setValue(true)
    await flushPromises()

    expect(handle.close).toHaveBeenCalledTimes(1)
  })
})
