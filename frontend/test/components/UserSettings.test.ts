// @vitest-environment happy-dom
import { DOMWrapper, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import axios, { AxiosError, CanceledError, type InternalAxiosRequestConfig } from 'axios'
import {
  ElButton,
  ElMessage,
  ElMessageBox,
  ElNotification,
  ElTableColumn,
  type MessageBoxData,
} from 'element-plus'
import { createPinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import AppUserSettings from '@/views/settings/tabs/AppUserSettings.vue'
import LoginSessions from '@/views/settings/tabs/LoginSessions.vue'
import TwoFactorSettings from '@/components/user-settings/TwoFactorSettings.vue'
import { httpKey } from '@/http/client'
import { markAuthInvalidationHandled } from '@/http/errors'
import { useAuthStore } from '@/stores/auth'
import type { APIResponse } from '@/api/types'
import { SHORT_SUCCESS_DURATION_MS, closeSettingsNotification } from '@/utils/settingsFeedback'
import { createDeferred } from '../support/deferred'

const { router } = vi.hoisted(() => ({ router: { replace: vi.fn() } }))
vi.mock('vue-router', () => ({
  useRouter: () => router,
  useRoute: () => ({ path: '/', meta: {} }),
}))
vi.mock('qrcode', () => ({
  default: {
    toDataURL: vi.fn((text: string) =>
      Promise.resolve(`data:image/png;base64,${encodeURIComponent(text)}`),
    ),
  },
}))

interface Reply {
  status: number
  data: APIResponse<unknown>
  headers?: Record<string, string>
}
const ok = (data: unknown = null): Reply => ({ status: 200, data: { status: 200, data } })
const fail = (status = 500, error_code?: string): Reply => ({
  status,
  data: {
    status: status,
    data: null,
    message: '服务暂不可用',
    error_code: error_code ?? 'TEST_REQUEST_FAILED',
    instance: '/request-errors/ComponentTestFailure0001',
  },
})
const sessions = [
  {
    session_id: 'sid',
    current: false,
    ip_address: '127.0.0.2',
    user_agent: 'Test browser',
    created_at: 1,
    last_seen_at: 1,
    expires_at: 2,
  },
]
const wrappers: VueWrapper[] = []

function mountPage(
  component: typeof AppUserSettings | typeof TwoFactorSettings | typeof LoginSessions,
  respond: (config: InternalAxiosRequestConfig) => Reply | Promise<Reply>,
  options: { prefillUser?: boolean } = {},
) {
  const { prefillUser = true } = options
  const request = vi.fn(async (config: InternalAxiosRequestConfig) => {
    const reply = await respond(config)
    const response = { ...reply, statusText: '', headers: reply.headers ?? {}, config }
    if (reply.status >= 400)
      throw new AxiosError('Request failed', 'ERR_BAD_RESPONSE', config, {}, response)
    return response
  })
  const http = axios.create({ adapter: request })
  const pinia = createPinia()
  const auth = useAuthStore(pinia)
  if (prefillUser) {
    auth.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf' })
  }
  const wrapper = mount(component, {
    attachTo: document.body,
    global: {
      plugins: [pinia],
      provide: { [httpKey]: http },
      stubs: {
        PageHeader: { template: '<header><slot name="actions" /></header>' },
        ...(component === AppUserSettings ? { TwoFactorSettings: true } : {}),
      },
    },
  })
  wrappers.push(wrapper)
  return { wrapper, request, auth }
}

function mountBasicUserSettings() {
  const pinia = createPinia()
  const authStore = useAuthStore(pinia)
  authStore.login({
    user: { id: '1', username: 'admin', role: 'admin' },
    csrfToken: 'csrf-token',
  })

  const wrapper = mount(AppUserSettings, {
    global: {
      plugins: [pinia],
      provide: {
        [httpKey]: { get: async () => ({ data: { status: 200, data: null }, status: 200 }) },
      },
      stubs: {
        ElForm: { template: '<form><slot /></form>' },
        ElFormItem: { template: '<div><slot /></div>' },
        ElInput: {
          props: ['modelValue', 'disabled'],
          template:
            '<input :value="modelValue" :disabled="disabled" @input="$emit(\'update:modelValue\', $event.target.value)" />',
        },
        ElButton: {
          props: ['disabled', 'loading'],
          template: '<button :disabled="disabled || loading"><slot /></button>',
        },
        ElAlert: {
          props: ['title'],
          template: '<section><strong>{{ title }}</strong><slot /></section>',
        },
        TwoFactorSettings: { template: '<div data-test="two-factor">两步验证</div>' },
      },
    },
  })
  wrappers.push(wrapper)
  return wrapper
}

async function click(wrapper: VueWrapper, label: string) {
  const button = wrapper.findAll('button').find((button) => button.text() === label)
  expect(button, label).toBeDefined()
  await button!.trigger('click')
  await flushPromises()
}

beforeEach(() => {
  router.replace.mockClear()
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'info').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(console, 'error').mockImplementation(() => undefined)
})
afterEach(() => {
  closeSettingsNotification()
  wrappers.splice(0).forEach((wrapper) => wrapper.unmount())
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

describe('AppUserSettings 基础交互', () => {
  it('用户名和密码都未变化时禁用保存，修改用户名后允许保存', async () => {
    const wrapper = mountBasicUserSettings()
    const saveButton = wrapper.find('button')

    expect(saveButton.element.disabled).toBe(true)

    await wrapper.findAll('input')[0]!.setValue('newadmin')

    expect(saveButton.element.disabled).toBe(false)
  })

  it('凭据变更后的重新登录提示显示在两步验证之前', async () => {
    const wrapper = mountBasicUserSettings()
    const text = wrapper.text()

    expect(text).toContain('用户名或密码修改后，你需要重新登录')
    expect(text.indexOf('用户名或密码修改后，你需要重新登录')).toBeLessThan(
      text.indexOf('两步验证'),
    )
  })

  it('保存按钮使用主题蓝、接入 .qms-action-bar 与 SettingsDirtyBar 放弃更改', async () => {
    const { wrapper } = mountPage(AppUserSettings, () => ok(false))
    await flushPromises()

    const saveBtn = wrapper.findAll('button').find((button) => button.text() === '保存设置')!
    expect(saveBtn.classes()).toContain('el-button--primary')
    expect(saveBtn.classes()).not.toContain('el-button--success')
    expect(wrapper.find('.qms-action-bar').exists()).toBe(true)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    const usernameInput = wrapper.get<HTMLInputElement>(
      'input[placeholder="请输入新的管理员用户名"]',
    )
    const currentPasswordInput = wrapper.get<HTMLInputElement>(
      'input[placeholder="请输入当前管理员密码"]',
    )
    const passwordInput = wrapper.get<HTMLInputElement>(
      'input[placeholder="请输入新的管理员密码（留空不修改）"]',
    )
    await usernameInput.setValue('draft-admin')
    await currentPasswordInput.setValue('OldPass123')
    await passwordInput.setValue('NewPass123')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    await click(wrapper, '放弃更改')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    expect(usernameInput.element.value).toBe('admin')
    expect(currentPasswordInput.element.value).toBe('')
    expect(passwordInput.element.value).toBe('')
  })
})

describe('用户凭据设置', () => {
  it.each([
    [fail(), '服务暂不可用'],
    [fail(403, 'REQUEST_ORIGIN_INVALID'), '访问地址校验失败'],
    [fail(403, 'CSRF_TOKEN_INVALID'), '请求安全校验失败'],
  ])('写入失败展示右上角错误通知并保留输入和会话', async (reply, message) => {
    const { wrapper, auth } = mountPage(AppUserSettings, (config) => {
      if (config.url?.endsWith('/two-factor/status')) return ok({ enabled: false })
      return reply
    })
    await flushPromises()
    await wrapper.get('input[placeholder="请输入当前管理员密码"]').setValue('CurrentPass1')
    await wrapper
      .get('input[placeholder="请输入新的管理员密码（留空不修改）"]')
      .setValue('NewPass123')
    await wrapper.get('input[placeholder="请再次输入密码"]').setValue('NewPass123')
    await click(wrapper, '保存设置')
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存用户设置失败',
        message: expect.stringContaining(message),
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(wrapper.find('.save-status').exists()).toBe(false)
    expect(
      wrapper.get<HTMLInputElement>('input[placeholder="请输入新的管理员密码（留空不修改）"]')
        .element.value,
    ).toBe('NewPass123')
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(auth.isAuthenticated).toBe(true)
    expect(router.replace).not.toHaveBeenCalled()
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toMatch(
      /NewPass123|CurrentPass1|private/,
    )
  })

  it.each([true, false])('成功响应 data=%s 决定是否重新登录', async (requiresLogin) => {
    const { wrapper, auth, request } = mountPage(AppUserSettings, (config) => {
      if (config.url?.endsWith('/two-factor/status')) return ok({ enabled: false })
      return {
        status: 200,
        data: {
          status: 200,
          data: requiresLogin,
          message: '服务端凭据操作结果',
          warnings: ['凭据应用提醒'],
        },
      }
    })
    await flushPromises()
    await wrapper.get('input[placeholder="请输入新的管理员用户名"]').setValue('newadmin')
    await wrapper.get('input[placeholder="请输入当前管理员密码"]').setValue('CurrentPass1')
    await click(wrapper, '保存设置')
    const changeCall = request.mock.calls.find(([config]) => config.url?.endsWith('/user/change'))
    expect(JSON.parse(String(changeCall?.[0].data))).toEqual({
      username: 'newadmin',
      current_password: 'CurrentPass1',
      new_password: '',
    })
    expect(auth.isAuthenticated).toBe(!requiresLogin)
    expect(router.replace).toHaveBeenCalledTimes(requiresLogin ? 1 : 0)
    if (requiresLogin) {
      expect(ElMessage.warning).toHaveBeenCalledWith('服务端凭据操作结果；凭据应用提醒；已退出登录')
      expect(ElNotification.warning).not.toHaveBeenCalled()
      expect(ElNotification.success).not.toHaveBeenCalled()
    } else {
      expect(ElNotification.warning).toHaveBeenCalledWith(
        expect.objectContaining({
          title: '服务端凭据操作结果',
          message: '用户名和密码已更新，下次登录时请使用新的凭据；凭据应用提醒',
          duration: 0,
          position: 'top-right',
          showClose: true,
        }),
      )
      expect(ElMessage.warning).not.toHaveBeenCalled()
    }
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(wrapper.find('.save-status').exists()).toBe(false)
    expect(
      wrapper.get<HTMLInputElement>('input[placeholder="请输入当前管理员密码"]').element.value,
    ).toBe('')
    expect(
      wrapper.get<HTMLInputElement>('input[placeholder="请输入新的管理员密码（留空不修改）"]')
        .element.value,
    ).toBe('')
  })

  it('开启 2FA 时条件展示并必填两步验证码，提交携带 current_password 与 totp_code', async () => {
    const { wrapper, request } = mountPage(AppUserSettings, (config) => {
      if (config.url?.endsWith('/two-factor/status')) return ok({ enabled: true })
      return ok(false)
    })
    await flushPromises()

    const totpInput = wrapper.get<HTMLInputElement>('input[placeholder="请输入 6 位动态验证码"]')
    await wrapper.get('input[placeholder="请输入新的管理员用户名"]').setValue('newadmin')
    await wrapper.get('input[placeholder="请输入当前管理员密码"]').setValue('CurrentPass1')

    // 未填验证码时本地校验拦截
    await click(wrapper, '保存设置')
    expect(request.mock.calls.filter(([c]) => c.url?.endsWith('/user/change'))).toHaveLength(0)
    await vi.waitFor(() => expect(wrapper.text()).toContain('请输入两步验证码'))

    await totpInput.setValue('123456')
    await click(wrapper, '保存设置')
    const changeCall = request.mock.calls.find(([c]) => c.url?.endsWith('/user/change'))
    expect(JSON.parse(String(changeCall?.[0].data))).toEqual({
      username: 'newadmin',
      current_password: 'CurrentPass1',
      new_password: '',
      totp_code: '123456',
    })
  })

  it('妥善展示后端 field_errors、409 冲突与 429 限流等待提示', async () => {
    let attempt = 0
    const { wrapper } = mountPage(AppUserSettings, (config) => {
      if (config.url?.endsWith('/two-factor/status')) return ok({ enabled: false })
      attempt += 1
      if (attempt === 1) {
        return {
          status: 400,
          data: {
            status: 400,
            data: null,
            message: '请求参数无效',
            error_code: 'INVALID_REQUEST',
            instance: '/request-errors/UserFieldErrTest00000001',
            field_errors: [
              { field: 'current_password', message: '不能为空' },
              { field: 'totp_code', message: '不能为空' },
            ],
          },
        }
      }
      if (attempt === 2) {
        return {
          status: 409,
          data: {
            status: 409,
            data: null,
            message: '新密码不能与当前密码相同',
            error_code: 'CREDENTIALS_UNCHANGED',
            instance: '/request-errors/UserConflictTest00000001',
          },
        }
      }
      return {
        status: 429,
        headers: { 'retry-after': '45' },
        data: {
          status: 429,
          data: null,
          message: '操作过于频繁',
          error_code: 'RATE_LIMITED',
          instance: '/request-errors/UserRateLimitTest0000001',
        },
      }
    })
    await flushPromises()

    await wrapper.get('input[placeholder="请输入新的管理员用户名"]').setValue('newadmin')
    await wrapper.get('input[placeholder="请输入当前管理员密码"]').setValue('CurrentPass1')
    await click(wrapper, '保存设置')
    await vi.waitFor(() => {
      expect(wrapper.text()).toContain('请输入当前密码')
      expect(wrapper.find('input[placeholder="请输入 6 位动态验证码"]').exists()).toBe(true)
      expect(wrapper.text()).toContain('请输入动态验证码')
    })

    await wrapper.get('input[placeholder="请输入 6 位动态验证码"]').setValue('654321')
    await click(wrapper, '保存设置')
    expect(ElNotification.error).toHaveBeenLastCalledWith(
      expect.objectContaining({
        title: '凭据未发生变更',
        message: '新密码不能与当前密码相同',
      }),
    )

    await click(wrapper, '保存设置')
    expect(ElNotification.error).toHaveBeenLastCalledWith(
      expect.objectContaining({
        title: '操作过于频繁',
        message: '请求过于频繁，请 45 秒后再试',
      }),
    )
  })

  it('新密码遵循 72 字节上限限制并本地化后端超长密码错误，同时保留当前密码长度兼容', async () => {
    const { wrapper, request } = mountPage(AppUserSettings, (config) => {
      if (config.url?.endsWith('/two-factor/status')) return ok({ enabled: false })
      return {
        status: 400,
        data: {
          status: 400,
          data: null,
          message: 'new_password：长度不能超过 72 字节',
          error_code: 'INVALID_REQUEST',
          instance: '/request-errors/UserPasswordLimitTest001',
          field_errors: [{ field: 'new_password', message: '长度不能超过 72 字节' }],
        },
      }
    })
    await flushPromises()

    const currentPasswordInput = wrapper.get('input[aria-label="当前密码"]')
    const newPasswordInput = wrapper.get('input[aria-label="新密码"]')
    const confirmPasswordInput = wrapper.get('input[aria-label="确认新密码"]')

    expect(currentPasswordInput.attributes('maxlength')).toBe('100')
    expect(newPasswordInput.attributes('maxlength')).toBe('72')
    expect(confirmPasswordInput.attributes('maxlength')).toBe('72')
    expect(wrapper.text()).toContain('不超过 72 字节')

    // 多字节 UTF-8 超过 72 字节时由前端校验直接拦截，不发请求
    const overByteLimitPassword = '密'.repeat(25) + '1'
    await currentPasswordInput.setValue('CurrentPass1')
    await newPasswordInput.setValue(overByteLimitPassword)
    await confirmPasswordInput.setValue(overByteLimitPassword)
    await click(wrapper, '保存设置')
    expect(request.mock.calls.filter(([c]) => c.url?.endsWith('/user/change'))).toHaveLength(0)
    await vi.waitFor(() => expect(wrapper.text()).toContain('密码长度不能超过 72 字节'))

    // 后端返回 new_password 超长错误时，通知和行内字段提示均本地化且不泄露英文字段名
    await newPasswordInput.setValue('ValidPass123')
    await confirmPasswordInput.setValue('ValidPass123')
    await click(wrapper, '保存设置')
    expect(ElNotification.error).toHaveBeenLastCalledWith(
      expect.objectContaining({
        title: '保存用户设置失败',
        message: '密码长度不能超过 72 字节',
      }),
    )
    await vi.waitFor(() => {
      expect(wrapper.text()).toContain('密码长度不能超过 72 字节')
      expect(wrapper.text()).not.toContain('new_password')
    })
  })

  it.each(['cancel', 'handled'] as const)('%s 不重复通知', async (kind) => {
    const error =
      kind === 'cancel' ? new CanceledError() : new AxiosError('Unauthorized', 'ERR_BAD_RESPONSE')
    if (kind === 'handled') markAuthInvalidationHandled(error)
    const { wrapper } = mountPage(AppUserSettings, (config) => {
      if (config.url?.endsWith('/two-factor/status')) return ok({ enabled: false })
      throw error
    })
    await flushPromises()
    await wrapper.get('input[placeholder="请输入新的管理员用户名"]').setValue('newadmin')
    await wrapper.get('input[placeholder="请输入当前管理员密码"]').setValue('CurrentPass1')
    await click(wrapper, '保存设置')
    expect(wrapper.find('.save-status').exists()).toBe(false)
    expect(ElNotification.error).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('初始加载用户名期间锁定表单，加载失败禁用提交并支持重试加载恢复', async () => {
    const firstRead = createDeferred<Reply>()
    let userReads = 0
    const { wrapper, request } = mountPage(
      AppUserSettings,
      (config) => {
        if (config.url?.endsWith('/two-factor/status')) return ok({ enabled: false })
        if (config.method === 'get') {
          userReads += 1
          return userReads === 1 ? firstRead.promise : ok({ username: 'loadedadmin' })
        }
        return ok(false)
      },
      { prefillUser: false },
    )

    const usernameInput = () =>
      wrapper.get<HTMLInputElement>('input[placeholder="请输入新的管理员用户名"]')
    const saveButton = () =>
      wrapper.findAll('button').find((button) => button.text() === '保存设置')!

    // 首次请求在途时禁用输入与保存，防止慢网覆写用户输入
    expect(usernameInput().attributes('disabled')).toBeDefined()
    expect(saveButton().attributes('disabled')).toBeDefined()

    // 首次加载失败后保持禁用并展示重试加载入口，阻止提交
    firstRead.resolve(fail())
    await flushPromises()
    expect(wrapper.get('.save-status').text()).toContain('加载当前用户名失败')
    expect(wrapper.find('.save-status .el-alert--error').exists()).toBe(true)
    expect(ElNotification.error).not.toHaveBeenCalled()
    expect(usernameInput().attributes('disabled')).toBeDefined()
    expect(saveButton().attributes('disabled')).toBeDefined()
    expect(wrapper.findAll('button').some((button) => button.text() === '重试加载')).toBe(true)
    await saveButton().trigger('click')
    await flushPromises()
    expect(request.mock.calls.filter(([config]) => config.method === 'post')).toHaveLength(0)

    // 点击重试加载成功后恢复表单并允许保存
    await click(wrapper, '重试加载')
    expect(wrapper.find('.save-status').exists()).toBe(false)
    expect(usernameInput().element.value).toBe('loadedadmin')
    expect(usernameInput().attributes('disabled')).toBeUndefined()
    expect(wrapper.findAll('button').some((button) => button.text() === '重试加载')).toBe(false)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    await usernameInput().setValue('updatedadmin')
    await wrapper.get('input[placeholder="请输入当前管理员密码"]').setValue('CurrentPass1')
    expect(saveButton().attributes('disabled')).toBeUndefined()
    await click(wrapper, '保存设置')
    expect(request.mock.calls.filter(([config]) => config.method === 'post')).toHaveLength(1)
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '用户设置已保存',
        message: '用户名和密码已更新，下次登录时请使用新的凭据',
        duration: SHORT_SUCCESS_DURATION_MS,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('校验失败时在设置行内联高亮提示且不关闭已有通知、不发请求；卸载丢弃在途保存并关闭通知', async () => {
    const firstSave = createDeferred<Reply>()
    let postCount = 0
    const { wrapper, auth } = mountPage(AppUserSettings, (config) => {
      if (config.url?.endsWith('/two-factor/status')) return ok({ enabled: false })
      if (config.method === 'post') {
        postCount += 1
        return postCount === 1 ? fail() : firstSave.promise
      }
      return ok(false)
    })
    await flushPromises()

    const saveBtn = wrapper.findAll('button').find((button) => button.text() === '保存设置')!
    expect(saveBtn.classes()).toContain('el-button--large')

    // 先产生一条错误通知
    await wrapper.get('input[placeholder="请输入新的管理员用户名"]').setValue('validuser')
    await wrapper.get('input[placeholder="请输入当前管理员密码"]').setValue('CurrentPass1')
    await click(wrapper, '保存设置')
    expect(ElNotification.error).toHaveBeenCalledTimes(1)
    const errorHandle = vi.mocked(ElNotification.error).mock.results[0]?.value as {
      close: ReturnType<typeof vi.fn>
    }

    // 输入非法短用户名触发内联校验错误：不关闭现有错误通知、不弹 ElMessage.error、不发请求
    await wrapper.get('input[placeholder="请输入新的管理员用户名"]').setValue('ab')
    await click(wrapper, '保存设置')
    expect(postCount).toBe(1)
    expect(errorHandle.close).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    await vi.waitFor(() => expect(wrapper.get('.el-form-item__error').text()).toContain('3'))

    // 卸载时清理已打开的通知并丢弃在途保存的认证清理与跳转
    await wrapper.get('input[placeholder="请输入新的管理员用户名"]').setValue('validnext')
    await saveBtn.trigger('click')
    wrapper.unmount()
    expect(errorHandle.close).toHaveBeenCalledTimes(1)

    firstSave.resolve(ok(true))
    await flushPromises()
    expect(auth.isAuthenticated).toBe(true)
    expect(router.replace).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
  })
})

describe('两步验证设置', () => {
  it.each(['enable', 'disable'] as const)('%s 成功后展示元信息并清理已提交凭据', async (action) => {
    let enabled = action === 'disable'
    const { wrapper, request } = mountPage(TwoFactorSettings, (config) => {
      if (config.url?.endsWith('/status')) return ok({ enabled })
      if (config.url?.endsWith('/setup'))
        return ok({ secret: 'TOTPSECRET', otpauth_url: 'otpauth://totp/test?secret=TOTPSECRET' })
      enabled = !enabled
      return {
        status: 200,
        data: {
          status: 200,
          data: null,
          message: '服务端两步验证结果',
          warnings: ['两步验证附加提醒'],
        },
      }
    })
    await flushPromises()
    if (action === 'enable') {
      await click(wrapper, '生成配置')
      const enableBtn = wrapper
        .findAll('button')
        .find((button) => button.text() === '启用两步验证')!
      expect(enableBtn.classes()).toContain('el-button--primary')
      expect(enableBtn.classes()).not.toContain('el-button--success')
      await wrapper.get('input[placeholder="请输入当前密码"]').setValue('Pass123')
      await wrapper.get('input[placeholder="输入动态验证码确认启用"]').setValue('123456')
      await click(wrapper, '启用两步验证')
    } else {
      await wrapper.get('input[placeholder="当前密码"]').setValue('Pass123')
      await wrapper.get('input[placeholder="当前动态验证码"]').setValue('123456')
      await click(wrapper, '关闭两步验证')
    }
    expect(ElNotification.warning).toHaveBeenCalledWith(
      expect.objectContaining({
        message: '服务端两步验证结果；两步验证附加提醒',
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(ElMessage.warning).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('TOTPSECRET')
    expect(request.mock.calls.filter(([config]) => config.url?.endsWith('/status'))).toHaveLength(2)
  })

  it('启用业务失败保留密钥和验证码，不刷新成功状态', async () => {
    const { wrapper, request } = mountPage(TwoFactorSettings, (config) => {
      if (config.url?.endsWith('/status')) return ok({ enabled: false })
      if (config.url?.endsWith('/setup'))
        return ok({ secret: 'TOTPSECRET', otpauth_url: 'otpauth://totp/test?secret=TOTPSECRET' })
      return fail()
    })
    await flushPromises()
    await click(wrapper, '生成配置')
    await wrapper.get('input[placeholder="请输入当前密码"]').setValue('Pass123')
    await wrapper.get('input[placeholder="输入动态验证码确认启用"]').setValue('123456')
    await click(wrapper, '启用两步验证')
    expect(wrapper.find('img').exists()).toBe(true)
    expect(wrapper.get<HTMLInputElement>('input[placeholder="请输入当前密码"]').element.value).toBe(
      'Pass123',
    )
    expect(
      wrapper.get<HTMLInputElement>('input[placeholder="输入动态验证码确认启用"]').element.value,
    ).toBe('123456')
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '启用两步验证失败',
        message: '服务暂不可用',
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(request.mock.calls.filter(([config]) => config.url?.endsWith('/status'))).toHaveLength(1)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toMatch(
      /TOTPSECRET|123456|private/,
    )
  })

  it('关闭两步验证来源失败保留当前密码和验证码', async () => {
    const { wrapper } = mountPage(TwoFactorSettings, (config) =>
      config.url?.endsWith('/status') ? ok({ enabled: true }) : fail(403, 'REQUEST_ORIGIN_INVALID'),
    )
    await flushPromises()
    await wrapper.get('input[placeholder="当前密码"]').setValue('Pass123')
    await wrapper.get('input[placeholder="当前动态验证码"]').setValue('123456')
    await click(wrapper, '关闭两步验证')
    expect(wrapper.get<HTMLInputElement>('input[placeholder="当前密码"]').element.value).toBe(
      'Pass123',
    )
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '关闭两步验证失败',
        message: '访问地址校验失败。使用反向代理时，请检查域名、协议和端口的转发配置',
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('生成配置取消不提示错误并结束loading', async () => {
    const { wrapper } = mountPage(TwoFactorSettings, (config) => {
      if (config.url?.endsWith('/status')) return ok({ enabled: false })
      throw new CanceledError()
    })
    await flushPromises()
    await click(wrapper, '生成配置')
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.find('button').classes()).not.toContain('is-loading')
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it.each(['enable', 'disable'] as const)(
    '%s 在途时按钮呈现 loading 并拦截重复点击',
    async (action) => {
      const pending = createDeferred<Reply>()
      let enabled = action === 'disable'
      const { wrapper, request } = mountPage(TwoFactorSettings, (config) => {
        if (config.url?.endsWith('/status')) return ok({ enabled })
        if (config.url?.endsWith('/setup'))
          return ok({ secret: 'TOTPSECRET', otpauth_url: 'otpauth://totp/test?secret=TOTPSECRET' })
        return pending.promise
      })
      await flushPromises()

      const targetLabel = action === 'enable' ? '启用两步验证' : '关闭两步验证'
      if (action === 'enable') {
        await click(wrapper, '生成配置')
        await wrapper.get('input[placeholder="请输入当前密码"]').setValue('Pass123')
        await wrapper.get('input[placeholder="输入动态验证码确认启用"]').setValue('123456')
      } else {
        await wrapper.get('input[placeholder="当前密码"]').setValue('Pass123')
        await wrapper.get('input[placeholder="当前动态验证码"]').setValue('123456')
      }

      const submitBtn = () =>
        wrapper.findAll('button').find((button) => button.text() === targetLabel)!
      await submitBtn().trigger('click')
      await flushPromises()
      expect(submitBtn().classes()).toContain('is-loading')
      expect(submitBtn().attributes('disabled')).toBeDefined()
      if (action === 'disable') {
        expect(wrapper.get('input[placeholder="当前密码"]').attributes('disabled')).toBeDefined()
        expect(
          wrapper.get('input[placeholder="当前动态验证码"]').attributes('disabled'),
        ).toBeDefined()
      }

      // 再次点击（含组件事件重入）均不会发出第二次 POST
      await submitBtn().trigger('click')
      await flushPromises()
      const postCalls = request.mock.calls.filter(([config]) =>
        config.url?.endsWith(action === 'enable' ? '/enable' : '/disable'),
      )
      expect(postCalls).toHaveLength(1)

      enabled = !enabled
      pending.resolve(ok(null))
      await flushPromises()
      expect(
        request.mock.calls.filter(([config]) =>
          config.url?.endsWith(action === 'enable' ? '/enable' : '/disable'),
        ),
      ).toHaveLength(1)
    },
  )

  it('启用与关闭两步验证的独立输入框均具备清晰 aria-label', async () => {
    const { wrapper: setupWrapper } = mountPage(TwoFactorSettings, (config) => {
      if (config.url?.endsWith('/status')) return ok({ enabled: false })
      return ok({ secret: 'TOTPSECRET', otpauth_url: 'otpauth://totp/test?secret=TOTPSECRET' })
    })
    await flushPromises()
    await click(setupWrapper, '生成配置')
    expect(
      setupWrapper.get('input[aria-label="两步验证密钥"]').attributes('readonly'),
    ).toBeDefined()
    expect(setupWrapper.get('input[aria-label="当前密码"]').attributes('type')).toBe('password')
    expect(setupWrapper.get('input[aria-label="动态验证码"]').attributes('placeholder')).toBe(
      '输入动态验证码确认启用',
    )

    const { wrapper: disableWrapper } = mountPage(TwoFactorSettings, () => ok({ enabled: true }))
    await flushPromises()
    expect(disableWrapper.get('input[aria-label="当前密码"]').attributes('type')).toBe('password')
    expect(disableWrapper.get('input[aria-label="当前动态验证码"]').attributes('placeholder')).toBe(
      '当前动态验证码',
    )
  })

  it('生成两步验证配置后套用设置卡片并支持复制只读密钥', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    const originalClipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard')
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    })
    try {
      const { wrapper } = mountPage(TwoFactorSettings, (config) => {
        if (config.url?.endsWith('/status')) return ok({ enabled: false })
        return ok({ secret: 'TOTPSECRET', otpauth_url: 'otpauth://totp/test?secret=TOTPSECRET' })
      })
      await flushPromises()
      expect(wrapper.find('.qms-setting-group .qms-card').exists()).toBe(true)

      await click(wrapper, '生成配置')
      const copyButton = wrapper.get('button[aria-label="复制两步验证密钥"]')
      await copyButton.trigger('click')
      await flushPromises()

      expect(writeText).toHaveBeenCalledExactlyOnceWith('TOTPSECRET')
      expect(ElMessage.success).toHaveBeenCalledWith('两步验证密钥已复制到剪贴板')
    } finally {
      if (originalClipboard) {
        Object.defineProperty(navigator, 'clipboard', originalClipboard)
      } else {
        Reflect.deleteProperty(navigator, 'clipboard')
      }
    }
  })

  it('空动态验证码内联拦截，卸载关闭两步验证通知，底栏按钮使用 large 尺寸', async () => {
    const { wrapper, request } = mountPage(TwoFactorSettings, (config) => {
      if (config.url?.endsWith('/status')) return ok({ enabled: false })
      if (config.url?.endsWith('/setup'))
        return ok({ secret: 'TOTPSECRET', otpauth_url: 'otpauth://totp/test?secret=TOTPSECRET' })
      return fail()
    })
    await flushPromises()
    await click(wrapper, '生成配置')

    const enableBtn = wrapper.findAll('button').find((button) => button.text() === '启用两步验证')!
    expect(enableBtn.classes()).toContain('el-button--large')

    await enableBtn.trigger('click')
    await flushPromises()
    await vi.waitFor(() => {
      const errors = wrapper.findAll('.el-form-item__error').map((node) => node.text())
      expect(errors).toContain('请输入当前密码')
      expect(errors).toContain('请输入动态验证码')
    })
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(request.mock.calls.filter(([config]) => config.url?.endsWith('/enable'))).toHaveLength(0)

    await wrapper.get('input[placeholder="请输入当前密码"]').setValue('Pass123')
    await wrapper.get('input[placeholder="输入动态验证码确认启用"]').setValue('123456')
    await enableBtn.trigger('click')
    await flushPromises()
    const errorHandle = vi.mocked(ElNotification.error).mock.results[0]?.value as {
      close: ReturnType<typeof vi.fn>
    }
    wrapper.unmount()
    expect(errorHandle.close).toHaveBeenCalledTimes(1)
  })

  it('启用两步验证展示后端 field_errors，并在 409 已启用冲突时同步状态', async () => {
    let enableCalls = 0
    const { wrapper } = mountPage(TwoFactorSettings, (config) => {
      if (config.url?.endsWith('/status')) return ok({ enabled: false })
      if (config.url?.endsWith('/setup'))
        return ok({ secret: 'TOTPSECRET', otpauth_url: 'otpauth://totp/test?secret=TOTPSECRET' })
      enableCalls += 1
      if (enableCalls === 1) {
        return {
          status: 400,
          data: {
            status: 400,
            data: null,
            message: '当前密码错误',
            error_code: 'CURRENT_PASSWORD_INVALID',
            instance: '/request-errors/TwoFactorErr000000000001',
            field_errors: [{ field: 'current_password', message: '不能为空' }],
          },
        }
      }
      return {
        status: 409,
        data: {
          status: 409,
          data: null,
          message: '两步验证已启用',
          error_code: 'TWO_FACTOR_ALREADY_ENABLED',
          instance: '/request-errors/TwoFactorConflict0000001',
        },
      }
    })
    await flushPromises()
    await click(wrapper, '生成配置')
    await wrapper.get('input[placeholder="请输入当前密码"]').setValue('WrongPass1')
    await wrapper.get('input[placeholder="输入动态验证码确认启用"]').setValue('123456')
    await click(wrapper, '启用两步验证')
    await vi.waitFor(() => expect(wrapper.text()).toContain('请输入当前密码'))

    await click(wrapper, '启用两步验证')
    expect(ElNotification.error).toHaveBeenLastCalledWith(
      expect.objectContaining({
        title: '启用两步验证失败',
        message: '两步验证已启用',
      }),
    )
    expect(wrapper.text()).toContain('已启用')
    expect(wrapper.find('img').exists()).toBe(false)
  })

  it('初始状态加载中与失败时不渲染未启用或生成配置，重试加载成功后恢复交互', async () => {
    const initialStatus = createDeferred<Reply>()
    let statusCalls = 0
    const { wrapper, request } = mountPage(TwoFactorSettings, (config) => {
      if (config.url?.endsWith('/status')) {
        statusCalls += 1
        if (statusCalls === 1) return initialStatus.promise
        if (statusCalls === 2) return ok({ enabled: false })
      }
      return ok(null)
    })

    // 初始请求在途：仅显示加载中，不展示未启用或生成配置
    expect(wrapper.text()).toContain('加载中…')
    expect(wrapper.text()).not.toContain('未启用')
    expect(wrapper.findAll('button').some((b) => b.text() === '生成配置')).toBe(false)

    // 初始加载失败：展示页面内错误提示与重试按钮，不误显示未启用
    initialStatus.resolve(fail())
    await flushPromises()
    expect(wrapper.text()).toContain('加载失败')
    expect(wrapper.text()).not.toContain('未启用')
    expect(wrapper.get('.two-factor-load-error').text()).toContain('加载两步验证状态失败')
    expect(ElNotification.error).not.toHaveBeenCalled()
    expect(wrapper.findAll('button').some((b) => b.text() === '生成配置')).toBe(false)
    expect(wrapper.findAll('button').some((b) => b.text() === '重试加载')).toBe(true)

    // 关闭错误提示条后仍禁止生成配置并保留重试入口
    await wrapper.get('.two-factor-load-error .el-alert__close-btn').trigger('click')
    expect(wrapper.find('.two-factor-load-error').exists()).toBe(false)
    expect(wrapper.findAll('button').some((b) => b.text() === '生成配置')).toBe(false)

    // 重试加载成功后恢复为未启用并开放生成配置
    await click(wrapper, '重试加载')
    expect(wrapper.text()).toContain('未启用')
    expect(wrapper.findAll('button').some((b) => b.text() === '生成配置')).toBe(true)
    expect(request.mock.calls.filter(([c]) => c.url?.endsWith('/status'))).toHaveLength(2)
  })

  it.each(['enable', 'disable'] as const)(
    '%s 成功但状态回读失败时仍立即更新已启用/未启用状态并独立报告回读失败',
    async (action) => {
      let statusReads = 0
      const { wrapper } = mountPage(TwoFactorSettings, (config) => {
        if (config.url?.endsWith('/status')) {
          statusReads += 1
          return statusReads === 1 ? ok({ enabled: action === 'disable' }) : fail()
        }
        if (config.url?.endsWith('/setup'))
          return ok({ secret: 'TOTPSECRET', otpauth_url: 'otpauth://totp/test?secret=TOTPSECRET' })
        return ok(null)
      })
      await flushPromises()

      if (action === 'enable') {
        await click(wrapper, '生成配置')
        await wrapper.get('input[placeholder="请输入当前密码"]').setValue('Pass123')
        await wrapper.get('input[placeholder="输入动态验证码确认启用"]').setValue('123456')
        await click(wrapper, '启用两步验证')
        expect(wrapper.text()).toContain('已启用')
        expect(wrapper.findAll('button').some((b) => b.text() === '关闭两步验证')).toBe(true)
      } else {
        await wrapper.get('input[placeholder="当前密码"]').setValue('Pass123')
        await wrapper.get('input[placeholder="当前动态验证码"]').setValue('123456')
        await click(wrapper, '关闭两步验证')
        expect(wrapper.text()).toContain('未启用')
        expect(wrapper.findAll('button').some((b) => b.text() === '生成配置')).toBe(true)
      }

      expect(ElNotification.success).toHaveBeenCalledTimes(1)
      expect(ElNotification.error).toHaveBeenCalledWith(
        expect.objectContaining({
          title: '加载两步验证状态失败',
          duration: 0,
        }),
      )
    },
  )

  it('重新生成配置在途时禁用验证码输入与启用按钮并拦截提交，完成后展示最新密钥与二维码并正常启用', async () => {
    const secondSetup = createDeferred<Reply>()
    let setupCalls = 0
    let enabled = false
    const { wrapper, request } = mountPage(TwoFactorSettings, (config) => {
      if (config.url?.endsWith('/status')) return ok({ enabled })
      if (config.url?.endsWith('/setup')) {
        setupCalls += 1
        return setupCalls === 1
          ? ok({ secret: 'FIRST-SECRET', otpauth_url: 'otpauth://totp/test?secret=FIRST-SECRET' })
          : secondSetup.promise
      }
      if (config.url?.endsWith('/enable')) {
        enabled = true
        return ok(null)
      }
      return ok(null)
    })
    await flushPromises()

    await click(wrapper, '生成配置')
    const secretInput = () => wrapper.get<HTMLInputElement>('input[aria-label="两步验证密钥"]')
    const enableCodeInput = () =>
      wrapper.get<HTMLInputElement>('input[placeholder="输入动态验证码确认启用"]')
    const enableBtn = () => wrapper.findAll('button').find((b) => b.text() === '启用两步验证')!
    const enableCalls = () =>
      request.mock.calls.filter(([config]) => config.url?.endsWith('/enable'))

    expect(secretInput().element.value).toBe('FIRST-SECRET')
    const firstQrSrc = wrapper.get('img').attributes('src')
    expect(firstQrSrc).toContain('FIRST-SECRET')
    await enableCodeInput().setValue('123456')

    // 二次点击生成配置进入加载态：验证码输入框与启用按钮均被禁用
    const setupBtn = wrapper.findAll('button').find((b) => b.text() === '生成配置')!
    await setupBtn.trigger('click')
    await flushPromises()
    expect(enableCodeInput().attributes('disabled')).toBeDefined()
    expect(enableBtn().attributes('disabled')).toBeDefined()

    // 加载期间无论点击启用按钮、按回车还是直接触发表单提交，均不得发起启用请求
    await enableBtn().trigger('click')
    await enableCodeInput().trigger('keydown.enter')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(enableCalls()).toHaveLength(0)
    expect(wrapper.text()).toContain('未启用')
    expect(wrapper.text()).not.toContain('已启用')

    // 重新生成配置完成后展示最新密钥与二维码，并恢复输入与启用交互
    secondSetup.resolve(
      ok({ secret: 'SECOND-SECRET', otpauth_url: 'otpauth://totp/test?secret=SECOND-SECRET' }),
    )
    await flushPromises()
    expect(secretInput().element.value).toBe('SECOND-SECRET')
    expect(wrapper.get('img').attributes('src')).toContain('SECOND-SECRET')
    expect(wrapper.get('img').attributes('src')).not.toBe(firstQrSrc)
    expect(enableCodeInput().attributes('disabled')).toBeUndefined()
    expect(enableBtn().attributes('disabled')).toBeUndefined()

    await enableCodeInput().setValue('654321')
    await wrapper.get('input[placeholder="请输入当前密码"]').setValue('MyPass123')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(enableCalls()).toHaveLength(1)
    expect(JSON.parse(String(enableCalls()[0]![0].data))).toEqual({
      current_password: 'MyPass123',
      totp_code: '654321',
    })
    expect(wrapper.text()).toContain('已启用')
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('SECOND-SECRET')
  })

  it('启用表单校验在途时开始重新生成配置，校验通过后不再并发发起启用请求', async () => {
    const secondSetup = createDeferred<Reply>()
    let setupCalls = 0
    const { wrapper, request } = mountPage(TwoFactorSettings, (config) => {
      if (config.url?.endsWith('/status')) return ok({ enabled: false })
      if (config.url?.endsWith('/setup')) {
        setupCalls += 1
        return setupCalls === 1
          ? ok({ secret: 'FIRST-SECRET', otpauth_url: 'otpauth://totp/test?secret=FIRST-SECRET' })
          : secondSetup.promise
      }
      return ok(null)
    })
    await flushPromises()

    await click(wrapper, '生成配置')
    await wrapper.get('input[placeholder="请输入当前密码"]').setValue('Pass123')
    await wrapper.get('input[placeholder="输入动态验证码确认启用"]').setValue('123456')

    const setupBtn = wrapper.findAll('button').find((b) => b.text() === '生成配置')!
    const submitPromise = wrapper.get('form').trigger('submit')
    const setupPromise = setupBtn.trigger('click')
    await Promise.all([submitPromise, setupPromise])
    await flushPromises()

    expect(request.mock.calls.filter(([config]) => config.url?.endsWith('/setup'))).toHaveLength(2)
    expect(request.mock.calls.filter(([config]) => config.url?.endsWith('/enable'))).toHaveLength(0)
    expect(wrapper.text()).toContain('未启用')

    secondSetup.resolve(
      ok({ secret: 'SECOND-SECRET', otpauth_url: 'otpauth://totp/test?secret=SECOND-SECRET' }),
    )
    await flushPromises()
    expect(wrapper.get<HTMLInputElement>('input[aria-label="两步验证密钥"]').element.value).toBe(
      'SECOND-SECRET',
    )
  })
})

describe('LoginSessions 登录设备列表与撤销', () => {
  const openInlineConfirm = async (wrapper: VueWrapper, triggerLabel: string) => {
    await click(wrapper, triggerLabel)
    const visiblePopovers = () =>
      new DOMWrapper(document.body)
        .findAll('.qms-inline-confirm')
        .filter((popup) => popup.isVisible())
    await vi.waitFor(() => expect(visiblePopovers()).toHaveLength(1))
    return visiblePopovers()[0]!
  }

  const confirmInlineAction = async (
    wrapper: VueWrapper,
    triggerLabel: string,
    buttonLabel = '撤销',
  ) => {
    const popup = await openInlineConfirm(wrapper, triggerLabel)
    const button = popup.findAll('button').find((item) => item.text() === buttonLabel)
    expect(button, `${buttonLabel} 确认按钮应存在`).toBeDefined()
    await button!.trigger('click')
    await flushPromises()
  }

  beforeEach(() => {
    vi.spyOn(ElMessageBox, 'confirm').mockResolvedValue('confirm' as MessageBoxData)
  })

  it('加载并展示当前登录设备', async () => {
    const http = {
      get: vi.fn().mockResolvedValue({
        data: {
          status: 200,
          data: [
            {
              session_id: 'sid-current',
              current: true,
              ip_address: '127.0.0.1',
              user_agent: 'Chrome',
              last_seen_at: 1710000000,
              expires_at: 1710003600,
              created_at: 1710000000,
            },
          ],
        },
        status: 200,
      }),
      delete: vi.fn(),
      post: vi.fn(),
    }
    const wrapper = mount(LoginSessions, {
      global: {
        provide: { [httpKey]: http },
        stubs: {
          PageHeader: true,
          'el-button': { template: '<button @click="$emit(\'click\')"><slot /></button>' },
          'el-table': {
            props: ['data'],
            template:
              '<div><span v-for="row in data" :key="row.session_id">{{ row.current ? "当前设备" : "其他设备" }}</span><slot /></div>',
          },
          'el-table-column': { props: ['label'], template: '<span>{{ label }}</span>' },
          'el-tag': { template: '<span><slot /></span>' },
          'el-alert': true,
        },
      },
    })
    wrappers.push(wrapper)

    await flushPromises()

    expect(http.get).toHaveBeenCalledWith(expect.stringContaining('/user/sessions'))
    expect(wrapper.text()).toContain('当前设备')
    expect(wrapper.text()).toContain('登录 IP')
  })

  it('撤销失败保留列表且不提示成功', async () => {
    const { wrapper, request } = mountPage(LoginSessions, (config) =>
      config.method === 'get' ? ok(sessions) : fail(403, 'CSRF_TOKEN_INVALID'),
    )
    await flushPromises()
    await confirmInlineAction(wrapper, '撤销')
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('Test browser')
    expect(request.mock.calls.filter(([config]) => config.method === 'get')).toHaveLength(1)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
      '请求安全校验失败，请刷新页面后重试；若问题持续，请重新登录',
    )
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('就地确认气泡取消不发请求也不显示错误', async () => {
    const { wrapper, request } = mountPage(LoginSessions, () => ok(sessions))
    await flushPromises()
    await confirmInlineAction(wrapper, '撤销其他设备', '取消')
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    expect(request).toHaveBeenCalledTimes(1)
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('撤销已成功但回读失败时准确提示加载失败', async () => {
    let reads = 0
    const { wrapper } = mountPage(LoginSessions, (config) =>
      config.method === 'get'
        ? ++reads === 1
          ? ok(sessions)
          : fail()
        : { status: 200, data: { status: 200, data: null, message: '服务端设备撤销结果' } },
    )
    await flushPromises()
    await confirmInlineAction(wrapper, '撤销其他设备')
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith('服务端设备撤销结果')
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('服务暂不可用')
    expect(wrapper.text()).toContain('Test browser')
  })

  it.each(['撤销', '撤销其他设备'])('%s 已提交的消息和警告进入现有反馈', async (action) => {
    const { wrapper, request } = mountPage(LoginSessions, (config) =>
      config.method === 'get'
        ? ok(sessions)
        : {
            status: 200,
            data: {
              status: 200,
              data: null,
              message: '服务端设备操作结果',
              warnings: ['设备操作提醒'],
            },
          },
    )
    await flushPromises()
    await confirmInlineAction(wrapper, action)
    expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith('服务端设备操作结果；设备操作提醒')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(request.mock.calls.filter(([config]) => config.method === 'get')).toHaveLength(2)
  })

  it('操作列在桌面端右侧固定、移动端取消固定避免窄屏挤压数据列', async () => {
    const originalWidth = window.innerWidth
    try {
      Object.defineProperty(window, 'innerWidth', {
        configurable: true,
        writable: true,
        value: 1280,
      })
      const { wrapper: desktopWrapper } = mountPage(LoginSessions, () => ok(sessions))
      await flushPromises()
      const desktopActionColumn = desktopWrapper
        .findAllComponents(ElTableColumn)
        .find((column) => (column.props() as { label?: string }).label === '操作')!
      expect((desktopActionColumn.props() as { fixed?: boolean | string }).fixed).toBe('right')

      Object.defineProperty(window, 'innerWidth', {
        configurable: true,
        writable: true,
        value: 320,
      })
      const { wrapper: mobileWrapper } = mountPage(LoginSessions, () => ok(sessions))
      await flushPromises()
      const mobileActionColumn = mobileWrapper
        .findAllComponents(ElTableColumn)
        .find((column) => (column.props() as { label?: string }).label === '操作')!
      expect((mobileActionColumn.props() as { fixed?: boolean | string }).fixed).toBe(false)
      expect((mobileActionColumn.props() as { width?: number | string }).width).toBe(76)
      const mobileRowConfirm = mobileWrapper
        .findAllComponents(InlineConfirmPopover)
        .find((popover) => popover.props('title') === '确定撤销该登录设备吗？')!
      expect(mobileRowConfirm.props('placement')).toBe('top-end')
    } finally {
      Object.defineProperty(window, 'innerWidth', {
        configurable: true,
        writable: true,
        value: originalWidth,
      })
    }
  })

  it('固定操作列在探测阶段不挂载隐藏幽灵浮层，并发刷新与卸载后丢弃过期响应', async () => {
    const originalWidth = window.innerWidth
    try {
      Object.defineProperty(window, 'innerWidth', {
        configurable: true,
        writable: true,
        value: 1280,
      })
      const initial = [{ ...sessions[0]!, session_id: 'sid-init', user_agent: 'Initial Browser' }]
      const stale = [{ ...sessions[0]!, session_id: 'sid-stale', user_agent: 'Stale Browser' }]
      const latest = [{ ...sessions[0]!, session_id: 'sid-latest', user_agent: 'Latest Browser' }]
      const refreshFirst = createDeferred<Reply>()
      const refreshSecond = createDeferred<Reply>()
      const refreshAfterUnmount = createDeferred<Reply>()
      let getCount = 0
      const { wrapper } = mountPage(LoginSessions, (config) => {
        if (config.method !== 'get') return ok(null)
        getCount += 1
        if (getCount === 1) return ok(initial)
        if (getCount === 2) return refreshFirst.promise
        if (getCount === 3) return refreshSecond.promise
        return refreshAfterUnmount.promise
      })
      await flushPromises()

      // 桌面端固定操作列不得在 Element Plus .hidden-columns 探测槽中挂载按钮/气泡
      expect(wrapper.find('.hidden-columns button').exists()).toBe(false)

      // 并发刷新：先返回的旧刷新不得覆盖新刷新状态或提前结束 loading
      const refreshBtn = () =>
        wrapper.findAllComponents(ElButton).find((button) => button.text().trim() === '刷新')!
      refreshBtn().vm.$emit('click', new MouseEvent('click'))
      refreshBtn().vm.$emit('click', new MouseEvent('click'))
      await flushPromises()
      expect(refreshBtn().props('loading')).toBe(true)

      refreshFirst.resolve(ok(stale))
      await flushPromises()
      expect(wrapper.text()).toContain('Initial Browser')
      expect(wrapper.text()).not.toContain('Stale Browser')
      expect(refreshBtn().props('loading')).toBe(true)

      refreshSecond.resolve(ok(latest))
      await flushPromises()
      expect(wrapper.text()).toContain('Latest Browser')
      expect(refreshBtn().props('loading')).toBe(false)

      // 卸载后在途刷新失败保持静默
      refreshBtn().vm.$emit('click', new MouseEvent('click'))
      await flushPromises()
      wrapper.unmount()
      refreshAfterUnmount.resolve(fail())
      await flushPromises()
      expect(ElMessage.error).not.toHaveBeenCalled()

      // 卸载后在途单项撤销与撤销其他设备均不弹窗或补发刷新
      const revokeDeferred = createDeferred<Reply>()
      const revokeMounted = mountPage(LoginSessions, (config) =>
        config.method === 'get' ? ok(sessions) : revokeDeferred.promise,
      )
      await flushPromises()
      await confirmInlineAction(revokeMounted.wrapper, '撤销')
      revokeMounted.wrapper.unmount()
      revokeDeferred.resolve(ok(null))
      await flushPromises()
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(revokeMounted.request.mock.calls.filter(([c]) => c.method === 'get')).toHaveLength(1)

      const revokeOthersDeferred = createDeferred<Reply>()
      const revokeOthersMounted = mountPage(LoginSessions, (config) =>
        config.method === 'get' ? ok(sessions) : revokeOthersDeferred.promise,
      )
      await flushPromises()
      await confirmInlineAction(revokeOthersMounted.wrapper, '撤销其他设备')
      revokeOthersMounted.wrapper.unmount()
      revokeOthersDeferred.resolve(fail())
      await flushPromises()
      expect(ElMessage.error).not.toHaveBeenCalled()
    } finally {
      Object.defineProperty(window, 'innerWidth', {
        configurable: true,
        writable: true,
        value: originalWidth,
      })
    }
  })
})
