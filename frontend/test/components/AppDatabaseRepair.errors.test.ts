import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { AxiosError, CanceledError } from 'axios'
import { ElMessage } from 'element-plus'
import { createPinia } from 'pinia'
import { defineComponent } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppDatabaseRepair from '@/views/backup/AppDatabaseRepair.vue'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import { useAuthStore } from '@/stores/auth'
import { createDeferred } from '../support/deferred'

const DialogStub = defineComponent({
  props: {
    modelValue: Boolean,
    title: String,
    width: String,
    closeOnClickModal: Boolean,
    closeOnPressEscape: Boolean,
    showClose: Boolean,
    beforeClose: Function,
  },
  emits: ['update:modelValue'],
  template:
    '<section v-if="modelValue" role="dialog" :data-title="title"><slot /><slot name="footer" /></section>',
})

const wrappers: VueWrapper[] = []
const failure = (status: number, error_code?: string) =>
  new HttpResponseError({
    status,
    data: {
      status: status,
      message: 'SQL secret',
      error_code: error_code ?? 'TEST_REQUEST_FAILED',
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    },
  })
const runRepair = async (post: ReturnType<typeof vi.fn>) => {
  const wrapper = mount(AppDatabaseRepair, {
    global: { provide: { [httpKey]: { post } }, stubs: { PageHeader: true } },
  })
  wrappers.push(wrapper)
  await wrapper.get('button').trigger('click')
  await flushPromises()
  expect(post).toHaveBeenCalledExactlyOnceWith('/api/database/repair')
  expect(wrapper.get('button').text()).toBe('修复数据库')
  return wrapper
}

beforeEach(() => {
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(console, 'error').mockImplementation(() => undefined)
})
afterEach(() => {
  wrappers.splice(0).forEach((wrapper) => wrapper.unmount())
  vi.restoreAllMocks()
})

