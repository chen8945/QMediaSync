import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import axios, { AxiosError, CanceledError, type InternalAxiosRequestConfig } from 'axios'
import { ElButton, ElDialog, ElMessage, ElMessageBox, ElSegmented } from 'element-plus'
import { effectScope } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppCloudAccounts from '@/views/accounts/AppCloudAccounts.vue'
import V115AppSelector from '@/components/cloud-auth/V115AppSelector.vue'
import V115AuthorizationChangeDialog from '@/components/cloud-auth/V115AuthorizationChangeDialog.vue'
import V115AuthorizationDialog from '@/components/cloud-auth/V115AuthorizationDialog.vue'
import type { V115CreatePayload } from '@/components/cloud-auth/v115AuthSources'
import { useCloudAccountOAuth } from '@/composables/useCloudAccountOAuth'
import type { CloudAccount, CloudDiskStatus } from '@/api/accounts'
import type { APIResponse } from '@/api/types'
import { httpKey } from '@/http/client'
import { markAuthInvalidationHandled } from '@/http/errors'
import {
  loadPendingV115Authorization,
  savePendingV115Authorization,
} from '@/utils/v115AuthorizationSession'

interface Reply {
  status: number
  data: APIResponse<unknown>
}
const success = (data: unknown = null): Reply => ({ status: 200, data: { status: 200, data } })
const failure = (
  message = '账号操作失败，请稍后重试',
  status = 500,
  error_code?: string,
): Reply => ({
  status,
  data: {
    status: status,
    data: null,
    message,
    error_code: error_code ?? 'TEST_REQUEST_FAILED',
    instance: '/request-errors/ComponentTestFailure0001',
  },
})
const account: CloudAccount = {
  id: 42,
  source_type: '115',
  name: '我的网盘',
  user_id: 'user-id',
  username: '用户',
  base_url: '',
  created_at: 1,
  authorized: false,
  auth_source_type: 'third_party_service',
  auth_provider: 'moviepilot',
  app_id: 'moviepilot',
}
const replacement: V115CreatePayload = {
  auth_source_type: 'third_party_service',
  auth_provider: 'moviepilot',
  app_id: 'moviepilot',
  app_id_name: 'MoviePilot',
}
const oauthURL = success({
  auth_url: 'https://authorize.example/login',
  state: 'private-state',
  polling: true,
})
const wrappers: VueWrapper[] = []

function createHTTP(
  respond: (config: InternalAxiosRequestConfig) => Reply | Promise<Reply> = () => success(),
  rows: CloudAccount[] = [account],
) {
  // 保留 Axios、领域 API 和错误解析，仅替换网络传输。
  const request = vi.fn(async (config: InternalAxiosRequestConfig) => {
    const reply = config.url === '/api/account/list' ? success(rows) : await respond(config)
    const response = { ...reply, config, headers: {}, statusText: '' }
    if (reply.status >= 400) {
      throw new AxiosError('Request failed', 'ERR_BAD_RESPONSE', config, {}, response)
    }
    return response
  })
  const http = axios.create({ adapter: request })
  const calls = (url: string) =>
    request.mock.calls.map(([config]) => config).filter((config) => config.url === url)
  return { http, request, calls }
}

const mountPage = async (transport = createHTTP()) => {
  const wrapper = mount(AppCloudAccounts, {
    attachTo: document.body,
    global: {
      provide: { [httpKey]: transport.http },
      stubs: {
        PageHeader: { template: '<header><slot name="actions"/><slot name="stats"/></header>' },
        PageStats: true,
        V115AppSelector: true,
        V115AuthorizationDialog: true,
        V115AuthorizationChangeDialog: true,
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
        teleport: true,
        Warning: true,
        Cloudy: true,
      },
    },
  })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}
const click = async (wrapper: VueWrapper, text: string) => {
  const button = wrapper
    .findAll('button')
    .find((item) => item.text() === text || item.attributes('aria-label') === text)
  expect(button, text).toBeDefined()
  await button!.trigger('click')
  await flushPromises()
}
const confirmAuthorize = async (wrapper: VueWrapper) => {
  await click(wrapper, '授权')
  const confirm = wrapper
    .get('.qms-inline-confirm[aria-label*="授权"]')
    .findAll('button')
    .find((item) => item.text() === '前往授权')
  expect(confirm, '前往授权').toBeDefined()
  await confirm!.trigger('click')
  await flushPromises()
}
const confirmDelete = async (wrapper: VueWrapper) => {
  await click(wrapper, '删除账号')
  const confirm = wrapper
    .get('.qms-inline-confirm[aria-label*="删除账号"]')
    .findAll('button')
    .find((item) => item.text() === '确定删除')
  expect(confirm, '确定删除').toBeDefined()
  await confirm!.trigger('click')
  await flushPromises()
}
const dialog = (wrapper: VueWrapper, title: string) =>
  wrapper.findAllComponents(ElDialog).find((item) => item.props('title') === title)!
