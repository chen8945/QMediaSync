// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ElementPlus, { ElMessage, ElUpload } from 'element-plus'
import { createPinia, disposePinia, getActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import App from '@/App.vue'
import AppBackupRestore from '@/views/backup/AppBackupRestore.vue'
import { httpKey } from '@/http/client'
import { HttpResponseError } from '@/http/errors'
import { useBackupStore } from '@/stores/backup'
import { useAuthStore } from '@/stores/auth'
import { formatDateTime } from '@/utils/timeUtils'
import * as authAPI from '@/api/auth'

enableAutoUnmount(afterEach)

describe('AppBackupRestore', () => {
  afterEach(() => {
    const activePinia = getActivePinia()
    if (activePinia) disposePinia(activePinia)
    vi.restoreAllMocks()
  })

  it('仅接受 .zip 备份文件、拦截非 ZIP 文件并提示恢复后重启服务', async () => {
    const messageError = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    const messageSuccess = vi
      .spyOn(ElMessage, 'success')
      .mockImplementation(() => ({ close: vi.fn() }))

    const wrapper = mount(AppBackupRestore, {
      global: {
        plugins: [createPinia(), ElementPlus],
        provide: {
          [httpKey]: {
            get: vi.fn().mockResolvedValue({
              status: 200,
              data: { status: 200, data: { directory: '/config/backups', files: [] } },
            }),
          },
        },
        stubs: { PageHeader: true },
      },
    })
    await flushPromises()

    const pageText = wrapper.text()
    expect(pageText).toContain('提示：恢复结束后服务保持暂停，需重启应用服务后重新登录')
    expect(pageText).toContain('原 config/')
    expect(pageText).toContain('encryption.key')
    expect(pageText.indexOf('提示：恢复结束后服务保持暂停')).toBeLessThan(
      pageText.indexOf('重要提示：当前备份与恢复功能仍在完善'),
    )

    const uploadOption = wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text().trim() === '上传备份')!
    await uploadOption.get('input').setValue(true)
    await flushPromises()

    const fileInput = wrapper.get('input[type="file"]')
    expect(fileInput.attributes('accept')).toBe('.zip')

    const startRestoreBtn = () =>
      wrapper.findAll('button').find((item) => item.text().trim() === '开始恢复')!
    expect(startRestoreBtn().attributes('disabled')).toBeDefined()

    // 选择非 .zip 文件应被拦截并保持“开始恢复”禁用
    Object.defineProperty(fileInput.element, 'files', {
      configurable: true,
      value: [new File(['SELECT 1;'], 'legacy.sql', { type: 'application/sql' })],
    })
    await fileInput.trigger('change')
    await flushPromises()

    expect(messageError).toHaveBeenCalledExactlyOnceWith('只支持 .zip 格式的文件')
    expect(startRestoreBtn().attributes('disabled')).toBeDefined()

    // 选择合法 .zip 文件应通过校验并启用“开始恢复”，并直接按毫秒格式化 lastModified
    const modifiedMs = Date.UTC(2026, 5, 28, 13, 31, 43)
    Object.defineProperty(fileInput.element, 'files', {
      configurable: true,
      value: [
        new File(['PK'], 'valid-backup.zip', {
          type: 'application/zip',
          lastModified: modifiedMs,
        }),
      ],
    })
    await fileInput.trigger('change')
    await flushPromises()

    expect(messageSuccess).toHaveBeenCalledExactlyOnceWith('文件已选择')
    expect(startRestoreBtn().attributes('disabled')).toBeUndefined()
    expect(wrapper.get('.file-info').text()).toContain(formatDateTime(modifiedMs))
    expect(wrapper.get('.file-info').text()).toContain('2 B')
  })

  it('不渲染 .el-upload-list，触发 ElUpload on-remove 时清空已选文件并禁用开始恢复', async () => {
    vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    const infoSpy = vi.spyOn(ElMessage, 'info').mockImplementation(() => ({ close: vi.fn() }))

    const wrapper = mount(AppBackupRestore, {
      global: {
        plugins: [createPinia(), ElementPlus],
        provide: {
          [httpKey]: {
            get: vi.fn().mockResolvedValue({
              status: 200,
              data: { status: 200, data: { directory: '/config/backups', files: [] } },
            }),
          },
        },
        stubs: { PageHeader: true },
      },
    })
    try {
      await flushPromises()

      const uploadOption = wrapper
        .findAll('.el-segmented__item')
        .find((item) => item.text().trim() === '上传备份')!
      await uploadOption.get('input').setValue(true)
      await flushPromises()

      const fileInput = wrapper.get('input[type="file"]')
      const validFile = new File(['PK'], 'valid-backup.zip', { type: 'application/zip' })
      Object.defineProperty(fileInput.element, 'files', {
        configurable: true,
        value: [validFile],
      })
      await fileInput.trigger('change')
      await flushPromises()

      const startRestoreBtn = () =>
        wrapper.findAll('button').find((item) => item.text().trim() === '开始恢复')!
      expect(wrapper.find('.el-upload-list').exists()).toBe(false)
      expect(wrapper.find('.file-info').exists()).toBe(true)
      expect(startRestoreBtn().attributes('disabled')).toBeUndefined()

      const uploadComponent = wrapper.getComponent(ElUpload)
      expect(uploadComponent.props('showFileList')).toBe(false)
      const onRemove = uploadComponent.props('onRemove') as
        ((file: unknown, files: unknown[]) => void) | undefined
      expect(typeof onRemove).toBe('function')
      onRemove!({ name: validFile.name, raw: validFile }, [])
      await flushPromises()

      expect(wrapper.find('.el-upload-list').exists()).toBe(false)
      expect(wrapper.find('.file-info').exists()).toBe(false)
      expect(startRestoreBtn().attributes('disabled')).toBeDefined()
      expect(infoSpy).not.toHaveBeenCalled()
    } finally {
      wrapper.unmount()
    }
  })

  it('在本地备份与上传备份间切换时通过 v-show 保留已加载文件列表，不重复请求接口', async () => {
    const get = vi.fn().mockResolvedValue({
      status: 200,
      data: {
        status: 200,
        data: {
          directory: '/config/backups',
          files: [{ file_name: 'kept.zip', file_size: 1024, modified_at: 1000 }],
        },
      },
    })
    const wrapper = mount(AppBackupRestore, {
      attachTo: document.body,
      global: {
        plugins: [createPinia(), ElementPlus],
        provide: { [httpKey]: { get } },
        stubs: { PageHeader: true },
      },
    })
    await flushPromises()
    expect(get).toHaveBeenCalledTimes(1)
    expect(wrapper.get('.restore-source-panel').isVisible()).toBe(true)
    expect(wrapper.get('.restore-upload-card').isVisible()).toBe(false)

    const findOption = (label: string) =>
      wrapper.findAll('.el-segmented__item').find((item) => item.text().trim() === label)!

    await findOption('上传备份').get('input').setValue(true)
    await flushPromises()
    expect(wrapper.get('.restore-source-panel').isVisible()).toBe(false)
    expect(wrapper.get('.restore-upload-card').isVisible()).toBe(true)

    await findOption('本地备份').get('input').setValue(true)
    await flushPromises()
    expect(wrapper.get('.restore-source-panel').isVisible()).toBe(true)
    expect(wrapper.get('.restore-upload-card').isVisible()).toBe(false)
    expect(get).toHaveBeenCalledTimes(1)
  })
})