describe('数据库修复请求', () => {
  it('修复返回的消息与警告进入现有反馈', async () => {
    const message = '服务器确认测试修复请求'
    const warning = '测试修复仍需人工确认'
    await runRepair(
      vi.fn().mockResolvedValue({
        status: 200,
        data: { status: 200, data: null, message, warnings: [warning] },
      }),
    )
    expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(`${message}；${warning}`)
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('业务失败不误报成功并展示服务端原因', async () => {
    await runRepair(
      vi.fn().mockResolvedValue({
        status: 500,
        data: {
          status: 500,
          message: '修复数据库失败：磁盘空间不足',
          data: null,
          instance: '/request-errors/ComponentTestFailure0001',
          error_code: 'TEST_REQUEST_FAILED',
        },
      }),
    )
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('修复数据库失败：磁盘空间不足')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(console.error).toHaveBeenCalledExactlyOnceWith(
      '数据库修复失败：',
      expect.objectContaining({ status: 500 }),
    )
  })
  it.each([
    [
      failure(403, 'CSRF_TOKEN_INVALID'),
      '请求安全校验失败，请刷新页面后重试；若问题持续，请重新登录',
    ],
    [
      failure(403, 'REQUEST_ORIGIN_INVALID'),
      '访问地址校验失败。使用反向代理时，请检查域名、协议和端口的转发配置',
    ],
    [
      new AxiosError('SQL secret', 'ETIMEDOUT', {
        method: 'post',
        url: '/x',
        headers: {},
      } as never),
      '请求超时，操作结果尚未确认。请先检查操作是否已生效，避免重复提交',
    ],
  ])('请求失败使用公共分类且不重发：%s', async (error, message) => {
    await runRepair(vi.fn().mockRejectedValue(error))
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(message)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('secret')
  })
  it.each(['cancel', 'handled'])('%s 静默结束', async (kind) => {
    const error = kind === 'cancel' ? new CanceledError() : failure(401)
    if (kind === 'handled') markAuthInvalidationHandled(error)
    await runRepair(vi.fn().mockRejectedValue(error))
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })
  it('合法空数据成功显示修复成功', async () => {
    await runRepair(vi.fn().mockResolvedValue({ status: 200, data: { status: 200, data: null } }))
    expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith('数据库修复成功')
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('修复请求在途期间禁止重入，卸载后完成或失败均保持静默', async () => {
    const firstPending = createDeferred<{ status: number; data: { status: number; data: null } }>()
    const post = vi.fn().mockReturnValueOnce(firstPending.promise)
    const wrapper = mount(AppDatabaseRepair, {
      global: { provide: { [httpKey]: { post } }, stubs: { PageHeader: true } },
    })
    wrappers.push(wrapper)

    const button = wrapper.get('button')
    await button.trigger('click')
    expect(post).toHaveBeenCalledTimes(1)
    expect(button.attributes('disabled')).toBeDefined()
    expect(button.text()).toBe('修复中…')

    await button.trigger('click')
    await flushPromises()
    expect(post).toHaveBeenCalledTimes(1)

    firstPending.resolve({ status: 200, data: { status: 200, data: null } })
    await flushPromises()
    expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith('数据库修复成功')
    expect(button.attributes('disabled')).toBeUndefined()
    expect(button.text()).toBe('修复数据库')

    for (const outcome of ['success', 'failure'] as const) {
      vi.mocked(ElMessage.success).mockClear()
      vi.mocked(ElMessage.error).mockClear()
      vi.mocked(console.error).mockClear()
      const unmountPending = createDeferred<unknown>()
      const unmountPost = vi.fn().mockReturnValueOnce(unmountPending.promise)
      const unmountWrapper = mount(AppDatabaseRepair, {
        global: { provide: { [httpKey]: { post: unmountPost } }, stubs: { PageHeader: true } },
      })
      wrappers.push(unmountWrapper)

      await unmountWrapper.get('button').trigger('click')
      unmountWrapper.unmount()
      if (outcome === 'success') {
        unmountPending.resolve({ status: 200, data: { status: 200, data: null } })
      } else {
        unmountPending.resolve({
          status: 500,
          data: {
            status: 500,
            message: '修复失败',
            data: null,
            instance: '/request-errors/ComponentTestFailure0001',
            error_code: 'TEST_REQUEST_FAILED',
          },
        })
      }
      await flushPromises()
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
    }
  })
})

describe('清理历史数据与清空重置数据库', () => {
  it('展示 6 项勾选项与安心提示，提交清理后展示分类清理计数', async () => {
    const post = vi.fn().mockResolvedValueOnce({
      status: 200,
      data: {
        status: 200,
        message: '共清理 42 条历史记录，并已回收数据库空间',
        warnings: [],
        data: {
          total_deleted: 42,
          sync_and_transfer: 20,
          media_server_history: 5,
          sessions_and_temp: 10,
          scrape_records: 4,
          failed_backups: 3,
          compacted: true,
          summary: '共清理 42 条历史记录，并已回收数据库空间',
        },
      },
    })
    const wrapper = mount(AppDatabaseRepair, {
      global: {
        provide: { [httpKey]: { post } },
        stubs: { PageHeader: true, ElDialog: DialogStub },
      },
    })
    wrappers.push(wrapper)

    expect(wrapper.text()).toContain('清理历史数据')
    expect(wrapper.text()).toContain(
      '清理不会影响系统配置、网盘账号、同步/刮削规则及本地/网盘媒体文件',
    )
    expect(wrapper.text()).toContain('默认保留最近 30 天记录，不影响正常回滚')
    expect(wrapper.text()).toContain('按需勾选，大数据库可能耗时数秒')

    const checkboxes = wrapper.findAll('.cleanup-options-list input[type="checkbox"]')
    expect(checkboxes).toHaveLength(6)
    expect(checkboxes.map((checkbox) => (checkbox.element as HTMLInputElement).checked)).toEqual([
      true,
      true,
      true,
      true,
      false,
      false,
    ])
    // 勾选后两项「无效历史备份记录」与「空间压缩」
    await checkboxes[4]!.setValue(true)
    await checkboxes[5]!.setValue(true)

    const cleanupBtn = wrapper
      .findAll('button')
      .find((button) => button.text().includes('开始清理'))!
    await cleanupBtn.trigger('click')
    await flushPromises()

    expect(post).toHaveBeenCalledExactlyOnceWith(
      '/api/database/cleanup',
      {
        clean_sync_and_transfer: true,
        clean_media_server_history: true,
        clean_sessions_and_temp: true,
        clean_scrape_records: true,
        clean_failed_backups: true,
        compact_database: true,
      },
      { timeout: 120000 },
    )
    expect(ElMessage.success).toHaveBeenCalledWith('共清理 42 条历史记录，并已回收数据库空间')
    expect(wrapper.get('.cleanup-result-box').text()).toContain('20 条')
    expect(wrapper.get('.cleanup-result-box').text()).toContain('5 条')
    expect(wrapper.get('.cleanup-result-box').text()).toContain('10 条')
    expect(wrapper.get('.cleanup-result-box').text()).toContain('4 条')
    expect(wrapper.get('.cleanup-result-box').text()).toContain('3 条')
    expect(wrapper.get('.cleanup-result-box').text()).toContain('已执行压缩')
    expect(wrapper.get('.cleanup-result-box').text()).toContain('42 条')
  })

  it('全部取消勾选时禁用清理按钮；收到 409 CLEANUP_IN_PROGRESS 时给出友好提示', async () => {
    const post = vi.fn().mockRejectedValueOnce(
      new HttpResponseError({
        status: 409,
        data: {
          status: 409,
          error_code: 'CLEANUP_IN_PROGRESS',
          message: '数据库清理或维护正在进行中，请稍后再试',
          data: null,
          instance: '/request-errors/ComponentTestFailure0001',
        },
      }),
    )
    const wrapper = mount(AppDatabaseRepair, {
      global: {
        provide: { [httpKey]: { post } },
        stubs: { PageHeader: true, ElDialog: DialogStub },
      },
    })
    wrappers.push(wrapper)

    const cleanupBtn = () =>
      wrapper.findAll('button').find((button) => button.text().includes('开始清理'))!
    await cleanupBtn().trigger('click')
    await flushPromises()

    expect(post).toHaveBeenCalledExactlyOnceWith(
      '/api/database/cleanup',
      {
        clean_sync_and_transfer: true,
        clean_media_server_history: true,
        clean_sessions_and_temp: true,
        clean_scrape_records: true,
        clean_failed_backups: false,
        compact_database: false,
      },
      { timeout: 60000 },
    )

    expect(ElMessage.warning).toHaveBeenCalledWith('数据库清理或维护正在进行中，请稍后再试')
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(wrapper.get('.cleanup-conflict-alert').text()).toContain(
      '数据库清理或维护正在进行中，请稍后再试',
    )

    const checkboxes = wrapper.findAll('.cleanup-options-list input[type="checkbox"]')
    for (const checkbox of checkboxes) {
      if ((checkbox.element as HTMLInputElement).checked) {
        await checkbox.setValue(false)
      }
    }
    expect(cleanupBtn().attributes('disabled')).toBeDefined()
  })

  it('清空全部数据表返回 restart_required 后清除本地会话、锁定操作并弹出不可关闭重启引导', async () => {
    const pinia = createPinia()
    const authStore = useAuthStore(pinia)
    authStore.login({
      user: { id: '1', username: 'admin' },
      csrfToken: 'csrf-token',
    })
    expect(authStore.isAuthenticated).toBe(true)

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/database/repair', name: 'database-repair', component: { template: '<div />' } },
        { path: '/login', name: 'login', component: { template: '<div />' } },
      ],
    })
    await router.push('/database/repair')
    await router.isReady()
    const replaceSpy = vi.spyOn(router, 'replace')

    const post = vi.fn().mockResolvedValueOnce({
      status: 200,
      data: {
        status: 200,
        message: '已删除所有表，请重启应用',
        warnings: [],
        data: { restart_required: true },
      },
    })

    const wrapper = mount(AppDatabaseRepair, {
      global: {
        plugins: [pinia, router],
        provide: { [httpKey]: { post } },
        stubs: { PageHeader: true, ElDialog: DialogStub },
      },
    })
    wrappers.push(wrapper)

    await wrapper
      .findAll('button')
      .find((button) => button.text().includes('清空全部数据表'))!
      .trigger('click')
    await flushPromises()

    const confirmDialog = wrapper.get('[data-title="危险操作确认：清空全部数据表"]')
    const confirmResetBtn = () =>
      confirmDialog.findAll('button').find((button) => button.text().includes('确认清空数据库'))!
    expect(confirmResetBtn().attributes('disabled')).toBeDefined()

    await confirmDialog.get('input[type="checkbox"]').setValue(true)
    expect(confirmResetBtn().attributes('disabled')).toBeUndefined()

    await confirmResetBtn().trigger('click')
    await flushPromises()

    expect(post).toHaveBeenCalledExactlyOnceWith('/api/database/delete-all-table')
    expect(authStore.isAuthenticated).toBe(false)
    expect(authStore.user).toBeNull()

    const restartDialog = wrapper
      .findAllComponents(DialogStub)
      .find((dialog) => dialog.props('title') === '请重启应用并重新初始化')!
    expect(restartDialog).toBeDefined()
    expect(restartDialog.attributes('data-title')).toBe('请重启应用并重新初始化')
    expect(restartDialog.props('width')).toBe('var(--qms-dialog-width-md)')
    expect(restartDialog.props('closeOnClickModal')).toBe(false)
    expect(restartDialog.props('closeOnPressEscape')).toBe(false)
    expect(restartDialog.props('showClose')).toBe(false)
    expect(restartDialog.text()).toContain('重启 QMediaSync')
    expect(restartDialog.text()).toContain('重新创建管理员账号')

    // 页面所有主按钮进入锁定态
    expect(
      wrapper
        .findAll('button')
        .find((button) => button.text() === '修复数据库')!
        .attributes('disabled'),
    ).toBeDefined()
    expect(
      wrapper
        .findAll('button')
        .find((button) => button.text().includes('开始清理'))!
        .attributes('disabled'),
    ).toBeDefined()

    await restartDialog
      .findAll('button')
      .find((button) => button.text().includes('前往登录 / 初始化页面'))!
      .trigger('click')
    expect(replaceSpy).toHaveBeenCalledWith({ name: 'login' })
  })
})