const openAddForm = async (wrapper: VueWrapper, source = '115') => {
  await click(wrapper, '添加账号')
  const form = dialog(wrapper, '添加账号')
  await form.get('select').setValue(source)
  if (source !== 'openlist')
    await form.get('input[placeholder="请输入账号备注"]').setValue('保留备注')
  return form
}
const prepareReplacement = async (wrapper: VueWrapper, payload = replacement) => {
  await click(wrapper, '更换授权')
  wrapper.getComponent(V115AuthorizationChangeDialog).vm.$emit('confirmed', payload)
  await flushPromises()
}
const deferred = <T>() => {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

beforeEach(() => {
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessageBox, 'confirm')
  vi.spyOn(console, 'error').mockImplementation(() => undefined)
  vi.spyOn(window, 'open').mockReturnValue(null)
  vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
  window.history.replaceState({}, '', '/')
  window.sessionStorage.clear()
})
afterEach(async () => {
  wrappers.splice(0).forEach((wrapper) => wrapper.unmount())
  await flushPromises()
  vi.useRealTimers()
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('云盘账号请求失败', () => {
  it.each([true, false])('删除成功的消息存在=%s 时保留操作反馈和警告', async (hasMessage) => {
    const transport = createHTTP(() => ({
      status: 200,
      data: {
        status: 200,
        data: null,
        ...(hasMessage ? { message: '服务端账号删除结果' } : {}),
        warnings: ['账号删除提醒'],
      },
    }))
    const wrapper = await mountPage(transport)
    await confirmDelete(wrapper)
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    expect(transport.calls('/api/account/delete')).toHaveLength(1)
    expect(transport.calls('/api/account/list')).toHaveLength(2)
    if (hasMessage)
      expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith('服务端账号删除结果；账号删除提醒')
    else {
      expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(
        expect.stringMatching(/.+；账号删除提醒$/),
      )
    }
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('无响应时保留添加输入且只显示安全提示，不再次抛出 TypeError', async () => {
    const transport = createHTTP((config) => {
      throw new AxiosError('credential-private', 'ERR_NETWORK', config)
    })
    const wrapper = await mountPage(transport)
    const form = await openAddForm(wrapper)
    await click(form, '添加账号')

    expect(form.props('modelValue')).toBe(true)
    expect(form.get<HTMLInputElement>('input[placeholder="请输入账号备注"]').element.value).toBe(
      '保留备注',
    )
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
      '无法获取服务器响应，请检查网络连接、服务状态或访问配置',
    )
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(transport.calls('/api/account/list')).toHaveLength(1)
    expect(console.error).toHaveBeenCalledExactlyOnceWith('添加账号失败', {
      method: 'POST',
      path: '/api/account/add',
    })
  })

  it.each([
    [failure('创建开放平台账号失败：账号备注已存在，请换一个'), '账号备注已存在，请换一个'],
    [failure(), '账号操作失败，请稍后重试'],
    [
      failure('private', 403, 'REQUEST_ORIGIN_INVALID'),
      '访问地址校验失败。使用反向代理时，请检查域名、协议和端口的转发配置',
    ],
    [
      failure('CSRF 校验失败', 403, 'CSRF_TOKEN_INVALID'),
      '请求安全校验失败，请刷新页面后重试；若问题持续，请重新登录',
    ],
  ])('添加失败保留输入且不刷新列表：%s', async (reply, message) => {
    const transport = createHTTP(() => reply)
    const wrapper = await mountPage(transport)
    const form = await openAddForm(wrapper)
    await click(form, '添加账号')
    expect(form.props('modelValue')).toBe(true)
    expect(form.get<HTMLInputElement>('input[placeholder="请输入账号备注"]').element.value).toBe(
      '保留备注',
    )
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(message)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(transport.calls('/api/account/list')).toHaveLength(1)
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('private')
  })

  it.each(['cancelled', 'handled'])('添加请求 %s 时静默且保留表单', async (kind) => {
    const transport = createHTTP((config) => {
      const error =
        kind === 'cancelled'
          ? new CanceledError()
          : new AxiosError(
              'private',
              '',
              config,
              {},
              { ...failure('', 401), headers: {}, statusText: '', config },
            )
      if (kind === 'handled') markAuthInvalidationHandled(error)
      throw error
    })
    const wrapper = await mountPage(transport)
    const form = await openAddForm(wrapper)
    await click(form, '添加账号')
    expect(form.props('modelValue')).toBe(true)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('账号创建在途时禁用确认并阻止重复提交，失败后允许重试', async () => {
    const pending = deferred<Reply>()
    const transport = createHTTP(() => pending.promise)
    const wrapper = await mountPage(transport)
    const form = await openAddForm(wrapper)
    const confirm = () =>
      form.findAllComponents(ElButton).find((button) => button.text() === '添加账号')!
    confirm().vm.$emit('click', new MouseEvent('click'))
    confirm().vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(confirm().props('loading')).toBe(true)
    expect(transport.calls('/api/account/add')).toHaveLength(1)
    pending.resolve(failure())
    await flushPromises()
    expect(confirm().props('loading')).toBe(false)
    expect(form.props('modelValue')).toBe(true)
    confirm().vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(transport.calls('/api/account/add')).toHaveLength(2)
  })

  it('账号编辑保存期间禁用确认并阻止重复提交，失败后允许重试', async () => {
    const pending = deferred<Reply>()
    let updateAttempts = 0
    const transport = createHTTP((config) => {
      if (config.url === '/api/account/update') {
        updateAttempts += 1
        return updateAttempts === 1 ? pending.promise : success()
      }
      return success()
    })
    const wrapper = await mountPage(transport)
    await click(wrapper, '编辑账号')
    const form = dialog(wrapper, '编辑账号')
    const confirm = () =>
      form.findAllComponents(ElButton).find((button) => button.text() === '保存修改')!

    confirm().vm.$emit('click', new MouseEvent('click'))
    confirm().vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(confirm().props('loading')).toBe(true)
    expect(transport.calls('/api/account/update')).toHaveLength(1)

    pending.resolve(failure())
    await flushPromises()
    expect(confirm().props('loading')).toBe(false)
    expect(form.props('modelValue')).toBe(true)

    confirm().vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(transport.calls('/api/account/update')).toHaveLength(2)
    expect(form.props('modelValue')).toBe(false)
  })

  it('成功后才关闭、清空表单并刷新列表，保留授权来源与服务端消息', async () => {
    const message = '服务器确认已保存测试账号'
    const transport = createHTTP(() => ({
      status: 200,
      data: { status: 200, data: null, message },
    }))
    const wrapper = await mountPage(transport)
    await click(await openAddForm(wrapper), '添加账号')
    expect(JSON.parse(transport.calls('/api/account/add')[0]!.data)).toEqual({
      source_type: '115',
      name: '保留备注',
      app_id: '100197849',
      app_id_name: 'QMediaSync',
      auth_source_type: 'built_in_appid',
      auth_provider: 'official_pkce',
    })
    expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith(message)
    expect(transport.calls('/api/account/list')).toHaveLength(2)
    await click(wrapper, '添加账号')
    expect(
      dialog(wrapper, '添加账号').get<HTMLInputElement>('input[placeholder="请输入账号备注"]')
        .element.value,
    ).toBe('')
  })

  it('OpenList 创建失败保留凭据，日志中不包含凭据', async () => {
    const transport = createHTTP(() => failure())
    const wrapper = await mountPage(transport)
    const form = await openAddForm(wrapper, 'openlist')
    await form
      .get('input[placeholder="请输入 OpenList 地址：http://ip:5244"]')
      .setValue('https://openlist.example')
    await form.get('input[placeholder="请输入用户名"]').setValue('account-user')
    await form.get('input[placeholder="请输入密码"]').setValue('password-private')
    await click(form, '添加账号')
    expect(JSON.parse(transport.calls('/api/account/openlist')[0]!.data)).toEqual({
      source_type: 'openlist',
      name: '',
      base_url: 'https://openlist.example',
      auth_type: 'password',
      username: 'account-user',
      password: 'password-private',
    })
    expect(form.get<HTMLInputElement>('input[placeholder="请输入密码"]').element.value).toBe(
      'password-private',
    )
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('账号操作失败，请稍后重试')
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('private')
  })

  it('账号保存的应用警告保留服务端确认，不误报完全成功', async () => {
    const message = '服务器确认已保存测试账号'
    const warning = '测试账号配置应用需要重试'
    const transport = createHTTP(() => ({
      status: 200,
      data: { status: 200, data: null, message, warnings: [warning] },
    }))
    const wrapper = await mountPage(transport)
    await click(wrapper, '编辑账号')
    await click(dialog(wrapper, '编辑账号'), '保存修改')
    expect(ElMessage.warning).toHaveBeenCalledWith(`${message}；${warning}`)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(transport.calls('/api/account/list')).toHaveLength(2)
  })

  it('OpenList 编辑凭据失败不继续保存资料，保留修改输入', async () => {
    const transport = createHTTP(
      () => failure(),
      [
        {
          ...account,
          source_type: 'openlist',
          auth_type: 'token',
          base_url: 'https://old.example',
        },
      ],
    )
    const wrapper = await mountPage(transport)
    await click(wrapper, '编辑账号')
    const form = dialog(wrapper, '编辑 OpenList 账号')
    await form.get('input[placeholder="请输入令牌"]').setValue('token-private')
    await click(form, '保存修改')
    expect(JSON.parse(transport.calls('/api/account/openlist')[0]!.data)).toEqual({
      id: 42,
      base_url: 'https://old.example',
      auth_type: 'token',
      token: 'token-private',
    })
    expect(transport.calls('/api/account/update')).toHaveLength(0)
    expect(form.props('modelValue')).toBe(true)
    expect(form.get<HTMLInputElement>('input[placeholder="请输入令牌"]').element.value).toBe(
      'token-private',
    )
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it.each([true, false])(
    'OpenList 配置已保存但备注冲突时保留已确认结果，消息存在=%s',
    async (hasMessage) => {
      const savedMessage = '服务端确认测试连接已保存'
      const warning = '测试连接应用提醒'
      const errorMessage = '服务端拒绝测试备注重复'
      const transport = createHTTP(
        (config) =>
          config.url === '/api/account/openlist'
            ? {
                status: 200,
                data: {
                  status: 200,
                  data: null,
                  ...(hasMessage ? { message: savedMessage } : {}),
                  warnings: [warning],
                },
              }
            : failure(errorMessage, 409, 'ACCOUNT_NAME_TAKEN'),
        [
          {
            ...account,
            source_type: 'openlist',
            auth_type: 'token',
            base_url: 'https://old.example',
          },
        ],
      )
      const wrapper = await mountPage(transport)
      await click(wrapper, '编辑账号')
      const form = dialog(wrapper, '编辑 OpenList 账号')
      await form.get('input[placeholder="请输入令牌"]').setValue('token-private')
      await form.get('input[placeholder="请输入账号备注"]').setValue('测试重复备注')
      await click(form, '保存修改')

      expect(transport.calls('/api/account/openlist')).toHaveLength(1)
      expect(transport.calls('/api/account/update')).toHaveLength(1)
      expect(transport.calls('/api/account/list')).toHaveLength(1)
      expect(form.props('modelValue')).toBe(true)
      expect(form.get<HTMLInputElement>('input[placeholder="请输入令牌"]').element.value).toBe(
        'token-private',
      )
      expect(form.get<HTMLInputElement>('input[placeholder="请输入账号备注"]').element.value).toBe(
        '测试重复备注',
      )
      if (hasMessage)
        expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
          `${savedMessage}；${warning}：${errorMessage}`,
        )
      else {
        expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
          expect.stringMatching(new RegExp(`.+已保存；${warning}：${errorMessage}$`)),
        )
      }
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.warning).not.toHaveBeenCalled()
      expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('token-private')
    },
  )

  it.each(['编辑账号', '删除账号'])('%s 的请求失败不成功、不刷新', async (action) => {
    const transport = createHTTP(() => failure())
    const wrapper = await mountPage(transport)
    if (action === '删除账号') {
      await confirmDelete(wrapper)
      expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    } else {
      await click(wrapper, action)
      const form = dialog(wrapper, '编辑账号')
      await form.get('input[placeholder="请输入账号备注"]').setValue('修改保留')
      await click(form, '保存修改')
      expect(form.props('modelValue')).toBe(true)
      expect(form.get<HTMLInputElement>('input[placeholder="请输入账号备注"]').element.value).toBe(
        '修改保留',
      )
    }
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('账号操作失败，请稍后重试')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(transport.calls('/api/account/list')).toHaveLength(1)
  })

  it.each(['button', 'escape'] as const)(
    '删除账号使用就地气泡确认，通过 %s 取消不发送请求且不弹 ElMessageBox',
    async (mode) => {
      const transport = createHTTP()
      const wrapper = await mountPage(transport)
      await click(wrapper, '删除账号')
      const popover = wrapper.get('.qms-inline-confirm[aria-label*="删除账号"]')
      if (mode === 'button') {
        const cancel = popover.findAll('button').find((item) => item.text() === '取消')!
        await cancel.trigger('click')
      } else {
        window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
      }
      await flushPromises()
      expect(ElMessageBox.confirm).not.toHaveBeenCalled()
      expect(transport.calls('/api/account/delete')).toHaveLength(0)
    },
  )

  it('删除账号在途时禁用按钮并防止重入重复提交，列表刷新后仍保持按 ID 索引的删除锁', async () => {
    const pending = deferred<Reply>()
    const transport = createHTTP((config) =>
      config.url === '/api/account/delete' ? pending.promise : success(),
    )
    const wrapper = await mountPage(transport)
    await confirmDelete(wrapper)

    const deleteBtn = () => wrapper.get('button[aria-label="删除账号"]')
    expect(deleteBtn().classes()).toContain('is-loading')
    expect(deleteBtn().attributes('disabled')).toBeDefined()

    // 列表刷新替换行对象后，同 ID 账号的删除锁仍保留
    wrapper.getComponent(V115AuthorizationDialog).vm.$emit('confirmed')
    await flushPromises()
    expect(transport.calls('/api/account/list')).toHaveLength(2)
    expect(deleteBtn().classes()).toContain('is-loading')
    expect(deleteBtn().attributes('disabled')).toBeDefined()
    await deleteBtn().trigger('click')
    await flushPromises()
    expect(transport.calls('/api/account/delete')).toHaveLength(1)

    pending.resolve(failure())
    await flushPromises()
    expect(deleteBtn().classes()).not.toContain('is-loading')
  })

  it('账号列表刷新失败保留现有账号快照，不清空已加载列表', async () => {
    let listCalls = 0
    const transport = createHTTP()
    transport.request.mockImplementation(async (config) => {
      if (config.url === '/api/account/list') {
        listCalls += 1
        const reply = listCalls === 1 ? success([account]) : failure('暂时无法连接服务')
        const response = { ...reply, config, headers: {}, statusText: '' }
        if (reply.status >= 400) {
          throw new AxiosError('Request failed', 'ERR_BAD_RESPONSE', config, {}, response)
        }
        return response
      }
      return { ...success(), config, headers: {}, statusText: '' }
    })
    const wrapper = await mountPage(transport)
    expect(wrapper.findAll('.account-card')).toHaveLength(1)
    expect(wrapper.text()).toContain('我的网盘')

    wrapper.getComponent(V115AuthorizationDialog).vm.$emit('confirmed')
    await flushPromises()
    expect(listCalls).toBe(2)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('暂时无法连接服务')
    expect(wrapper.findAll('.account-card')).toHaveLength(1)
    expect(wrapper.text()).toContain('我的网盘')
  })

  it('新建 115 扫码账号清空 APP ID 或留空自定义 APP ID 时拦截提交', async () => {
    const transport = createHTTP()
    const wrapper = await mountPage(transport)
    const form = await openAddForm(wrapper, '115')
    const selector = form.getComponent(V115AppSelector)

    selector.vm.$emit('update:selectedQrApp', { appId: '', appName: '' })
    await click(form, '添加账号')
    expect(ElMessage.warning).toHaveBeenLastCalledWith('请选择 115 开放平台 APP ID')
    expect(transport.calls('/api/account/add')).toHaveLength(0)

    selector.vm.$emit('update:selectedQrApp', { appId: 'custom', appName: '自定义 APP ID' })
    selector.vm.$emit('update:customAppId', '  ')
    await click(form, '添加账号')
    expect(ElMessage.warning).toHaveBeenLastCalledWith('请填写自定义 APP ID')
    expect(transport.calls('/api/account/add')).toHaveLength(0)
  })

  it('账号表单弹窗禁用遮罩关闭、采用响应式宽度，支持添加/编辑表单回车提交并在途锁定关闭', async () => {
    const addPending = deferred<Reply>()
    const editPending = deferred<Reply>()
    const transport = createHTTP((config) => {
      if (config.url === '/api/account/add') return addPending.promise
      if (config.url === '/api/account/update') return editPending.promise
      return success()
    })
    const wrapper = await mountPage(transport)
    const editBtn = wrapper.get('button[aria-label="编辑账号"]')
    const deleteBtn = wrapper.get('button[aria-label="删除账号"]')
    expect(editBtn.classes()).toContain('qms-card-tool')
    expect(editBtn.classes()).toContain('is-circle')
    expect(deleteBtn.classes()).toContain('qms-card-tool')
    expect(deleteBtn.classes()).toContain('qms-card-tool--danger')

    const addDialog = await openAddForm(wrapper)
    expect(addDialog.props('closeOnClickModal')).toBe(false)
    expect(addDialog.props('width')).toBe('var(--qms-dialog-width-md)')
    expect(addDialog.find('form button[type="submit"]').exists()).toBe(true)

    const addSubmit = new Event('submit', { bubbles: true, cancelable: true })
    addDialog.get('form').element.dispatchEvent(addSubmit)
    await flushPromises()
    expect(addSubmit.defaultPrevented).toBe(true)
    expect(transport.calls('/api/account/add')).toHaveLength(1)

    const addCancel = addDialog
      .findAllComponents(ElButton)
      .find((button) => button.text() === '取消')!
    expect(addCancel.props('disabled')).toBe(true)
    expect(addDialog.props('showClose')).toBe(false)
    expect(addDialog.props('closeOnPressEscape')).toBe(false)
    const addDone = vi.fn()
    addDialog.props('beforeClose')?.(addDone)
    expect(addDone).not.toHaveBeenCalled()
    addDialog.vm.$emit('update:modelValue', false)
    await flushPromises()
    expect(addDialog.props('modelValue')).toBe(true)

    addPending.resolve(success())
    await flushPromises()
    expect(addDialog.props('modelValue')).toBe(false)

    await click(wrapper, '编辑账号')
    const editDialog = dialog(wrapper, '编辑账号')
    expect(editDialog.props('closeOnClickModal')).toBe(false)
    expect(editDialog.props('width')).toBe('var(--qms-dialog-width-md)')
    expect(editDialog.find('form button[type="submit"]').exists()).toBe(true)

    const editSubmit = new Event('submit', { bubbles: true, cancelable: true })
    editDialog.get('form').element.dispatchEvent(editSubmit)
    await flushPromises()
    expect(editSubmit.defaultPrevented).toBe(true)
    expect(transport.calls('/api/account/update')).toHaveLength(1)

    const editCancel = editDialog
      .findAllComponents(ElButton)
      .find((button) => button.text() === '取消')!
    expect(editCancel.props('disabled')).toBe(true)
    expect(editDialog.props('showClose')).toBe(false)
    expect(editDialog.props('closeOnPressEscape')).toBe(false)
    const editDone = vi.fn()
    editDialog.props('beforeClose')?.(editDone)
    expect(editDone).not.toHaveBeenCalled()
    editDialog.vm.$emit('update:modelValue', false)
    await flushPromises()
    expect(editDialog.props('modelValue')).toBe(true)

    editPending.resolve(success())
    await flushPromises()
    expect(editDialog.props('modelValue')).toBe(false)
  })

  it.each([
    {
      label: '内置 115 应用',
      row: {
        ...account,
        auth_source_type: 'built_in_appid' as const,
        auth_provider: 'official_pkce' as const,
        app_id: '100197849',
        app_id_name: 'QMediaSync',
      },
      editable: false,
    },
    {
      label: '第三方 115 应用',
      row: {
        ...account,
        auth_source_type: 'third_party_service' as const,
        auth_provider: 'moviepilot' as const,
        app_id: 'moviepilot',
        app_id_name: 'MoviePilot',
      },
      editable: false,
    },
    {
      label: '自定义 115 应用',
      row: {
        ...account,
        auth_source_type: 'custom_appid' as const,
        auth_provider: 'official_pkce' as const,
        app_id: '999999',
        app_id_name: '自建应用',
      },
      editable: true,
    },
  ])('编辑 $label 时按 auth_source_type 控制应用名展示与提交', async ({ row, editable }) => {
    const transport = createHTTP(() => success(), [row])
    const wrapper = await mountPage(transport)
    await click(wrapper, '编辑账号')
    const editDialog = dialog(wrapper, '编辑账号')

    const appNameInput = editDialog.find('input[placeholder="请输入应用名，可留空"]')
    expect(appNameInput.exists()).toBe(editable)

    if (editable) {
      await appNameInput.setValue('更新后的自建应用')
    }
    await click(editDialog, '保存修改')

    const payload = JSON.parse(transport.calls('/api/account/update')[0]!.data)
    if (editable) {
      expect(payload).toEqual({ id: row.id, name: row.name, app_id_name: '更新后的自建应用' })
    } else {
      expect(payload).toEqual({ id: row.id, name: row.name })
      expect(payload).not.toHaveProperty('app_id_name')
    }
  })

  it('编辑账号提交前校验空白或超长备注及 OpenList 空白地址并零请求拦截', async () => {
    // 1. 普通账号编辑：空白、纯空格和超过 64 字符的备注均弹出警告且不发送请求
    const standardTransport = createHTTP()
    const standardWrapper = await mountPage(standardTransport)
    await click(standardWrapper, '编辑账号')
    const editDialog = dialog(standardWrapper, '编辑账号')
    const nameInput = editDialog.get('input[placeholder="请输入账号备注"]')

    for (const [badName, expectedWarning] of [
      ['', '请先填写账号备注'],
      ['   ', '请先填写账号备注'],
      ['a'.repeat(65), '账号备注不能超过 64 个字符'],
    ] as const) {
      vi.mocked(ElMessage.warning).mockClear()
      await nameInput.setValue(badName)
      await click(editDialog, '保存修改')

      expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(expectedWarning)
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(editDialog.props('modelValue')).toBe(true)
      expect(standardTransport.calls('/api/account/update')).toHaveLength(0)
      expect(standardTransport.calls('/api/account/openlist')).toHaveLength(0)
      expect(standardTransport.calls('/api/account/list')).toHaveLength(1)
    }

    // 2. OpenList 账号编辑：空白或纯空格访问地址弹出警告且不发送任何写请求
    const openListTransport = createHTTP(
      () => success(),
      [
        {
          ...account,
          source_type: 'openlist',
          auth_type: 'token',
          base_url: 'https://old.example',
        },
      ],
    )
    const openListWrapper = await mountPage(openListTransport)
    await click(openListWrapper, '编辑账号')
    const openListDialog = dialog(openListWrapper, '编辑 OpenList 账号')
    const baseUrlInput = openListDialog.get(
      'input[placeholder="请输入 OpenList 地址：http://ip:5244"]',
    )

    for (const badUrl of ['', '   ']) {
      vi.mocked(ElMessage.warning).mockClear()
      await baseUrlInput.setValue(badUrl)
      await click(openListDialog, '保存修改')

      expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith('请先填写 OpenList 访问地址')
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(openListDialog.props('modelValue')).toBe(true)
      expect(openListTransport.calls('/api/account/openlist')).toHaveLength(0)
      expect(openListTransport.calls('/api/account/update')).toHaveLength(0)
      expect(openListTransport.calls('/api/account/list')).toHaveLength(1)
    }
  })
})

describe('网盘状态请求和列表生命周期', () => {
  const authorizedAccount = { ...account, authorized: true }
  const otherAccount: CloudAccount = {
    ...authorizedAccount,
    id: 43,
    source_type: 'baidupan',
    name: '另一个网盘',
  }
  const statusReply = (member_level: string) =>
    success({
      user_id: 'status-user',
      username: '状态用户',
      used_space: 1024,
      total_space: 2048,
      member_level,
      expire_time: '',
    } satisfies CloudDiskStatus)
  const refreshButtons = (wrapper: VueWrapper) =>
    wrapper.findAllComponents(ElButton).filter((button) => button.text() === '刷新')

  it.each(['success', 'failure'])(
    '删除最后一个账号后，在途状态 %s 不抛错、不提示',
    async (result) => {
      const pending = deferred<Reply>()
      const rows = [authorizedAccount]
      const transport = createHTTP((config) => {
        if (config.url?.endsWith('/status')) return pending.promise
        if (config.url === '/api/account/delete') rows.splice(0)
        return success()
      }, rows)
      const wrapper = await mountPage(transport)
      expect(refreshButtons(wrapper)[0]!.props('loading')).toBe(true)

      await confirmDelete(wrapper)
      expect(wrapper.findAll('.account-card')).toHaveLength(0)
      expect(wrapper.text()).toContain('暂无网盘账号')

      pending.resolve(result === 'success' ? statusReply('过期会员') : failure())
      await flushPromises()
      expect(wrapper.findAll('.account-card')).toHaveLength(0)
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
    },
  )

  it.each([
    { name: '同 ID 的新账号快照', initial: [authorizedAccount], next: [authorizedAccount] },
    { name: '另一个账号', initial: [authorizedAccount], next: [otherAccount] },
    {
      name: '账号顺序变化',
      initial: [authorizedAccount, otherAccount],
      next: [otherAccount, authorizedAccount],
    },
    {
      name: '列表缩短',
      initial: [authorizedAccount, otherAccount],
      next: [otherAccount],
    },
  ])('列表刷新为 $name 后，旧结果不影响当前状态和 loading', async ({ initial, next }) => {
    const requests: Array<ReturnType<typeof deferred<Reply>>> = []
    const rows = [...initial]
    const transport = createHTTP((config) => {
      if (!config.url?.endsWith('/status')) return success()
      const pending = deferred<Reply>()
      requests.push(pending)
      return pending.promise
    }, rows)
    const wrapper = await mountPage(transport)
    const oldRequests = requests.splice(0)
    expect(oldRequests).toHaveLength(initial.length)

    rows.splice(0, rows.length, ...next)
    wrapper.getComponent(V115AuthorizationDialog).vm.$emit('confirmed')
    await flushPromises()
    expect(requests).toHaveLength(next.length)
    expect(wrapper.findAll('.card-name').map((card) => card.text())).toEqual(
      next.map((row) => row.name),
    )

    oldRequests.forEach((request) => request.resolve(statusReply('过期会员')))
    await flushPromises()
    expect(refreshButtons(wrapper).map((button) => button.props('loading'))).toEqual(
      next.map(() => true),
    )
    expect(wrapper.text()).not.toContain('过期会员')
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()

    requests.forEach((request, index) => request.resolve(statusReply(`当前会员 ${index}`)))
    await flushPromises()
    wrapper.findAll('.account-card').forEach((card, index) => {
      expect(card.text()).toContain(`当前会员 ${index}`)
    })
    expect(refreshButtons(wrapper).map((button) => button.props('loading'))).toEqual(
      next.map(() => false),
    )
  })

  it('列表替换后旧状态失败静默，当前状态失败只记录诊断并结束 loading', async () => {
    const oldRequest = deferred<Reply>()
    const currentRequest = deferred<Reply>()
    let requestCount = 0
    const transport = createHTTP(
      () => (++requestCount === 1 ? oldRequest.promise : currentRequest.promise),
      [authorizedAccount],
    )
    const wrapper = await mountPage(transport)
    wrapper.getComponent(V115AuthorizationDialog).vm.$emit('confirmed')
    await flushPromises()

    oldRequest.resolve(failure())
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
    expect(refreshButtons(wrapper)[0]!.props('loading')).toBe(true)

    currentRequest.resolve(failure())
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).toHaveBeenCalledExactlyOnceWith(
      '获取网盘状态失败',
      expect.objectContaining({
        method: 'GET',
        path: '/api/115/status',
        status: 500,
      }),
    )
    expect(refreshButtons(wrapper)[0]!.props('loading')).toBe(false)
    expect(wrapper.text()).toContain('暂无状态信息')
  })

  it.each([
    { result: 'success', order: '旧请求先完成' },
    { result: 'failure', order: '旧请求先完成' },
    { result: 'success', order: '新请求先完成' },
    { result: 'failure', order: '新请求先完成' },
  ])('同一账号再次刷新：$order，旧请求 $result 不干扰新请求', async ({ result, order }) => {
    const oldRequest = deferred<Reply>()
    const currentRequest = deferred<Reply>()
    let requestCount = 0
    const transport = createHTTP(
      () => (++requestCount === 1 ? oldRequest.promise : currentRequest.promise),
      [authorizedAccount],
    )
    const wrapper = await mountPage(transport)
    // 通过按钮的公开事件重入同一行，不读取或改写页面内部状态。
    refreshButtons(wrapper)[0]!.vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(transport.calls('/api/115/status')).toHaveLength(2)

    const resolveOld = async () => {
      oldRequest.resolve(result === 'success' ? statusReply('过期会员') : failure())
      await flushPromises()
      expect(wrapper.text()).not.toContain('过期会员')
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
    }
    if (order === '旧请求先完成') {
      await resolveOld()
      expect(refreshButtons(wrapper)[0]!.props('loading')).toBe(true)
    }

    currentRequest.resolve(statusReply('当前会员'))
    await flushPromises()
    expect(wrapper.text()).toContain('当前会员')
    expect(refreshButtons(wrapper)[0]!.props('loading')).toBe(false)

    if (order === '新请求先完成') await resolveOld()
    expect(wrapper.text()).toContain('当前会员')
    expect(refreshButtons(wrapper)[0]!.props('loading')).toBe(false)
  })

  it('批量状态查询失败静默，手动刷新失败给出提示并结束加载', async () => {
    const transport = createHTTP(() => failure(), [authorizedAccount])
    const wrapper = await mountPage(transport)
    expect(ElMessage.error).not.toHaveBeenCalled()
    refreshButtons(wrapper)[0]!.vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('账号操作失败，请稍后重试')
    expect(refreshButtons(wrapper)[0]!.props('loading')).toBe(false)
  })

  it.each(['success', 'failure'])('页面卸载后在途状态 %s 保持静默', async (result) => {
    const pending = deferred<Reply>()
    const transport = createHTTP(() => pending.promise, [authorizedAccount])
    const wrapper = await mountPage(transport)
    wrapper.unmount()

    pending.resolve(result === 'success' ? statusReply('过期会员') : failure())
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
    expect(transport.calls('/api/115/status')).toHaveLength(1)
  })

  it.each(['success', 'failure'])('卸载后账号列表 %s 不再请求状态或提示错误', async (result) => {
    const pending = deferred<Reply>()
    const transport = createHTTP()
    transport.request.mockImplementationOnce(async (config) => ({
      ...(await pending.promise),
      config,
      headers: {},
      statusText: '',
    }))
    const wrapper = await mountPage(transport)
    expect(transport.calls('/api/account/list')).toHaveLength(1)
    wrapper.unmount()

    pending.resolve(result === 'success' ? success([authorizedAccount]) : failure())
    await flushPromises()
    expect(transport.calls('/api/115/status')).toHaveLength(0)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('并发加载账号列表时拒绝过期响应，刷新已有列表不闪烁底部加载卡片', async () => {
    const staleList = deferred<Reply>()
    const latestList = deferred<Reply>()
    let listCall = 0
    const transport = createHTTP()
    transport.request.mockImplementation(async (config) => {
      if (config.url === '/api/account/list') {
        listCall += 1
        const reply =
          listCall === 1
            ? success([account])
            : listCall === 2
              ? await staleList.promise
              : await latestList.promise
        return { ...reply, config, headers: {}, statusText: '' }
      }
      return { ...success(), config, headers: {}, statusText: '' }
    })

    const wrapper = await mountPage(transport)
    // 连续触发两次并发 loadAccounts（第二次覆盖第一次）
    wrapper.getComponent(V115AuthorizationDialog).vm.$emit('confirmed')
    wrapper.getComponent(V115AuthorizationDialog).vm.$emit('confirmed')
    await flushPromises()
    expect(transport.calls('/api/account/list')).toHaveLength(3)
    // 刷新已有账号列表时不应闪烁 ListStateBlock 加载态
    expect(wrapper.find('.qms-list-state--loading').exists()).toBe(false)
    expect(wrapper.findAll('.account-card')).toHaveLength(1)

    // 旧请求先返回：不得覆写列表
    staleList.resolve(success([{ ...account, id: 100, name: '过期账号' }]))
    await flushPromises()
    expect(wrapper.text()).not.toContain('过期账号')
    expect(wrapper.find('.qms-list-state--loading').exists()).toBe(false)

    // 最新请求返回：更新列表
    latestList.resolve(success([{ ...account, id: 101, name: '最新账号' }]))
    await flushPromises()
    expect(wrapper.text()).toContain('最新账号')
    expect(wrapper.find('.qms-list-state--loading').exists()).toBe(false)
  })

  it('首屏列表为空加载期间通过 ListStateBlock 展示加载态，并发过期响应不提前结束加载', async () => {
    const staleList = deferred<Reply>()
    const latestList = deferred<Reply>()
    let listCall = 0
    const transport = createHTTP()
    transport.request.mockImplementation(async (config) => {
      if (config.url === '/api/account/list') {
        listCall += 1
        const reply = listCall === 1 ? await staleList.promise : await latestList.promise
        return { ...reply, config, headers: {}, statusText: '' }
      }
      return { ...success(), config, headers: {}, statusText: '' }
    })

    const wrapper = mount(AppCloudAccounts, {
      attachTo: document.body,
      global: {
        provide: { [httpKey]: transport.http },
        stubs: {
          PageHeader: { template: '<header><slot name="actions"/><slot name="stats"/></header>' },
          PageStats: true,
          V115AppSelector: true,
          V115AuthorizationDialog: true,
          V115AuthorizationChangeDialog: true,
          teleport: true,
        },
      },
    })
    wrappers.push(wrapper)
    await flushPromises()
    expect(wrapper.find('.qms-list-state--loading').exists()).toBe(true)

    wrapper.getComponent(V115AuthorizationDialog).vm.$emit('confirmed')
    await flushPromises()
    expect(transport.calls('/api/account/list')).toHaveLength(2)

    staleList.resolve(success([{ ...account, id: 100, name: '过期账号' }]))
    await flushPromises()
    expect(wrapper.text()).not.toContain('过期账号')
    expect(wrapper.find('.qms-list-state--loading').exists()).toBe(true)

    latestList.resolve(success([{ ...account, id: 101, name: '最新账号' }]))
    await flushPromises()
    expect(wrapper.text()).toContain('最新账号')
    expect(wrapper.find('.qms-list-state--loading').exists()).toBe(false)
  })
})

describe('云盘 OAuth 请求和生命周期', () => {
  it('OpenList 账号不显示授权按钮', async () => {
    const wrapper = await mountPage(
      createHTTP(undefined, [{ ...account, source_type: 'openlist' }]),
    )
    expect(wrapper.findAll('button').map((button) => button.text())).not.toContain('授权')
  })

  it.each(['115', 'baidupan'] as const)('%s 获取地址失败不跳转且安全提示', async (source_type) => {
    const transport = createHTTP(
      () => failure('private', 403, 'CSRF_TOKEN_INVALID'),
      [{ ...account, source_type }],
    )
    const wrapper = await mountPage(transport)
    await confirmAuthorize(wrapper)
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    expect(transport.calls(`/api/${source_type}/oauth-url`)[0]!.params).toEqual({
      account_id: 42,
      redirect_url: window.location.href,
    })
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
      '请求安全校验失败，请刷新页面后重试；若问题持续，请重新登录',
    )
    expect(window.open).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it.each(['button', 'escape'] as const)(
    '通过 %s 取消授权就地气泡确认不请求、不提示',
    async (mode) => {
      const transport = createHTTP()
      const wrapper = await mountPage(transport)
      await click(wrapper, '授权')
      if (mode === 'button') {
        const cancel = wrapper
          .get('.qms-inline-confirm[aria-label*="授权"]')
          .findAll('button')
          .find((item) => item.text() === '取消')!
        await cancel.trigger('click')
      } else {
        window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
      }
      await flushPromises()
      expect(ElMessageBox.confirm).not.toHaveBeenCalled()
      expect(transport.calls('/api/115/oauth-url')).toHaveLength(0)
      expect(ElMessage.error).not.toHaveBeenCalled()
    },
  )

  it('115 PKCE 账号直接打开二维码授权弹窗而不经过 OAuth 跳转气泡确认', async () => {
    const transport = createHTTP(undefined, [
      { ...account, auth_source_type: 'built_in_appid', auth_provider: 'official_pkce' },
    ])
    const wrapper = await mountPage(transport)
    await click(wrapper, '授权')
    expect(wrapper.find('.qms-inline-confirm[aria-label*="授权"]').exists()).toBe(false)
    expect(wrapper.getComponent(V115AuthorizationDialog).props('visible')).toBe(true)
  })

  it('更换授权准备在途锁定弹窗、失败保留弹窗不丢草稿、成功后才关闭', async () => {
    const firstAttempt = deferred<Reply>()
    let prepareCalls = 0
    const transport = createHTTP((config) => {
      if (config.url?.endsWith('/prepare')) {
        prepareCalls += 1
        return prepareCalls === 1
          ? firstAttempt.promise
          : success({ authorization_id: 'retry-ok', expires_in: 600 })
      }
      if (config.url?.endsWith('/oauth-url')) return oauthURL
      return success()
    })
    const wrapper = await mountPage(transport)
    await click(wrapper, '更换授权')
    const changeDialog = () => wrapper.getComponent(V115AuthorizationChangeDialog)
    expect(changeDialog().props('visible')).toBe(true)
    expect(changeDialog().props('loading')).toBe(false)

    changeDialog().vm.$emit('confirmed', replacement)
    await flushPromises()
    expect(changeDialog().props('visible')).toBe(true)
    expect(changeDialog().props('loading')).toBe(true)

    firstAttempt.resolve(failure())
    await flushPromises()
    expect(changeDialog().props('visible')).toBe(true)
    expect(changeDialog().props('loading')).toBe(false)
    expect(transport.calls('/api/115/oauth-url')).toHaveLength(0)
    expect(loadPendingV115Authorization()).toBeNull()
    expect(wrapper.get('.card-name').text()).toBe('我的网盘')
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('账号操作失败，请稍后重试')
    expect(ElMessage.success).not.toHaveBeenCalled()

    // 失败后弹窗保持打开，重试成功后才关闭
    changeDialog().vm.$emit('confirmed', replacement)
    await flushPromises()
    expect(changeDialog().props('visible')).toBe(false)
    expect(changeDialog().props('loading')).toBe(false)
    expect(transport.calls('/api/115/oauth-url')).toHaveLength(1)
  })

  it('取消旧更换授权准备后启动新准备，旧准备迟到结算不得提前清空新准备 loading', async () => {
    const firstPrepare = deferred<Reply>()
    const secondPrepare = deferred<Reply>()
    let prepareCalls = 0
    const transport = createHTTP((config) => {
      if (config.url?.endsWith('/prepare')) {
        prepareCalls += 1
        return prepareCalls === 1 ? firstPrepare.promise : secondPrepare.promise
      }
      return success()
    })
    const scope = effectScope()
    const oauth = scope.run(() =>
      useCloudAccountOAuth({
        http: transport.http,
        onAuthorized: vi.fn(),
        onError: vi.fn(),
      }),
    )!
    try {
      await oauth.handleChangeAuthorization(account)
      void oauth.prepareV115AuthorizationChange(replacement)
      expect(oauth.preparingAuthorizationChange.value).toBe(true)

      await oauth.cancelActiveAuthorizationFlow()
      expect(oauth.preparingAuthorizationChange.value).toBe(false)

      await oauth.handleChangeAuthorization(account)
      void oauth.prepareV115AuthorizationChange(replacement)
      expect(oauth.preparingAuthorizationChange.value).toBe(true)

      // 旧准备迟到结算（无论失败或成功）均不得解锁当前在途的新准备
      firstPrepare.resolve(failure())
      await flushPromises()
      expect(oauth.preparingAuthorizationChange.value).toBe(true)

      secondPrepare.resolve(failure())
      await flushPromises()
      expect(oauth.preparingAuthorizationChange.value).toBe(false)
    } finally {
      scope.stop()
    }
  })

  it('更换授权 ID 贯穿准备、地址、状态；业务失败取消会话并停止轮询', async () => {
    vi.useFakeTimers()
    const transport = createHTTP((config) => {
      if (config.url?.endsWith('/prepare'))
        return success({ authorization_id: 'change-id', expires_in: 600 })
      if (config.url?.endsWith('/oauth-url')) return oauthURL
      if (config.url?.endsWith('/oauth-status')) return failure()
      return success()
    })
    const wrapper = await mountPage(transport)
    await prepareReplacement(wrapper)
    expect(JSON.parse(transport.calls('/api/account/authorization/prepare')[0]!.data)).toEqual({
      account_id: 42,
      source_type: '115',
      confirmed: true,
      ...replacement,
    })
    expect(transport.calls('/api/115/oauth-url')[0]!.params).toMatchObject({
      account_id: 42,
      authorization_id: 'change-id',
    })
    await vi.advanceTimersByTimeAsync(3000)
    expect(transport.calls('/api/115/oauth-status')[0]!.params).toEqual({
      account_id: 42,
      state: 'private-state',
      authorization_id: 'change-id',
    })
    expect(JSON.parse(transport.calls('/api/account/authorization/cancel')[0]!.data)).toEqual({
      account_id: 42,
      authorization_id: 'change-id',
    })
    expect(loadPendingV115Authorization()).toBeNull()
    await vi.advanceTimersByTimeAsync(12000)
    expect(transport.calls('/api/115/oauth-status')).toHaveLength(1)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('账号操作失败，请稍后重试')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('private')
  })

  it.each(['cancelled', 'handled'])('OAuth 状态请求 %s 时静默结束并取消会话', async (kind) => {
    vi.useFakeTimers()
    const transport = createHTTP((config) => {
      if (config.url?.endsWith('/prepare'))
        return success({ authorization_id: 'change-id', expires_in: 600 })
      if (config.url?.endsWith('/oauth-url')) return oauthURL
      if (config.url?.endsWith('/oauth-status')) {
        const error =
          kind === 'cancelled'
            ? new CanceledError()
            : new AxiosError(
                'private',
                '',
                config,
                {},
                { ...failure('', 401), headers: {}, statusText: '', config },
              )
        if (kind === 'handled') markAuthInvalidationHandled(error)
        throw error
      }
      return success()
    })
    const wrapper = await mountPage(transport)
    await prepareReplacement(wrapper)
    await vi.advanceTimersByTimeAsync(12000)
    expect(transport.calls('/api/115/oauth-status')).toHaveLength(1)
    expect(transport.calls('/api/account/authorization/cancel')).toHaveLength(1)
    expect(loadPendingV115Authorization()).toBeNull()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('OAuth 未完成继续等待，成功后才刷新账号并消费暂存会话', async () => {
    vi.useFakeTimers()
    let done = false
    const transport = createHTTP((config) => {
      if (config.url?.endsWith('/prepare'))
        return success({ authorization_id: 'change-id', expires_in: 600 })
      if (config.url?.endsWith('/oauth-url')) return oauthURL
      return success({ done })
    })
    const wrapper = await mountPage(transport)
    await prepareReplacement(wrapper)
    await vi.advanceTimersByTimeAsync(3000)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(transport.calls('/api/account/list')).toHaveLength(1)
    expect(loadPendingV115Authorization()?.authorizationId).toBe('change-id')
    done = true
    await vi.advanceTimersByTimeAsync(12000)
    expect(transport.calls('/api/115/oauth-status')).toHaveLength(2)
    expect(transport.calls('/api/account/list')).toHaveLength(2)
    expect(transport.calls('/api/account/authorization/cancel')).toHaveLength(0)
    expect(loadPendingV115Authorization()).toBeNull()
    expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith('授权成功')
  })

  it('直接 OAuth 跳转时保留更换会话，页面卸载不提前取消', async () => {
    const transport = createHTTP((config) =>
      config.url?.endsWith('/prepare')
        ? success({ authorization_id: 'redirect-id', expires_in: 600 })
        : success('https://authorize.example/login'),
    )
    const wrapper = await mountPage(transport)
    await prepareReplacement(wrapper)
    expect(window.location.href).toBe('https://authorize.example/login')
    wrapper.unmount()
    await flushPromises()
    expect(transport.calls('/api/account/authorization/cancel')).toHaveLength(0)
    expect(loadPendingV115Authorization()).toEqual({
      accountId: 42,
      authorizationId: 'redirect-id',
    })
  })

  it('隐藏时暂停、恢复可见继续轮询，请求飞行中不重叠且卸载丢弃旧成功', async () => {
    vi.useFakeTimers()
    const pending = deferred<Reply>()
    const transport = createHTTP((config) =>
      config.url?.endsWith('/oauth-url') ? oauthURL : pending.promise,
    )
    const wrapper = await mountPage(transport)
    await confirmAuthorize(wrapper)
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)
    document.dispatchEvent(new Event('visibilitychange'))
    await vi.advanceTimersByTimeAsync(6000)
    expect(transport.calls('/api/115/oauth-status')).toHaveLength(0)
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    // 恢复可见后应立即补查一次，无需等待 3 秒周期
    expect(transport.calls('/api/115/oauth-status')).toHaveLength(1)
    await vi.advanceTimersByTimeAsync(12000)
    expect(transport.calls('/api/115/oauth-status')).toHaveLength(1)
    wrapper.unmount()
    pending.resolve(success({ done: true }))
    await flushPromises()
    await vi.advanceTimersByTimeAsync(12000)
    expect(transport.calls('/api/115/oauth-status')).toHaveLength(1)
    expect(transport.calls('/api/account/list')).toHaveLength(1)
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('卸载后的旧授权地址不能打开页面或重启轮询', async () => {
    vi.useFakeTimers()
    const pending = deferred<Reply>()
    const transport = createHTTP(() => pending.promise)
    const wrapper = await mountPage(transport)
    await confirmAuthorize(wrapper)
    wrapper.unmount()
    pending.resolve(oauthURL)
    await flushPromises()
    await vi.advanceTimersByTimeAsync(6000)
    expect(window.open).not.toHaveBeenCalled()
    expect(transport.calls('/api/115/oauth-status')).toHaveLength(0)
  })

  it('卸载期间完成准备的会话被回收，不打开二维码', async () => {
    const pending = deferred<Reply>()
    const transport = createHTTP((config) =>
      config.url?.endsWith('/prepare') ? pending.promise : success(),
    )
    const wrapper = await mountPage(transport)
    await prepareReplacement(wrapper, { ...replacement, auth_provider: 'official_pkce' })
    wrapper.unmount()
    pending.resolve(success({ authorization_id: 'late-change', expires_in: 600 }))
    await flushPromises()
    expect(JSON.parse(transport.calls('/api/account/authorization/cancel')[0]!.data)).toEqual({
      account_id: 42,
      authorization_id: 'late-change',
    })
    expect(loadPendingV115Authorization()).toBeNull()
  })

  it('二维码更换收到授权 ID，关闭时取消并仅在业务成功后清理暂存', async () => {
    const transport = createHTTP((config) =>
      config.url?.endsWith('/prepare')
        ? success({ authorization_id: 'qr-change', expires_in: 600 })
        : failure(),
    )
    const wrapper = await mountPage(transport)
    await prepareReplacement(wrapper, { ...replacement, auth_provider: 'official_pkce' })
    const qr = wrapper.getComponent(V115AuthorizationDialog)
    expect(qr.props()).toMatchObject({ visible: true, accountId: 42, authorizationId: 'qr-change' })
    qr.vm.$emit('update:visible', false)
    await flushPromises()
    expect(transport.calls('/api/account/authorization/cancel')).toHaveLength(1)
    expect(loadPendingV115Authorization()?.authorizationId).toBe('qr-change')
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('二维码更换授权确认后消费并清理暂存会话，关闭弹窗不误发 cancel', async () => {
    const transport = createHTTP((config) =>
      config.url?.endsWith('/prepare')
        ? success({ authorization_id: 'qr-confirmed-id', expires_in: 600 })
        : success(),
    )
    const wrapper = await mountPage(transport)
    await prepareReplacement(wrapper, { ...replacement, auth_provider: 'official_pkce' })
    const qr = wrapper.getComponent(V115AuthorizationDialog)
    expect(qr.props()).toMatchObject({
      visible: true,
      accountId: 42,
      authorizationId: 'qr-confirmed-id',
    })
    expect(loadPendingV115Authorization()).toEqual({
      accountId: 42,
      authorizationId: 'qr-confirmed-id',
    })

    // 模拟 V115AuthorizationDialog 先 emit('confirmed') 再关闭弹窗的顺序。
    qr.vm.$emit('confirmed')
    qr.vm.$emit('update:visible', false)
    await flushPromises()

    expect(transport.calls('/api/account/authorization/cancel')).toHaveLength(0)
    expect(loadPendingV115Authorization()).toBeNull()
    expect(transport.calls('/api/account/list')).toHaveLength(2)
    expect(qr.props('visible')).toBe(false)
  })

  it.each(['success', 'failure'] as const)(
    'OAuth 回调确认在途卸载后（%s）不创建跳转定时器也不弹出提示',
    async (outcome) => {
      vi.useFakeTimers()
      window.history.replaceState(
        {},
        '',
        '/?account_id=42&source=115&token_data=token-private&authorization_id=unmount-id',
      )
      savePendingV115Authorization({ accountId: 42, authorizationId: 'unmount-id' })
      const pending = deferred<Reply>()
      const transport = createHTTP((config) =>
        config.url?.endsWith('/oauth-confirm') ? pending.promise : success(),
      )
      const wrapper = await mountPage(transport)
      expect(transport.calls('/api/115/oauth-confirm')).toHaveLength(1)

      wrapper.unmount()
      pending.resolve(outcome === 'success' ? success() : failure())
      await flushPromises()
      await vi.advanceTimersByTimeAsync(3000)

      expect(loadPendingV115Authorization()).toBeNull()
      expect(window.location.search).toContain('token_data=token-private')
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.warning).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      if (outcome === 'failure') {
        expect(transport.calls('/api/account/authorization/cancel')).toHaveLength(1)
      } else {
        expect(transport.calls('/api/account/authorization/cancel')).toHaveLength(0)
      }
    },
  )

  it('授权流程在取消旧会话期间锁定防重入，且卸载后不再发起新 OAuth', async () => {
    savePendingV115Authorization({ accountId: 42, authorizationId: 'stale-id' })
    const pendingCancel = deferred<Reply>()
    const transport = createHTTP((config) => {
      if (config.url?.endsWith('/cancel')) return pendingCancel.promise
      return oauthURL
    })
    const wrapper = await mountPage(transport)
    // 清除首次进入页面时已由 checkOAuthCallback 发起的取消，并重新写入待取消会话模拟发起新授权前的清理。
    pendingCancel.resolve(success())
    await flushPromises()

    const pendingCancel2 = deferred<Reply>()
    transport.request.mockImplementation(async (config) => {
      const reply =
        config.url === '/api/account/list'
          ? success([account])
          : config.url?.endsWith('/cancel')
            ? await pendingCancel2.promise
            : oauthURL
      return { ...reply, config, headers: {}, statusText: '' }
    })
    savePendingV115Authorization({ accountId: 42, authorizationId: 'stale-before-authorize' })

    await confirmAuthorize(wrapper)
    const authorizeButton = wrapper
      .findAllComponents(ElButton)
      .find((button) => button.text() === '授权')!
    expect(authorizeButton.props('disabled')).toBe(true)

    wrapper.unmount()
    pendingCancel2.resolve(success())
    await flushPromises()
    expect(transport.calls('/api/115/oauth-url')).toHaveLength(0)
  })

  it('百度网盘 OAuth 请求在途期间锁定授权按钮防重入，失败后释放锁', async () => {
    const pending = deferred<Reply>()
    let attempts = 0
    const transport = createHTTP(
      (config) => {
        if (config.url === '/api/baidupan/oauth-url') {
          attempts += 1
          return attempts === 1 ? pending.promise : failure()
        }
        return success()
      },
      [{ ...account, source_type: 'baidupan' }],
    )
    const wrapper = await mountPage(transport)
    await confirmAuthorize(wrapper)

    const authorizeButton = wrapper
      .findAllComponents(ElButton)
      .find((button) => button.text() === '授权')!
    expect(authorizeButton.props('disabled')).toBe(true)
    expect(transport.calls('/api/baidupan/oauth-url')).toHaveLength(1)

    pending.resolve(failure())
    await flushPromises()
    expect(authorizeButton.props('disabled')).toBe(false)
  })

  it.each(['115', 'baidupan'])('%s 回调业务失败不成功、不刷新跳转', async (source) => {
    vi.useFakeTimers()
    window.history.replaceState(
      {},
      '',
      `/?account_id=42&source=${source}&token_data=token-private&authorization_id=change-id`,
    )
    savePendingV115Authorization({ accountId: 42, authorizationId: 'change-id' })
    const transport = createHTTP((config) =>
      config.url?.endsWith('/oauth-confirm') ? failure() : success(),
    )
    await mountPage(transport)
    expect(JSON.parse(transport.calls(`/api/${source}/oauth-confirm`)[0]!.data)).toEqual({
      account_id: 42,
      data: 'token-private',
      authorization_id: 'change-id',
    })
    expect(transport.calls('/api/account/authorization/cancel')).toHaveLength(1)
    expect(loadPendingV115Authorization()).toBeNull()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('账号操作失败，请稍后重试')
    expect(ElMessage.success).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(3000)
    expect(window.location.search).toContain('token_data=token-private')
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('private')
  })

  it.each(['115', 'baidupan'])('%s 确认后保留授权反馈和原刷新说明', async (source) => {
    vi.useFakeTimers()
    window.history.replaceState(
      {},
      '',
      `/?account_id=42&source=${source}&token_data=token-private&authorization_id=change-id`,
    )
    savePendingV115Authorization({ accountId: 42, authorizationId: 'change-id' })
    const transport = createHTTP(() => ({
      status: 200,
      data: { status: 200, data: null, message: '服务端授权确认结果', warnings: ['授权确认提醒'] },
    }))
    await mountPage(transport)
    expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith({
      message: expect.stringContaining('服务端授权确认结果'),
      duration: 2000,
    })
    expect(vi.mocked(ElMessage.warning).mock.calls[0]![0]).toMatchObject({
      message: expect.stringContaining('授权确认提醒'),
    })
    expect(loadPendingV115Authorization()).toBeNull()
    expect(transport.calls('/api/account/authorization/cancel')).toHaveLength(0)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('回调 ID 不匹配时仅取消原会话，不确认其他会话', async () => {
    window.history.replaceState(
      {},
      '',
      '/?account_id=42&token_data=private&authorization_id=other-id',
    )
    savePendingV115Authorization({ accountId: 42, authorizationId: 'original-id' })
    const transport = createHTTP()
    await mountPage(transport)
    expect(transport.calls('/api/115/oauth-confirm')).toHaveLength(0)
    expect(JSON.parse(transport.calls('/api/account/authorization/cancel')[0]!.data)).toEqual({
      account_id: 42,
      authorization_id: 'original-id',
    })
    expect(loadPendingV115Authorization()).toBeNull()
  })

  it.each(['javascript:alert(1)', 'data:text/html,<script>alert(1)</script>'])(
    '115 轮询 OAuth 返回非法协议 %s 时拦截弹窗与轮询，取消更换会话并释放授权锁',
    async (badUrl) => {
      vi.useFakeTimers()
      const transport = createHTTP((config) => {
        if (config.url?.endsWith('/prepare'))
          return success({ authorization_id: 'unsafe-poll-id', expires_in: 600 })
        if (config.url?.endsWith('/oauth-url'))
          return success({ auth_url: badUrl, state: 'private-state', polling: true })
        return success()
      })
      const wrapper = await mountPage(transport)
      await prepareReplacement(wrapper)
      await vi.advanceTimersByTimeAsync(6000)

      expect(window.open).not.toHaveBeenCalled()
      expect(transport.calls('/api/115/oauth-status')).toHaveLength(0)
      expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
        '授权地址无效，仅支持 HTTP/HTTPS 链接',
      )
      expect(JSON.parse(transport.calls('/api/account/authorization/cancel')[0]!.data)).toEqual({
        account_id: 42,
        authorization_id: 'unsafe-poll-id',
      })
      expect(loadPendingV115Authorization()).toBeNull()
      const authorizeButton = wrapper
        .findAllComponents(ElButton)
        .find((button) => button.text() === '授权')!
      expect(authorizeButton.props('disabled')).toBe(false)
    },
  )

  it.each([
    { label: 'string javascript:', reply: success('javascript:alert(1)') },
    { label: 'string data:', reply: success('data:text/html,<script>alert(1)</script>') },
    {
      label: 'object javascript:',
      reply: success({ auth_url: 'javascript:alert(1)', polling: false }),
    },
    {
      label: 'object data:',
      reply: success({ auth_url: 'data:text/html,<script>alert(1)</script>', polling: false }),
    },
  ])(
    '115 直接跳转 OAuth 返回非法协议（$label）时阻止跳转、取消更换会话并释放授权锁',
    async ({ reply }) => {
      const initialHref = window.location.href
      const transport = createHTTP((config) => {
        if (config.url?.endsWith('/prepare'))
          return success({ authorization_id: 'unsafe-redirect-id', expires_in: 600 })
        if (config.url?.endsWith('/oauth-url')) return reply
        return success()
      })
      const wrapper = await mountPage(transport)
      await prepareReplacement(wrapper)

      expect(window.location.href).toBe(initialHref)
      expect(window.open).not.toHaveBeenCalled()
      expect(transport.calls('/api/115/oauth-status')).toHaveLength(0)
      expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
        '授权地址无效，仅支持 HTTP/HTTPS 链接',
      )
      expect(JSON.parse(transport.calls('/api/account/authorization/cancel')[0]!.data)).toEqual({
        account_id: 42,
        authorization_id: 'unsafe-redirect-id',
      })
      expect(loadPendingV115Authorization()).toBeNull()
      const authorizeButton = wrapper
        .findAllComponents(ElButton)
        .find((button) => button.text() === '授权')!
      expect(authorizeButton.props('disabled')).toBe(false)
    },
  )

  it.each(['javascript:alert(1)', 'data:text/html,<script>alert(1)</script>'])(
    '百度网盘 OAuth 返回非法协议 %s 时阻止跳转并释放授权锁',
    async (badUrl) => {
      const initialHref = window.location.href
      const transport = createHTTP(
        (config) => (config.url === '/api/baidupan/oauth-url' ? success(badUrl) : success()),
        [{ ...account, source_type: 'baidupan' }],
      )
      const wrapper = await mountPage(transport)
      await confirmAuthorize(wrapper)

      expect(window.location.href).toBe(initialHref)
      expect(window.open).not.toHaveBeenCalled()
      expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
        '授权地址无效，仅支持 HTTP/HTTPS 链接',
      )
      const authorizeButton = wrapper
        .findAllComponents(ElButton)
        .find((button) => button.text() === '授权')!
      expect(authorizeButton.props('disabled')).toBe(false)
    },
  )

  it('状态分段筛选零后端请求即时过滤已授权/未授权/授权失败，并支持空筛选查看全部复位', async () => {
    const transport = createHTTP(
      () => success(),
      [
        { ...account, id: 101, name: '已授权账号', authorized: true, token_failed_reason: '' },
        { ...account, id: 102, name: '未授权账号', authorized: false, token_failed_reason: '' },
      ],
    )
    const wrapper = await mountPage(transport)
    const initialListCalls = transport.calls('/api/account/list').length
    expect(wrapper.findAll('.account-card')).toHaveLength(2)

    const segmented = wrapper.getComponent(ElSegmented)
    segmented.vm.$emit('update:modelValue', 'authorized')
    await flushPromises()
    expect(wrapper.findAll('.account-card')).toHaveLength(1)
    expect(wrapper.text()).toContain('已授权账号')
    expect(wrapper.text()).not.toContain('未授权账号')

    segmented.vm.$emit('update:modelValue', 'unauthorized')
    await flushPromises()
    expect(wrapper.findAll('.account-card')).toHaveLength(1)
    expect(wrapper.text()).toContain('未授权账号')
    expect(wrapper.text()).not.toContain('已授权账号')

    segmented.vm.$emit('update:modelValue', 'failed')
    await flushPromises()
    expect(wrapper.findAll('.account-card')).toHaveLength(0)
    expect(wrapper.text()).toContain('当前状态下暂无网盘账号')
    await click(wrapper, '查看全部')
    expect(wrapper.findAll('.account-card')).toHaveLength(2)
    expect(transport.calls('/api/account/list')).toHaveLength(initialListCalls)
  })

  it.each(['success', 'failure'] as const)(
    '删除、添加与编辑账号请求在途卸载后，%s 均不再刷新列表或弹出提示',
    async (outcome) => {
      // 删除在途卸载
      const deletePending = deferred<Reply>()
      const deleteTransport = createHTTP((config) =>
        config.url === '/api/account/delete' ? deletePending.promise : success(),
      )
      const deleteWrapper = await mountPage(deleteTransport)
      await confirmDelete(deleteWrapper)
      deleteWrapper.unmount()
      deletePending.resolve(outcome === 'success' ? success() : failure())
      await flushPromises()
      expect(deleteTransport.calls('/api/account/list')).toHaveLength(1)
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()

      // 添加在途卸载
      const addPending = deferred<Reply>()
      const addTransport = createHTTP((config) =>
        config.url === '/api/account/add' ? addPending.promise : success(),
      )
      const addWrapper = await mountPage(addTransport)
      await click(await openAddForm(addWrapper), '添加账号')
      addWrapper.unmount()
      addPending.resolve(outcome === 'success' ? success() : failure())
      await flushPromises()
      expect(addTransport.calls('/api/account/list')).toHaveLength(1)
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()

      // OpenList 编辑：保存配置在途卸载后，不继续提交 updateAccount 也不提示
      const openListPending = deferred<Reply>()
      const openListTransport = createHTTP(
        (config) => (config.url === '/api/account/openlist' ? openListPending.promise : success()),
        [
          {
            ...account,
            source_type: 'openlist',
            auth_type: 'token',
            base_url: 'https://old.example',
          },
        ],
      )
      const openListWrapper = await mountPage(openListTransport)
      await click(openListWrapper, '编辑账号')
      const openListForm = dialog(openListWrapper, '编辑 OpenList 账号')
      await openListForm.get('input[placeholder="请输入令牌"]').setValue('token-private')
      await click(openListForm, '保存修改')
      openListWrapper.unmount()
      openListPending.resolve(outcome === 'success' ? success() : failure())
      await flushPromises()
      expect(openListTransport.calls('/api/account/update')).toHaveLength(0)
      expect(openListTransport.calls('/api/account/list')).toHaveLength(1)
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()

      // 普通编辑：updateAccount 在途卸载后不刷新也不提示
      const updatePending = deferred<Reply>()
      const updateTransport = createHTTP((config) =>
        config.url === '/api/account/update' ? updatePending.promise : success(),
      )
      const updateWrapper = await mountPage(updateTransport)
      await click(updateWrapper, '编辑账号')
      await click(dialog(updateWrapper, '编辑账号'), '保存修改')
      updateWrapper.unmount()
      updatePending.resolve(outcome === 'success' ? success() : failure())
      await flushPromises()
      expect(updateTransport.calls('/api/account/list')).toHaveLength(1)
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
    },
  )

  it('在途获取 115 OAuth 地址期间离开页面会用当前变更账号 ID 取消会话且不误用旧二维码账号', async () => {
    const qrAccount: CloudAccount = {
      ...account,
      id: 10,
      name: '二维码账号',
      auth_source_type: 'built_in_appid',
      auth_provider: 'official_pkce',
      app_id: '100197849',
    }
    const oauthAccount: CloudAccount = {
      ...account,
      id: 42,
      name: 'OAuth 账号',
    }
    const pendingOAuthUrl = deferred<Reply>()
    const transport = createHTTP(
      (config) => {
        if (config.url?.endsWith('/prepare'))
          return success({ authorization_id: 'in-flight-url-id', expires_in: 600 })
        if (config.url?.endsWith('/oauth-url')) return pendingOAuthUrl.promise
        return success()
      },
      [qrAccount, oauthAccount],
    )
    const wrapper = await mountPage(transport)

    // 先打开并关闭账号 10 的二维码弹窗，确保关闭后不会残留旧账号引用
    const qrAuthBtn = wrapper
      .findAll('.account-card')[0]!
      .findAll('button')
      .find((b) => b.text() === '授权')!
    await qrAuthBtn.trigger('click')
    await flushPromises()
    wrapper.getComponent(V115AuthorizationDialog).vm.$emit('update:visible', false)
    await flushPromises()

    // 对账号 42 发起更换授权（OAuth），在 fetchV115OAuthURL 在途时卸载页面
    const changeBtn = wrapper
      .findAll('.account-card')[1]!
      .findAll('button')
      .find((b) => b.text() === '更换授权')!
    await changeBtn.trigger('click')
    await flushPromises()
    wrapper.getComponent(V115AuthorizationChangeDialog).vm.$emit('confirmed', replacement)
    await flushPromises()

    expect(transport.calls('/api/115/oauth-url')).toHaveLength(1)
    wrapper.unmount()
    await flushPromises()

    expect(transport.calls('/api/account/authorization/cancel')).toHaveLength(1)
    expect(JSON.parse(transport.calls('/api/account/authorization/cancel')[0]!.data)).toEqual({
      account_id: 42,
      authorization_id: 'in-flight-url-id',
    })
    expect(loadPendingV115Authorization()).toBeNull()

    // 迟到的 oauth-url 响应既不弹窗也不重复取消
    pendingOAuthUrl.resolve(oauthURL)
    await flushPromises()
    expect(window.open).not.toHaveBeenCalled()
    expect(transport.calls('/api/account/authorization/cancel')).toHaveLength(1)
  })

  it('原账号已删除返回 404 时清理陈旧暂存会话，并继续确认无 authorization_id 的普通 OAuth 回调', async () => {
    vi.useFakeTimers()
    window.history.replaceState({}, '', '/?account_id=42&source=baidupan&token_data=baidu-token')
    savePendingV115Authorization({ accountId: 99, authorizationId: 'deleted-account-session' })

    const transport = createHTTP((config) => {
      if (config.url?.endsWith('/cancel'))
        return failure('账号 ID 不存在', 404, 'ACCOUNT_NOT_FOUND')
      return success()
    })
    await mountPage(transport)

    expect(transport.calls('/api/account/authorization/cancel')).toHaveLength(1)
    expect(JSON.parse(transport.calls('/api/account/authorization/cancel')[0]!.data)).toEqual({
      account_id: 99,
      authorization_id: 'deleted-account-session',
    })
    expect(loadPendingV115Authorization()).toBeNull()
    expect(transport.calls('/api/baidupan/oauth-confirm')).toHaveLength(1)
    expect(JSON.parse(transport.calls('/api/baidupan/oauth-confirm')[0]!.data)).toEqual({
      account_id: 42,
      data: 'baidu-token',
    })
    expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith({
      message: '授权成功，2 秒后将自动刷新页面',
      duration: 2000,
    })
    expect(console.error).not.toHaveBeenCalled()
  })

  it('轮询 OAuth 置空弹窗 opener、支持拦截提示与页面内「取消授权」中止流程', async () => {
    vi.useFakeTimers()
    const popup = { opener: window as Window | null }
    vi.mocked(window.open).mockReturnValueOnce(popup as unknown as Window)

    const transport = createHTTP((config) => {
      if (config.url?.endsWith('/prepare'))
        return success({ authorization_id: 'poll-cancel-id', expires_in: 600 })
      if (config.url?.endsWith('/oauth-url')) return oauthURL
      return success({ done: false })
    })
    const wrapper = await mountPage(transport)
    await prepareReplacement(wrapper)

    expect(window.open).toHaveBeenCalledWith('https://authorize.example/login', '_blank')
    expect(popup.opener).toBeNull()
    expect(ElMessage.warning).not.toHaveBeenCalled()
    expect(wrapper.find('.oauth-polling-alert').exists()).toBe(true)

    await click(wrapper, '取消授权')
    expect(wrapper.find('.oauth-polling-alert').exists()).toBe(false)
    expect(JSON.parse(transport.calls('/api/account/authorization/cancel')[0]!.data)).toEqual({
      account_id: 42,
      authorization_id: 'poll-cancel-id',
    })
    expect(loadPendingV115Authorization()).toBeNull()
    await vi.advanceTimersByTimeAsync(9000)
    expect(transport.calls('/api/115/oauth-status')).toHaveLength(0)

    // 弹窗被拦截（window.open 返回 null）时给出警告提示并提供手动打开入口
    vi.mocked(window.open).mockReturnValueOnce(null)
    await confirmAuthorize(wrapper)
    expect(ElMessage.warning).toHaveBeenCalledTimes(1)
    expect(wrapper.get('.oauth-polling-alert').text()).toContain('阻止')
    const reopenedPopup = { opener: window as Window | null }
    vi.mocked(window.open).mockReturnValueOnce(reopenedPopup as unknown as Window)
    await click(wrapper, '打开授权页面')
    expect(reopenedPopup.opener).toBeNull()
  })

  it('从 bfcache 返回触发 persisted pageshow 时重置授权按钮忙态，卸载后移除监听', async () => {
    const transport = createHTTP(
      (config) =>
        config.url === '/api/baidupan/oauth-url'
          ? success('https://openapi.baidu.com/oauth')
          : success(),
      [{ ...account, source_type: 'baidupan' }],
    )
    const wrapper = await mountPage(transport)
    await confirmAuthorize(wrapper)

    const authorizeButton = () =>
      wrapper.findAllComponents(ElButton).find((button) => button.text() === '授权')!
    expect(authorizeButton().props('disabled')).toBe(true)

    // persisted=false 不误解锁
    window.dispatchEvent(Object.assign(new Event('pageshow'), { persisted: false }))
    await flushPromises()
    expect(authorizeButton().props('disabled')).toBe(true)

    // persisted=true 模拟浏览器从 bfcache 后退恢复，立即解锁按钮
    window.dispatchEvent(Object.assign(new Event('pageshow'), { persisted: true }))
    await flushPromises()
    expect(authorizeButton().props('disabled')).toBe(false)
  })
})