describe('恢复结果与重启服务交互', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.spyOn(authAPI, 'fetchSession').mockResolvedValue({ authenticated: false })
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    for (const method of ['success', 'error', 'warning'] as const)
      vi.spyOn(ElMessage, method).mockImplementation(() => ({ close: vi.fn() }))
  })
  afterEach(() => {
    disposePinia(getActivePinia()!)
    vi.clearAllTimers()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  const setup = async (overrides = {}) => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: { template: '<div />' } },
        { path: '/login', name: 'login', component: { template: '<div>登录页面</div>' } },
      ],
    })
    await router.push('/')
    await router.isReady()
    const pinia = createPinia()
    const store = useBackupStore(pinia)
    const wrapper = mount(App, {
      global: {
        plugins: [pinia, router, ElementPlus],
        provide: {
          [httpKey]: { get: vi.fn().mockResolvedValue({ data: { status: 200, data: null } }) },
        },
        stubs: {
          DirectoryOperations: true,
          ElDialog: {
            props: ['modelValue', 'title'],
            template:
              '<div v-if="modelValue" role="dialog"><h2>{{ title }}</h2><slot /><slot name="footer" /></div>',
          },
        },
      },
    })
    const result = {
      type: 'restore',
      status: 'completed',
      is_running: false,
      restart_required: true,
      restart_supported: true,
      restart_requested: false,
      count: 2,
      total: 2,
      elapsed_ms: 1000,
      desc: '',
      error_msg: '',
      ...overrides,
    }
    const http = {
      get: vi.fn().mockResolvedValue({ data: { status: 200, data: result }, status: 200 }),
      post: vi.fn().mockResolvedValue({
        data: { status: 200, data: { ...result, restart_requested: true } },
        status: 200,
      }),
    }
    store.startProgressPolling('restore', http as never, 'test-restore-receipt')
    await flushPromises()
    await vi.dynamicImportSettled()
    await flushPromises()
    await vi.advanceTimersByTimeAsync(3000)
    await flushPromises()
    return { wrapper, router, store, http, auth: useAuthStore(pinia) }
  }

  const button = (wrapper: VueWrapper, label: string) =>
    wrapper.findAll('button').find((item) => item.text() === label)

  it.each(['completed', 'failed'])(
    '%s 后点击重启并等待上线，保留原结果，点击重新登录后关闭结果弹窗',
    async (status) => {
      const { wrapper, router, store, http, auth } = await setup({ status })
      const expectedTitle = status === 'failed' ? '数据库恢复失败' : '数据库恢复已完成'
      expect(wrapper.get('[role="dialog"]').text()).toContain(expectedTitle)
      await button(wrapper, '重启服务')!.trigger('click')
      await flushPromises()
      expect(button(wrapper, '正在重启服务')!.attributes('disabled')).toBeDefined()
      expect(wrapper.text()).toContain('正在等待服务重新上线')
      expect(wrapper.text()).toContain(expectedTitle)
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
      expect(wrapper.text()).toContain(expectedTitle)
      expect(wrapper.text()).toContain('服务已重新上线，请重新登录')
      expect(router.currentRoute.value.path).toBe('/')
      expect(store.progress?.status).toBe(status)
      const clearAuth = vi.spyOn(auth, 'clearAuth')
      await button(wrapper, '重新登录')!.trigger('click')
      await flushPromises()
      expect(router.currentRoute.value.path).toBe('/login')
      expect(clearAuth).toHaveBeenCalledOnce()
      expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
      expect(http.post).toHaveBeenCalledTimes(1)
    },
  )

  it('不支持的运行方式显示手动提示，预检失败仅允许关闭', async () => {
    const { wrapper, store } = await setup({ restart_supported: false })
    expect(button(wrapper, '重启服务')).toBeUndefined()
    expect(wrapper.text()).toContain('当前运行方式不支持页面重启')
    expect(button(wrapper, '检查服务状态')).toBeDefined()
    store.restartRequired = false
    store.progress = { running: false, status: 'failed', current_step: '恢复任务失败' }
    await flushPromises()
    expect(button(wrapper, '检查服务状态')).toBeUndefined()
    await button(wrapper, '关闭')!.trigger('click')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it('手动检查服务先保留恢复弹窗，重启且会话可用后才允许重新登录', async () => {
    const { wrapper, router, store, http } = await setup({ restart_supported: false })
    const reload = vi.spyOn(window.location, 'reload').mockImplementation(() => {})
    await button(wrapper, '检查服务状态')!.trigger('click')
    expect(wrapper.text()).toContain('正在检查服务状态')
    expect(button(wrapper, '正在重启服务')).toBeUndefined()
    await vi.advanceTimersByTimeAsync(3000)
    expect(wrapper.text()).toContain('请先重启 QMediaSync 服务后再检查')
    expect(router.currentRoute.value.path).toBe('/')
    expect(store.showProgressDialog).toBe(true)
    expect(reload).not.toHaveBeenCalled()
    expect(http.post).not.toHaveBeenCalled()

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
    vi.mocked(authAPI.fetchSession).mockRejectedValueOnce(
      new HttpResponseError({
        status: 503,
        data: {
          status: 503,
          data: null,
          message: '请求处理失败',
          instance: '/request-errors/ComponentTestFailure0001',
          error_code: 'DATABASE_MAINTENANCE',
        },
      }),
    )
    await button(wrapper, '检查服务状态')!.trigger('click')
    await vi.advanceTimersByTimeAsync(3000)
    expect(button(wrapper, '重新登录')).toBeUndefined()
    await vi.advanceTimersByTimeAsync(2000)
    expect(button(wrapper, '重新登录')).toBeDefined()
    await button(wrapper, '重新登录')!.trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/login')
    expect(http.post).not.toHaveBeenCalled()
    expect(reload).not.toHaveBeenCalled()
  })

  it('恢复已提交后的收尾失败明确说明数据已提交，重启后仍保留结论', async () => {
    const { wrapper, http } = await setup({
      status: 'failed',
      error_code: 'RESTORE_FAILED',
      error_msg: '恢复任务失败，请查看服务日志。',
      restore_outcome: 'committed',
    })
    expect(wrapper.get('[role="dialog"]').text()).toContain('数据库恢复已提交，后续处理未完成')
    expect(wrapper.text()).not.toContain('已确认回滚')
    await button(wrapper, '重启服务')!.trigger('click')
    await flushPromises()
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
    expect(wrapper.get('[role="dialog"]').text()).toContain('数据库恢复已提交，后续处理未完成')
    expect(button(wrapper, '重新登录')).toBeDefined()
  })
})
