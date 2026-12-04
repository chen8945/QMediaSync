// @vitest-environment happy-dom
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import SettingsDirtyBar from '@/components/common/SettingsDirtyBar.vue'
import SettingsFeedbackAlert, {
  type SettingsFeedback,
} from '@/components/common/SettingsFeedbackAlert.vue'

enableAutoUnmount(afterEach)

describe('SettingsDirtyBar', () => {
  it('未脏时不渲染，产生脏改动时显示主题蓝保存按钮与放弃按钮', async () => {
    const wrapper = mount(SettingsDirtyBar, {
      props: { dirty: false },
    })

    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    await wrapper.setProps({ dirty: true })
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    const buttons = wrapper.findAll('button')
    const discardBtn = buttons.find((button) => button.text() === '放弃更改')!
    const saveBtn = buttons.find((button) => button.text() === '保存设置')!

    expect(saveBtn.classes()).toContain('el-button--primary')
    expect(saveBtn.classes()).not.toContain('el-button--success')

    await discardBtn.trigger('click')
    await saveBtn.trigger('click')
    expect(wrapper.emitted('discard')).toHaveLength(1)
    expect(wrapper.emitted('save')).toHaveLength(1)
  })

  it('saving 或 saveDisabled 为 true 时禁用保存按钮', async () => {
    const wrapper = mount(SettingsDirtyBar, {
      props: { dirty: true, saveDisabled: true },
    })
    const saveBtn = wrapper.findAll('button').find((button) => button.text() === '保存设置')!
    expect(saveBtn.attributes('disabled')).toBeDefined()

    await wrapper.setProps({ saveDisabled: false, saving: true })
    expect(saveBtn.attributes('disabled')).toBeDefined()
    expect(
      wrapper
        .findAll('button')
        .find((button) => button.text() === '放弃更改')!
        .attributes('disabled'),
    ).toBeDefined()
  })
})

describe('SettingsFeedbackAlert', () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
  })

  afterEach(() => {
    vi.clearAllTimers()
    vi.useRealTimers()
    vi.restoreAllMocks()
    document.body.innerHTML = ''
  })

  it('内置视口滚动：新提示越界时滚入视口，关闭 autoReveal 时不滚动', async () => {
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue(
      DOMRect.fromRect({ y: window.innerHeight + 40, width: 400, height: 60 }),
    )
    const scroll = vi.spyOn(HTMLElement.prototype, 'scrollIntoView').mockImplementation(() => {})

    const wrapper = mount(SettingsFeedbackAlert, {
      attachTo: document.body,
      props: { status: null as SettingsFeedback | null },
    })

    await wrapper.setProps({
      status: { title: '保存成功', type: 'success', description: '已保存' },
    })
    await nextTick()
    expect(scroll).toHaveBeenCalledExactlyOnceWith({ block: 'nearest' })

    scroll.mockClear()
    await wrapper.setProps({
      status: { title: '初次读取失败', type: 'error', description: '网络不可用', reveal: false },
    })
    await nextTick()
    expect(scroll).not.toHaveBeenCalled()

    await wrapper.setProps({
      autoReveal: false,
      status: { title: '保存失败', type: 'error', description: '写盘失败' },
    })
    await nextTick()
    expect(scroll).not.toHaveBeenCalled()
  })

  it('autoCloseMs 仅自动关闭 success/info，warning 与 error 保留，卸载自动清理定时器', async () => {
    const onClose = vi.fn()
    const wrapper = mount(SettingsFeedbackAlert, {
      props: {
        status: {
          title: '保存成功',
          type: 'success',
          description: 'ok',
        } as SettingsFeedback | null,
        autoCloseMs: 3000,
        onClose,
      },
    })

    expect(wrapper.get('.el-alert').text()).toContain('保存成功')
    await vi.advanceTimersByTimeAsync(2999)
    expect(onClose).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1)
    expect(onClose).toHaveBeenCalledTimes(1)

    // warning 不自动关闭
    await wrapper.setProps({
      status: { title: '尚未完全生效', type: 'warning', description: '请重试' },
    })
    await vi.advanceTimersByTimeAsync(5000)
    expect(onClose).toHaveBeenCalledTimes(1)

    // error 不自动关闭，同时取消先前定时器
    await wrapper.setProps({
      status: { title: '再次成功', type: 'success', description: 'ok' },
    })
    await wrapper.setProps({
      status: { title: '保存失败', type: 'error', description: '失败原因' },
    })
    expect(wrapper.get('.el-alert').text()).toContain('保存失败')
    await vi.advanceTimersByTimeAsync(5000)
    expect(onClose).toHaveBeenCalledTimes(1)

    // 卸载时清理未到期定时器，不再触发 close
    await wrapper.setProps({
      status: { title: '即将卸载', type: 'info', description: 'info' },
    })
    expect(vi.getTimerCount()).toBe(1)
    wrapper.unmount()
    expect(vi.getTimerCount()).toBe(0)
    await vi.advanceTimersByTimeAsync(5000)
    expect(onClose).toHaveBeenCalledTimes(1)
  })
})
