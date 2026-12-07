// @vitest-environment happy-dom
import { defineComponent, KeepAlive, nextTick, ref } from 'vue'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'

import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'

enableAutoUnmount(afterEach)

const ElPopoverStub = defineComponent({
  name: 'ElPopover',
  props: {
    visible: { type: Boolean, default: false },
    disabled: { type: Boolean, default: false },
    placement: { type: String, default: '' },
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
      :data-placement="placement"
      :data-strategy="popperOptions?.strategy || ''"
      :data-modifiers="JSON.stringify(popperOptions?.modifiers || [])"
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
    vi.unstubAllGlobals()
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

  it('loading 为 true 时同时禁用取消和确认双按钮，按 Escape 与外部关闭均不触发关闭或取消', async () => {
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

    const escapeEvent = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true })
    const stopPropagationSpy = vi.spyOn(escapeEvent, 'stopPropagation')
    window.dispatchEvent(escapeEvent)
    await nextTick()
    expect(stopPropagationSpy).toHaveBeenCalledTimes(1)
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(true)
    expect(wrapper.emitted('cancel')).toBeUndefined()

    // 再次点击触发器或 el-popover 派发 update:visible(false) 在 loading 期间不能关闭气泡
    await wrapper.get('.el-popover-stub__reference').trigger('click')
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(true)
    expect(wrapper.get('.el-popover-stub').attributes('data-visible')).toBe('true')

    wrapper.findComponent(ElPopoverStub).vm.$emit('update:visible', false)
    await nextTick()
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(true)
    expect(wrapper.get('.el-popover-stub').attributes('data-visible')).toBe('true')

    await confirmButton!.trigger('click')
    expect(wrapper.emitted('confirm')).toBeUndefined()
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(true)

    // loading 结束后恢复可关闭
    await wrapper.setProps({ loading: false })
    await wrapper.get('.el-popover-stub__reference').trigger('click')
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(false)
    expect(wrapper.get('.el-popover-stub').attributes('data-visible')).toBe('false')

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

  it('随视口宽度在桌面与移动端间动态重映射 left/right 定位为 top-end，并透传 preventOverflow/flip 修饰器', async () => {
    vi.stubGlobal('innerWidth', 1280)
    try {
      const wrapper = mount(InlineConfirmPopover, {
        props: { title: '响应式确认', placement: 'left' },
        slots: { reference: '<button type="button">删除</button>' },
        global: { stubs: createStubs() },
      })
      const popper = wrapper.get('.el-popover-stub')
      expect(popper.attributes('data-placement')).toBe('left')
      expect(JSON.parse(popper.attributes('data-modifiers') ?? '[]')).toEqual([
        { name: 'preventOverflow', options: { padding: 12 } },
        { name: 'flip', options: { padding: 12 } },
      ])

      vi.stubGlobal('innerWidth', 375)
      window.dispatchEvent(new Event('resize'))
      await nextTick()
      expect(popper.attributes('data-placement')).toBe('top-end')

      await wrapper.setProps({ placement: 'right' })
      expect(popper.attributes('data-placement')).toBe('top-end')

      await wrapper.setProps({ placement: 'top' })
      expect(popper.attributes('data-placement')).toBe('top')

      await wrapper.setProps({ placement: 'left' })
      vi.stubGlobal('innerWidth', 1280)
      window.dispatchEvent(new Event('resize'))
      await nextTick()
      expect(popper.attributes('data-placement')).toBe('left')
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('打开气泡时聚焦取消按钮，通过取消、Escape 与外部关闭时恢复焦点到触发按钮', async () => {
    const wrapper = mount(InlineConfirmPopover, {
      attachTo: document.body,
      props: {
        title: '确认删除？',
      },
      slots: {
        reference: '<button type="button" data-test="trigger">触发</button>',
      },
      global: { stubs: createStubs() },
    })

    const trigger = wrapper.get('[data-test="trigger"]').element as HTMLButtonElement
    trigger.focus()
    expect(document.activeElement).toBe(trigger)

    await wrapper.get('.el-popover-stub__reference').trigger('click')
    await flushPromises()
    const cancelBtn = wrapper.findAll('.qms-inline-confirm__actions button')[0]!.element
    expect(document.activeElement).toBe(cancelBtn)

    await wrapper.findAll('.qms-inline-confirm__actions button')[0]!.trigger('click')
    await flushPromises()
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(false)
    expect(document.activeElement).toBe(trigger)

    await wrapper.get('.el-popover-stub__reference').trigger('click')
    await flushPromises()
    expect(document.activeElement).toBe(
      wrapper.findAll('.qms-inline-confirm__actions button')[0]!.element,
    )

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', cancelable: true }))
    await flushPromises()
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(false)
    expect(document.activeElement).toBe(trigger)

    await wrapper.get('.el-popover-stub__reference').trigger('click')
    await flushPromises()
    wrapper.findComponent(ElPopoverStub).vm.$emit('update:visible', false)
    await flushPromises()
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(false)
    expect(document.activeElement).toBe(trigger)
  })

  it('loading 态打开时聚焦提示框容器；确认、外部转移焦点或卸载时不抢回触发按钮焦点', async () => {
    const loadingWrapper = mount(InlineConfirmPopover, {
      attachTo: document.body,
      props: {
        title: '处理中确认',
        loading: true,
      },
      slots: {
        reference: '<button type="button" data-test="loading-trigger">打开</button>',
      },
      global: { stubs: createStubs() },
    })

    const loadingTrigger = loadingWrapper.get('[data-test="loading-trigger"]')
      .element as HTMLButtonElement
    loadingTrigger.focus()
    await loadingWrapper.get('.el-popover-stub__reference').trigger('click')
    await flushPromises()
    expect(document.activeElement).toBe(loadingWrapper.get('.qms-inline-confirm').element)
    loadingWrapper.unmount()

    let focusNextOnConfirm = false
    const Host = defineComponent({
      components: { InlineConfirmPopover },
      setup() {
        const nextRef = ref<HTMLButtonElement | null>(null)
        const handleConfirm = () => {
          if (focusNextOnConfirm) {
            nextRef.value?.focus()
          }
        }
        return { nextRef, handleConfirm }
      },
      template: `
        <div>
          <InlineConfirmPopover title="确认清空？" @confirm="handleConfirm">
            <template #reference>
              <button type="button" data-test="trigger">触发</button>
            </template>
          </InlineConfirmPopover>
          <button ref="nextRef" type="button" data-test="next">后续元素</button>
        </div>
      `,
    })

    const wrapper = mount(Host, {
      attachTo: document.body,
      global: { stubs: createStubs() },
    })
    const trigger = wrapper.get('[data-test="trigger"]').element as HTMLButtonElement
    const nextBtn = wrapper.get('[data-test="next"]').element as HTMLButtonElement

    // 确认后不回抢焦点到触发按钮
    trigger.focus()
    await wrapper.get('.el-popover-stub__reference').trigger('click')
    await flushPromises()
    await wrapper.findAll('.qms-inline-confirm__actions button')[1]!.trigger('click')
    await flushPromises()
    expect(document.activeElement).not.toBe(trigger)

    // confirm 处理器显式移动焦点时，关闭气泡不会覆盖新焦点
    focusNextOnConfirm = true
    trigger.focus()
    await wrapper.get('.el-popover-stub__reference').trigger('click')
    await flushPromises()
    await wrapper.findAll('.qms-inline-confirm__actions button')[1]!.trigger('click')
    await flushPromises()
    expect(document.activeElement).toBe(nextBtn)

    // 气泡展开期间焦点移到外部元素后关闭，不从外部元素抢回焦点
    focusNextOnConfirm = false
    trigger.focus()
    await wrapper.get('.el-popover-stub__reference').trigger('click')
    await flushPromises()
    nextBtn.focus()
    wrapper.findComponent(ElPopoverStub).vm.$emit('update:visible', false)
    await flushPromises()
    expect(document.activeElement).toBe(nextBtn)

    // 打开态卸载与关闭后尚未完成 nextTick 时卸载，均不回抢仍连接在文档中的外部前置焦点
    const externalFocus = document.createElement('button')
    externalFocus.type = 'button'
    externalFocus.textContent = '外部前置焦点'
    document.body.appendChild(externalFocus)
    const externalFocusSpy = vi.spyOn(externalFocus, 'focus')
    try {
      // 1) 打开状态下直接卸载不触发焦点恢复
      externalFocus.focus()
      externalFocusSpy.mockClear()
      await wrapper.get('.el-popover-stub__reference').trigger('click')
      await flushPromises()
      expect(document.activeElement).toBe(
        wrapper.findAll('.qms-inline-confirm__actions button')[0]!.element,
      )
      wrapper.unmount()
      await flushPromises()
      expect(externalFocus.isConnected).toBe(true)
      expect(externalFocusSpy).not.toHaveBeenCalled()
      expect(document.activeElement).not.toBe(externalFocus)

      // 2) 关闭调度焦点恢复后、在 restorePreviousFocus 内部 nextTick 完成前卸载，同样不回抢焦点
      const wrapper2 = mount(Host, {
        attachTo: document.body,
        global: { stubs: createStubs() },
      })
      externalFocus.focus()
      externalFocusSpy.mockClear()
      await wrapper2.get('.el-popover-stub__reference').trigger('click')
      await flushPromises()
      expect(document.activeElement).toBe(
        wrapper2.findAll('.qms-inline-confirm__actions button')[0]!.element,
      )
      wrapper2.findComponent(ElPopoverStub).vm.$emit('update:visible', false)
      await nextTick()
      expect(externalFocusSpy).not.toHaveBeenCalled()
      wrapper2.unmount()
      await flushPromises()
      expect(externalFocus.isConnected).toBe(true)
      expect(externalFocusSpy).not.toHaveBeenCalled()
      expect(document.activeElement).not.toBe(externalFocus)
    } finally {
      externalFocusSpy.mockRestore()
      externalFocus.remove()
    }
  })
})
