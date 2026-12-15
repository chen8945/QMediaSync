// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ElementPlus, { ElMessage } from 'element-plus'
import { createPinia, disposePinia, getActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import GlobalBackupProgressDialog from '@/components/backup/GlobalBackupProgressDialog.vue'
import {
  activateBackupDialog,
  backupDialogActive,
  deactivateBackupDialog,
} from '@/composables/useBackupDialogSignal'
import { HttpResponseError } from '@/http/errors'
import { useAuthStore } from '@/stores/auth'
import { useBackupStore } from '@/stores/backup'
import * as authAPI from '@/api/auth'

describe('GlobalBackupProgressDialog 与无依赖懒挂载信号', () => {
  enableAutoUnmount(afterEach)

  beforeEach(() => {
    vi.useFakeTimers()
    deactivateBackupDialog()
    vi.spyOn(authAPI, 'fetchSession').mockResolvedValue({ authenticated: false })
    Object.defineProperty(document, 'hidden', { configurable: true, value: false })
    for (const method of ['success', 'error', 'warning'] as const) {
      vi.spyOn(ElMessage, method).mockImplementation(() => ({ close: vi.fn() }))
    }
  })

  afterEach(() => {
    const activePinia = getActivePinia()
    if (activePinia) disposePinia(activePinia)
    deactivateBackupDialog()
    vi.clearAllTimers()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  const setup = async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: { template: '<div />' } },
        { path: '/login', name: 'login', component: { template: '<div>登录页</div>' } },
      ],
    })
    await router.push('/')
    await router.isReady()
    const pinia = createPinia()
    const store = useBackupStore(pinia)
    const auth = useAuthStore(pinia)
    const wrapper = mount(GlobalBackupProgressDialog, {
      global: {
        plugins: [pinia, router, ElementPlus],
        stubs: {
          ElDialog: {
            props: ['modelValue', 'title'],
            template:
              '<div v-if="modelValue" role="dialog"><h2>{{ title }}</h2><slot /><slot name="footer" /></div>',
          },
        },
      },
    })
    return { wrapper, router, store, auth }
  }

  const button = (wrapper: VueWrapper, label: string) =>
    wrapper.findAll('button').find((item) => item.text() === label)

  it('初始信号为 false，直接调用激活/停用函数可切换', () => {
    expect(backupDialogActive.value).toBe(false)
    activateBackupDialog()
    expect(backupDialogActive.value).toBe(true)
    deactivateBackupDialog()
    expect(backupDialogActive.value).toBe(false)
  })

  it('启动备份任务自动激活信号、展示表进度并在完成后自动关闭复位信号', async () => {
    const { wrapper, store } = await setup()
    expect(backupDialogActive.value).toBe(false)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)

    const http = {
      get: vi
        .fn()
        .mockResolvedValueOnce({
          data: {
            status: 200,
            data: {
              type: 'backup',
              status: 'running',
              is_running: true,
              count: 2,
              total: 5,
              elapsed_ms: 855,
              desc: '正在导出数据表',
              error_msg: '',
            },
          },
          status: 200,
        })
        .mockResolvedValueOnce({
          data: {
            status: 200,
            data: {
              type: 'backup',
              status: 'completed',
              is_running: false,
              count: 5,
              total: 5,
              elapsed_ms: 20000,
              desc: '',
              error_msg: '',
            },
          },
          status: 200,
        }),
    }

    store.startProgressPolling('backup', http as never)
    expect(backupDialogActive.value).toBe(true)
    await flushPromises()
    expect(wrapper.get('[role="dialog"]').text()).toContain('备份进行中')

    await vi.advanceTimersByTimeAsync(3000)
    expect(wrapper.get('[role="dialog"]').text()).toContain('正在导出数据表')
    expect(wrapper.get('[role="dialog"]').text()).toContain('已处理：2 / 5 个表')
    expect(wrapper.get('[role="dialog"]').text()).toContain('855 ms')
    expect(wrapper.get('[role="dialog"]').text()).not.toContain('0 秒')
    expect(wrapper.find('.qms-live-dot').exists()).toBe(true)

    await vi.advanceTimersByTimeAsync(2000)
    expect(wrapper.get('[role="dialog"]').text()).toContain('备份已完成')
    expect(wrapper.get('[role="dialog"]').text()).toContain('20 秒')
    expect(wrapper.find('.qms-live-dot').exists()).toBe(false)

    await vi.advanceTimersByTimeAsync(1500)
    expect(store.showProgressDialog).toBe(false)
    expect(backupDialogActive.value).toBe(false)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it('恢复完成并重启上线后可重新登录并关闭复位信号', async () => {
    const { wrapper, router, store, auth } = await setup()
    const restoreResult = {
      type: 'restore',
      status: 'completed',
      is_running: false,
      restart_required: true,
      restart_supported: true,
      restart_requested: false,
      count: 3,
      total: 3,
      elapsed_ms: 4000,
      desc: '',
      error_msg: '',
    }
    const http = {
      get: vi.fn().mockResolvedValue({ data: { status: 200, data: restoreResult }, status: 200 }),
      post: vi.fn().mockResolvedValue({
        data: { status: 200, data: { ...restoreResult, restart_requested: true } },
        status: 200,
      }),
    }

    store.startProgressPolling('restore', http as never, 'receipt-1')
    expect(backupDialogActive.value).toBe(true)

    await vi.advanceTimersByTimeAsync(3000)
    expect(wrapper.get('[role="dialog"]').text()).toContain('数据库恢复已完成')
    expect(button(wrapper, '重启服务')).toBeDefined()
    expect(button(wrapper, '检查服务状态')).toBeDefined()

    await button(wrapper, '重启服务')!.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('正在等待服务重新上线')

    http.get.mockRejectedValue(
      new HttpResponseError({
        status: 401,
        data: {
          status: 401,
          data: null,
          message: '请求处理失败',
          instance: '/request-errors/ComponentTestFailure0001',
          error_code: 'RESTORE_RECEIPT_INVALID',
        },
      }),
    )
    await vi.advanceTimersByTimeAsync(3000)
    expect(wrapper.text()).toContain('服务已重新上线，请重新登录')

    const clearAuth = vi.spyOn(auth, 'clearAuth')
    await button(wrapper, '重新登录')!.trigger('click')
    await flushPromises()

    expect(clearAuth).toHaveBeenCalledOnce()
    expect(router.currentRoute.value.path).toBe('/login')
    expect(store.showProgressDialog).toBe(false)
    expect(backupDialogActive.value).toBe(false)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it('无需重启的恢复失败结果点击关闭后重置状态与信号', async () => {
    const { wrapper, store } = await setup()
    const http = {
      get: vi.fn().mockResolvedValue({
        data: {
          status: 200,
          data: {
            type: 'restore',
            status: 'failed',
            is_running: false,
            restart_required: false,
            restart_supported: false,
            restart_requested: false,
            count: 0,
            total: 1,
            elapsed_ms: 1000,
            desc: '',
            error_msg: '',
          },
        },
        status: 200,
      }),
    }

    store.startProgressPolling('restore', http as never, 'receipt-2')
    await vi.advanceTimersByTimeAsync(3000)
    expect(wrapper.get('[role="dialog"]').text()).toContain('数据库恢复失败')
    expect(button(wrapper, '关闭')).toBeDefined()

    await button(wrapper, '关闭')!.trigger('click')
    await flushPromises()
    expect(store.showProgressDialog).toBe(false)
    expect(backupDialogActive.value).toBe(false)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it('备份进度查询重试耗尽后展示「重新查询」与「关闭」操作，支持恢复轮询或手动关闭', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const { wrapper, store } = await setup()
    const http = {
      get: vi.fn().mockRejectedValue(
        new HttpResponseError({
          status: 503,
          data: {
            status: 503,
            data: null,
            message: '服务暂不可用',
            error_code: 'SERVER_BUSY',
            instance: '/request-errors/ComponentTestFailure0002',
          },
        }),
      ),
    }

    store.startProgressPolling('backup', http as never)
    await vi.advanceTimersByTimeAsync(7000)
    await flushPromises()

    expect(wrapper.get('[role="dialog"]').text()).toContain('服务暂不可用，请重新查询或关闭弹窗。')
    expect(button(wrapper, '重新查询')).toBeDefined()
    expect(button(wrapper, '关闭')).toBeDefined()

    // 先验证「重新查询」可重新触发轮询并恢复
    http.get.mockResolvedValueOnce({
      status: 200,
      data: {
        status: 200,
        data: {
          type: 'backup',
          status: 'running',
          is_running: true,
          count: 3,
          total: 5,
          elapsed_ms: 8000,
          desc: '继续导出中',
          error_msg: '',
        },
      },
    })
    await button(wrapper, '重新查询')!.trigger('click')
    await vi.advanceTimersByTimeAsync(3000)
    await flushPromises()
    expect(wrapper.get('[role="dialog"]').text()).toContain('继续导出中')
    expect(button(wrapper, '关闭')).toBeUndefined()

    // 再次重试耗尽后通过「关闭」退出并复位信号
    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(button(wrapper, '关闭')).toBeDefined()
    await button(wrapper, '关闭')!.trigger('click')
    await flushPromises()

    expect(store.showProgressDialog).toBe(false)
    expect(backupDialogActive.value).toBe(false)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it('备份遇到 401 或认证清空时自动关闭弹窗，而恢复弹窗保持打开', async () => {
    const { wrapper, store, auth } = await setup()
    const http = {
      get: vi.fn().mockRejectedValue(
        new HttpResponseError({
          status: 401,
          data: {
            status: 401,
            data: null,
            message: '会话失效',
            error_code: 'SESSION_INVALID',
            instance: '/request-errors/ComponentTestFailure0003',
          },
        }),
      ),
    }

    store.startProgressPolling('backup', http as never)
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)

    await vi.advanceTimersByTimeAsync(3000)
    await flushPromises()
    expect(store.showProgressDialog).toBe(false)
    expect(backupDialogActive.value).toBe(false)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)

    // 恢复任务在 auth.clearAuth() 后仍保持弹窗可见
    http.get.mockResolvedValue({
      status: 200,
      data: {
        status: 200,
        data: {
          type: 'restore',
          status: 'running',
          is_running: true,
          count: 1,
          total: 2,
          elapsed_ms: 1000,
          desc: '恢复中',
          error_msg: '',
        },
      },
    })
    store.startProgressPolling('restore', http as never, 'receipt-keep')
    await flushPromises()
    auth.clearAuth()
    await flushPromises()
    expect(store.showProgressDialog).toBe(true)
    expect(backupDialogActive.value).toBe(true)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
    store.stopProgressPolling()
  })
})
