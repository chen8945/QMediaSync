// @vitest-environment happy-dom
import axios from 'axios'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElNotification } from 'element-plus'
import { defineComponent, h } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import MediaServerSettings from '@/components/media-library/MediaServerSettings.vue'
import type { CustomAssetItem, EmbyProxyOptions, MediaServerType } from '@/api/mediaLibrary'
import type { APIResponse } from '@/api/types'
import { httpKey } from '@/http/client'
import { closeSettingsNotification } from '@/utils/settingsFeedback'

const defaultProxyOptions: EmbyProxyOptions = {
  insecure_skip_verify: false,
  images_original: false,
  images_quality: 85,
  download_strategy: 'direct',
  proxy_error_strategy: 'origin',
  resort_random_items: true,
  cache_enable: true,
  cache_expired: '12h',
}

const defaultAssets: CustomAssetItem[] = [
  {
    name: '首页样式',
    kind: 'inline',
    asset_type: 'css',
    content: '.card { border-radius: 12px; }',
    enabled: true,
  },
]

const popoverStub = defineComponent({
  name: 'ElPopover',
  inheritAttrs: false,
  props: {
    visible: { type: Boolean, default: false },
    disabled: { type: Boolean, default: false },
  },
  emits: ['update:visible'],
  setup: (props, { slots, emit }) => {
    return () =>
      h('span', { class: 'el-popover-stub' }, [
        h(
          'span',
          {
            class: 'el-popover-stub__reference',
            onClick: () => {
              if (!props.disabled) emit('update:visible', !props.visible)
            },
          },
          slots.reference?.(),
        ),
        props.visible ? h('div', { class: 'el-popover-stub__content' }, slots.default?.()) : null,
      ])
  },
})

