// @vitest-environment happy-dom
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { afterAll, describe, expect, it, vi } from 'vitest'
import { CanceledError } from 'axios'
import { ElMessage } from 'element-plus'

import AppLogin from '@/views/auth/AppLogin.vue'
import InitialAdminSetupForm from '@/components/auth/InitialAdminSetupForm.vue'
import { httpKey } from '@/http/client'

const router = {
  push: vi.fn(),
  replace: vi.fn(),
  currentRoute: {
    value: {
      query: {},
    },
  },
}

const messageError = vi.spyOn(ElMessage, 'error').mockImplementation(() => undefined as never)
const messageSuccess = vi.spyOn(ElMessage, 'success').mockImplementation(() => undefined as never)
const messageWarning = vi.spyOn(ElMessage, 'warning').mockImplementation(() => undefined as never)
vi.spyOn(console, 'error').mockImplementation(() => undefined)

afterAll(() => {
  vi.restoreAllMocks()
})

vi.mock('vue-router', () => ({
  useRouter: () => router,
}))

const mountLogin = (http: { get: ReturnType<typeof vi.fn>; post: ReturnType<typeof vi.fn> }) =>
  mount(AppLogin, {
    global: {
      plugins: [createPinia()],
      provide: {
        [httpKey]: http,
      },
      stubs: {
        ElForm: {
          name: 'ElForm',
          props: ['model', 'rules'],
          methods: { validate: async () => true },
          template: '<form v-bind="$attrs" @submit="$emit(\'submit\', $event)"><slot /></form>',
        },
        ElFormItem: { props: ['prop'], template: '<div><slot /></div>' },
        ElInput: {
          props: ['modelValue', 'type', 'name', 'autocomplete', 'placeholder', 'disabled', 'id'],
          template:
            '<input :id="id" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" :type="type || \'text\'" :name="name" :autocomplete="autocomplete" :placeholder="placeholder" :disabled="disabled" />',
        },
        ElCheckbox: {
          props: ['modelValue', 'disabled'],
          template:
            '<label><input type="checkbox" :checked="modelValue" :disabled="disabled" /> <slot /></label>',
        },
        ElButton: {
          props: ['type', 'nativeType', 'loading'],
          template:
            '<button :type="nativeType || \'button\'" :disabled="loading"><slot /></button>',
        },
      },
    },
  })

