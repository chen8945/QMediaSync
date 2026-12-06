// @vitest-environment happy-dom
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'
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
  afterEach(() => {
    vi.restoreAllMocks()
    document.body.innerHTML = ''
  })

  it('内联提示不再触发 scrollIntoView 滚动', async () => {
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
    expect(scroll).not.toHaveBeenCalled()

    await wrapper.setProps({
      status: { title: '保存失败', type: 'error', description: '写盘失败' },
    })
    await nextTick()
    expect(scroll).not.toHaveBeenCalled()
  })
})
