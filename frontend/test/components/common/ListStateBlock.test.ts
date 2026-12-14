// @vitest-environment happy-dom
import { enableAutoUnmount, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { afterEach, describe, expect, it } from 'vitest'

import ListStateBlock from '@/components/common/ListStateBlock.vue'

enableAutoUnmount(afterEach)

describe('ListStateBlock', () => {
  it('按 loading > filteredEmpty > empty > default 优先级切换展示状态', async () => {
    const wrapper = mount(ListStateBlock, {
      props: {
        loading: true,
        loadingText: '正在加载目录…',
        emptyDescription: '暂无同步目录',
        filteredEmptyDescription: '当前状态下暂无同步目录',
      },
      slots: {
        default: '<div class="list-content">列表内容</div>',
        'filtered-actions': '<button type="button" class="reset-btn">查看全部</button>',
        'empty-actions': '<button type="button" class="add-btn">添加目录</button>',
      },
      global: { plugins: [ElementPlus] },
    })

    expect(wrapper.get('.qms-list-state--loading').text()).toContain('正在加载目录…')
    expect(wrapper.find('.qms-spin').exists()).toBe(true)
    expect(wrapper.find('.list-content').exists()).toBe(false)

    await wrapper.setProps({ loading: false, filteredEmpty: true, empty: true })
    expect(wrapper.get('.qms-list-state--empty').text()).toContain('当前状态下暂无同步目录')
    expect(wrapper.find('.reset-btn').exists()).toBe(true)
    expect(wrapper.find('.add-btn').exists()).toBe(false)

    await wrapper.setProps({ filteredEmpty: false, empty: true })
    expect(wrapper.get('.qms-list-state--empty').text()).toContain('暂无同步目录')
    expect(wrapper.find('.add-btn').exists()).toBe(true)

    await wrapper.setProps({ empty: false })
    expect(wrapper.find('.qms-list-state').exists()).toBe(false)
    expect(wrapper.get('.list-content').text()).toBe('列表内容')
  })
})
