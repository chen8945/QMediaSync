// @vitest-environment happy-dom
import axios, { CanceledError } from 'axios'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import {
  ElButton,
  ElDialog,
  ElEmpty,
  ElForm,
  ElMessage,
  ElMessageBox,
  ElSwitch,
  ElTable,
} from 'element-plus'
import { defineComponent, h } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import ResponsiveIconButton from '@/components/common/ResponsiveIconButton.vue'
import AppNotificationChannels from '@/views/settings/AppNotificationChannels.vue'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import type { ChannelType, NotificationConfig } from '@/utils/notificationUtils'
import { formatDateTime } from '@/utils/timeUtils'
import { createDeferred } from '../support/deferred'

const success = (data: unknown = null, warnings?: string[], message = '') => ({
  status: 200,
  data: { status: 200, message, data, ...(warnings === undefined ? {} : { warnings }) },
})
const failure = (message = '通知渠道操作失败，请稍后重试', status = 500, error_code?: string) => ({
  status,
  data: {
    status: status,
    message,
    data: null,
    error_code: error_code ?? 'TEST_REQUEST_FAILED',
    instance: '/request-errors/ComponentTestFailure0001',
  },
})
const initialConfig: NotificationConfig = {
  bot_token: 'stored-token',
  chat_id: '123',
  nickname: '昵称',
  device_key: '设备',
  sc_key: 'SCKEY',
  endpoint: 'https://notify.example',
  server_url: 'https://bark.example',
  method: 'POST',
  format: 'json',
  template: '{{content}}',
  headers: {},
}
const createHTTP = (type: ChannelType = 'telegram') => {
  const channel = {
    id: 7,
    channel_type: type,
    channel_name: '通知渠道',
    is_enabled: true,
    created_at: 1,
    updated_at: 1,
  }
  const reply = vi.fn(async () => success())
  const read = vi.fn(async (url: string) => {
    if (url.endsWith('/channels')) return success([channel])
    if (url.endsWith('/rules'))
      return success([{ id: 5, channel_id: 7, event_type: 'sync_finish', is_enabled: true }])
    return success({ channel, config: initialConfig })
  })
  const adapter = vi.fn(async (config) => ({
    config,
    statusText: '',
    headers: {},
    ...(config.method === 'get' ? await read(config.url) : await reply()),
  }))
  return { http: axios.create({ adapter }), adapter, reply, read }
}
const popoverStub = defineComponent({
  name: 'ElPopover',
  inheritAttrs: false,
  props: {
    visible: { type: Boolean, default: false },
    disabled: { type: Boolean, default: false },
  },
  emits: ['update:visible'],
  setup: (props, { slots, emit }) => {
    return () =>
      h('span', { class: 'el-popover-stub' }, [
        h(
          'span',
          {
            class: 'el-popover-stub__reference',
            onClick: () => {
              if (!props.disabled) emit('update:visible', !props.visible)
            },
          },
          slots.reference?.(),
        ),
        props.visible ? h('div', { class: 'el-popover-stub__content' }, slots.default?.()) : null,
      ])
  },
})

const tooltipStub = defineComponent({
  name: 'ElTooltip',
  inheritAttrs: false,
  setup:
    (_, { slots }) =>
    () =>
      slots.default?.(),
})

const mountPage = async (transport = createHTTP()) => {
  const wrapper = mount(AppNotificationChannels, {
    attachTo: document.body,
    global: {
      provide: { [httpKey]: transport.http },
      stubs: {
        PageHeader: { template: '<header><slot name="actions"/></header>' },
        ElPopover: popoverStub,
        ElTooltip: tooltipStub,
        teleport: true,
        ElSelect: {
          props: ['modelValue'],
          emits: ['update:modelValue'],
          template:
            '<select :value="modelValue" @change="$emit(\'update:modelValue\', $event.target.value)"><slot /></select>',
        },
        ElOption: {
          props: ['value', 'label'],
          template: '<option :value="value">{{ label }}</option>',
        },
      },
    },
  })
  await flushPromises()
  return wrapper
}
const click = async (wrapper: VueWrapper, label: string) => {
  const button = wrapper
    .findAll('button')
    .find((item) => item.text() === label || item.attributes('aria-label') === label)
  expect(button, label).toBeDefined()
  await button!.trigger('click')
  await flushPromises()
}
const confirmDelete = async (wrapper: VueWrapper) => {
  await click(wrapper, '删除渠道')
  const confirm = wrapper
    .get('.qms-inline-confirm')
    .findAll('button')
    .find((item) => item.text() === '删除')
  expect(confirm, '删除').toBeDefined()
  await confirm!.trigger('click')
  await flushPromises()
}
const dialog = (wrapper: VueWrapper, title: string) =>
  wrapper.findAllComponents(ElDialog).find((item) => item.props('title') === title)!
const field = (wrapper: VueWrapper, label: string) => {
  const item = wrapper
    .findAll('.el-form-item')
    .find(
      (item) =>
        item.find('.el-form-item__label').exists() &&
        item.find('.el-form-item__label').text().trim() === label,
    )
  expect(item, label).toBeDefined()
  return item!.get('input,textarea')
}
const createForm = async (wrapper: VueWrapper, type: ChannelType = 'telegram') => {
  await click(wrapper, '添加渠道')
  const form = dialog(wrapper, '添加通知渠道')
  await form.get(`.channel-type-card.type-${type}`).trigger('click')
  await field(form, '渠道名称').setValue('保留渠道名称')
  return form
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessageBox, 'confirm')
  vi.spyOn(console, 'error').mockImplementation(() => undefined)
})
afterEach(() => vi.restoreAllMocks())

