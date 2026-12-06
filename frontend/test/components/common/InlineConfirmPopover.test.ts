// @vitest-environment happy-dom
import { defineComponent, KeepAlive, nextTick, ref } from 'vue'
import { mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'

import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'

const ElPopoverStub = defineComponent({
  name: 'ElPopover',
  props: {
    visible: { type: Boolean, default: false },
    disabled: { type: Boolean, default: false },
    popperOptions: { type: Object, default: () => ({}) },
  },
  emits: ['update:visible'],
  setup(props, { emit }) {
    const toggle = () => {
      if (props.disabled) return
      emit('update:visible', !props.visible)
    }
    return { toggle }
  },
  template: `
    <div
      class="el-popover-stub"
      :data-visible="String(visible)"
      :data-strategy="popperOptions?.strategy || ''"
    >
      <div class="el-popover-stub__reference" @click="toggle">
        <slot name="reference" />
      </div>
      <div v-if="visible" class="el-popover-stub__content">
        <slot />
      </div>
    </div>
  `,
})

const ElButtonStub = defineComponent({
  name: 'ElButton',
  props: {
    disabled: { type: Boolean, default: false },
    loading: { type: Boolean, default: false },
    type: { type: String, default: '' },
    size: { type: String, default: '' },
  },
  emits: ['click'],
  template: `
    <button
      type="button"
      :disabled="disabled"
      :data-loading="String(loading)"
      :data-type="type"
      @click="$emit('click', $event)"
    >
      <slot />
    </button>
  `,
})

const createStubs = () => ({
  ElPopover: ElPopoverStub,
  ElButton: ElButtonStub,
})

describe('InlineConfirmPopover', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('向 el-popover 透传 strategy: fixed，点击确认和取消触发对应事件并关闭气泡', async () => {
    const wrapper = mount(InlineConfirmPopover, {
      props: {
        title: '确认清空队列？',
        description: '此操作仅清理已完成记录',
        confirmText: '清空',
        cancelText: '返回',
      },
      slots: {
        reference: '<button type="button" data-test="trigger">打开</button>',
      },
      global: { stubs: createStubs() },
    })

    expect(wrapper.get('.el-popover-stub').attributes('data-strategy')).toBe('fixed')
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(false)

    await wrapper.get('.el-popover-stub__reference').trigger('click')
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(true)
    expect(wrapper.text()).toContain('确认清空队列？')
    expect(wrapper.text()).toContain('此操作仅清理已完成记录')

    const buttons = wrapper.findAll('.qms-inline-confirm__actions button')
    expect(buttons).toHaveLength(2)
    await buttons[0]!.trigger('click')
    expect(wrapper.emitted('cancel')).toHaveLength(1)
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(false)

    await wrapper.get('.el-popover-stub__reference').trigger('click')
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(true)
    await wrapper.findAll('.qms-inline-confirm__actions button')[1]!.trigger('click')
    expect(wrapper.emitted('confirm')).toHaveLength(1)
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(false)

    wrapper.unmount()
  })

  it('disabled 动态变为 true 时自动关闭已打开的气泡并解绑键盘监听', async () => {
    const wrapper = mount(InlineConfirmPopover, {
      props: {
        title: '确认停止任务？',
        disabled: false,
      },
      slots: {
        reference: '<button type="button">停止</button>',
      },
      global: { stubs: createStubs() },
    })

    await wrapper.get('.el-popover-stub__reference').trigger('click')
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(true)

    await wrapper.setProps({ disabled: true })
    await nextTick()
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(false)

    const escapeEvent = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true })
    const stopPropagationSpy = vi.spyOn(escapeEvent, 'stopPropagation')
    window.dispatchEvent(escapeEvent)
    expect(stopPropagationSpy).not.toHaveBeenCalled()
    expect(wrapper.emitted('cancel')).toBeUndefined()

    wrapper.unmount()
  })

  it('loading 为 true 时同时禁用取消和确认双按钮', async () => {
    const wrapper = mount(InlineConfirmPopover, {
      props: {
        title: '确认删除所选记录？',
        loading: true,
      },
      slots: {
        reference: '<button type="button">删除</button>',
      },
      global: { stubs: createStubs() },
    })

    await wrapper.get('.el-popover-stub__reference').trigger('click')
    const [cancelButton, confirmButton] = wrapper.findAll('.qms-inline-confirm__actions button')

    expect(cancelButton?.attributes('disabled')).toBeDefined()
    expect(confirmButton?.attributes('disabled')).toBeDefined()
    expect(confirmButton?.attributes('data-loading')).toBe('true')

    wrapper.unmount()
  })

  it('展开状态下按 Escape 调用 stopPropagation、关闭气泡并触发 cancel', async () => {
    const wrapper = mount(InlineConfirmPopover, {
      props: {
        title: '确认重试失败任务？',
      },
      slots: {
        reference: '<button type="button">重试</button>',
      },
      global: { stubs: createStubs() },
    })

    await wrapper.get('.el-popover-stub__reference').trigger('click')
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(true)

    const escapeEvent = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true })
    const stopPropagationSpy = vi.spyOn(escapeEvent, 'stopPropagation')
    window.dispatchEvent(escapeEvent)
    await nextTick()

    expect(stopPropagationSpy).toHaveBeenCalledTimes(1)
    expect(wrapper.emitted('cancel')).toHaveLength(1)
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(false)

    // 关闭后再次按 Escape 不再拦截事件
    const secondEscape = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true })
    const secondStopSpy = vi.spyOn(secondEscape, 'stopPropagation')
    window.dispatchEvent(secondEscape)
    expect(secondStopSpy).not.toHaveBeenCalled()
    expect(wrapper.emitted('cancel')).toHaveLength(1)

    wrapper.unmount()
  })

  it('KeepAlive 停用（onDeactivated）时关闭气泡并解绑全局 Escape 监听', async () => {
    const onCancel = vi.fn()

    const PopoverPage = defineComponent({
      name: 'PopoverPage',
      components: { InlineConfirmPopover },
      setup() {
        return { onCancel }
      },
      template: `
        <InlineConfirmPopover title="确认清空？" @cancel="onCancel">
          <template #reference>
            <button type="button">清空</button>
          </template>
        </InlineConfirmPopover>
      `,
    })

    const OtherPage = defineComponent({
      name: 'OtherPage',
      template: '<div class="other-page">其他页面</div>',
    })

    const Host = defineComponent({
      components: { KeepAlive, PopoverPage, OtherPage },
      setup() {
        const active = ref<'popover' | 'other'>('popover')
        return { active }
      },
      template: `
        <KeepAlive>
          <PopoverPage v-if="active === 'popover'" />
          <OtherPage v-else />
        </KeepAlive>
      `,
    })

    const wrapper = mount(Host, {
      global: { stubs: createStubs() },
    })

    await wrapper.get('.el-popover-stub__reference').trigger('click')
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(true)

    // 切走路由触发 KeepAlive 停用
    ;(wrapper.vm as unknown as { active: 'popover' | 'other' }).active = 'other'
    await nextTick()
    expect(wrapper.find('.other-page').exists()).toBe(true)

    // 停用后全局 Escape 不再被拦截
    const escapeWhileDeactivated = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true })
    const stopSpy = vi.spyOn(escapeWhileDeactivated, 'stopPropagation')
    window.dispatchEvent(escapeWhileDeactivated)
    expect(stopSpy).not.toHaveBeenCalled()
    expect(onCancel).not.toHaveBeenCalled()

    // 重新激活后气泡保持关闭状态，不残留幽灵弹窗
    ;(wrapper.vm as unknown as { active: 'popover' | 'other' }).active = 'popover'
    await nextTick()
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(false)
    expect(wrapper.get('.el-popover-stub').attributes('data-visible')).toBe('false')

    wrapper.unmount()
  })

  it('组件卸载（onUnmounted）时解绑全局 Escape 监听', async () => {
    const onCancel = vi.fn()
    const wrapper = mount(InlineConfirmPopover, {
      props: {
        title: '确认撤销设备？',
        onCancel,
      },
      slots: {
        reference: '<button type="button">撤销</button>',
      },
      global: { stubs: createStubs() },
    })

    await wrapper.get('.el-popover-stub__reference').trigger('click')
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(true)

    wrapper.unmount()

    const escapeEvent = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true })
    const stopPropagationSpy = vi.spyOn(escapeEvent, 'stopPropagation')
    window.dispatchEvent(escapeEvent)

    expect(stopPropagationSpy).not.toHaveBeenCalled()
    expect(onCancel).not.toHaveBeenCalled()
  })

  it('在捕获阶段拦截 Escape，优先阻断 document 冒泡监听（如嵌套弹窗）并在关闭后解绑', async () => {
    const documentEscapeHandler = vi.fn()
    document.addEventListener('keydown', documentEscapeHandler)

    const wrapper = mount(InlineConfirmPopover, {
      attachTo: document.body,
      props: {
        title: '确认清空规则？',
      },
      slots: {
        reference: '<button type="button">清空</button>',
      },
      global: { stubs: createStubs() },
    })

    try {
      await wrapper.get('.el-popover-stub__reference').trigger('click')
      expect(wrapper.find('.qms-inline-confirm').exists()).toBe(true)

      document.body.dispatchEvent(
        new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }),
      )
      await nextTick()

      expect(wrapper.find('.qms-inline-confirm').exists()).toBe(false)
      expect(wrapper.emitted('cancel')).toHaveLength(1)
      expect(documentEscapeHandler).not.toHaveBeenCalled()

      // 关闭后已按 capture=true 解绑，后续 Escape 正常到达 document 冒泡监听
      document.body.dispatchEvent(
        new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }),
      )
      expect(documentEscapeHandler).toHaveBeenCalledTimes(1)
    } finally {
      document.removeEventListener('keydown', documentEscapeHandler)
      wrapper.unmount()
    }
  })
})
