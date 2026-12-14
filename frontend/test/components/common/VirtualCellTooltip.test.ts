// @vitest-environment happy-dom
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { afterEach, describe, expect, it } from 'vitest'

import VirtualCellTooltip from '@/components/common/VirtualCellTooltip.vue'

enableAutoUnmount(afterEach)

const ElTooltipCaptureStub = defineComponent({
  name: 'ElTooltip',
  props: {
    visible: { type: Boolean, default: false },
    virtualRef: { type: Object, default: undefined },
    virtualTriggering: { type: Boolean, default: false },
    persistent: { type: Boolean, default: true },
    enterable: { type: Boolean, default: true },
    content: { type: String, default: '' },
    placement: { type: String, default: '' },
    popperClass: { type: String, default: '' },
    popperOptions: { type: Object, default: undefined },
    appendTo: { type: [String, Object], default: undefined },
  },
  template: '<div class="el-tooltip-stub"><slot name="content" /></div>',
})

describe('VirtualCellTooltip', () => {
  it('封装单例虚拟触发 Tooltip 并固定透传 fixed 策略与 qms-contained-tooltip', () => {
    const trigger = document.createElement('span')
    const wrapper = mount(VirtualCellTooltip, {
      props: {
        visible: true,
        virtualRef: trigger,
        content: '/media/movies/example.mkv',
        popperClass: 'custom-tip',
      },
      global: {
        stubs: {
          ElTooltip: ElTooltipCaptureStub,
        },
      },
    })

    const tooltip = wrapper.getComponent(ElTooltipCaptureStub)
    expect(tooltip.props('visible')).toBe(true)
    expect(tooltip.props('virtualRef')).toBe(trigger)
    expect(tooltip.props('virtualTriggering')).toBe(true)
    expect(tooltip.props('persistent')).toBe(false)
    expect(tooltip.props('enterable')).toBe(false)
    expect(tooltip.props('content')).toBe('/media/movies/example.mkv')
    expect(tooltip.props('placement')).toBe('top')
    expect(tooltip.props('popperClass')).toBe('qms-contained-tooltip custom-tip')
    expect(tooltip.props('popperOptions')).toMatchObject({
      strategy: 'fixed',
    })
  })
})
