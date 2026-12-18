// @vitest-environment happy-dom
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { ElMessage } from 'element-plus'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'

import V115AuthorizationChangeDialog from '@/components/cloud-auth/V115AuthorizationChangeDialog.vue'

const V115AppSelectorStub = defineComponent({
  name: 'V115AppSelector',
  props: ['authMode', 'selectedQrApp', 'selectedWebProvider', 'customAppId', 'customAppName'],
  emits: [
    'update:authMode',
    'update:selectedQrApp',
    'update:selectedWebProvider',
    'update:customAppId',
    'update:customAppName',
  ],
  template: '<div data-test="selector" />',
})

const mountDialog = (props: Record<string, unknown> = {}) =>
  mount(V115AuthorizationChangeDialog, {
    props: {
      visible: true,
      account: {
        id: 42,
        name: '原账号',
        user_id: 'old-user',
        source_type: '115',
        auth_source_type: 'built_in_appid',
        auth_provider: 'official_pkce',
        app_id: '100197665',
        app_id_name: 'Q115-STRM',
      },
      ...props,
    },
    global: {
      stubs: {
        V115AppSelector: V115AppSelectorStub,
        ElDialog: {
          name: 'ElDialog',
          props: [
            'modelValue',
            'width',
            'closeOnClickModal',
            'closeOnPressEscape',
            'showClose',
            'beforeClose',
          ],
          emits: ['update:modelValue'],
          template: '<div><slot /><slot name="footer" /></div>',
        },
        ElAlert: { template: '<div><slot name="title" /><slot /></div>' },
        ElForm: { name: 'ElForm', props: ['disabled'], template: '<form><slot /></form>' },
        ElCheckbox: {
          props: ['modelValue'],
          emits: ['update:modelValue'],
          template:
            '<label><input data-test="risk-checkbox" type="checkbox" :checked="modelValue" @change="$emit(\'update:modelValue\', true)" /><slot /></label>',
        },
        ElButton: {
          name: 'ElButton',
          props: ['disabled', 'loading'],
          emits: ['click'],
          template: '<button :disabled="disabled" @click="$emit(\'click\')"><slot /></button>',
        },
      },
    },
  })

enableAutoUnmount(afterEach)
afterEach(() => {
  vi.restoreAllMocks()
})