const mountPanel = async (
  serverType: MediaServerType,
  overrides: {
    proxy_options?: Partial<EmbyProxyOptions>
    custom_assets?: CustomAssetItem[]
  } = {},
) => {
  let storedConfig: Record<string, unknown> =
    serverType === 'emby'
      ? {
          enabled: true,
          emby_url: 'http://emby:8096',
          emby_api_key: 'emby-key',
          sync_enabled: 0,
          sync_cron: '0 * * * *',
          proxy_options: { ...defaultProxyOptions, ...overrides.proxy_options },
          custom_assets: overrides.custom_assets ?? defaultAssets,
        }
      : {
          enabled: true,
          jellyfin_url: 'http://jellyfin:8096',
          jellyfin_api_key: 'jellyfin-key',
          sync_enabled: 0,
          sync_cron: '0 * * * *',
        }

  const savedPayloads: Record<string, unknown>[] = []
  const adapter = vi.fn(async (config) => {
    let data: APIResponse<unknown>
    if (config.method === 'post' && config.url.endsWith('-config')) {
      const payload = JSON.parse(config.data) as Record<string, unknown>
      savedPayloads.push(payload)
      storedConfig = payload
      data = { status: 200, message: '配置已保存', data: null, warnings: [] }
    } else if (config.url.endsWith('-config')) {
      data = { status: 200, message: '', data: { exists: true, config: storedConfig } }
    } else {
      data = { status: 200, message: '', data: { is_running: false } }
    }
    return { config, status: 200, statusText: 'OK', headers: {}, data }
  })

  const wrapper = mount(MediaServerSettings, {
    props: { serverType, active: true },
    attachTo: document.body,
    global: {
      provide: { [httpKey]: axios.create({ adapter }) },
      stubs: { RouterLink: true, ElPopover: popoverStub },
    },
  })
  await flushPromises()

  const click = async (label: string) => {
    const button = wrapper.findAll('button').find((item) => item.text().trim() === label)
    expect(button, `${label} 按钮应存在`).toBeDefined()
    await button!.trigger('click')
    await flushPromises()
  }

  return { wrapper, savedPayloads, click }
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.spyOn(ElNotification, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'info').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => {
  closeSettingsNotification()
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

describe('Emby 折叠高级设置（proxy_options 与 custom_assets）', () => {
  it('Emby 面板支持展开编辑 proxy_options 与 custom_assets 并热生效提交', async () => {
    const { wrapper, savedPayloads, click } = await mountPanel('emby')

    // 默认折叠，展开后显示代理参数与自定义资源
    expect(wrapper.find('.emby-advanced-collapse .el-collapse-item.is-active').exists()).toBe(false)
    await wrapper.get('.emby-advanced-collapse .el-collapse-item__header').trigger('click')
    await flushPromises()
    expect(wrapper.find('.emby-advanced-collapse .el-collapse-item.is-active').exists()).toBe(true)
    expect(wrapper.text()).toContain('保存后会立即热生效')
    expect(wrapper.text()).toContain('首页样式')

    // 切换下载策略为 403、代理异常策略为 reject、点击缓存时间快捷预设 7d
    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text().trim() === '禁止下载')!
      .get('input')
      .setValue(true)
    await wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text().trim() === '拒绝请求')!
      .get('input')
      .setValue(true)
    await click('7d')
    expect(wrapper.find('input[aria-label="本地媒体根目录"]').exists()).toBe(false)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    // 添加外部链接 JS 资源（内联编辑器非嵌套 <form>，回车仅确认草稿不触发整页保存）
    await click('添加自定义资源')
    expect(wrapper.find('form .asset-editor').element.tagName).toBe('DIV')
    await wrapper.get('input[aria-label="自定义资源名称"]').setValue('外链增强脚本')
    await wrapper
      .findAll('.asset-editor .el-segmented__item')
      .find((item) => item.text().trim() === '外部链接')!
      .get('input')
      .setValue(true)
    await wrapper
      .get('input[aria-label="自定义资源内容"]')
      .setValue('https://cdn.example.com/emby-enhance.js')
    await wrapper.get('input[aria-label="自定义资源内容"]').trigger('keydown.enter')
    await flushPromises()
    expect(savedPayloads).toHaveLength(0)
    expect(wrapper.text()).toContain('外链增强脚本')

    // 切换原资源启用开关并保存
    await wrapper.get('input[aria-label="启用 首页样式"]').setValue(false)
    await click('保存设置')

    expect(savedPayloads).toHaveLength(1)
    expect(savedPayloads[0]).toMatchObject({
      proxy_options: {
        insecure_skip_verify: false,
        images_original: false,
        images_quality: 85,
        download_strategy: '403',
        proxy_error_strategy: 'reject',
        resort_random_items: true,
        cache_enable: true,
        cache_expired: '7d',
      },
      custom_assets: [
        {
          name: '首页样式',
          kind: 'inline',
          asset_type: 'css',
          content: '.card { border-radius: 12px; }',
          enabled: false,
        },
        {
          name: '外链增强脚本',
          kind: 'url',
          asset_type: 'js',
          content: 'https://cdn.example.com/emby-enhance.js',
          enabled: true,
        },
      ],
    })
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
  })

  it('校验非法缓存时间与非法外链资源，阻止提交并展示内联提示', async () => {
    const { wrapper, savedPayloads, click } = await mountPanel('emby')
    await wrapper.get('.emby-advanced-collapse .el-collapse-item__header').trigger('click')
    await flushPromises()

    // 非法外链 URL 在编辑器内拦截
    await click('添加自定义资源')
    await wrapper.get('input[aria-label="自定义资源名称"]').setValue('非法链接')
    await wrapper
      .findAll('.asset-editor .el-segmented__item')
      .find((item) => item.text().trim() === '外部链接')!
      .get('input')
      .setValue(true)
    await wrapper.get('input[aria-label="自定义资源内容"]').setValue('javascript:alert(1)')
    await click('添加条目')
    expect(wrapper.text()).toContain('必须是有效的 http:// 或 https:// URL')
    await click('取消')

    // 非法缓存时长在保存时拦截
    await wrapper.get('input[aria-label="缓存有效时长"]').setValue('999d')
    await click('保存设置')
    expect(savedPayloads).toHaveLength(0)
    expect(wrapper.text()).toContain('缓存有效时长格式无效')
  })

  it('Jellyfin 面板保持纯粹，不渲染高级反代与自定义资源，也不提交相关字段', async () => {
    const { wrapper, savedPayloads, click } = await mountPanel('jellyfin')
    expect(wrapper.find('.emby-advanced-collapse').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('代理运行参数')
    expect(wrapper.text()).not.toContain('自定义脚本与样式')

    await click('保存设置')
    expect(savedPayloads).toHaveLength(1)
    expect(savedPayloads[0]).not.toHaveProperty('proxy_options')
    expect(savedPayloads[0]).not.toHaveProperty('custom_assets')
  })

  it('高亮匹配的缓存预设按钮，删除自定义资源需经就地气泡二次确认', async () => {
    const { wrapper, click } = await mountPanel('emby')
    await wrapper.get('.emby-advanced-collapse .el-collapse-item__header').trigger('click')
    await flushPromises()

    const presetBtn = (label: string) =>
      wrapper.findAll('.cache-preset-list button').find((item) => item.text().trim() === label)!

    expect(presetBtn('12h').classes()).toContain('el-button--primary')
    expect(presetBtn('12h').classes()).toContain('is-plain')
    expect(presetBtn('7d').classes()).not.toContain('el-button--primary')

    await presetBtn('7d').trigger('click')
    await flushPromises()
    expect(presetBtn('7d').classes()).toContain('el-button--primary')
    expect(presetBtn('12h').classes()).not.toContain('el-button--primary')

    // 点击删除弹出二次确认，取消保留资源，确认后才移除
    await click('删除')
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(true)
    expect(wrapper.text()).toContain('首页样式')

    await wrapper
      .get('.qms-inline-confirm')
      .findAll('button')
      .find((item) => item.text().trim() === '取消')!
      .trigger('click')
    await flushPromises()
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(false)
    expect(wrapper.text()).toContain('首页样式')

    await click('删除')
    await wrapper
      .get('.qms-inline-confirm')
      .findAll('button')
      .find((item) => item.text().trim() === '删除')!
      .trigger('click')
    await flushPromises()
    expect(wrapper.text()).not.toContain('首页样式')
    expect(wrapper.text()).toContain('暂未添加自定义脚本或样式')
  })
})
