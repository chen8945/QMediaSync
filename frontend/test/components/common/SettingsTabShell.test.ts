// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, describe, expect, it, vi } from 'vitest'

import SettingsTabShell from '@/components/common/SettingsTabShell.vue'

enableAutoUnmount(afterEach)

const tabs = [
  { value: 'network', label: '网络代理' },
  { value: 'log', label: '日志设置' },
  { value: 'appearance', label: '外观主题' },
] as const

const createTestRouter = async (initialPath = '/settings/operations') => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      {
        path: '/settings/operations',
        name: 'settings-operations',
        meta: {
          title: '系统运维',
          requiresAuth: true,
          page: { title: '系统运维', description: '管理代理、日志与主题', variant: 'settings' },
        },
        component: { template: '<div />' },
      },
    ],
  })
  await router.push(initialPath)
  await router.isReady()
  return router
}

describe('SettingsTabShell', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('按 hash 懒挂载并保持单根 v-show 面板，支持 before-panels 与 actions 插槽', async () => {
    vi.stubGlobal('innerWidth', 1280)
    const router = await createTestRouter('/settings/operations#log')

    const wrapper = mount(SettingsTabShell, {
      props: {
        tabs,
        defaultTab: 'network',
        tabsAriaLabel: '系统运维分组',
      },
      slots: {
        actions: '<button type="button" class="extra-action">扩展操作</button>',
        'before-panels': '<div class="proxy-hint">代理提示</div>',
        network: '<div class="panel-network">网络面板</div>',
        log: '<div class="panel-log">日志面板</div>',
        appearance: '<div class="panel-appearance">外观面板</div>',
      },
      global: {
        plugins: [router, ElementPlus],
      },
    })

    expect(wrapper.find('.proxy-hint').exists()).toBe(true)
    expect(wrapper.find('.extra-action').exists()).toBe(true)
    // 桌面端保留自然宽度类
    const segmented = wrapper.get('.qms-settings-tab-shell__tabs')
    expect(segmented.classes()).toContain('qms-segmented--natural')

    // 初始仅挂载已访问的 #log 面板
    expect(wrapper.find('.panel-log').exists()).toBe(true)
    expect(wrapper.find('.panel-network').exists()).toBe(false)
    expect(wrapper.find('.panel-appearance').exists()).toBe(false)

    // 切换至外观主题后，#log 保留在 DOM 中（v-show 隐藏），#appearance 挂载可见
    const appearanceOption = wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text().trim() === '外观主题')!
    await appearanceOption.get('input').setValue(true)
    await flushPromises()

    expect(router.currentRoute.value.hash).toBe('#appearance')
    expect(wrapper.find('.panel-log').exists()).toBe(true)
    expect(wrapper.find('.panel-appearance').exists()).toBe(true)
    expect(wrapper.emitted('change')?.at(-1)).toEqual(['appearance'])
  })

  it('移动端移除 qms-segmented--natural 并启用 block，且支持 suppressPanels 与 onBeforeSelect', async () => {
    vi.stubGlobal('innerWidth', 375)
    const router = await createTestRouter('/settings/operations')
    const onBeforeSelect = vi.fn(() => false)

    const wrapper = mount(SettingsTabShell, {
      props: {
        tabs,
        defaultTab: 'network',
        onBeforeSelect,
        suppressPanels: true,
      },
      slots: {
        network: '<div class="panel-network">网络面板</div>',
        log: '<div class="panel-log">日志面板</div>',
      },
      global: {
        plugins: [router, ElementPlus],
      },
    })

    const segmented = wrapper.getComponent({ name: 'ElSegmented' })
    expect(segmented.props('block')).toBe(true)
    expect(segmented.classes()).not.toContain('qms-segmented--natural')
    expect(wrapper.find('.panel-network').exists()).toBe(false)
    const exposed = wrapper.vm as unknown as { isVisited: (tab: string) => boolean }
    expect(exposed.isVisited('network')).toBe(false)

    const logOption = wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text().trim() === '日志设置')!
    await logOption.get('input').setValue(true)
    await flushPromises()
    expect(onBeforeSelect).toHaveBeenCalledWith('log')
    expect(router.currentRoute.value.hash).toBe('')
    expect(wrapper.emitted('change')).toBeUndefined()

    await wrapper.setProps({ suppressPanels: false })
    await flushPromises()
    expect(exposed.isVisited('network')).toBe(true)
    expect(wrapper.find('.panel-network').exists()).toBe(true)
  })
})