describe('V115AuthorizationChangeDialog', () => {
  it('显示账号关联风险并在勾选确认后提交目标来源，由父组件在准备成功后关闭', async () => {
    const wrapper = mountDialog()

    expect(wrapper.text()).toContain('账号关联会保留，但云盘用户可能发生变化')
    expect(wrapper.text()).toContain('当前账号 ID：42')
    expect(wrapper.text()).toContain('旧路径或文件 ID 可能不再对应')
    expect(wrapper.text()).toContain('我已确认保留本地账号关联')

    await wrapper.get('[data-test="risk-checkbox"]').setValue(true)
    await wrapper.findAll('button').at(-1)!.trigger('click')

    expect(wrapper.emitted('confirmed')).toEqual([
      [
        {
          auth_source_type: 'built_in_appid',
          auth_provider: 'official_pkce',
          app_id: '100197849',
          app_id_name: 'QMediaSync',
        },
      ],
    ])
    expect(wrapper.getComponent({ name: 'ElDialog' }).props('closeOnClickModal')).toBe(false)
    expect(wrapper.emitted('update:visible')).toBeUndefined()
  })

  it('拦截表单原生 submit 事件并复用确认校验与提交逻辑', async () => {
    const wrapper = mountDialog()

    const form = wrapper.get('form').element
    const unconfirmedSubmit = new Event('submit', { bubbles: true, cancelable: true })
    form.dispatchEvent(unconfirmedSubmit)
    expect(unconfirmedSubmit.defaultPrevented).toBe(true)
    expect(wrapper.emitted('confirmed')).toBeUndefined()
    expect(wrapper.emitted('update:visible')).toBeUndefined()

    await wrapper.get('[data-test="risk-checkbox"]').setValue(true)
    const confirmedSubmit = new Event('submit', { bubbles: true, cancelable: true })
    form.dispatchEvent(confirmedSubmit)
    expect(confirmedSubmit.defaultPrevented).toBe(true)
    expect(wrapper.emitted('confirmed')).toHaveLength(1)
    expect(wrapper.emitted('update:visible')).toBeUndefined()
  })

  it('自定义 APP ID 允许应用名留空，并拦截空的自定义或内置 APP ID', async () => {
    const warningSpy = vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
    const wrapper = mountDialog()
    const selector = wrapper.getComponent(V115AppSelectorStub)
    await wrapper.get('[data-test="risk-checkbox"]').setValue(true)

    // 清空内置 APP ID 应阻止提交
    selector.vm.$emit('update:selectedQrApp', { appId: '', appName: '' })
    await wrapper.findAll('button').at(-1)!.trigger('click')
    expect(warningSpy).toHaveBeenLastCalledWith('请选择 115 开放平台 APP ID')
    expect(wrapper.emitted('confirmed')).toBeUndefined()

    // 切换自定义 APP ID 且未填写 customAppId 应阻止提交
    selector.vm.$emit('update:selectedQrApp', { appId: 'custom', appName: '自定义 APP ID' })
    selector.vm.$emit('update:customAppId', '   ')
    selector.vm.$emit('update:customAppName', '')
    await wrapper.findAll('button').at(-1)!.trigger('click')
    expect(warningSpy).toHaveBeenLastCalledWith('请填写自定义 APP ID')
    expect(wrapper.emitted('confirmed')).toBeUndefined()

    // 填写 customAppId 且 customAppName 留空应允许提交
    selector.vm.$emit('update:customAppId', '100999999')
    await wrapper.findAll('button').at(-1)!.trigger('click')
    expect(wrapper.emitted('confirmed')).toEqual([
      [
        {
          auth_source_type: 'custom_appid',
          auth_provider: 'official_pkce',
          app_id: '100999999',
          app_id_name: '',
          custom_app_name: '',
        },
      ],
    ])
  })

  it('loading 期间锁定表单、关闭按钮、Esc、beforeClose、取消与确认重入', async () => {
    const wrapper = mountDialog({ loading: true })
    const dialog = wrapper.getComponent({ name: 'ElDialog' })
    expect(dialog.props('showClose')).toBe(false)
    expect(dialog.props('closeOnPressEscape')).toBe(false)
    expect(wrapper.getComponent({ name: 'ElForm' }).props('disabled')).toBe(true)

    const doneSpy = vi.fn()
    ;(dialog.props('beforeClose') as (done: () => void) => void)(doneSpy)
    expect(doneSpy).not.toHaveBeenCalled()

    dialog.vm.$emit('update:modelValue', false)
    await wrapper.get('[data-test="risk-checkbox"]').setValue(true)
    const cancelBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '取消')
    const confirmBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '更换授权')
    expect(cancelBtn!.attributes('disabled')).toBeDefined()
    expect(confirmBtn!.attributes('disabled')).toBeDefined()

    // 直接触发组件 click 与表单 submit，绕过原生 button[disabled] 拦截以验证 JS 防重入守卫
    const [cancelBtnComp, confirmBtnComp] = wrapper.findAllComponents({ name: 'ElButton' })
    expect(cancelBtnComp!.props('disabled')).toBe(true)
    expect(confirmBtnComp!.props('disabled')).toBe(true)
    expect(confirmBtnComp!.props('loading')).toBe(true)
    cancelBtnComp!.vm.$emit('click')
    confirmBtnComp!.vm.$emit('click')
    const submitEvent = new Event('submit', { bubbles: true, cancelable: true })
    wrapper.get('form').element.dispatchEvent(submitEvent)
    expect(submitEvent.defaultPrevented).toBe(true)

    expect(wrapper.emitted('update:visible')).toBeUndefined()
    expect(wrapper.emitted('confirmed')).toBeUndefined()
  })
})