describe('AppLogin 初始化模式', () => {
  it('用户表为空时显示创建管理员表单', async () => {
    const http = {
      get: vi.fn().mockResolvedValue({
        data: {
          status: 200,
          data: { required: true },
        },
        status: 200,
      }),
      post: vi.fn(),
    }
    const wrapper = mountLogin(http)

    await flushPromises()

    expect(wrapper.text()).toContain('创建管理员')
    expect(wrapper.text()).toContain('初始化码')
    expect(wrapper.get('input[name="setup-token"]').attributes('aria-label')).toBe('初始化码')
    expect(wrapper.get('input[name="username"]').attributes('aria-label')).toBe('管理员用户名')
    expect(wrapper.get('input[name="new-password"]').attributes('aria-label')).toBe('管理员密码')
    expect(wrapper.get('input[name="new-password-confirm"]').attributes('aria-label')).toBe(
      '确认管理员密码',
    )
  })

  it('用户表已有用户时显示登录表单', async () => {
    const http = {
      get: vi.fn().mockResolvedValue({
        data: {
          status: 200,
          data: { required: false },
        },
        status: 200,
      }),
      post: vi.fn(),
    }
    const wrapper = mountLogin(http)

    await flushPromises()

    expect(wrapper.text()).toContain('系统登录')
    expect(wrapper.text()).toContain('登录')
  })

  it.each([
    ['初始化码无效', '初始化码无效'],
    ['创建管理员失败：username：不能为空', '创建管理员失败：用户名：不能为空'],
    [
      '创建管理员失败：username：长度必须在 3 到 20 个字符之间',
      '创建管理员失败：用户名：长度必须在 3 到 20 个字符之间',
    ],
    ['创建管理员失败：username：只能包含英文和数字', '创建管理员失败：用户名：只能包含英文和数字'],
    ['创建管理员失败：password：长度不能小于 6', '创建管理员失败：密码：长度不能小于 6'],
    [
      '创建管理员失败：password：不能是纯数字或纯字母',
      '创建管理员失败：密码：不能是纯数字或纯字母',
    ],
    ['创建管理员失败：数据库繁忙', '创建管理员失败：数据库繁忙'],
    ['创建管理员失败：username：不能为空', '创建管理员失败：用户名：不能为空'],
  ])('创建失败 %s 保留输入且不切换登录表单', async (message, expected) => {
    const http = {
      get: vi
        .fn()
        .mockResolvedValue({ data: { status: 200, data: { required: true } }, status: 200 }),
      post: vi.fn().mockResolvedValue({
        data: {
          status: 500,
          message,
          data: null,
          instance: '/request-errors/ComponentTestFailure0001',
          error_code: 'TEST_REQUEST_FAILED',
        },
        status: 500,
      }),
    }
    const wrapper = mountLogin(http)
    await flushPromises()
    await wrapper.get('input[name="setup-token"]').setValue('setup-secret')
    await wrapper.get('input[name="new-password"]').setValue('secret123')
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(messageError).toHaveBeenCalledExactlyOnceWith(expected)
    expect(messageSuccess).not.toHaveBeenCalled()
    expect(http.post).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('创建管理员')
    expect(wrapper.get<HTMLInputElement>('input[name="setup-token"]').element.value).toBe(
      'setup-secret',
    )
    expect(wrapper.get<HTMLInputElement>('input[name="new-password"]').element.value).toBe(
      'secret123',
    )
    expect(router.replace).not.toHaveBeenCalled()
  })

  it('创建成功接受空 data 并切换登录表单', async () => {
    const http = {
      get: vi
        .fn()
        .mockResolvedValue({ data: { status: 200, data: { required: true } }, status: 200 }),
      post: vi.fn().mockResolvedValue({
        data: {
          status: 201,
          data: null,
          message: '服务端管理员创建结果',
          warnings: ['管理员创建提醒'],
        },
        status: 201,
      }),
    }
    const wrapper = mountLogin(http)
    await flushPromises()
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(messageWarning).toHaveBeenCalledExactlyOnceWith('服务端管理员创建结果；管理员创建提醒')
    expect(messageSuccess).not.toHaveBeenCalled()
    expect(messageError).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('系统登录')
    expect(wrapper.find('input[name="setup-token"]').exists()).toBe(false)
    expect(router.replace).not.toHaveBeenCalled()
  })

  it('创建请求取消时静默保留初始化表单', async () => {
    const http = {
      get: vi
        .fn()
        .mockResolvedValue({ data: { status: 200, data: { required: true } }, status: 200 }),
      post: vi.fn().mockRejectedValue(new CanceledError()),
    }
    const wrapper = mountLogin(http)
    await flushPromises()
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(messageError).not.toHaveBeenCalled()
    expect(messageSuccess).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('创建管理员')
    expect(wrapper.get('button').attributes('disabled')).toBeUndefined()
  })

  it('初始化表单校验拒绝时静默中止提交、恢复按钮且不产生未捕获 Promise 拒绝', async () => {
    const unhandled = vi.fn()
    process.on('unhandledRejection', unhandled)
    try {
      const wrapper = mount(InitialAdminSetupForm, {
        props: { loading: false },
        global: {
          stubs: {
            ElForm: {
              name: 'ElForm',
              props: ['model', 'rules'],
              methods: {
                validate: () => Promise.reject({ setupToken: [{ message: '请输入初始化码' }] }),
              },
              template: '<form v-bind="$attrs" @submit="$emit(\'submit\', $event)"><slot /></form>',
            },
            ElFormItem: { props: ['prop'], template: '<div><slot /></div>' },
            ElInput: {
              props: ['modelValue', 'type', 'name', 'autocomplete', 'placeholder', 'disabled'],
              template:
                '<input :value="modelValue" :type="type || \'text\'" :name="name" :disabled="disabled" />',
            },
            ElButton: {
              props: ['type', 'nativeType', 'loading'],
              template:
                '<button :type="nativeType || \'button\'" :disabled="loading"><slot /></button>',
            },
          },
        },
      })

      await wrapper.get('form').trigger('submit')
      await flushPromises()
      await new Promise((resolve) => setTimeout(resolve, 0))

      expect(unhandled).not.toHaveBeenCalled()
      expect(wrapper.emitted('submit')).toBeUndefined()
      expect(wrapper.get('button').attributes('disabled')).toBeUndefined()
    } finally {
      process.off('unhandledRejection', unhandled)
    }
  })
})