describe('通知渠道失败反馈', () => {
  it('创建已提交但应用失败时关闭表单并显示警告，列表刷新失败单独报告', async () => {
    const transport = createHTTP()
    const wrapper = await mountPage(transport)
    const form = await createForm(wrapper)
    await field(form, 'Bot Token').setValue('private-token')
    await field(form, 'Chat ID').setValue('456')
    const warning = '通知渠道已保存，但应用失败，请重新保存'
    transport.reply.mockResolvedValueOnce(success({ id: 8 }, [warning]))
    transport.read.mockResolvedValueOnce(failure())
    await click(form, '创建')
    expect(form.props('modelValue')).toBe(false)
    expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(warning)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('通知渠道操作失败，请稍后重试')
    expect(wrapper.get('.channel-name').text()).toBe('通知渠道')
  })

  it.each(['渠道', '规则'])('%s开关已保存但应用失败不回滚，只显示应用警告', async (target) => {
    const transport = createHTTP()
    const wrapper = await mountPage(transport)
    const warning = '通知设置已保存，但应用失败，请重新保存'
    transport.reply.mockResolvedValueOnce(success(null, [warning]))
    if (target === '规则') await click(wrapper, '通知规则')
    const control =
      target === '规则'
        ? dialog(wrapper, '通知渠道 - 通知规则').get('.el-switch')
        : wrapper.get('.channel-card-header .el-switch')
    await control.trigger('click')
    await flushPromises()
    expect(control.classes()).not.toContain('is-checked')
    expect(JSON.parse(transport.adapter.mock.calls.at(-1)![0].data)).toMatchObject({
      channel_id: 7,
      is_enabled: false,
    })
    expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(warning)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it.each([
    [failure('创建通知渠道失败：名称重复'), '创建通知渠道失败：名称重复'],
    [failure('bot_token：不能为空', 400), '请填写 Bot Token'],
    [failure('private', 403, 'REQUEST_ORIGIN_INVALID'), '访问地址校验失败'],
    [failure('CSRF 校验失败', 403, 'CSRF_TOKEN_INVALID'), '请求安全校验失败'],
  ])('创建失败保留输入，不关闭或刷新：%s', async (reply, message) => {
    const transport = createHTTP()
    transport.reply.mockResolvedValue(reply)
    const wrapper = await mountPage(transport)
    const form = await createForm(wrapper)
    await field(form, 'Bot Token').setValue('private-token')
    await field(form, 'Chat ID').setValue('456')
    await click(form, '创建')
    expect(form.props('modelValue')).toBe(true)
    expect((field(form, 'Bot Token').element as HTMLInputElement).value).toBe('private-token')
    expect((field(form, '渠道名称').element as HTMLInputElement).value).toBe('保留渠道名称')
    expect(transport.read).toHaveBeenCalledTimes(1)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(expect.stringContaining(message))
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('private')
  })

  it.each(['cancel', 'handled'])('创建请求 %s 时保留表单并静默', async (kind) => {
    const error =
      kind === 'cancel'
        ? new CanceledError()
        : new HttpResponseError({
            status: 401,
            data: {
              status: 401,
              data: null,
              message: '请求处理失败',
              instance: '/request-errors/ComponentTestFailure0001',
              error_code: 'TEST_REQUEST_FAILED',
            },
          })
    if (kind === 'handled') markAuthInvalidationHandled(error)
    const transport = createHTTP()
    transport.reply.mockRejectedValue(error)
    const wrapper = await mountPage(transport)
    const form = await createForm(wrapper)
    await field(form, 'Bot Token').setValue('private-token')
    await field(form, 'Chat ID').setValue('456')
    await click(form, '创建')
    expect(form.props('modelValue')).toBe(true)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('编辑失败保留输入和配置，不执行列表刷新', async () => {
    const transport = createHTTP()
    transport.reply.mockResolvedValue(failure())
    const wrapper = await mountPage(transport)
    await click(wrapper, '编辑渠道')
    const form = dialog(wrapper, '编辑渠道 - 通知渠道')
    await field(form, 'Bot Token').setValue('changed-private')
    await click(form, '保存')
    expect(form.props('modelValue')).toBe(true)
    expect((field(form, 'Bot Token').element as HTMLInputElement).value).toBe('changed-private')
    expect(transport.read).toHaveBeenCalledTimes(2)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('通知渠道操作失败，请稍后重试')
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('切换渠道失败恢复旧开关状态，不提示成功', async () => {
    const transport = createHTTP()
    transport.reply.mockResolvedValue(failure())
    const wrapper = await mountPage(transport)
    await wrapper.get('.channel-card-header .el-switch').trigger('click')
    await flushPromises()
    expect(JSON.parse(transport.adapter.mock.calls.at(-1)![0].data)).toEqual({
      channel_id: 7,
      is_enabled: false,
    })
    expect(wrapper.get('.channel-card-header .el-switch').classes()).toContain('is-checked')
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('通知渠道操作失败，请稍后重试')
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('规则保存失败恢复旧开关状态，保留事件和渠道 ID', async () => {
    const transport = createHTTP()
    transport.reply.mockResolvedValue(failure())
    const wrapper = await mountPage(transport)
    await click(wrapper, '通知规则')
    const form = dialog(wrapper, '通知渠道 - 通知规则')
    await form.get('.el-switch').trigger('click')
    await flushPromises()
    expect(transport.adapter.mock.calls.at(-1)![0].url).toBe('/api/setting/notification/rules')
    expect(JSON.parse(transport.adapter.mock.calls.at(-1)![0].data)).toEqual({
      channel_id: 7,
      event_type: 'sync_finish',
      is_enabled: false,
    })
    expect(form.get('.el-switch').classes()).toContain('is-checked')
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('通知渠道操作失败，请稍后重试')
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('切换渠道后上一渠道的规则和晚到响应不能被当前窗口修改', async () => {
    const transport = createHTTP()
    const channel = (id: number, channel_name: string) => ({
      id,
      channel_type: 'telegram',
      channel_name,
      is_enabled: true,
      created_at: 1,
      updated_at: 1,
    })
    const rules = (channel_id: number) =>
      success([{ id: channel_id, channel_id, event_type: 'sync_finish', is_enabled: true }])
    transport.read.mockResolvedValueOnce(success([channel(7, '渠道 A'), channel(8, '渠道 B')]))
    const wrapper = await mountPage(transport)
    const openRules = async (index: number) => {
      await wrapper
        .findAll('button')
        .filter((item) => item.attributes('aria-label') === '通知规则')
        [index]!.trigger('click')
      await flushPromises()
    }
    const late = createDeferred<ReturnType<typeof rules>>()
    transport.read.mockReturnValueOnce(late.promise)
    await openRules(0)
    await click(dialog(wrapper, '渠道 A - 通知规则'), '关闭')
    transport.read.mockResolvedValueOnce(rules(8))
    await openRules(1)
    late.resolve(rules(7))
    await flushPromises()
    const form = dialog(wrapper, '渠道 B - 通知规则')
    await form.get('.el-switch').trigger('click')
    await flushPromises()
    expect(JSON.parse(transport.adapter.mock.calls.at(-1)![0].data)).toEqual({
      channel_id: 8,
      event_type: 'sync_finish',
      is_enabled: false,
    })
    await click(form, '关闭')
    transport.read.mockResolvedValueOnce(failure())
    await openRules(0)
    expect(dialog(wrapper, '渠道 A - 通知规则').find('.el-switch').exists()).toBe(false)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('通知渠道操作失败，请稍后重试')
  })

  it.each(['success', 'failure'])(
    '关闭后重开同一渠道时旧规则 %s 不结束新加载或修改当前窗口',
    async (outcome) => {
      const transport = createHTTP()
      const wrapper = await mountPage(transport)
      const old = createDeferred<ReturnType<typeof success>>()
      const current = createDeferred<ReturnType<typeof success>>()
      transport.read.mockReturnValueOnce(old.promise).mockReturnValueOnce(current.promise)
      await click(wrapper, '通知规则')
      await click(dialog(wrapper, '通知渠道 - 通知规则'), '关闭')
      await click(wrapper, '通知规则')
      old.resolve(
        outcome === 'success'
          ? success([{ id: 1, channel_id: 7, event_type: 'sync_finish', is_enabled: true }])
          : failure(),
      )
      await flushPromises()
      const form = dialog(wrapper, '通知渠道 - 通知规则')
      expect(form.find('.el-switch').exists()).toBe(false)
      expect(form.find('.el-loading-mask').exists()).toBe(true)
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
      current.resolve(
        success([{ id: 2, channel_id: 7, event_type: 'sync_finish', is_enabled: false }]),
      )
      await flushPromises()
      expect(form.find('.el-switch').exists()).toBe(true)
      expect(form.get('.el-switch').classes()).not.toContain('is-checked')
    },
  )

  it('卸载后旧规则请求失败不再提示', async () => {
    const transport = createHTTP()
    const wrapper = await mountPage(transport)
    const pending = createDeferred<ReturnType<typeof success>>()
    transport.read.mockReturnValueOnce(pending.promise)
    await click(wrapper, '通知规则')
    wrapper.unmount()
    pending.resolve(failure())
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it.each([
    [
      failure('发送通知测试消息失败，请检查渠道配置或查看服务日志'),
      '发送通知测试消息失败，请检查渠道配置或查看服务日志',
    ],
    [failure('private', 403, 'REQUEST_ORIGIN_INVALID'), '访问地址校验失败'],
  ])('测试失败只提示一次安全原因：%s', async (reply, message) => {
    const transport = createHTTP()
    transport.reply.mockResolvedValue(reply)
    const wrapper = await mountPage(transport)
    await click(wrapper, '测试')
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(expect.stringContaining(message))
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('private')
  })

  it('删除业务失败不移除渠道也不刷新列表', async () => {
    const transport = createHTTP()
    transport.reply.mockResolvedValue(failure())
    const wrapper = await mountPage(transport)
    await confirmDelete(wrapper)
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    expect(wrapper.get('.channel-name').text()).toBe('通知渠道')
    expect(transport.read).toHaveBeenCalledTimes(1)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('通知渠道操作失败，请稍后重试')
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it.each(['button', 'escape'] as const)(
    '删除渠道使用就地气泡确认，通过 %s 取消不发送删除请求或提示',
    async (mode) => {
      const transport = createHTTP()
      const wrapper = await mountPage(transport)
      await click(wrapper, '删除渠道')
      expect(wrapper.find('.qms-inline-confirm').exists()).toBe(true)
      if (mode === 'button') {
        const cancel = wrapper
          .get('.qms-inline-confirm')
          .findAll('button')
          .find((item) => item.text() === '取消')!
        await cancel.trigger('click')
      } else {
        window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
      }
      await flushPromises()
      expect(ElMessageBox.confirm).not.toHaveBeenCalled()
      expect(transport.reply).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
    },
  )

  it('读取配置失败不打开编辑框或显示原始错误', async () => {
    const transport = createHTTP()
    const wrapper = await mountPage(transport)
    transport.read.mockResolvedValue(failure())
    await click(wrapper, '编辑渠道')
    expect(dialog(wrapper, '编辑渠道 - 通知渠道').props('modelValue')).toBe(false)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('通知渠道操作失败，请稍后重试')
  })

  it('保存应用警告不被刷新失败掩盖，并保留已有列表', async () => {
    const transport = createHTTP()
    const wrapper = await mountPage(transport)
    await click(wrapper, '编辑渠道')
    const form = dialog(wrapper, '编辑渠道 - 通知渠道')
    const warning = '通知渠道已保存，但应用失败，请重新保存'
    const savedMessage = 'saved-channel-feedback'
    transport.reply.mockResolvedValueOnce(success({ id: 7 }, [warning], savedMessage))
    transport.read.mockResolvedValue(failure())
    await click(form, '保存')
    expect(form.props('modelValue')).toBe(false)
    expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(`${savedMessage}；${warning}`)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('通知渠道操作失败，请稍后重试')
    expect(wrapper.get('.channel-name').text()).toBe('通知渠道')
  })
})

describe('通知渠道创建字段兼容', () => {
  it('创建 Webhook 渠道时提交多个自定义请求头', async () => {
    const adapter = vi.fn(async (config) => ({
      config,
      status: 200,
      statusText: '',
      headers: {},
      data: { status: 200, data: config.method === 'get' ? [] : null },
    }))
    const wrapper = mount(AppNotificationChannels, {
      global: {
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: true,
          ElPopover: popoverStub,
          ElTooltip: tooltipStub,
          teleport: true,
          ElSelect: {
            props: ['modelValue'],
            template: '<select :value="modelValue"><slot /></select>',
          },
          ElOption: {
            props: ['value', 'label'],
            template: '<option :value="value">{{ label }}</option>',
          },
        },
      },
    })
    await flushPromises()
    await wrapper.get('.empty-state button').trigger('click')
    const form = dialog(wrapper, '添加通知渠道')
    await form.get('.channel-type-card.type-webhook').trigger('click')
    await field(form, '渠道名称').setValue('Webhook')
    await form
      .get('input[placeholder="https://example.com/webhook"]')
      .setValue('https://example.com/webhook')
    await form.get('textarea').setValue('{"title":"{{title}}"}')
    const headers = [
      { key: 'X-Trace-ID', value: 'trace-1' },
      { key: 'X-Webhook-Source', value: 'qmediasync' },
    ]
    for (const header of headers) {
      const add = form.findAll('button').find((item) => item.text() === '添加 Header')!
      await add.trigger('click')
      const row = form.findAll('.webhook-header-row').at(-1)!
      await row.get('input[placeholder="Header 名称"]').setValue(header.key)
      await row.get('input[placeholder="Header 值"]').setValue(header.value)
    }
    const create = form.findAll('button').find((item) => item.text() === '创建')!
    await create.trigger('click')
    await flushPromises()

    const request = adapter.mock.calls.find(([config]) => config.method === 'post')![0]
    expect(request.url).toBe('/api/setting/notification/channels/webhook')
    expect(JSON.parse(request.data)).toMatchObject({
      headers: { 'X-Trace-ID': 'trace-1', 'X-Webhook-Source': 'qmediasync' },
    })
  })

  it('Webhook GET 保留查询参数鉴权，不发送 POST 数据格式', async () => {
    const transport = createHTTP('webhook')
    const wrapper = await mountPage(transport)
    const form = await createForm(wrapper, 'webhook')
    await field(form, '请求地址').setValue('https://hook.example')
    await field(form, '消息模板').setValue('{{content}}')
    await form
      .findAll('.el-form-item')
      .find((item) => item.find('.el-form-item__label').text().trim() === '请求方法')!
      .get('select')
      .setValue('GET')
    await field(form, '查询参数名').setValue('message')
    await form
      .findAll('.el-form-item')
      .find((item) => item.find('.el-form-item__label').text().trim() === '鉴权类型')!
      .get('select')
      .setValue('query')
    await field(form, '参数值').setValue('private-token')
    await field(form, '参数名').setValue('access_key')
    await click(form, '创建')
    const request = transport.adapter.mock.calls.find(([config]) => config.method === 'post')![0]
    expect(JSON.parse(request.data)).toEqual({
      channel_name: '保留渠道名称',
      endpoint: 'https://hook.example',
      method: 'GET',
      template: '{{content}}',
      query_param: 'message',
      auth_type: 'query',
      auth_token: 'private-token',
      auth_query_key: 'access_key',
    })
  })

  it('Webhook 编辑清空请求头和关闭鉴权时显式提交空头与 none', async () => {
    const transport = createHTTP('webhook')
    const wrapper = await mountPage(transport)
    transport.read.mockResolvedValueOnce(
      success({
        channel: { channel_name: '通知渠道' },
        config: {
          ...initialConfig,
          auth_type: 'bearer',
          auth_token: 'private-token',
          headers: { 'X-Api-Key': 'private-key' },
        },
      }),
    )
    await click(wrapper, '编辑渠道')
    const form = dialog(wrapper, '编辑渠道 - 通知渠道')
    const deleteHeaderButton = form.get('.webhook-header-row button')
    expect(deleteHeaderButton.attributes('aria-label')).toBe('删除 Header 1')
    await deleteHeaderButton.trigger('click')
    await form
      .findAll('.el-form-item')
      .find((item) => item.find('.el-form-item__label').text().trim() === '鉴权类型')!
      .get('select')
      .setValue('none')
    const savedMessage = 'updated-channel-feedback'
    transport.reply.mockResolvedValueOnce(success(null, undefined, savedMessage))
    await click(form, '保存')
    const request = transport.adapter.mock.calls.find(([config]) => config.method === 'put')![0]
    const payload = JSON.parse(request.data)
    expect(payload).toMatchObject({
      channel_id: 7,
      channel_name: '通知渠道',
      headers: {},
      auth_type: 'none',
    })
    expect(payload).not.toHaveProperty('auth_token')
    expect(form.props('modelValue')).toBe(false)
    expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith(savedMessage)
  })

  const cases: Array<[ChannelType, Record<string, string>, Record<string, string>]> = [
    [
      'telegram',
      { 'Bot Token': 'token-value', 'Chat ID': '456' },
      { bot_token: 'token-value', chat_id: '456' },
    ],
    [
      'meow',
      { 昵称: 'meow-name', 'API 地址': 'https://meow.example' },
      { nickname: 'meow-name', endpoint: 'https://meow.example' },
    ],
    [
      'bark',
      {
        设备密钥: 'bark-key',
        服务器地址: 'https://bark.example',
        通知声音: 'alert',
        通知图标: 'https://bark.example/icon.png',
      },
      {
        device_key: 'bark-key',
        server_url: 'https://bark.example',
        sound: 'alert',
        icon: 'https://bark.example/icon.png',
      },
    ],
    [
      'serverchan',
      { SCKEY: 'sc-key', 'API 地址': 'https://server.example' },
      { sc_key: 'sc-key', endpoint: 'https://server.example' },
    ],
    [
      'webhook',
      { 请求地址: 'https://hook.example', 消息模板: '{"title":"{{title}}"}' },
      {
        endpoint: 'https://hook.example',
        method: 'POST',
        format: 'json',
        template: '{"title":"{{title}}"}',
      },
    ],
  ]
  it.each(cases)('%s 创建保留字段，成功响应后关闭并刷新', async (type, inputs, expected) => {
    const transport = createHTTP(type)
    const wrapper = await mountPage(transport)
    const form = await createForm(wrapper, type)
    for (const [label, value] of Object.entries(inputs)) await field(form, label).setValue(value)
    await click(form, '创建')
    const request = transport.adapter.mock.calls.find(([config]) => config.method === 'post')![0]
    expect(request.url).toBe(`/api/setting/notification/channels/${type}`)
    expect(JSON.parse(request.data)).toEqual({ channel_name: '保留渠道名称', ...expected })
    expect(form.props('modelValue')).toBe(false)
    expect(transport.read).toHaveBeenCalledTimes(2)
    expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith('创建成功')
  })

  it('卡片辅助工具按钮统一为中性圆形按钮、开关保持标准尺寸且删除走就地气泡确认', async () => {
    const transport = createHTTP()
    const wrapper = await mountPage(transport)

    expect(wrapper.get('.channel-card-header .el-switch').classes()).not.toContain(
      'el-switch--small',
    )
    const editBtn = wrapper.get('button[aria-label="编辑渠道"]')
    const rulesBtn = wrapper.get('button[aria-label="通知规则"]')
    const deleteBtn = wrapper.get('button[aria-label="删除渠道"]')
    expect(editBtn.classes()).toContain('qms-card-tool')
    expect(editBtn.classes()).toContain('is-circle')
    expect(rulesBtn.classes()).toContain('qms-card-tool')
    expect(deleteBtn.classes()).toContain('qms-card-tool')
    expect(deleteBtn.classes()).toContain('qms-card-tool--danger')

    await deleteBtn.trigger('click')
    await flushPromises()
    expect(wrapper.find('.qms-inline-confirm').exists()).toBe(true)
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
  })

  it('弹窗禁用遮罩关闭、空态尺寸 80、规则表挂载 qms-table、Webhook 删除头带无障碍标签、渠道类型卡片为原生按钮', async () => {
    const transport = createHTTP('webhook')
    transport.read.mockResolvedValueOnce(success([]))
    const emptyWrapper = await mountPage(transport)
    expect(emptyWrapper.get('.empty-state').classes()).toContain('qms-card')
    expect(emptyWrapper.getComponent(ElEmpty).props('imageSize')).toBe(80)

    await click(emptyWrapper, '添加渠道')
    const createDialog = dialog(emptyWrapper, '添加通知渠道')
    expect(createDialog.props('closeOnClickModal')).toBe(false)

    const typeCards = createDialog.findAll('.channel-type-card')
    expect(typeCards.length).toBeGreaterThan(0)
    typeCards.forEach((card) => {
      expect(card.element.tagName).toBe('BUTTON')
      expect(card.attributes('type')).toBe('button')
    })

    await createDialog.get('.channel-type-card.type-webhook').trigger('click')
    await click(createDialog, '添加 Header')
    expect(createDialog.get('.webhook-header-row button').attributes('aria-label')).toBe(
      '删除 Header 1',
    )

    const wrapper = await mountPage(createHTTP('telegram'))
    await click(wrapper, '编辑渠道')
    expect(dialog(wrapper, '编辑渠道 - 通知渠道').props('closeOnClickModal')).toBe(false)
    await click(dialog(wrapper, '编辑渠道 - 通知渠道'), '取消')

    await click(wrapper, '通知规则')
    const rulesDialog = dialog(wrapper, '通知渠道 - 通知规则')
    expect(rulesDialog.getComponent(ElTable).classes()).toContain('qms-table')
  })

  it.each([
    { initialWidth: 390, nextWidth: 1280 },
    { initialWidth: 1280, nextWidth: 768 },
  ])(
    'Webhook 请求头按视口宽度（$initialWidth -> $nextWidth）始终仅渲染单个删除按钮且 DOM 顺序稳定',
    async ({ initialWidth, nextWidth }) => {
      const expectedOrder = ['webhook-header-name', 'webhook-header-value', 'webhook-header-remove']
      const rowChildOrder = (form: VueWrapper) => {
        const row = form.get('.webhook-header-row').element
        return Array.from(row.children).map((child) =>
          expectedOrder.find((cls) => child.classList.contains(cls)),
        )
      }
      const setViewport = async (width: number) => {
        vi.stubGlobal('innerWidth', width)
        window.dispatchEvent(new Event('resize'))
        await flushPromises()
      }

      try {
        await setViewport(initialWidth)
        const wrapper = await mountPage(createHTTP('webhook'))
        const form = await createForm(wrapper, 'webhook')
        await click(form, '添加 Header')

        const initialButtonEl = form.get('.webhook-header-row button').element
        expect(rowChildOrder(form)).toEqual(expectedOrder)
        expect(form.findAll('.webhook-header-row button')).toHaveLength(1)

        await setViewport(nextWidth)
        expect(rowChildOrder(form)).toEqual(expectedOrder)
        expect(form.findAll('.webhook-header-row button')).toHaveLength(1)
        expect(form.get('.webhook-header-row button').element).toBe(initialButtonEl)
      } finally {
        vi.unstubAllGlobals()
        window.dispatchEvent(new Event('resize'))
      }
    },
  )

  it('编辑按钮加载态按渠道 ID 隔离，卡片使用 EntityCard 与语义弹窗宽度', async () => {
    const channelA = {
      id: 7,
      channel_type: 'telegram' as const,
      channel_name: '渠道 A',
      is_enabled: true,
      created_at: 1,
      updated_at: 1,
    }
    const channelB = {
      id: 8,
      channel_type: 'telegram' as const,
      channel_name: '渠道 B',
      is_enabled: false,
      created_at: 1,
      updated_at: 1,
    }
    const detailA = createDeferred<ReturnType<typeof success>>()
    const transport = createHTTP('telegram')
    transport.read
      .mockResolvedValueOnce(success([channelA, channelB]))
      .mockReturnValueOnce(detailA.promise)

    const wrapper = await mountPage(transport)
    expect(wrapper.find('.qms-card-grid').exists()).toBe(true)
    const cards = wrapper.findAll('.qms-entity-card')
    expect(cards).toHaveLength(2)
    expect(cards[0]!.classes()).toContain('qms-entity-card--running')
    expect(cards[1]!.classes()).toContain('qms-entity-card--idle')

    const editButtons = wrapper
      .findAllComponents(ElButton)
      .filter((button) => button.attributes('aria-label') === '编辑渠道')
    expect(editButtons).toHaveLength(2)

    await editButtons[0]!.trigger('click')
    await flushPromises()
    expect(editButtons[0]!.props('loading')).toBe(true)
    expect(editButtons[1]!.props('loading')).toBe(false)

    detailA.resolve(success({ channel: channelA, config: initialConfig }))
    await flushPromises()
    expect(editButtons[0]!.props('loading')).toBe(false)
    expect(editButtons[1]!.props('loading')).toBe(false)

    for (const dlg of wrapper.findAllComponents(ElDialog)) {
      expect(dlg.props('width')).toBe('var(--qms-dialog-width-lg)')
      expect(dlg.props('closeOnClickModal')).toBe(false)
    }
  })

  it('创建与编辑弹窗按视口切换 label-width，且“重新选择类型”按钮不套空表单项', async () => {
    const setViewport = async (width: number) => {
      vi.stubGlobal('innerWidth', width)
      window.dispatchEvent(new Event('resize'))
      await flushPromises()
    }

    try {
      await setViewport(1280)
      const wrapper = await mountPage(createHTTP('telegram'))
      const createDlg = await createForm(wrapper, 'telegram')
      expect(createDlg.getComponent(ElForm).props('labelWidth')).toBe('120px')
      expect(createDlg.getComponent(ElForm).props('labelPosition')).toBe('left')
      const reselectBtn = createDlg
        .findAll('button')
        .find((button) => button.text().includes('重新选择类型'))!
      expect(reselectBtn.element.closest('.el-form-item')).toBeNull()

      await setViewport(390)
      expect(createDlg.getComponent(ElForm).props('labelWidth')).toBe('auto')
      expect(createDlg.getComponent(ElForm).props('labelPosition')).toBe('top')

      await click(createDlg, '取消')
      await click(wrapper, '编辑渠道')
      const editDlg = dialog(wrapper, '编辑渠道 - 通知渠道')
      expect(editDlg.getComponent(ElForm).props('labelWidth')).toBe('auto')
      expect(editDlg.getComponent(ElForm).props('labelPosition')).toBe('top')
    } finally {
      vi.unstubAllGlobals()
      window.dispatchEvent(new Event('resize'))
    }
  })

  it('渠道开关、测试、删除与表单提交具备防重入锁', async () => {
    const transport = createHTTP('telegram')
    const wrapper = await mountPage(transport)

    // _switching 防重入
    const switchPending = createDeferred<ReturnType<typeof success>>()
    transport.reply.mockReturnValueOnce(switchPending.promise)
    const switchComp = wrapper.getComponent(ElSwitch)
    await switchComp.trigger('click')
    await flushPromises()
    expect(switchComp.props('loading')).toBe(true)
    switchComp.vm.$emit('change', true)
    await flushPromises()
    expect(transport.reply).toHaveBeenCalledTimes(1)
    switchPending.resolve(success())
    await flushPromises()
    expect(switchComp.props('loading')).toBe(false)

    // _testing 防重入
    const testPending = createDeferred<ReturnType<typeof success>>()
    transport.reply.mockReturnValueOnce(testPending.promise)
    const testBtn = wrapper.findAllComponents(ElButton).find((button) => button.text() === '测试')!
    await testBtn.trigger('click')
    await flushPromises()
    expect(testBtn.props('loading')).toBe(true)
    testBtn.vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(transport.reply).toHaveBeenCalledTimes(2)
    testPending.resolve(success())
    await flushPromises()
    expect(testBtn.props('loading')).toBe(false)

    // _deleting 防重入
    const deletePending = createDeferred<ReturnType<typeof success>>()
    transport.reply.mockReturnValueOnce(deletePending.promise)
    const deleteBtn = wrapper
      .findAllComponents(ElButton)
      .find((button) => button.attributes('aria-label') === '删除渠道')!
    await confirmDelete(wrapper)
    expect(deleteBtn.props('loading')).toBe(true)
    expect(deleteBtn.props('disabled')).toBe(true)
    await deleteBtn.trigger('click')
    await flushPromises()
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    expect(transport.reply).toHaveBeenCalledTimes(3)
    deletePending.resolve(failure())
    await flushPromises()
    expect(deleteBtn.props('loading')).toBe(false)

    // createChannel 防重入
    const createPending = createDeferred<ReturnType<typeof success>>()
    transport.reply.mockReturnValueOnce(createPending.promise)
    const form = await createForm(wrapper, 'telegram')
    await field(form, 'Bot Token').setValue('tok')
    await field(form, 'Chat ID').setValue('100')
    const getCreateBtn = () =>
      form.findAllComponents(ElButton).find((button) => button.text() === '创建')!
    getCreateBtn().vm.$emit('click', new MouseEvent('click'))
    getCreateBtn().vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(getCreateBtn().props('loading')).toBe(true)
    expect(transport.reply).toHaveBeenCalledTimes(4)
    createPending.resolve(failure())
    await flushPromises()
    expect(getCreateBtn().props('loading')).toBe(false)
    await click(form, '取消')

    // updateChannel 防重入
    const updatePending = createDeferred<ReturnType<typeof success>>()
    transport.reply.mockReturnValueOnce(updatePending.promise)
    await click(wrapper, '编辑渠道')
    const editForm = dialog(wrapper, '编辑渠道 - 通知渠道')
    const getSaveBtn = () =>
      editForm.findAllComponents(ElButton).find((button) => button.text() === '保存')!
    getSaveBtn().vm.$emit('click', new MouseEvent('click'))
    getSaveBtn().vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(getSaveBtn().props('loading')).toBe(true)
    expect(transport.reply).toHaveBeenCalledTimes(5)
    updatePending.resolve(failure())
    await flushPromises()
    expect(getSaveBtn().props('loading')).toBe(false)
  })

  it('编辑不同渠道前先重置表单，防止上一渠道字段污染当前渠道', async () => {
    const channelA = {
      id: 7,
      channel_type: 'webhook' as const,
      channel_name: '渠道 A',
      is_enabled: true,
      created_at: 1,
      updated_at: 1,
    }
    const channelB = {
      id: 8,
      channel_type: 'webhook' as const,
      channel_name: '渠道 B',
      is_enabled: true,
      created_at: 1,
      updated_at: 1,
    }
    const transport = createHTTP('webhook')
    transport.read.mockImplementation(async (url: string) => {
      if (url.endsWith('/channels')) return success([channelA, channelB])
      if (url.endsWith('/7')) {
        return success({
          channel: { ...channelA, description: 'A 专属说明' },
          config: {
            endpoint: 'https://a.example/hook',
            method: 'POST',
            format: 'json',
            template: 'A {{content}}',
            auth_type: 'bearer',
            auth_token: 'secret-from-a',
            headers: { 'X-From-A': 'leak' },
          },
        })
      }
      return success({
        channel: { ...channelB, description: '' },
        config: null,
      })
    })
    const wrapper = await mountPage(transport)
    const editButtons = wrapper
      .findAllComponents(ElButton)
      .filter((button) => button.attributes('aria-label') === '编辑渠道')

    await editButtons[0]!.trigger('click')
    await flushPromises()
    const dialogA = dialog(wrapper, '编辑渠道 - 渠道 A')
    expect(dialogA.props('modelValue')).toBe(true)
    expect(dialogA.findAll('.webhook-header-row')).toHaveLength(1)
    await click(dialogA, '取消')

    await editButtons[1]!.trigger('click')
    await flushPromises()
    const dialogB = dialog(wrapper, '编辑渠道 - 渠道 B')
    expect(dialogB.props('modelValue')).toBe(true)
    expect((field(dialogB, '请求地址').element as HTMLInputElement).value).toBe('')
    expect(dialogB.findAll('.webhook-header-row')).toHaveLength(0)

    await click(dialogB, '保存')
    const putReq = transport.adapter.mock.calls.find(([config]) => config.method === 'put')![0]
    const payload = JSON.parse(putReq.data)
    expect(payload.channel_id).toBe(8)
    expect(payload.headers).toEqual({})
    expect(payload).not.toHaveProperty('endpoint')
    expect(payload).not.toHaveProperty('auth_token')
    expect(payload).not.toHaveProperty('description')
  }, 15000)

  it('showEditDialog 具备请求代次与卸载门控，晚到响应不覆写或弹出错误', async () => {
    const channelA = {
      id: 7,
      channel_type: 'telegram' as const,
      channel_name: '渠道 A',
      is_enabled: true,
      created_at: 1,
      updated_at: 1,
    }
    const channelB = {
      id: 8,
      channel_type: 'telegram' as const,
      channel_name: '渠道 B',
      is_enabled: true,
      created_at: 1,
      updated_at: 1,
    }
    const detailA = createDeferred<ReturnType<typeof success>>()
    const detailB = createDeferred<ReturnType<typeof success>>()
    const transport = createHTTP('telegram')
    transport.read
      .mockResolvedValueOnce(success([channelA, channelB]))
      .mockReturnValueOnce(detailA.promise)
      .mockReturnValueOnce(detailB.promise)

    const wrapper = await mountPage(transport)
    const editButtons = wrapper
      .findAllComponents(ElButton)
      .filter((button) => button.attributes('aria-label') === '编辑渠道')

    editButtons[0]!.vm.$emit('click', new MouseEvent('click'))
    editButtons[1]!.vm.$emit('click', new MouseEvent('click'))
    await flushPromises()

    detailB.resolve(
      success({
        channel: channelB,
        config: { bot_token: 'token-b', chat_id: '200' },
      }),
    )
    await flushPromises()
    const editForm = dialog(wrapper, '编辑渠道 - 渠道 B')
    expect(editForm.props('modelValue')).toBe(true)
    expect((field(editForm, 'Bot Token').element as HTMLInputElement).value).toBe('token-b')

    detailA.resolve(
      success({
        channel: channelA,
        config: { bot_token: 'stale-token-a', chat_id: '100' },
      }),
    )
    await flushPromises()
    expect(dialog(wrapper, '编辑渠道 - 渠道 B').props('modelValue')).toBe(true)
    expect((field(editForm, 'Bot Token').element as HTMLInputElement).value).toBe('token-b')

    // 卸载后在途编辑查询失败保持静默
    await click(editForm, '取消')
    const unmountPending = createDeferred<ReturnType<typeof success>>()
    transport.read.mockReturnValueOnce(unmountPending.promise)
    editButtons[0]!.vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    wrapper.unmount()
    unmountPending.resolve(failure())
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('创建与编辑提交在途期间阻断弹窗关闭，请求结束后恢复可关闭', async () => {
    const transport = createHTTP('telegram')
    const wrapper = await mountPage(transport)

    // 创建弹窗提交在途期间阻断关闭
    const createPending = createDeferred<ReturnType<typeof success>>()
    transport.reply.mockReturnValueOnce(createPending.promise)
    const createDialog = await createForm(wrapper, 'telegram')
    await field(createDialog, 'Bot Token').setValue('tok')
    await field(createDialog, 'Chat ID').setValue('100')
    expect(createDialog.props('closeOnPressEscape')).toBe(true)
    expect(createDialog.props('showClose')).toBe(true)

    const createBtn = createDialog
      .findAllComponents(ElButton)
      .find((button) => button.text() === '创建')!
    createBtn.vm.$emit('click', new MouseEvent('click'))
    await flushPromises()

    expect(createDialog.props('closeOnPressEscape')).toBe(false)
    expect(createDialog.props('showClose')).toBe(false)
    const getCreateCancelBtn = () =>
      createDialog.findAllComponents(ElButton).find((button) => button.text() === '取消')!
    const getResetTypeBtn = () =>
      createDialog.findAllComponents(ElButton).find((button) => button.text() === '重新选择类型')!
    expect(getCreateCancelBtn().props('disabled')).toBe(true)
    expect(getResetTypeBtn().props('disabled')).toBe(true)

    const createBeforeClose = createDialog.props('beforeClose') as (done: () => void) => void
    const createDone = vi.fn()
    createBeforeClose(createDone)
    expect(createDone).not.toHaveBeenCalled()
    getCreateCancelBtn().vm.$emit('click', new MouseEvent('click'))
    getResetTypeBtn().vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(createDialog.props('modelValue')).toBe(true)

    createPending.resolve(failure())
    await flushPromises()
    expect(createDialog.props('closeOnPressEscape')).toBe(true)
    expect(createDialog.props('showClose')).toBe(true)
    expect(getCreateCancelBtn().props('disabled')).toBe(false)
    createBeforeClose(createDone)
    expect(createDone).toHaveBeenCalledOnce()
    await click(createDialog, '取消')
    expect(createDialog.props('modelValue')).toBe(false)

    // 编辑弹窗提交在途期间阻断关闭
    const updatePending = createDeferred<ReturnType<typeof success>>()
    transport.reply.mockReturnValueOnce(updatePending.promise)
    await click(wrapper, '编辑渠道')
    const editDialog = dialog(wrapper, '编辑渠道 - 通知渠道')
    expect(editDialog.props('closeOnPressEscape')).toBe(true)
    expect(editDialog.props('showClose')).toBe(true)

    const saveBtn = editDialog
      .findAllComponents(ElButton)
      .find((button) => button.text() === '保存')!
    saveBtn.vm.$emit('click', new MouseEvent('click'))
    await flushPromises()

    expect(editDialog.props('closeOnPressEscape')).toBe(false)
    expect(editDialog.props('showClose')).toBe(false)
    const getEditCancelBtn = () =>
      editDialog.findAllComponents(ElButton).find((button) => button.text() === '取消')!
    expect(getEditCancelBtn().props('disabled')).toBe(true)

    const editBeforeClose = editDialog.props('beforeClose') as (done: () => void) => void
    const editDone = vi.fn()
    editBeforeClose(editDone)
    expect(editDone).not.toHaveBeenCalled()
    getEditCancelBtn().vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(editDialog.props('modelValue')).toBe(true)

    updatePending.resolve(failure())
    await flushPromises()
    expect(editDialog.props('closeOnPressEscape')).toBe(true)
    expect(editDialog.props('showClose')).toBe(true)
    expect(getEditCancelBtn().props('disabled')).toBe(false)
    editBeforeClose(editDone)
    expect(editDone).toHaveBeenCalledOnce()
  })

  it('在途创建或编辑请求若窗口上下文已切换，晚到响应不误关新开弹窗', async () => {
    const channelA = {
      id: 7,
      channel_type: 'telegram' as const,
      channel_name: '渠道 A',
      is_enabled: true,
      created_at: 1,
      updated_at: 1,
    }
    const channelB = {
      id: 8,
      channel_type: 'telegram' as const,
      channel_name: '渠道 B',
      is_enabled: true,
      created_at: 1,
      updated_at: 1,
    }
    const transport = createHTTP('telegram')
    transport.read.mockImplementation(async (url: string) => {
      if (url.endsWith('/channels')) return success([channelA, channelB])
      if (url.endsWith('/7')) {
        return success({ channel: channelA, config: { bot_token: 'token-a', chat_id: '100' } })
      }
      return success({ channel: channelB, config: { bot_token: 'token-b', chat_id: '200' } })
    })
    const wrapper = await mountPage(transport)
    const editButtons = wrapper
      .findAllComponents(ElButton)
      .filter((button) => button.attributes('aria-label') === '编辑渠道')

    // 渠道 A 提交编辑期间强制切走并打开渠道 B 编辑弹窗
    const updateAPending = createDeferred<ReturnType<typeof success>>()
    transport.reply.mockReturnValueOnce(updateAPending.promise)
    await editButtons[0]!.trigger('click')
    await flushPromises()
    const editDialogA = dialog(wrapper, '编辑渠道 - 渠道 A')
    editDialogA
      .findAllComponents(ElButton)
      .find((button) => button.text() === '保存')!
      .vm.$emit('click', new MouseEvent('click'))
    await flushPromises()

    editDialogA.vm.$emit('update:modelValue', false)
    await flushPromises()
    await editButtons[1]!.trigger('click')
    await flushPromises()
    const editDialogB = dialog(wrapper, '编辑渠道 - 渠道 B')
    expect(editDialogB.props('modelValue')).toBe(true)

    // 渠道 A 晚到响应不得误关渠道 B 编辑弹窗
    updateAPending.resolve(success())
    await flushPromises()
    expect(dialog(wrapper, '编辑渠道 - 渠道 B').props('modelValue')).toBe(true)
    expect(ElMessage.success).not.toHaveBeenCalled()
    await click(editDialogB, '取消')

    // 创建窗口提交在途期间强制关闭并重开，旧创建响应不得误关新创建弹窗
    const createPending = createDeferred<ReturnType<typeof success>>()
    transport.reply.mockReturnValueOnce(createPending.promise)
    const createDialog = await createForm(wrapper, 'telegram')
    await field(createDialog, 'Bot Token').setValue('tok')
    await field(createDialog, 'Chat ID').setValue('100')
    createDialog
      .findAllComponents(ElButton)
      .find((button) => button.text() === '创建')!
      .vm.$emit('click', new MouseEvent('click'))
    await flushPromises()

    createDialog.vm.$emit('update:modelValue', false)
    await flushPromises()
    await click(wrapper, '添加渠道')
    expect(dialog(wrapper, '添加通知渠道').props('modelValue')).toBe(true)

    createPending.resolve(success())
    await flushPromises()
    expect(dialog(wrapper, '添加通知渠道').props('modelValue')).toBe(true)
    expect(ElMessage.success).not.toHaveBeenCalled()
  }, 15000)

  it('卡片与通知规则列表的独立开关具备清晰 aria-label', async () => {
    const transport = createHTTP('telegram')
    const wrapper = await mountPage(transport)

    const channelSwitchInput = wrapper.get('.channel-card-header .el-switch input')
    expect(channelSwitchInput.attributes('aria-label')).toBe('启用通知渠道：通知渠道')

    await click(wrapper, '通知规则')
    const rulesDialog = dialog(wrapper, '通知渠道 - 通知规则')
    const ruleSwitchInput = rulesDialog.get('.el-switch input')
    expect(ruleSwitchInput.attributes('aria-label')).toBe('启用通知规则：STRM 同步完成')
  })

  it('loadChannels 具备请求代次与卸载门控，忽略过期响应和卸载后错误', async () => {
    const channel = (id: number, channel_name: string) => ({
      id,
      channel_type: 'telegram' as const,
      channel_name,
      is_enabled: true,
      created_at: 1,
      updated_at: 1,
    })
    const transport = createHTTP('telegram')
    const wrapper = await mountPage(transport)

    const stale = createDeferred<ReturnType<typeof success>>()
    const latest = createDeferred<ReturnType<typeof success>>()
    const unmountPending = createDeferred<ReturnType<typeof success>>()
    transport.read
      .mockReturnValueOnce(stale.promise)
      .mockReturnValueOnce(latest.promise)
      .mockReturnValueOnce(unmountPending.promise)

    const refreshBtn = wrapper
      .findAllComponents(ResponsiveIconButton)
      .find((button) => button.props('label') === '刷新')!
    refreshBtn.vm.$emit('click', new MouseEvent('click'))
    refreshBtn.vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(transport.read).toHaveBeenCalledTimes(3)

    latest.resolve(success([channel(8, '最新渠道')]))
    await flushPromises()
    expect(wrapper.get('.channel-name').text()).toBe('最新渠道')

    stale.resolve(failure())
    await flushPromises()
    expect(wrapper.get('.channel-name').text()).toBe('最新渠道')
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()

    refreshBtn.vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    wrapper.unmount()
    unmountPending.resolve(failure())
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it.each(['switch', 'test', 'delete'] as const)(
    '渠道 %s 在卸载后不再提示、回滚或刷新列表',
    async (action) => {
      const transport = createHTTP('telegram')
      const wrapper = await mountPage(transport)
      const pending = createDeferred<ReturnType<typeof success>>()
      transport.reply.mockReturnValueOnce(pending.promise)
      const readsBefore = transport.read.mock.calls.length

      if (action === 'switch') {
        await wrapper.get('.channel-card-header .el-switch').trigger('click')
        await flushPromises()
      } else if (action === 'test') {
        await click(wrapper, '测试')
      } else {
        await confirmDelete(wrapper)
      }

      wrapper.unmount()
      pending.resolve(action === 'switch' ? failure() : success())
      await flushPromises()

      expect(transport.read).toHaveBeenCalledTimes(readsBefore)
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.warning).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
    },
  )

  it.each(['close', 'switchChannel', 'unmount'] as const)(
    '规则更新在 %s 后不再弹出提示或回滚新窗口开关状态',
    async (scenario) => {
      const channelA = {
        id: 7,
        channel_type: 'telegram' as const,
        channel_name: '渠道 A',
        is_enabled: true,
        created_at: 1,
        updated_at: 1,
      }
      const channelB = {
        id: 8,
        channel_type: 'telegram' as const,
        channel_name: '渠道 B',
        is_enabled: true,
        created_at: 1,
        updated_at: 1,
      }
      const transport = createHTTP('telegram')
      transport.read.mockImplementation(async (url: string) => {
        if (url.endsWith('/channels')) return success([channelA, channelB])
        if (url.includes('/7/'))
          return success([{ id: 5, channel_id: 7, event_type: 'sync_finish', is_enabled: true }])
        return success([{ id: 6, channel_id: 8, event_type: 'sync_finish', is_enabled: true }])
      })
      const wrapper = await mountPage(transport)
      const openRules = async (index: number) => {
        await wrapper
          .findAll('button')
          .filter((item) => item.attributes('aria-label') === '通知规则')
          [index]!.trigger('click')
        await flushPromises()
      }

      await openRules(0)
      const pending = createDeferred<ReturnType<typeof success>>()
      transport.reply.mockReturnValueOnce(pending.promise)
      const rulesDialogA = dialog(wrapper, '渠道 A - 通知规则')
      await rulesDialogA.get('.el-switch').trigger('click')
      await flushPromises()

      if (scenario === 'close') {
        await click(rulesDialogA, '关闭')
      } else if (scenario === 'switchChannel') {
        await click(rulesDialogA, '关闭')
        await openRules(1)
      } else {
        wrapper.unmount()
      }

      pending.resolve(failure())
      await flushPromises()

      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.warning).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
      if (scenario === 'switchChannel') {
        expect(dialog(wrapper, '渠道 B - 通知规则').get('.el-switch').classes()).toContain(
          'is-checked',
        )
      }
    },
  )

  it('渠道切换、测试与删除行锁按 ID 维护，并发刷新后不丢失锁定且切换失败回滚现行对象', async () => {
    const channelA = {
      id: 7,
      channel_type: 'telegram' as const,
      channel_name: '渠道 A',
      is_enabled: true,
      created_at: 1,
      updated_at: 1,
    }
    const channelB = {
      id: 8,
      channel_type: 'telegram' as const,
      channel_name: '渠道 B',
      is_enabled: true,
      created_at: 1,
      updated_at: 1,
    }
    const switchPending = createDeferred<ReturnType<typeof success>>()
    const testPending = createDeferred<ReturnType<typeof success>>()
    const deletePending = createDeferred<ReturnType<typeof success>>()
    const transport = createHTTP('telegram')
    transport.read
      .mockResolvedValueOnce(success([{ ...channelA }, { ...channelB }]))
      // 模拟并发刷新替换列表数组，且返回 channelA 为 false 以验证回滚作用于新对象
      .mockResolvedValueOnce(success([{ ...channelA, is_enabled: false }, { ...channelB }]))
    transport.reply
      .mockReturnValueOnce(switchPending.promise)
      .mockReturnValueOnce(testPending.promise)
      .mockReturnValueOnce(deletePending.promise)

    const wrapper = await mountPage(transport)
    const switches = () => wrapper.findAllComponents(ElSwitch)
    const testButtons = () =>
      wrapper.findAllComponents(ElButton).filter((button) => button.text() === '测试')
    const deleteButtons = () =>
      wrapper
        .findAllComponents(ElButton)
        .filter((button) => button.attributes('aria-label') === '删除渠道')

    // 分别在途发起切换（渠道 A）、测试（渠道 A）、删除（渠道 B）
    await switches()[0]!.trigger('click')
    await flushPromises()
    await testButtons()[0]!.trigger('click')
    await flushPromises()
    await deleteButtons()[1]!.trigger('click')
    await flushPromises()
    const confirmBtn = wrapper
      .get('.qms-inline-confirm')
      .findAll('button')
      .find((item) => item.text() === '删除')!
    await confirmBtn.trigger('click')
    await flushPromises()
    expect(transport.reply).toHaveBeenCalledTimes(3)

    // 触发列表刷新替换 channels.value 数组，三类按 ID 维护的行锁必须保留
    const refreshBtn = wrapper
      .findAllComponents(ResponsiveIconButton)
      .find((button) => button.props('label') === '刷新')!
    refreshBtn.vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(switches()[0]!.props('loading')).toBe(true)
    expect(testButtons()[0]!.props('loading')).toBe(true)
    expect(deleteButtons()[1]!.props('loading')).toBe(true)
    expect(deleteButtons()[1]!.props('disabled')).toBe(true)

    // 刷新后重复触发不得发起重复请求
    switches()[0]!.vm.$emit('change', true)
    testButtons()[0]!.vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(transport.reply).toHaveBeenCalledTimes(3)

    // 切换失败后回滚刷新后的现行渠道 A（恢复 is_enabled=true），并释放全部行锁
    switchPending.resolve(failure())
    testPending.resolve(success())
    deletePending.resolve(failure())
    await flushPromises()
    expect(switches()[0]!.props('loading')).toBe(false)
    expect(testButtons()[0]!.props('loading')).toBe(false)
    expect(deleteButtons()[1]!.props('loading')).toBe(false)
    expect(wrapper.findAll('.channel-card-header .el-switch')[0]!.classes()).toContain('is-checked')
  })

  it.each(['rules', 'delete'] as const)(
    '在途编辑查询在打开 %s 操作后立即作废，迟到响应不再串弹编辑弹窗',
    async (action) => {
      const channelA = {
        id: 7,
        channel_type: 'telegram' as const,
        channel_name: '渠道 A',
        is_enabled: true,
        created_at: 1,
        updated_at: 1,
      }
      const channelB = {
        id: 8,
        channel_type: 'telegram' as const,
        channel_name: '渠道 B',
        is_enabled: true,
        created_at: 1,
        updated_at: 1,
      }
      const editDetailA = createDeferred<ReturnType<typeof success>>()
      const transport = createHTTP('telegram')
      transport.read.mockImplementation(async (url: string) => {
        if (url.endsWith('/channels')) return success([channelA, channelB])
        if (url.endsWith('/7')) return editDetailA.promise
        if (url.endsWith('/rules'))
          return success([{ id: 6, channel_id: 8, event_type: 'sync_finish', is_enabled: true }])
        return success({ channel: channelB, config: initialConfig })
      })

      const wrapper = await mountPage(transport)
      const editButtons = wrapper
        .findAllComponents(ElButton)
        .filter((button) => button.attributes('aria-label') === '编辑渠道')

      // 点击渠道 A 编辑，进入异步详情加载
      editButtons[0]!.vm.$emit('click', new MouseEvent('click'))
      await flushPromises()
      expect(editButtons[0]!.props('loading')).toBe(true)

      if (action === 'rules') {
        const rulesButtons = wrapper
          .findAllComponents(ElButton)
          .filter((button) => button.attributes('aria-label') === '通知规则')
        await rulesButtons[1]!.trigger('click')
        await flushPromises()
        expect(dialog(wrapper, '渠道 B - 通知规则').props('modelValue')).toBe(true)
      } else {
        await confirmDelete(wrapper)
      }

      // 此时迟到的渠道 A 编辑详情返回，不得弹出编辑弹窗
      editDetailA.resolve(
        success({
          channel: channelA,
          config: { bot_token: 'late-token', chat_id: '100' },
        }),
      )
      await flushPromises()
      expect(dialog(wrapper, '编辑渠道 - 渠道 A').props('modelValue')).toBe(false)
      expect(editButtons[0]!.props('loading')).toBe(false)
      if (action === 'rules') {
        expect(dialog(wrapper, '渠道 B - 通知规则').props('modelValue')).toBe(true)
      }
    },
  )

  it('通知规则的 UTC Unix 毫秒级数字时间戳与渠道一致正常渲染，不出现 Invalid Date 或 NaN', async () => {
    const channelTs = 1735689600000
    const ruleUpdatedTs = 1735776000000
    const ruleCreatedTs = 1735603200000
    const transport = createHTTP('telegram')
    transport.read.mockImplementation(async (url: string) => {
      if (url.endsWith('/channels')) {
        return success([
          {
            id: 7,
            channel_type: 'telegram',
            channel_name: '通知渠道',
            is_enabled: true,
            created_at: channelTs,
            updated_at: channelTs,
          },
        ])
      }
      if (url.endsWith('/rules')) {
        return success([
          {
            id: 1,
            channel_id: 7,
            event_type: 'sync_finish',
            is_enabled: true,
            created_at: ruleCreatedTs,
            updated_at: ruleUpdatedTs,
          },
          {
            id: 2,
            channel_id: 7,
            event_type: 'scrape_finish',
            is_enabled: false,
            created_at: ruleCreatedTs,
            updated_at: 0,
          },
          {
            id: 3,
            channel_id: 7,
            event_type: 'system_alert',
            is_enabled: false,
            created_at: 0,
            updated_at: 0,
          },
        ])
      }
      return success({ channel: {}, config: initialConfig })
    })

    const wrapper = await mountPage(transport)
    expect(wrapper.get('.channel-meta').text()).toContain(formatDateTime(channelTs))
    expect(wrapper.text()).not.toContain('Invalid Date')
    expect(wrapper.text()).not.toContain('NaN')

    await click(wrapper, '通知规则')
    const rulesDialog = dialog(wrapper, '通知渠道 - 通知规则')
    const rulesText = rulesDialog.text()
    expect(rulesText).toContain(formatDateTime(ruleUpdatedTs))
    expect(rulesText).toContain(formatDateTime(ruleCreatedTs))
    expect(rulesText).not.toContain('Invalid Date')
    expect(rulesText).not.toContain('NaN')

    const timeCells = rulesDialog.findAll('.rule-time').map((el) => el.text().trim())
    expect(timeCells).toEqual([formatDateTime(ruleUpdatedTs), formatDateTime(ruleCreatedTs), '-'])

    // 移动端视口下同样正常渲染规则时间戳，不出现 Invalid Date 或 NaN
    try {
      vi.stubGlobal('innerWidth', 390)
      window.dispatchEvent(new Event('resize'))
      await flushPromises()
      const mobileTimes = rulesDialog.findAll('.rule-time-sub').map((el) => el.text().trim())
      expect(mobileTimes).toEqual([
        `更新于 ${formatDateTime(ruleUpdatedTs)}`,
        `更新于 ${formatDateTime(ruleCreatedTs)}`,
        '更新于 -',
      ])
      expect(rulesDialog.text()).not.toContain('Invalid Date')
      expect(rulesDialog.text()).not.toContain('NaN')
    } finally {
      vi.unstubAllGlobals()
      window.dispatchEvent(new Event('resize'))
    }
  })
})
