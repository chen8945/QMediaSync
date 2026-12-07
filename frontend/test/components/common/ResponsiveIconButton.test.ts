// @vitest-environment happy-dom
import { markRaw } from 'vue'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { Plus } from '@element-plus/icons-vue'
import { afterEach, describe, expect, it } from 'vitest'
import ResponsiveIconButton from '@/components/common/ResponsiveIconButton.vue'

enableAutoUnmount(afterEach)

describe('ResponsiveIconButton', () => {
  it('移动端隐藏文字并保留 aria-label', () => {
    const wrapper = mount(ResponsiveIconButton, {
      props: {
        icon: markRaw(Plus),
        label: '添加渠道',
        mobileIconOnly: true,
        isMobile: true,
      },
      global: {
        stubs: {
          'el-button': {
            props: ['ariaLabel'],
            template:
              '<button :aria-label="ariaLabel" class="el-button"><slot /><slot name="icon" /></button>',
          },
          'el-icon': { template: '<i><slot /></i>' },
        },
      },
    })

    expect(wrapper.find('button').attributes('aria-label')).toBe('添加渠道')
    expect(wrapper.find('.responsive-icon-button__label').exists()).toBe(false)
  })

  it('桌面端显示按钮文字', () => {
    const wrapper = mount(ResponsiveIconButton, {
      props: {
        icon: markRaw(Plus),
        label: '添加渠道',
        isMobile: false,
      },
      global: {
        stubs: {
          'el-button': {
            template: '<button class="el-button"><slot /><slot name="icon" /></button>',
          },
          'el-icon': { template: '<i><slot /></i>' },
        },
      },
    })

    expect(wrapper.text()).toContain('添加渠道')
  })

  it.each([
    { mode: '桌面端', isMobile: false, mobileIconOnly: true, expectsLabel: true },
    { mode: '移动端 iconOnly', isMobile: true, mobileIconOnly: true, expectsLabel: false },
  ])(
    '$mode 在 loading 为 true 时省略静态图标，loading 为 false 时渲染静态图标',
    async ({ isMobile, mobileIconOnly, expectsLabel }) => {
      const wrapper = mount(ResponsiveIconButton, {
        props: {
          icon: markRaw(Plus),
          label: '添加渠道',
          isMobile,
          mobileIconOnly,
          loading: true,
        },
        global: {
          plugins: [ElementPlus],
        },
      })

      expect(wrapper.find('.el-icon.is-loading').exists()).toBe(true)
      expect(wrapper.find('.el-icon svg[aria-hidden="true"]').exists()).toBe(false)
      expect(wrapper.findAll('.el-icon')).toHaveLength(1)
      expect(wrapper.findComponent(Plus).exists()).toBe(false)
      expect(wrapper.find('.responsive-icon-button__label').exists()).toBe(expectsLabel)
      expect(wrapper.find('span').exists()).toBe(expectsLabel)
      expect(wrapper.find('.responsive-icon-button--icon-only').exists()).toBe(!expectsLabel)

      await wrapper.setProps({ loading: false })

      expect(wrapper.find('.el-icon.is-loading').exists()).toBe(false)
      expect(wrapper.find('.el-icon svg[aria-hidden="true"]').exists()).toBe(true)
      expect(wrapper.findAll('.el-icon')).toHaveLength(1)
      expect(wrapper.findComponent(Plus).exists()).toBe(true)
      expect(wrapper.find('.responsive-icon-button__label').exists()).toBe(expectsLabel)
      expect(wrapper.find('span').exists()).toBe(expectsLabel)
    },
  )
})
