import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'

import ConsoleEmpty from '@/components/console/ConsoleEmpty.vue'
import ConsolePageHeader from '@/components/console/ConsolePageHeader.vue'
import ConsoleStats from '@/components/console/ConsoleStats.vue'
import ConsoleStatus from '@/components/console/ConsoleStatus.vue'
import ConsoleSurface from '@/components/console/ConsoleSurface.vue'

describe('控制台共享组件', () => {
  it('状态胶囊使用统一类名与默认文案', () => {
    const wrapper = mount(ConsoleStatus, { props: { type: 'running' } })

    expect(wrapper.classes()).toContain('console-status')
    expect(wrapper.classes()).toContain('running')
    expect(wrapper.text()).toBe('运行中')
  })

  it('页面头部在缺少操作插槽时不渲染空操作区', () => {
    const wrapper = mount(ConsolePageHeader, {
      props: { title: '仪表盘', description: '运行状态' },
    })

    expect(wrapper.find('h1').text()).toBe('仪表盘')
    expect(wrapper.find('p').text()).toBe('运行状态')
    expect(wrapper.find('.console-actions').exists()).toBe(false)
  })

  it('统计卡片输出统计前缀和趋势提示', () => {
    const wrapper = mount(ConsoleStats, {
      props: {
        items: [{ label: '今日完成', value: 3, prefix: '≥', hint: '翻页上限内', trend: true }],
      },
    })

    expect(wrapper.find('.console-stat-v').text()).toBe('≥3')
    expect(wrapper.find('.console-trend-up').text()).toBe('翻页上限内')
  })

  it('空状态使用默认文案', () => {
    expect(mount(ConsoleEmpty).text()).toBe('暂无数据')
  })

  it('空状态支持自定义图标和底部操作插槽', () => {
    const wrapper = mount(ConsoleEmpty, {
      props: { text: '暂无通知渠道', illustration: true, imageSize: 40 },
      slots: {
        icon: '<span class="custom-empty-icon">自定义图标</span>',
        default: '<button class="empty-action">添加渠道</button>',
      },
      global: {
        stubs: {
          'el-empty': {
            props: ['description', 'imageSize'],
            template:
              '<div class="el-empty"><slot name="image" /><span>{{ description }}</span><slot /></div>',
          },
        },
      },
    })

    expect(wrapper.text()).toContain('暂无通知渠道')
    expect(wrapper.find('.custom-empty-icon').exists()).toBe(true)
    expect(wrapper.find('.empty-action').exists()).toBe(true)
  })

  it('页面卡片壳支持 flush 变体', () => {
    const normal = mount(ConsoleSurface, { slots: { default: '<p>页面内容</p>' } })
    const flush = mount(ConsoleSurface, {
      props: { flush: true },
      slots: { default: '<p>页面内容</p>' },
    })

    expect(normal.classes()).toContain('console-surface')
    expect(normal.classes()).not.toContain('console-surface--flush')
    expect(flush.classes()).toContain('console-surface--flush')
    expect(flush.text()).toBe('页面内容')
  })
})
