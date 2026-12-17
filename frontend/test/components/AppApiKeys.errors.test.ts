import { DOMWrapper, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { AxiosError, CanceledError, type InternalAxiosRequestConfig } from 'axios'
import {
  ElButton,
  ElDialog,
  ElForm,
  ElMessage,
  ElMessageBox,
  ElSwitch,
  ElTableColumn,
} from 'element-plus'
import InlineConfirmPopover from '@/components/common/InlineConfirmPopover.vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppApiKeys from '@/views/settings/tabs/AppApiKeys.vue'
import { httpKey } from '@/http/client'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'

const createRejectableDeferred = <T>() => {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((resolvePromise, rejectPromise) => {
    resolve = resolvePromise
    reject = rejectPromise
  })
  return { promise, resolve, reject }
}

const row = { id: 4, name: 'CI', key_prefix: 'qms_ci', is_active: true, created_at: 1 }
const success = (data: unknown = null) => ({ status: 200, data: { status: 200, data } })
const failure = (status = 500, error_code?: string) =>
  new HttpResponseError({
    status,
    data: {
      status: status,
      message: 'API Key 操作失败，请稍后重试',
      error_code: error_code ?? 'TEST_REQUEST_FAILED',
      data: null,
      instance: '/request-errors/ComponentTestFailure0001',
    },
  })
const wrappers: VueWrapper[] = []
const createHTTP = () => ({
  get: vi.fn().mockResolvedValue(success([{ ...row }])),
  post: vi.fn().mockResolvedValue(success({ ...row, key: 'qms_created_once' })),
  put: vi.fn().mockResolvedValue(success()),
  delete: vi.fn().mockResolvedValue(success()),
})
const mountPage = async (http = createHTTP()) => {
  const wrapper = mount(AppApiKeys, {
    attachTo: document.body,
    global: {
      provide: { [httpKey]: http },
      stubs: { PageHeader: { template: '<div><slot name="actions" /></div>' } },
    },
  })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}
const clickButton = async (wrapper: VueWrapper, label: string) => {
  const button = wrapper.findAll('button').find((button) => button.text() === label)
  expect(button, label).toBeDefined()
  await button!.trigger('click')
  await flushPromises()
}
const visibleConfirmPopovers = () =>
  new DOMWrapper(document.body)
    .findAll('.qms-inline-confirm')
    .filter((popover) => popover.isVisible())
const confirmInlineDelete = async (wrapper: VueWrapper, index = 0) => {
  const trigger = wrapper.findAll('button').filter((button) => button.text() === '删除')[index]
  expect(trigger, '删除按钮').toBeDefined()
  await trigger!.trigger('click')
  await flushPromises()
  await vi.waitFor(() => expect(visibleConfirmPopovers()).toHaveLength(1))
  const confirmButton = visibleConfirmPopovers()[0]!
    .findAll('button')
    .find((button) => button.text() === '删除')
  expect(confirmButton, '删除').toBeDefined()
  await confirmButton!.trigger('click')
  await flushPromises()
}
const openCreate = async (wrapper: VueWrapper) => {
  await clickButton(wrapper, '生成 API Key')
  const dialog = wrapper.findAllComponents(ElDialog)[0]
  await dialog.get('input').setValue('  kept name  ')
  return dialog
}

beforeEach(() => {
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(console, 'error').mockImplementation(() => undefined)
})
afterEach(() => {
  wrappers.splice(0).forEach((wrapper) => wrapper.unmount())
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

describe('API Key 请求失败行为', () => {
  it.each(['create', 'toggle', 'delete'] as const)(
    '%s 成功反馈保留消息、警告和已提交结果',
    async (action) => {
      const http = createHTTP()
      const reply = {
        status: 200,
        data: {
          status: 200,
          data: action === 'create' ? { ...row, key: 'qms_created_once' } : null,
          message: '服务端密钥操作结果',
          warnings: ['密钥操作附加提醒'],
        },
      }
      http.post.mockResolvedValue(reply)
      http.put.mockResolvedValue(reply)
      http.delete.mockResolvedValue(reply)
      const wrapper = await mountPage(http)
      if (action === 'create') {
        await clickButton(await openCreate(wrapper), '生成')
        const created = wrapper.findAllComponents(ElDialog)[1]
        expect(created.props('modelValue')).toBe(true)
        expect(created.get<HTMLInputElement>('input').element.value).toBe('qms_created_once')
      } else if (action === 'toggle') {
        await wrapper.get('[role="switch"]').trigger('click')
        await flushPromises()
      } else {
        await confirmInlineDelete(wrapper)
      }
      expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(
        '服务端密钥操作结果；密钥操作附加提醒',
      )
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(http.get).toHaveBeenCalledTimes(2)
      expect(console.error).not.toHaveBeenCalled()
    },
  )

  it.each([
    [failure(), 'API Key 操作失败，请稍后重试'],
    [
      failure(403, 'REQUEST_ORIGIN_INVALID'),
      '访问地址校验失败。使用反向代理时，请检查域名、协议和端口的转发配置',
    ],
    [
      failure(403, 'CSRF_TOKEN_INVALID'),
      '请求安全校验失败，请刷新页面后重试；若问题持续，请重新登录',
    ],
    [
      new AxiosError('timeout qms_secret_key', 'ETIMEDOUT', {
        method: 'post',
        url: '/api/api-keys',
      } as InternalAxiosRequestConfig),
      '请求超时，操作结果尚未确认。请先检查操作是否已生效，避免重复提交',
    ],
  ])('创建失败保留弹窗和原始输入：%s', async (error, message) => {
    const http = createHTTP()
    http.post.mockRejectedValue(error)
    const wrapper = await mountPage(http)
    const dialog = await openCreate(wrapper)
    await clickButton(dialog, '生成')
    expect(http.post).toHaveBeenCalledExactlyOnceWith('/api/api-keys', { name: 'kept name' })
    expect(dialog.props('modelValue')).toBe(true)
    expect(dialog.get<HTMLInputElement>('input').element.value).toBe('  kept name  ')
    expect(wrapper.findAllComponents(ElDialog)[1].props('modelValue')).toBe(false)
    expect(http.get).toHaveBeenCalledTimes(1)
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(message)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('qms_secret_key')
  })

  it('请求失败不展示新密钥或刷新列表', async () => {
    const http = createHTTP()
    http.post.mockResolvedValue({
      status: 500,
      data: {
        status: 500,
        message: 'API Key 操作失败，请稍后重试',
        data: null,
        instance: '/request-errors/ComponentTestFailure0001',
        error_code: 'TEST_REQUEST_FAILED',
      },
    })
    const wrapper = await mountPage(http)
    const dialog = await openCreate(wrapper)
    await clickButton(dialog, '生成')
    expect(dialog.props('modelValue')).toBe(true)
    expect(http.get).toHaveBeenCalledTimes(1)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('API Key 操作失败，请稍后重试')
  })

  it.each([true, false])('状态 %s 的开关更新失败恢复原值', async (is_active) => {
    const http = createHTTP()
    http.get.mockResolvedValue(success([{ ...row, is_active }]))
    http.put.mockResolvedValue({
      status: 500,
      data: {
        status: 500,
        message: 'API Key 操作失败，请稍后重试',
        data: null,
        instance: '/request-errors/ComponentTestFailure0001',
        error_code: 'TEST_REQUEST_FAILED',
      },
    })
    const wrapper = await mountPage(http)
    const toggle = wrapper.get('[role="switch"]')
    await toggle.trigger('click')
    await flushPromises()
    expect(http.put).toHaveBeenCalledExactlyOnceWith('/api/api-keys/4/status', {
      is_active: !is_active,
    })
    expect(toggle.attributes('aria-checked')).toBe(String(is_active))
    expect(http.get).toHaveBeenCalledTimes(1)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('API Key 操作失败，请稍后重试')
  })

  it('创建成功后刷新失败且无具体原因时不重复拼接加载失败文案', async () => {
    const http = createHTTP()
    const wrapper = await mountPage(http)
    const dialog = await openCreate(wrapper)
    http.get.mockRejectedValue(new Error('secret'))
    await clickButton(dialog, '生成')
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('操作已成功，但刷新 API Key 列表失败')
  })

  it('创建成功后刷新失败仍展示一次明文，并准确说明刷新失败', async () => {
    const http = createHTTP()
    http.post.mockResolvedValue({
      status: 201,
      data: { status: 201, data: { ...row, key: 'qms_created_once' }, message: '已提交的密钥结果' },
    })
    const wrapper = await mountPage(http)
    const dialog = await openCreate(wrapper)
    http.get.mockRejectedValue(failure())
    await clickButton(dialog, '生成')
    expect(wrapper.get('.el-table.qms-table').text()).toContain('qms_ci')
    const created = wrapper.findAllComponents(ElDialog)[1]
    expect(dialog.props('modelValue')).toBe(false)
    expect(created.props('modelValue')).toBe(true)
    expect(created.get<HTMLInputElement>('input').element.value).toBe('qms_created_once')
    expect(ElMessage.success).toHaveBeenCalledExactlyOnceWith('已提交的密钥结果')
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith(
      '操作已成功，但刷新 API Key 列表失败：API Key 操作失败，请稍后重试',
    )
    expect(http.post).toHaveBeenCalledTimes(1)
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toMatch(
      /qms_created_once|qms_secret_key/,
    )
    await clickButton(created, '我已妥善保存')
    expect(created.props('modelValue')).toBe(false)
  })

  it('删除失败保留原列表，不进行成功刷新', async () => {
    const http = createHTTP()
    http.delete.mockRejectedValue(failure())
    const wrapper = await mountPage(http)
    await confirmInlineDelete(wrapper)
    expect(http.delete).toHaveBeenCalledExactlyOnceWith('/api/api-keys/4')
    expect(http.get).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('qms_ci')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('API Key 操作失败，请稍后重试')
  })

  it.each(['cancel', 'handled'])('创建请求 %s 静默保留输入', async (kind) => {
    const error = kind === 'cancel' ? new CanceledError() : failure(401)
    if (kind === 'handled') markAuthInvalidationHandled(error)
    const http = createHTTP()
    http.post.mockRejectedValue(error)
    const wrapper = await mountPage(http)
    const dialog = await openCreate(wrapper)
    await clickButton(dialog, '生成')
    expect(dialog.props('modelValue')).toBe(true)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it.each(['button', 'escape'] as const)('删除就地气泡通过 %s 取消不发请求', async (mode) => {
    const confirmBox = vi.spyOn(ElMessageBox, 'confirm')
    const http = createHTTP()
    const wrapper = await mountPage(http)
    await clickButton(wrapper, '删除')
    await vi.waitFor(() => expect(visibleConfirmPopovers()).toHaveLength(1))
    expect(visibleConfirmPopovers()[0]!.text()).toContain('确认删除“CI”吗？')
    if (mode === 'button') {
      await visibleConfirmPopovers()[0]!
        .findAll('button')
        .find((button) => button.text() === '取消')!
        .trigger('click')
    } else {
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    }
    await flushPromises()
    await vi.waitFor(() => expect(visibleConfirmPopovers()).toHaveLength(0))
    expect(confirmBox).not.toHaveBeenCalled()
    expect(http.delete).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('删除操作具备行级防重入锁，请求在途期间禁止重复触发且不阻塞其他行', async () => {
    const rowA = { ...row, id: 4, name: 'CI', key_prefix: 'qms_ci' }
    const rowB = { ...row, id: 5, name: 'Deploy', key_prefix: 'qms_dep' }
    const deleteDeferred = createRejectableDeferred<ReturnType<typeof success>>()
    const http = createHTTP()
    http.get.mockResolvedValue(success([rowA, rowB]))
    http.delete.mockReturnValueOnce(deleteDeferred.promise)

    const wrapper = await mountPage(http)
    const deleteButtons = () =>
      wrapper
        .findAllComponents(ElButton)
        .filter((button) => button.classes().includes('api-key-row-delete-btn'))
    const switches = () => wrapper.findAllComponents(ElSwitch)

    // 确认后进入删除在途：当前行按钮 loading + disabled、开关 disabled，其他行不受影响，重触发不发二次 DELETE
    await confirmInlineDelete(wrapper, 0)
    expect(deleteButtons()[0]!.props('loading')).toBe(true)
    expect(deleteButtons()[0]!.props('disabled')).toBe(true)
    expect(switches()[0]!.props('disabled')).toBe(true)
    expect(deleteButtons()[1]!.props('disabled')).toBe(false)

    deleteButtons()[0]!.vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(visibleConfirmPopovers()).toHaveLength(0)
    expect(http.delete).toHaveBeenCalledTimes(1)

    // 删除失败后释放行级锁
    deleteDeferred.reject(failure())
    await flushPromises()
    expect(deleteButtons()[0]!.props('loading')).toBe(false)
    expect(deleteButtons()[0]!.props('disabled')).toBe(false)
    expect(switches()[0]!.props('disabled')).toBe(false)
  })

  it('并发刷新列表具备请求代次门控与卸载失效保护，旧响应不覆写新状态或提前清除 loading', async () => {
    const first = createRejectableDeferred<ReturnType<typeof success>>()
    const second = createRejectableDeferred<ReturnType<typeof success>>()
    const third = createRejectableDeferred<ReturnType<typeof success>>()
    const fourth = createRejectableDeferred<ReturnType<typeof success>>()
    const unmountReq = createRejectableDeferred<ReturnType<typeof success>>()

    const http = createHTTP()
    http.get
      .mockResolvedValueOnce(success([{ ...row, name: 'Initial', key_prefix: 'qms_init' }]))
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise)
      .mockReturnValueOnce(third.promise)
      .mockReturnValueOnce(fourth.promise)
      .mockReturnValueOnce(unmountReq.promise)

    const wrapper = await mountPage(http)
    const refreshButton = () =>
      wrapper.findAllComponents(ElButton).find((button) => button.text() === '刷新')!

    // 并发两次刷新，旧请求先返回时不得覆写列表也不得提前清除 loading
    refreshButton().vm.$emit('click', new MouseEvent('click'))
    refreshButton().vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(refreshButton().props('loading')).toBe(true)

    first.resolve(success([{ ...row, name: 'Stale', key_prefix: 'qms_stale' }]))
    await flushPromises()
    expect(wrapper.text()).toContain('qms_init')
    expect(wrapper.text()).not.toContain('qms_stale')
    expect(refreshButton().props('loading')).toBe(true)

    second.resolve(success([{ ...row, name: 'Latest', key_prefix: 'qms_latest' }]))
    await flushPromises()
    expect(wrapper.text()).toContain('qms_latest')
    expect(refreshButton().props('loading')).toBe(false)

    // 新请求先返回、旧请求晚到（无论成功还是失败）均不得覆写最新列表或弹窗报错
    refreshButton().vm.$emit('click', new MouseEvent('click'))
    refreshButton().vm.$emit('click', new MouseEvent('click'))
    await flushPromises()

    fourth.resolve(success([{ ...row, name: 'Newest', key_prefix: 'qms_newest' }]))
    await flushPromises()
    expect(wrapper.text()).toContain('qms_newest')
    expect(refreshButton().props('loading')).toBe(false)

    third.reject(failure())
    await flushPromises()
    expect(wrapper.text()).toContain('qms_newest')
    expect(ElMessage.error).not.toHaveBeenCalled()

    // 组件卸载后在途请求失败保持静默
    refreshButton().vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    wrapper.unmount()
    unmountReq.reject(failure())
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
  })

  it('操作列在桌面端右侧固定、移动端取消固定避免窄屏挤压数据列', async () => {
    const originalWidth = window.innerWidth
    try {
      Object.defineProperty(window, 'innerWidth', {
        configurable: true,
        writable: true,
        value: 1280,
      })
      const desktopWrapper = await mountPage()
      const desktopActionColumn = desktopWrapper
        .findAllComponents(ElTableColumn)
        .find((column) => (column.props() as { label?: string }).label === '操作')!
      expect((desktopActionColumn.props() as { fixed?: boolean | string }).fixed).toBe('right')

      Object.defineProperty(window, 'innerWidth', {
        configurable: true,
        writable: true,
        value: 320,
      })
      const mobileWrapper = await mountPage()
      const mobileActionColumn = mobileWrapper
        .findAllComponents(ElTableColumn)
        .find((column) => (column.props() as { label?: string }).label === '操作')!
      expect((mobileActionColumn.props() as { fixed?: boolean | string }).fixed).toBe(false)
    } finally {
      Object.defineProperty(window, 'innerWidth', {
        configurable: true,
        writable: true,
        value: originalWidth,
      })
    }
  })

  it('行内启用开关与新生成密钥只读输入框均向真实原生 input 透传清晰 aria-label', async () => {
    const http = createHTTP()
    http.get.mockResolvedValue(
      success([
        { ...row, id: 4, name: 'CI', key_prefix: 'qms_ci' },
        { ...row, id: 5, name: '', key_prefix: 'qms_fallback' },
      ]),
    )
    const wrapper = await mountPage(http)

    const switches = wrapper.findAllComponents(ElSwitch)
    expect(switches).toHaveLength(2)
    expect(switches[0]!.props('ariaLabel')).toBe('启用 API Key CI')
    expect(switches[1]!.props('ariaLabel')).toBe('启用 API Key qms_fallback')
    expect(wrapper.find('input[role="switch"][aria-label="启用 API Key CI"]').exists()).toBe(true)
    expect(
      wrapper.find('input[role="switch"][aria-label="启用 API Key qms_fallback"]').exists(),
    ).toBe(true)

    await clickButton(await openCreate(wrapper), '生成')
    const createdDialog = wrapper.findAllComponents(ElDialog)[1]!
    const createdInput = createdDialog.get<HTMLInputElement>('input[aria-label="新生成的 API Key"]')
    expect(createdInput.attributes('readonly')).toBeDefined()
    expect(createdInput.element.value).toBe('qms_created_once')
  })

  it('创建表单回车走异步提交且防重复提交，提交在途锁定关闭，关闭重开或卸载后丢弃过期响应', async () => {
    const firstCreate = createRejectableDeferred<{
      status: number
      data: { status: number; data: typeof row & { key: string } }
    }>()
    const secondCreate = createRejectableDeferred<{
      status: number
      data: { status: number; data: typeof row & { key: string } }
    }>()
    const unmountCreate = createRejectableDeferred<{
      status: number
      data: { status: number; data: typeof row & { key: string } }
    }>()
    const http = createHTTP()
    http.post
      .mockReturnValueOnce(firstCreate.promise)
      .mockReturnValueOnce(secondCreate.promise)
      .mockReturnValueOnce(unmountCreate.promise)

    const wrapper = await mountPage(http)
    const createDialog = await openCreate(wrapper)
    const form = createDialog.get('form')
    const submitEvent = new Event('submit', { bubbles: true, cancelable: true })
    form.element.dispatchEvent(submitEvent)
    await flushPromises()

    expect(submitEvent.defaultPrevented).toBe(true)
    expect(http.post).toHaveBeenCalledTimes(1)

    // 在途期间锁定关闭并防重复提交
    const cancelBtn = createDialog
      .findAllComponents(ElButton)
      .find((button) => button.text() === '取消')!
    const submitBtn = createDialog
      .findAllComponents(ElButton)
      .find((button) => button.text() === '生成')!
    expect(cancelBtn.props('disabled')).toBe(true)
    expect(submitBtn.props('disabled')).toBe(true)
    expect(createDialog.props('showClose')).toBe(false)
    expect(createDialog.props('closeOnPressEscape')).toBe(false)
    expect(createDialog.props('closeOnClickModal')).toBe(false)
    const done = vi.fn()
    createDialog.props('beforeClose')?.(done)
    expect(done).not.toHaveBeenCalled()

    form.element.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    submitBtn.vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(http.post).toHaveBeenCalledTimes(1)

    // 若在途期间弹窗被关闭并重开，旧响应返回不得打开密钥展示窗或弹出提示
    createDialog.vm.$emit('update:modelValue', false)
    await flushPromises()
    await clickButton(wrapper, '生成 API Key')
    expect(cancelBtn.props('disabled')).toBe(false)

    firstCreate.resolve(success({ ...row, key: 'qms_stale_key' }) as never)
    await flushPromises()
    expect(wrapper.findAllComponents(ElDialog)[1]!.props('modelValue')).toBe(false)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(http.get).toHaveBeenCalledTimes(1)

    // 取消当前空提交后重新发起，测试失败场景再测试卸载丢弃
    await createDialog.get('input').setValue('reopened')
    await clickButton(createDialog, '生成')
    expect(http.post).toHaveBeenCalledTimes(2)
    createDialog.vm.$emit('update:modelValue', false)
    await flushPromises()
    secondCreate.reject(failure())
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()

    // 重新打开并发起请求后卸载组件，过期成功和失败都不再弹窗或打开明文弹窗
    await openCreate(wrapper)
    await clickButton(createDialog, '生成')
    expect(http.post).toHaveBeenCalledTimes(3)
    wrapper.unmount()
    unmountCreate.resolve(success({ ...row, key: 'qms_after_unmount' }) as never)
    await flushPromises()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(http.get).toHaveBeenCalledTimes(1)
  })

  it.each(['success', 'failure'] as const)(
    '状态切换请求在途卸载后，%s 不触发列表刷新、状态回滚或错误提示',
    async (outcome) => {
      const pending = createRejectableDeferred<ReturnType<typeof success>>()
      const http = createHTTP()
      http.put.mockReturnValueOnce(pending.promise)
      const wrapper = await mountPage(http)

      await wrapper.get('[role="switch"]').trigger('click')
      await flushPromises()
      expect(http.put).toHaveBeenCalledTimes(1)
      expect(http.get).toHaveBeenCalledTimes(1)

      wrapper.unmount()
      if (outcome === 'success') {
        pending.resolve(success())
      } else {
        pending.reject(failure())
      }
      await flushPromises()

      expect(http.get).toHaveBeenCalledTimes(1)
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(ElMessage.warning).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      expect(console.error).not.toHaveBeenCalled()
    },
  )

  it('状态切换采用按 ID 维护的行锁：并发刷新列表后仍保持锁定，失败时回滚当前行而非旧对象', async () => {
    const rowA = { ...row, id: 4, name: 'CI', key_prefix: 'qms_ci', is_active: true }
    const rowB = { ...row, id: 5, name: 'Deploy', key_prefix: 'qms_dep', is_active: true }
    const togglePending = createRejectableDeferred<ReturnType<typeof success>>()
    const http = createHTTP()
    http.get
      .mockResolvedValueOnce(success([{ ...rowA }, { ...rowB }]))
      // 模拟并发刷新返回新行对象且状态为切换目标值，验证失败回滚写入新行对象而非脱离列表的旧引用
      .mockResolvedValueOnce(success([{ ...rowA, is_active: false }, { ...rowB }]))
    http.put.mockReturnValueOnce(togglePending.promise)

    const wrapper = await mountPage(http)
    const switches = () => wrapper.findAllComponents(ElSwitch)

    // 发起行 A 状态切换（true -> false）
    await wrapper.findAll('[role="switch"]')[0]!.trigger('click')
    await flushPromises()
    expect(http.put).toHaveBeenCalledTimes(1)
    expect(switches()[0]!.props('loading')).toBe(true)
    expect(switches()[1]!.props('loading')).toBe(false)

    // 在途期间触发列表刷新替换整表数组，行 A 锁不得被刷新清空，且重复触发不发二次 PUT
    await clickButton(wrapper, '刷新')
    expect(http.get).toHaveBeenCalledTimes(2)
    expect(switches()[0]!.props('loading')).toBe(true)
    switches()[0]!.vm.$emit('change', true)
    await flushPromises()
    expect(http.put).toHaveBeenCalledTimes(1)

    // 切换失败后应按 ID 定位刷新后的现行对象回滚为 original=true，并释放行锁
    togglePending.reject(failure())
    await flushPromises()
    expect(switches()[0]!.props('loading')).toBe(false)
    expect(wrapper.findAll('[role="switch"]')[0]!.attributes('aria-checked')).toBe('true')
    expect(ElMessage.error).toHaveBeenCalledExactlyOnceWith('API Key 操作失败，请稍后重试')
  })

  it('弹窗宽度使用语义 Token，移动端表单 label-width 为 auto 且确认气泡使用 top-end，嵌入模式复用单份操作栏', async () => {
    const originalWidth = window.innerWidth
    try {
      Object.defineProperty(window, 'innerWidth', {
        configurable: true,
        writable: true,
        value: 375,
      })
      const http = createHTTP()
      const wrapper = mount(AppApiKeys, {
        props: { embedded: true },
        attachTo: document.body,
        global: {
          provide: { [httpKey]: http },
        },
      })
      wrappers.push(wrapper)
      await flushPromises()

      expect(wrapper.find('.embedded-panel-header').exists()).toBe(true)
      expect(wrapper.findAll('button').filter((b) => b.text() === '生成 API Key')).toHaveLength(1)
      expect(wrapper.findAll('button').filter((b) => b.text() === '刷新')).toHaveLength(1)

      const confirmPopover = wrapper.findComponent(InlineConfirmPopover)
      expect(confirmPopover.props('placement')).toBe('top-end')

      const dialogs = wrapper.findAllComponents(ElDialog)
      expect(dialogs[0]!.props('width')).toBe('var(--qms-dialog-width-sm)')
      expect(dialogs[1]!.props('width')).toBe('var(--qms-dialog-width-md)')

      await clickButton(wrapper, '生成 API Key')
      const form = dialogs[0]!.findComponent(ElForm)
      expect(form.props('labelWidth')).toBe('auto')
      expect(form.props('labelPosition')).toBe('top')
    } finally {
      Object.defineProperty(window, 'innerWidth', {
        configurable: true,
        writable: true,
        value: originalWidth,
      })
    }
  })
})
