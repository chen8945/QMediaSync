// @vitest-environment happy-dom
import { markRaw } from 'vue'
import { mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { Clock, FolderOpened, Loading, Warning } from '@element-plus/icons-vue'
import { describe, expect, it } from 'vitest'

import PageStats from '@/components/common/PageStats.vue'

describe('PageStats', () => {
  it('按顺序渲染统计项的数值、标签、语义色阶和装饰性图标', () => {
    const wrapper = mount(PageStats, {
      global: { plugins: [ElementPlus] },
      props: {
        items: [
          { icon: markRaw(FolderOpened), value: 12, label: '总目录数', tone: 'total' },
          { icon: markRaw(Loading), value: 2, label: '运行中', tone: 'running' },
          { icon: markRaw(Clock), value: 0, label: '等待中', tone: 'waiting' },
          { icon: markRaw(Warning), value: 1, label: '授权失败', tone: 'failed' },
        ],
      },
    })

    const statItems = wrapper.findAll('.qms-page-stats__item')
    expect(statItems).toHaveLength(4)

    expect(wrapper.findAll('.qms-page-stats__label').map((node) => node.text())).toEqual([
      '总目录数',
      '运行中',
      '等待中',
      '授权失败',
    ])
    expect(wrapper.findAll('.qms-page-stats__value').map((node) => node.text())).toEqual([
      '12',
      '2',
      '0',
      '1',
    ])

    const expectedTones = ['total', 'running', 'waiting', 'failed']
    statItems.forEach((item, index) => {
      const icon = item.find('.qms-page-stats__icon')
      expect(icon.classes()).toContain(`qms-page-stats__icon--${expectedTones[index]}`)
      expect(item.find('[aria-hidden="true"]').exists()).toBe(true)
    })
  })

  it('空数组时不渲染统计项', () => {
    const wrapper = mount(PageStats, {
      global: { plugins: [ElementPlus] },
      props: { items: [] },
    })

    expect(wrapper.find('.qms-page-stats').exists()).toBe(true)
    expect(wrapper.findAll('.qms-page-stats__item')).toHaveLength(0)
  })
})
