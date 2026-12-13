import axios, { AxiosError, CanceledError, type AxiosInstance } from 'axios'
import { isVNode, nextTick } from 'vue'
import {
  DOMWrapper,
  enableAutoUnmount,
  flushPromises,
  mount,
  type VueWrapper,
} from '@vue/test-utils'
import { createPinia } from 'pinia'
import {
  ElInputNumber,
  ElMessage,
  ElMessageBox,
  ElNotification,
  ElSelect,
  type MessageBoxData,
} from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppBackupSettings from '@/views/backup/AppBackupSettings.vue'
import AppBackupRestore from '@/views/backup/AppBackupRestore.vue'
import AppBackupRecords from '@/views/backup/AppBackupRecords.vue'
import CronSelector from '@/components/common/CronSelector.vue'
import { httpKey } from '@/http/client'
import { useBackupStore } from '@/stores/backup'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import type { APIResponse } from '@/api/types'
import { SHORT_SUCCESS_DURATION_MS, closeSettingsNotification } from '@/utils/settingsFeedback'
import { createDeferred } from '../support/deferred'

const extractNoticeText = (node: unknown): string => {
  if (typeof node === 'string' || typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(extractNoticeText).join('')
  if (isVNode(node)) return extractNoticeText(node.children)
  return ''
}

const configData = {
  backup_enabled: 1,
  backup_cron: '0 3 * * *',
  backup_retention: 7,
  backup_max_count: 10,
  backup_compress: 1,
}
const record = {
  id: 7,
  created_at: 1000,
  status: 'completed',
  file_path: '/backups/kept-name.zip',
  file_size: 100,
  file_status: 'available',
  backup_type: 'manual',
  duration_ms: 350,
  created_reason: '手动备份',
}
const setup = async (
  component: typeof AppBackupSettings | typeof AppBackupRestore | typeof AppBackupRecords,
  records = [record],
) => {
  const reply = vi
    .fn<() => Promise<APIResponse<unknown>>>()
    .mockResolvedValue({ status: 200, message: '', data: null })
  const read = vi.fn(async (url: string): Promise<unknown> => {
    if (url.endsWith('/config')) return { status: 200, data: configData }
    if (url.endsWith('/list'))
      return { status: 200, data: { list: records, total: records.length } }
    if (url.endsWith('/files'))
      return {
        status: 200,
        data: {
          directory: '/config/backups',
          files: [{ file_name: 'stored-upload.zip', file_size: 512, modified_at: 1 }],
        },
      }
    if (url.includes('/download/')) return new Blob(['PK archive'])
    return { status: 200, data: [] }
  })
  const adapter = vi.fn(async (config) => {
    const responseBody = config.method === 'get' ? await read(config.url) : await reply()
    return {
      config,
      status:
        responseBody instanceof Blob
          ? /json/i.test(responseBody.type)
            ? 404
            : 200
          : (responseBody as { status: number }).status,
      statusText: 'OK',
      headers: {},
      data: responseBody,
    }
  })
  const pinia = createPinia()
  const store = useBackupStore(pinia)
  const poll = vi.spyOn(store, 'startProgressPolling').mockImplementation(() => {})
  const wrapper = mount(component, {
    global: {
      plugins: [pinia],
      provide: { [httpKey]: axios.create({ adapter }) },
      stubs: { PageHeader: { template: '<div><slot name="actions" /></div>' } },
    },
  })
  await flushPromises()
  return { wrapper, reply, read, adapter, poll }
}
const click = async (wrapper: VueWrapper, label: string) => {
  const button = wrapper.findAll('button').find((button) => button.text() === label)
  expect(button, label).toBeDefined()
  await button!.trigger('click')
  await flushPromises()
}
const visibleConfirmPopovers = () =>
  new DOMWrapper(document.body)
    .findAll('.qms-inline-confirm')
    .filter((popover) => popover.isVisible())
const confirmInlineRecordDelete = async (wrapper: VueWrapper) => {
  await click(wrapper, '删除')
  await vi.waitFor(() => expect(visibleConfirmPopovers()).toHaveLength(1))
  const confirmButton = visibleConfirmPopovers()[0]!
    .findAll('button')
    .find((button) => button.text() === '确定删除')
  expect(confirmButton, '确定删除').toBeDefined()
  await confirmButton!.trigger('click')
  await flushPromises()
}
const selectFile = async (wrapper: VueWrapper) => {
  const uploadOption = wrapper
    .findAll('.el-segmented__item')
    .find((item) => item.text().trim() === '上传备份')!
  await uploadOption.get('input').setValue(true)
  await flushPromises()
  const input = wrapper.get('input[type="file"]')
  Object.defineProperty(input.element, 'files', {
    configurable: true,
    value: [new File(['zip'], 'keep.zip', { type: 'application/zip' })],
  })
  await input.trigger('change')
  await flushPromises()
  vi.mocked(ElMessage.success).mockClear()
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
  vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessage, 'info').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'success').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'warning').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'error').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElNotification, 'info').mockImplementation(() => ({ close: vi.fn() }))
  vi.spyOn(ElMessageBox, 'confirm').mockResolvedValue('confirm' as MessageBoxData)
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => {
  closeSettingsNotification()
  document.body.innerHTML = ''
  vi.clearAllTimers()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('备份页面失败反馈', () => {
  it('配置保存消息透传，应用警告保留已提交事实', async () => {
    const { wrapper, reply } = await setup(AppBackupSettings)
    const message = '服务器确认已保存备份测试配置'
    reply.mockResolvedValueOnce({ status: 200, data: null, message })
    await click(wrapper, '保存配置')
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存成功',
        message,
        duration: SHORT_SUCCESS_DURATION_MS,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(wrapper.find('.backup-save-status').exists()).toBe(false)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()

    const successHandle = vi.mocked(ElNotification.success).mock.results[0]?.value as {
      close: ReturnType<typeof vi.fn>
    }
    const warning = '测试备份配置应用需要重试'
    reply.mockResolvedValueOnce({ status: 200, data: null, message, warnings: [warning] })
    await click(wrapper, '保存配置')
    expect(successHandle.close).toHaveBeenCalledTimes(1)
    expect(ElNotification.warning).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '配置已保存，尚未完全生效',
        message: `${message}；${warning}`,
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(wrapper.find('.backup-save-status').exists()).toBe(false)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('首次读取备份配置失败在页面内展示错误提示并禁止保存，重试成功后可保存', async () => {
    let configReads = 0
    const adapter = vi.fn(async (config) => {
      if (config.method === 'get' && config.url.endsWith('/config')) {
        configReads += 1
        if (configReads === 1) {
          return {
            config,
            status: 500,
            statusText: 'Internal Server Error',
            headers: {},
            data: {
              status: 500,
              data: null,
              message: '备份配置读取失败',
              error_code: 'TEST_REQUEST_FAILED',
              instance: '/request-errors/ComponentTestFailure0001',
            },
          }
        }
        return {
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data: configData },
        }
      }
      return { config, status: 200, statusText: 'OK', headers: {}, data: { status: 200, data: [] } }
    })
    const pinia = createPinia()
    const wrapper = mount(AppBackupSettings, {
      global: {
        plugins: [pinia],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: { PageHeader: true },
      },
    })
    await flushPromises()
    expect(wrapper.get('.backup-save-status').text()).toContain('加载备份配置失败')
    expect(wrapper.get('.backup-save-status').text()).toContain('备份配置读取失败')
    expect(wrapper.find('.backup-save-status .el-alert--error').exists()).toBe(true)
    expect(ElNotification.error).not.toHaveBeenCalled()
    const saveButton = wrapper.findAll('button').find((button) => button.text() === '保存配置')!
    expect(saveButton.attributes('disabled')).toBeDefined()

    await click(wrapper, '重试加载')
    expect(wrapper.find('.backup-save-status').exists()).toBe(false)
    expect(saveButton.attributes('disabled')).toBeUndefined()
  })

  it('从服务器目录恢复文件只发送文件名，保留原有回执与进度流程', async () => {
    const { wrapper, adapter, reply, poll, read } = await setup(AppBackupRestore)
    expect(wrapper.text()).toContain('/config/backups')
    expect(wrapper.text()).toContain('stored-upload.zip')
    expect(wrapper.text()).toContain('每次恢复时会校验所选备份')
    expect(read).toHaveBeenCalledExactlyOnceWith('/api/backup/files')
    reply.mockResolvedValueOnce({
      status: 200,
      message: '',
      data: { restore_receipt: 'file-receipt' },
    })
    await click(wrapper, '恢复')
    const request = adapter.mock.calls.find(([config]) => config.method === 'post')?.[0]
    expect(request.url).toBe('/api/backup/restore')
    expect(JSON.parse(request.data)).toEqual({ file_name: 'stored-upload.zip' })
    expect(poll).toHaveBeenCalledWith('restore', expect.anything(), 'file-receipt')
  })

  it('服务器文件列表读取失败不伪装成空目录，允许刷新重试', async () => {
    const { wrapper, read, reply, poll } = await setup(AppBackupRestore)
    read.mockResolvedValueOnce({
      status: 500,
      message: '备份目录不可访问',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await click(wrapper, '刷新文件列表')
    expect(wrapper.text()).toContain('备份目录不可访问')
    expect(wrapper.text()).toContain('stored-upload.zip')
    expect(reply).not.toHaveBeenCalled()
    expect(poll).not.toHaveBeenCalled()
    await click(wrapper, '刷新文件列表')
    expect(wrapper.text()).not.toContain('备份目录不可访问')
  })

  it('服务器文件恢复失败保留文件入口，确认取消不发起恢复', async () => {
    const { wrapper, reply, poll } = await setup(AppBackupRestore)
    vi.mocked(ElMessageBox.confirm).mockRejectedValueOnce('cancel')
    await click(wrapper, '恢复')
    expect(reply).not.toHaveBeenCalled()
    reply.mockResolvedValueOnce({
      status: 500,
      message: '备份文件已不存在',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await click(wrapper, '恢复')
    expect(wrapper.text()).toContain('stored-upload.zip')
    expect(ElMessage.error).toHaveBeenCalledWith('备份文件已不存在')
    expect(poll).not.toHaveBeenCalled()
  })

  it.each(['unconfirmed', 'failed'])('任务 %s 但文件存在时仍可选择恢复', async (status) => {
    const { wrapper, reply, poll } = await setup(AppBackupRecords, [{ ...record, status }])
    expect(wrapper.text()).toContain(status === 'unconfirmed' ? '结果未记录' : '失败')
    expect(wrapper.text()).toContain('文件存在')
    await click(wrapper, '恢复')
    expect(reply).toHaveBeenCalledOnce()
    expect(poll).toHaveBeenCalledOnce()
  })

  it.each([
    { file_status: 'missing', label: '文件已缺失' },
    { file_status: 'unavailable', label: '文件不可用' },
  ])('历史成功而文件 $file_status 时保留状态但不提供恢复和下载', async ({ file_status, label }) => {
    const { wrapper } = await setup(AppBackupRecords, [{ ...record, file_status }])
    expect(wrapper.text()).toContain('成功')
    expect(wrapper.text()).toContain(label)
    expect(
      wrapper.findAll('button').some((button) => ['恢复', '下载'].includes(button.text())),
    ).toBe(false)
  })

  it.each([
    { component: AppBackupRestore, upload: true, label: '开始恢复' },
    { component: AppBackupRecords, upload: false, label: '恢复' },
  ])(
    '$label 成功后携带恢复凭证查询，并说明回滚与重启要求',
    async ({ component, upload, label }) => {
      const { wrapper, reply, poll } = await setup(component)
      if (upload) await selectFile(wrapper)
      const message = '服务器受理测试恢复请求'
      const warning = '测试恢复受理仍需等待完成'
      reply.mockResolvedValueOnce({
        status: 202,
        message,
        warnings: [warning],
        data: { restore_receipt: 'test-restore-receipt' },
      })
      await click(wrapper, label)
      expect(ElMessage.warning).toHaveBeenCalledExactlyOnceWith(`${message}；${warning}`)
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(poll).toHaveBeenCalledWith('restore', expect.anything(), 'test-restore-receipt')
      const lastCall = vi.mocked(ElMessageBox.confirm).mock.lastCall
      const notice = extractNoticeText(lastCall?.[0])
      expect(notice).toContain('导入失败会回滚')
      expect(notice).toContain('config/')
      expect(notice).toContain('encryption.key')
      expect(notice).toContain('重启应用服务')
      expect(notice).toContain('重新登录')
      expect(lastCall?.[2]).not.toHaveProperty('dangerouslyUseHTMLString', true)
      expect(isVNode(lastCall?.[0])).toBe(true)
      expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain(
        'test-restore-receipt',
      )
    },
  )

  it('保存业务失败保留设置输入，不显示成功或查询新的 Cron', async () => {
    const { wrapper, reply, read } = await setup(AppBackupSettings)
    const retention = wrapper
      .findAll('input')
      .find((input) => input.attributes('role') === 'spinbutton')!
    await retention.setValue('12')
    await retention.trigger('change')
    reply.mockResolvedValueOnce({
      status: 500,
      message: '备份目录不可写',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    read.mockClear()
    await click(wrapper, '保存配置')
    expect((retention.element as HTMLInputElement).value).toBe('12')
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存备份配置失败',
        message: expect.stringContaining('备份目录不可写'),
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(wrapper.find('.backup-save-status').exists()).toBe(false)
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(read).not.toHaveBeenCalled()
    expect(JSON.stringify(vi.mocked(console.error).mock.calls)).not.toContain('secret')
  })

  it('保存成功后的 Cron 刷新失败只报告字段级刷新失败，保留保存成功反馈', async () => {
    const { wrapper, read } = await setup(AppBackupSettings)
    read.mockResolvedValueOnce({
      status: 500,
      message: 'Cron 表达式无效',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await click(wrapper, '保存配置')
    await vi.advanceTimersByTimeAsync(100)
    expect(ElNotification.success).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存成功',
        message: '备份配置保存成功',
        duration: SHORT_SUCCESS_DURATION_MS,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(ElNotification.error).not.toHaveBeenCalled()
    expect(wrapper.get('.el-form-item__error').text()).toContain('Cron 表达式无效')
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('备份设置放弃更改恢复 CronSelector 预设下拉态，并支持 300ms 防抖、竞态隔离与卸载清理', async () => {
    const { wrapper, read } = await setup(AppBackupSettings)
    const cronSelector = wrapper.findComponent(CronSelector)
    const presetSelect = cronSelector.findComponent(ElSelect)
    expect(presetSelect.props('modelValue')).toBe('0 3 * * *')

    // 切到自定义并快速连续输入：300ms 防抖仅发最后一次，且错误仅落在字段级不刷屏 toast
    presetSelect.vm.$emit('update:modelValue', 'custom')
    presetSelect.vm.$emit('change', 'custom')
    await nextTick()
    const customInput = cronSelector.get<HTMLInputElement>('input[placeholder*="Cron"]')

    read.mockClear()
    const staleSuccess = createDeferred<unknown>()
    read.mockReturnValueOnce(staleSuccess.promise)
    await customInput.setValue('0 4 * * *')
    await vi.advanceTimersByTimeAsync(299)
    expect(read).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1)
    expect(read).toHaveBeenCalledTimes(1)

    const failureReply = createDeferred<unknown>()
    read.mockReturnValueOnce(failureReply.promise)
    await customInput.setValue('bad cron')
    staleSuccess.resolve({ status: 200, data: ['2099-01-01 04:00:00'] })
    await flushPromises()
    expect(wrapper.text()).not.toContain('2099-01-01 04:00:00')

    await vi.advanceTimersByTimeAsync(300)
    expect(read).toHaveBeenCalledTimes(2)
    failureReply.resolve({
      status: 500,
      message: 'Cron 格式不正确',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await flushPromises()
    await vi.advanceTimersByTimeAsync(100)
    expect(wrapper.get('.el-form-item__error').text()).toContain('Cron 格式不正确')
    expect(ElMessage.error).not.toHaveBeenCalled()

    // 放弃更改后恢复预设下拉态并隐藏自定义输入框
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
    await click(wrapper, '放弃更改')
    await vi.advanceTimersByTimeAsync(100)
    expect(presetSelect.props('modelValue')).toBe('0 3 * * *')
    expect(cronSelector.find('input[placeholder*="Cron"]').exists()).toBe(false)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    expect(wrapper.find('.el-form-item__error').exists()).toBe(false)

    // 卸载时清理待触发防抖定时器与在途请求
    read.mockClear()
    presetSelect.vm.$emit('update:modelValue', 'custom')
    presetSelect.vm.$emit('change', 'custom')
    await nextTick()
    await cronSelector.get<HTMLInputElement>('input[placeholder*="Cron"]').setValue('0 6 * * *')
    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(400)
    expect(read).not.toHaveBeenCalled()
  })

  it('备份记录全状态标签无空类型告警，恢复确认框纯文本渲染 created_reason 防止 HTML 注入', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const statuses = [
      'pending',
      'running',
      'completed',
      'cancelled',
      'timeout',
      'failed',
      'unconfirmed',
    ] as const
    const xssReason = '<img src=x onerror=alert(1)>'
    const records = statuses.map((status, idx) => ({
      ...record,
      id: idx + 1,
      status,
      created_reason: idx === 0 ? xssReason : `原因-${status}`,
    }))
    const { wrapper } = await setup(AppBackupRecords, records)
    expect(wrapper.find('.el-table.qms-table').exists()).toBe(true)
    expect(
      warn.mock.calls.some((args) => args.join(' ').includes('validation failed for prop "type"')),
    ).toBe(false)

    await click(wrapper, '恢复')
    const confirmCall = vi.mocked(ElMessageBox.confirm).mock.lastCall
    expect(confirmCall?.[2]).not.toHaveProperty('dangerouslyUseHTMLString', true)
    expect(isVNode(confirmCall?.[0])).toBe(true)
    expect(extractNoticeText(confirmCall?.[0])).toContain(xssReason)
  })

  it('备份记录分页受请求代次保护，删除受行级防重入锁保护，卸载后旧失败静默', async () => {
    const page1 = Array.from({ length: 3 }, (_, idx) => ({
      ...record,
      id: idx + 1,
      file_path: `/backups/p1-${idx + 1}.zip`,
    }))
    const { wrapper, read, reply } = await setup(AppBackupRecords, page1)

    // 行级删除防重入锁（经 InlineConfirmPopover 确认）
    const pendingDelete = createDeferred<APIResponse<unknown>>()
    reply.mockReturnValueOnce(pendingDelete.promise)
    const firstDeleteBtn = () =>
      wrapper.findAll('button').find((button) => button.text() === '删除')!
    await confirmInlineRecordDelete(wrapper)
    expect(firstDeleteBtn().attributes('disabled')).toBeDefined()
    await firstDeleteBtn().trigger('click')
    await flushPromises()
    expect(visibleConfirmPopovers()).toHaveLength(0)
    expect(reply).toHaveBeenCalledTimes(1)
    pendingDelete.resolve({ status: 200, message: '', data: null })
    await flushPromises()

    // 快速翻页时旧页响应晚到不覆盖新页
    const staleList = createDeferred<unknown>()
    const latestList = createDeferred<unknown>()
    read.mockReturnValueOnce(staleList.promise).mockReturnValueOnce(latestList.promise)
    const pagination = wrapper.findComponent({ name: 'ResponsivePagination' })
    pagination.vm.$emit('update:currentPage', 1)
    pagination.vm.$emit('currentChange', 1)
    pagination.vm.$emit('update:currentPage', 2)
    pagination.vm.$emit('currentChange', 2)
    latestList.resolve({
      status: 200,
      data: {
        list: [{ ...record, id: 99, file_path: '/backups/page-2-only.zip' }],
        total: 25,
      },
    })
    await flushPromises()
    expect(wrapper.text()).toContain('page-2-only.zip')
    staleList.resolve({
      status: 200,
      data: {
        list: [{ ...record, id: 88, file_path: '/backups/stale-page-1.zip' }],
        total: 25,
      },
    })
    await flushPromises()
    expect(wrapper.text()).toContain('page-2-only.zip')
    expect(wrapper.text()).not.toContain('stale-page-1.zip')

    // 卸载后在途列表请求失败不弹错误提示
    const unmountPending = createDeferred<void>()
    read.mockImplementationOnce(async () => {
      await unmountPending.promise
      throw new AxiosError('late failure', 'ERR_NETWORK')
    })
    pagination.vm.$emit('currentChange', 2)
    wrapper.unmount()
    unmountPending.resolve()
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('备份记录当前页越界时回退到末页并最多补读一次，总数为 0 时复位至第一页不重复请求', async () => {
    const paginationStub = {
      name: 'ResponsivePagination',
      props: ['total', 'currentPage', 'pageSize', 'isMobile'],
      emits: ['update:currentPage', 'update:pageSize', 'currentChange', 'sizeChange'],
      template: '<div class="pagination-stub" :data-page="currentPage" :data-total="total" />',
    }
    const read = vi.fn<() => Promise<unknown>>().mockResolvedValue({
      status: 200,
      data: { list: [record], total: 1 },
    })
    const reply = vi
      .fn<() => Promise<APIResponse<unknown>>>()
      .mockResolvedValue({ status: 200, message: '', data: null })
    const adapter = vi.fn(async (config) => {
      const responseBody = config.method === 'get' ? await read() : await reply()
      return {
        config,
        status: (responseBody as { status: number }).status,
        statusText: 'OK',
        headers: {},
        data: responseBody,
      }
    })
    const pinia = createPinia()
    vi.spyOn(useBackupStore(pinia), 'startProgressPolling').mockImplementation(() => {})
    const wrapper = mount(AppBackupRecords, {
      global: {
        plugins: [pinia],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: {
          PageHeader: { template: '<div><slot name="actions" /></div>' },
          ResponsivePagination: paginationStub,
        },
      },
    })
    await flushPromises()

    const listPages = () =>
      adapter.mock.calls
        .filter(([config]) => config.method === 'get' && config.url?.endsWith('/list'))
        .map(([config]) => config.params?.page)

    expect(listPages()).toEqual([1])

    const pagination = wrapper.getComponent(paginationStub)

    // 第 3 页返回 total: 25, list: [] -> 回退到第 2 页并只补读 1 次
    read
      .mockResolvedValueOnce({ status: 200, data: { list: [], total: 25 } })
      .mockResolvedValueOnce({
        status: 200,
        data: {
          list: [{ ...record, id: 25, file_path: '/backups/clamped-page-2.zip' }],
          total: 25,
        },
      })
    pagination.vm.$emit('update:currentPage', 3)
    pagination.vm.$emit('currentChange', 3)
    await flushPromises()

    expect(listPages()).toEqual([1, 3, 2])
    expect(wrapper.text()).toContain('clamped-page-2.zip')
    expect(pagination.props('currentPage')).toBe(2)

    // 即使补读第 2 页仍返回越界空列表（total: 10），也严格封顶只补读 1 次，不再二次钳位到第 1 页
    read
      .mockResolvedValueOnce({ status: 200, data: { list: [], total: 25 } })
      .mockResolvedValueOnce({ status: 200, data: { list: [], total: 10 } })
    pagination.vm.$emit('update:currentPage', 3)
    pagination.vm.$emit('currentChange', 3)
    await flushPromises()

    expect(listPages()).toEqual([1, 3, 2, 3, 2])
    expect(pagination.props('currentPage')).toBe(2)
    expect(wrapper.text()).not.toContain('clamped-page-2.zip')

    // 第 2 页收到 total: 0 时将 currentPage 归位为 1，且不额外发起补读
    read.mockResolvedValueOnce({ status: 200, data: { list: [], total: 0 } })
    pagination.vm.$emit('currentChange', 2)
    await flushPromises()

    expect(listPages()).toEqual([1, 3, 2, 3, 2, 2])
    expect(wrapper.find('.pagination-stub').exists()).toBe(false)

    // 后续刷新（如手动备份触发延迟刷新）直接请求第 1 页并恢复第 1 页分页展示
    read.mockResolvedValueOnce({ status: 200, data: { list: [record], total: 1 } })
    await click(wrapper, '手动备份')
    await vi.advanceTimersByTimeAsync(2000)
    await flushPromises()

    expect(listPages()).toEqual([1, 3, 2, 3, 2, 2, 1])
    expect(wrapper.getComponent(paginationStub).props('currentPage')).toBe(1)
  })

  it.each(['button', 'escape'] as const)(
    '备份记录删除就地确认气泡通过 %s 取消，不触发删除也不调用 ElMessageBox.confirm',
    async (mode) => {
      const { wrapper, reply } = await setup(AppBackupRecords)
      vi.mocked(ElMessageBox.confirm).mockClear()
      const deleteBtn = () => wrapper.findAll('button').find((button) => button.text() === '删除')!

      await deleteBtn().trigger('click')
      await flushPromises()
      await vi.waitFor(() => expect(visibleConfirmPopovers()).toHaveLength(1))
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

      expect(reply).not.toHaveBeenCalled()
      expect(ElMessageBox.confirm).not.toHaveBeenCalled()
    },
  )

  it('上传备份文件信息卡使用无硬格线 .qms-detail-card 风格，文件列表表格含 .qms-table', async () => {
    const { wrapper } = await setup(AppBackupRestore)
    expect(wrapper.find('.el-table.qms-table').exists()).toBe(true)
    await selectFile(wrapper)
    const fileInfo = wrapper.get('.file-info')
    expect(fileInfo.classes()).toContain('qms-detail-card')
    expect(fileInfo.find('.is-bordered').exists()).toBe(false)
  })

  it.each(['business', 'limit', 'timeout', 'csrf', 'cancel', 'handled'])(
    '上传恢复 %s 保留文件且不启动轮询',
    async (kind) => {
      const { wrapper, reply, poll, adapter } = await setup(AppBackupRestore)
      await selectFile(wrapper)
      if (kind === 'business')
        reply.mockResolvedValueOnce({
          status: 500,
          message: '恢复包格式不正确',
          data: null,
          error_code: 'TEST_REQUEST_FAILED',
          instance: '/request-errors/ComponentTestFailure0001',
        })
      else if (kind === 'limit')
        reply.mockRejectedValueOnce(
          new HttpResponseError({
            status: 413,
            data: {
              status: 413,
              message: '备份文件大小不能超过 1 GiB',
              data: null,
              instance: '/request-errors/ComponentTestFailure0001',
              error_code: 'BACKUP_ARCHIVE_LIMIT',
            },
          }),
        )
      else if (kind === 'timeout')
        reply.mockRejectedValueOnce(
          new AxiosError('secret', 'ETIMEDOUT', {
            method: 'post',
            url: '/x',
            headers: {},
          } as never),
        )
      else if (kind === 'cancel') reply.mockRejectedValueOnce(new CanceledError())
      else {
        const error = new HttpResponseError({
          status: kind === 'handled' ? 401 : 403,
          data: {
            status: kind === 'handled' ? 401 : 403,
            error_code: kind === 'handled' ? 'SESSION_INVALID' : 'CSRF_TOKEN_INVALID',
            message: 'internal secret',
            data: null,
            instance: '/request-errors/ComponentTestFailure0001',
          },
        })
        if (kind === 'handled') markAuthInvalidationHandled(error)
        reply.mockRejectedValueOnce(error)
      }
      await click(wrapper, '开始恢复')
      expect(wrapper.text()).toContain('keep.zip')
      expect(poll).not.toHaveBeenCalled()
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(adapter.mock.calls.filter(([config]) => config.method === 'post')).toHaveLength(1)
      if (kind === 'cancel' || kind === 'handled') expect(ElMessage.error).not.toHaveBeenCalled()
      else {
        expect(ElMessage.error).toHaveBeenCalledTimes(1)
        expect(JSON.stringify(vi.mocked(ElMessage.error).mock.calls)).not.toContain('secret')
        if (kind === 'timeout')
          expect(ElMessage.error).toHaveBeenCalledWith(expect.stringContaining('操作结果尚未确认'))
        if (kind === 'csrf')
          expect(ElMessage.error).toHaveBeenCalledWith(expect.stringContaining('请求安全校验失败'))
        if (kind === 'limit')
          expect(ElMessage.error).toHaveBeenCalledWith('备份文件大小不能超过 1 GiB')
      }
    },
  )

  it.each(['手动备份', '恢复', '删除'])('%s 业务失败没有成功后续动作', async (label) => {
    const { wrapper, reply, read, poll } = await setup(AppBackupRecords)
    reply.mockResolvedValueOnce({
      status: 500,
      message: '恢复包格式不正确',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    read.mockClear()
    if (label === '删除') await confirmInlineRecordDelete(wrapper)
    else await click(wrapper, label)
    await vi.advanceTimersByTimeAsync(2000)
    expect(poll).not.toHaveBeenCalled()
    expect(read).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledTimes(1)
  })

  it('下载错误 JSON 不生成文件，正常 ZIP 沿用记录文件名（兼容 Windows 路径）、防重入且延时释放 URL', async () => {
    const { wrapper, read } = await setup(AppBackupRecords, [
      { ...record, file_path: 'C:\\backups\\kept-name.zip' },
    ])
    const createURL = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:backup')
    const revokeURL = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
    const clickLink = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    read.mockResolvedValueOnce(
      new Blob(
        [
          JSON.stringify({
            status: 404,
            data: null,
            message: '备份记录不存在',
            error_code: 'BACKUP_NOT_FOUND',
            instance: '/request-errors/ComponentTestFailure0001',
          }),
        ],
        {
          type: 'application/json',
        },
      ),
    )
    await click(wrapper, '下载')
    expect(createURL).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledWith('备份记录不存在')

    // 并发点击同一行下载受 downloadingIds 锁保护
    const pendingDownload = createDeferred<Blob>()
    read.mockReturnValueOnce(pendingDownload.promise)
    const downloadButton = () =>
      wrapper.findAll('button').find((button) => button.text() === '下载')!
    await downloadButton().trigger('click')
    expect(downloadButton().attributes('disabled')).toBeDefined()
    await downloadButton().trigger('click')
    expect(read.mock.calls.filter(([url]) => url.includes('/download/'))).toHaveLength(2)

    pendingDownload.resolve(new Blob(['PK archive']))
    await flushPromises()
    expect(createURL).toHaveBeenCalledTimes(1)
    expect((clickLink.mock.instances[0] as HTMLAnchorElement).download).toBe('kept-name.zip')
    expect(revokeURL).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(100)
    expect(revokeURL).toHaveBeenCalledWith('blob:backup')
  })

  it('BackupFileList 在 disabled=true 挂载跳过首刷，恢复可用后自动补读且已加载后不重复请求', async () => {
    const pinia = createPinia()
    const store = useBackupStore(pinia)
    store.progress = { running: true, status: 'running' }

    const read = vi.fn(async () => ({
      status: 200,
      data: {
        directory: '/config/backups',
        files: [{ file_name: 'auto-reloaded.zip', file_size: 256, modified_at: 1 }],
      },
    }))
    const adapter = vi.fn(async (config) => {
      const responseBody = await read()
      return { config, status: 200, statusText: 'OK', headers: {}, data: responseBody }
    })

    const wrapper = mount(AppBackupRestore, {
      global: {
        plugins: [pinia],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: { PageHeader: { template: '<div><slot name="actions" /></div>' } },
      },
    })
    await flushPromises()
    expect(read).not.toHaveBeenCalled()

    store.progress = { running: false, status: 'completed' }
    await flushPromises()
    expect(read).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('auto-reloaded.zip')

    // 再次禁用再恢复可用时，已成功加载不再发冗余请求
    store.progress = { running: true, status: 'running' }
    await flushPromises()
    store.progress = { running: false, status: 'completed' }
    await flushPromises()
    expect(read).toHaveBeenCalledTimes(1)
  })

  it('备份设置支持 backup_max_count 为 0（不限制）到 1000，并在加载/保存期间禁用输入', async () => {
    const pendingConfig = createDeferred<{ status: number; data: typeof configData }>()
    const pendingSave = createDeferred<APIResponse<unknown>>()
    let currentSaveResolver: (() => Promise<APIResponse<unknown>>) | null = null
    const submittedPayloads: Array<Record<string, unknown>> = []
    const adapter = vi.fn(async (config) => {
      if (config.method === 'get' && config.url.endsWith('/config')) {
        const body = await pendingConfig.promise
        return { config, status: 200, statusText: 'OK', headers: {}, data: body }
      }
      if (config.method === 'put') {
        submittedPayloads.push(JSON.parse(config.data as string) as Record<string, unknown>)
        const body = currentSaveResolver
          ? await currentSaveResolver()
          : { status: 200, message: '', data: null }
        return { config, status: 200, statusText: 'OK', headers: {}, data: body }
      }
      return { config, status: 200, statusText: 'OK', headers: {}, data: { status: 200, data: [] } }
    })

    const wrapper = mount(AppBackupSettings, {
      global: {
        plugins: [createPinia()],
        provide: { [httpKey]: axios.create({ adapter }) },
        stubs: { PageHeader: true },
      },
    })
    await nextTick()

    const spinbuttons = () =>
      wrapper.findAll('input').filter((input) => input.attributes('role') === 'spinbutton')
    expect(spinbuttons()[1]!.attributes('disabled')).toBeDefined()

    pendingConfig.resolve({
      status: 200,
      data: { ...configData, backup_max_count: 0 },
    })
    await flushPromises()

    expect(spinbuttons()[1]!.attributes('disabled')).toBeUndefined()
    expect(spinbuttons()[1]!.attributes('aria-valuemin')).toBe('0')
    expect(spinbuttons()[1]!.attributes('aria-valuemax')).toBe('1000')
    expect((spinbuttons()[1]!.element as HTMLInputElement).value).toBe('0')

    // 直接保存原 0（不限制）配置时不应被控件钳位为 1
    await click(wrapper, '保存配置')
    expect(submittedPayloads[0]?.backup_max_count).toBe(0)

    await spinbuttons()[1]!.setValue('1000')
    await spinbuttons()[1]!.trigger('change')
    expect((spinbuttons()[1]!.element as HTMLInputElement).value).toBe('1000')

    currentSaveResolver = () => pendingSave.promise
    await wrapper
      .findAll('button')
      .find((btn) => btn.text() === '保存配置')!
      .trigger('click')
    expect(spinbuttons()[1]!.attributes('disabled')).toBeDefined()

    pendingSave.resolve({ status: 200, message: '', data: null })
    await flushPromises()
    expect(submittedPayloads[1]?.backup_max_count).toBe(1000)
    expect(spinbuttons()[1]!.attributes('disabled')).toBeUndefined()
  })

  it('备份设置清空保留天数或最大备份数时拦截提交并保留未保存状态，合法 0 可正常保存', async () => {
    const { wrapper, reply, adapter } = await setup(AppBackupSettings)
    const numberInputs = wrapper.findAllComponents(ElInputNumber)
    expect(numberInputs).toHaveLength(2)
    expect(numberInputs[0]!.props('precision')).toBe(0)
    expect(numberInputs[1]!.props('precision')).toBe(0)

    const spinbuttons = wrapper
      .findAll('input')
      .filter((input) => input.attributes('role') === 'spinbutton')
    expect(spinbuttons).toHaveLength(2)
    const [retentionInput, maxCountInput] = spinbuttons

    // 清空保留天数（变为 null）应阻止保存并保留脏状态
    await retentionInput!.setValue('')
    await retentionInput!.trigger('change')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
    await click(wrapper, '保存配置')
    expect(reply).not.toHaveBeenCalled()
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存备份配置失败',
        message: '保留天数必须是 1 到 365 的整数',
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(ElNotification.success).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    // 恢复保留天数并清空最大备份数（变为 null）也应阻止保存并保留脏状态
    vi.mocked(ElNotification.error).mockClear()
    await retentionInput!.setValue('7')
    await retentionInput!.trigger('change')
    await maxCountInput!.setValue('')
    await maxCountInput!.trigger('change')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
    await click(wrapper, '保存配置')
    expect(reply).not.toHaveBeenCalled()
    expect(ElNotification.error).toHaveBeenCalledWith(
      expect.objectContaining({
        title: '保存备份配置失败',
        message: '最大备份数必须是 0 到 1000 的整数',
        duration: 0,
        position: 'top-right',
        showClose: true,
      }),
    )
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    // 填入合法 0（不限制）后可正常保存并清除脏状态
    await maxCountInput!.setValue('0')
    await maxCountInput!.trigger('change')
    await click(wrapper, '保存配置')
    expect(reply).toHaveBeenCalledTimes(1)
    const putCall = adapter.mock.calls.find(([config]) => config.method === 'put')?.[0]
    expect(JSON.parse(putCall.data as string)).toEqual(
      expect.objectContaining({
        backup_retention: 7,
        backup_max_count: 0,
      }),
    )
    expect(ElNotification.success).toHaveBeenCalledTimes(1)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
  })

  it('备份设置保存前 JS 校验拒绝空值、非整数与越界输入并保留脏状态', async () => {
    const put = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, message: '', data: null }, status: 200 })
    const get = vi.fn(async (url: string) => {
      if (url.endsWith('/config')) return { data: { status: 200, data: configData }, status: 200 }
      return { data: { status: 200, data: ['2026-07-30 03:00:00'] }, status: 200 }
    })

    const wrapper = mount(AppBackupSettings, {
      global: {
        provide: { [httpKey]: { get, put } as unknown as AxiosInstance },
        stubs: {
          PageHeader: true,
          ElInputNumber: {
            name: 'ElInputNumber',
            props: ['modelValue', 'min', 'max', 'precision'],
            emits: ['update:modelValue'],
            template: '<input type="number" :value="modelValue ?? \'\'" />',
          },
        },
      },
    })
    await flushPromises()

    const [retentionInput, maxCountInput] = wrapper.findAllComponents({ name: 'ElInputNumber' })
    const cases: Array<{ index: 0 | 1; value: number | null; expectedMessage: string }> = [
      { index: 0, value: null, expectedMessage: '保留天数必须是 1 到 365 的整数' },
      { index: 0, value: 1.5, expectedMessage: '保留天数必须是 1 到 365 的整数' },
      { index: 0, value: 0, expectedMessage: '保留天数必须是 1 到 365 的整数' },
      { index: 0, value: 366, expectedMessage: '保留天数必须是 1 到 365 的整数' },
      { index: 1, value: null, expectedMessage: '最大备份数必须是 0 到 1000 的整数' },
      { index: 1, value: 2.5, expectedMessage: '最大备份数必须是 0 到 1000 的整数' },
      { index: 1, value: -1, expectedMessage: '最大备份数必须是 0 到 1000 的整数' },
      { index: 1, value: 1001, expectedMessage: '最大备份数必须是 0 到 1000 的整数' },
    ]
    const inputs = [retentionInput!, maxCountInput!]

    for (const { index, value, expectedMessage } of cases) {
      retentionInput!.vm.$emit('update:modelValue', 7)
      maxCountInput!.vm.$emit('update:modelValue', 10)
      await nextTick()

      vi.mocked(ElNotification.error).mockClear()
      inputs[index]!.vm.$emit('update:modelValue', value)
      await nextTick()
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

      await click(wrapper, '保存配置')
      expect(put).not.toHaveBeenCalled()
      expect(ElNotification.error).toHaveBeenCalledWith(
        expect.objectContaining({
          title: '保存备份配置失败',
          message: expectedMessage,
          duration: 0,
          position: 'top-right',
          showClose: true,
        }),
      )
      expect(ElNotification.success).not.toHaveBeenCalled()
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
    }

    // 改为合法 0 后应正常提交并清除脏状态
    retentionInput!.vm.$emit('update:modelValue', 7)
    maxCountInput!.vm.$emit('update:modelValue', 0)
    await nextTick()
    await click(wrapper, '保存配置')
    expect(put).toHaveBeenCalledExactlyOnceWith(
      '/api/backup/config',
      expect.objectContaining({ backup_retention: 7, backup_max_count: 0 }),
    )
    expect(ElNotification.success).toHaveBeenCalledTimes(1)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
  })

  it('加载与默认值不同的 Cron 时只查询一次下次执行时间', async () => {
    const get = vi.fn(async (url: string, _config?: unknown) => {
      void _config
      if (url === '/api/backup/config') {
        return {
          data: {
            status: 200,
            data: {
              backup_enabled: 1,
              backup_cron: '0 4 * * *',
              backup_retention: 7,
              backup_max_count: 10,
              backup_compress: 1,
            },
          },
          status: 200,
        }
      }
      return { data: { status: 200, data: ['2026-07-30 04:00:00'] }, status: 200 }
    })

    mount(AppBackupSettings, {
      global: {
        provide: { [httpKey]: { get } as unknown as AxiosInstance },
        stubs: {
          PageHeader: true,
          ElIcon: { template: '<span><slot /></span>' },
          ElForm: { template: '<form><slot /></form>' },
          ElFormItem: { template: '<div><slot /></div>' },
          ElSwitch: { template: '<input type="checkbox" />' },
          ElInputNumber: { template: '<input type="number" />' },
          ElButton: { template: '<button><slot /></button>' },
          ElTag: { template: '<span><slot /></span>' },
          CronSelector: { template: '<input />' },
        },
      },
    })

    await flushPromises()

    const cronRequests = get.mock.calls.filter(([url]) => url === '/api/setting/cron')
    expect(cronRequests).toHaveLength(1)
    expect(cronRequests[0]?.[1]).toEqual({ params: { cron: '0 4 * * *' } })
  })

  it('备份设置使用主题蓝保存按钮、ResponsiveActionBar、CronPreviewInput 与 SettingsDirtyBar', async () => {
    const { wrapper, read } = await setup(AppBackupSettings)
    expect(wrapper.find('.responsive-action-bar.qms-action-bar').exists()).toBe(true)
    const saveButton = wrapper.findAll('button').find((btn) => btn.text() === '保存配置')!
    expect(saveButton.classes()).toContain('el-button--primary')
    expect(saveButton.classes()).not.toContain('el-button--success')
    expect(wrapper.find('.qms-cron-preview').exists()).toBe(true)
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    const retention = wrapper
      .findAll('input')
      .find((input) => input.attributes('role') === 'spinbutton')!
    await retention.setValue('14')
    await retention.trigger('change')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)

    await click(wrapper, '放弃更改')
    expect((retention.element as HTMLInputElement).value).toBe('7')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

    await retention.setValue('21')
    await retention.trigger('change')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
    read.mockResolvedValueOnce({ status: 200, data: ['2026-07-30 03:00:00'] })
    await click(wrapper, '保存配置')
    expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    expect(wrapper.get('.qms-cron-preview__times').text()).toContain('2026-07-30 03:00:00')
  })

  it('备份记录卸载后清理手动备份延迟刷新定时器，不发多余列表请求', async () => {
    const { wrapper, read, poll } = await setup(AppBackupRecords)
    read.mockClear()
    await click(wrapper, '手动备份')
    expect(poll).toHaveBeenCalledWith('backup', expect.anything())
    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(2500)
    expect(read).not.toHaveBeenCalled()
  })

  it('手动备份请求在途卸载时仍启动全局进度轮询，但不再调度延迟列表刷新且跳过提示', async () => {
    const { wrapper, reply, read, poll } = await setup(AppBackupRecords)
    const pending = createDeferred<APIResponse<unknown>>()
    reply.mockReturnValueOnce(pending.promise)
    read.mockClear()
    const button = wrapper.findAll('button').find((entry) => entry.text() === '手动备份')!
    await button.trigger('click')
    wrapper.unmount()
    pending.resolve({ status: 200, message: '手动备份已启动', data: null })
    await flushPromises()
    expect(poll).toHaveBeenCalledWith('backup', expect.anything())
    expect(ElMessage.success).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(2500)
    expect(read).not.toHaveBeenCalled()
  })

  it('手动备份、下载与恢复确认在途卸载时保持视图侧静默，服务端恢复已受理仍保留进度轮询', async () => {
    // 1. AppBackupRecords: 手动备份失败在途卸载静默
    const manualFailed = await setup(AppBackupRecords)
    const manualPending = createDeferred<APIResponse<unknown>>()
    manualFailed.reply.mockReturnValueOnce(manualPending.promise)
    await manualFailed.wrapper
      .findAll('button')
      .find((entry) => entry.text() === '手动备份')!
      .trigger('click')
    manualFailed.wrapper.unmount()
    manualPending.resolve({
      status: 500,
      message: '备份启动失败',
      data: null,
      error_code: 'TEST_REQUEST_FAILED',
      instance: '/request-errors/ComponentTestFailure0001',
    })
    await flushPromises()
    expect(manualFailed.poll).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()

    // 2. AppBackupRecords: 下载备份在途卸载后不触发下载链接或错误提示
    for (const outcome of ['success', 'failure'] as const) {
      const dl = await setup(AppBackupRecords)
      const createURL = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:unmounted')
      const pending = createDeferred<unknown>()
      dl.read.mockImplementationOnce(() => pending.promise)
      await dl.wrapper
        .findAll('button')
        .find((entry) => entry.text() === '下载')!
        .trigger('click')
      dl.wrapper.unmount()
      if (outcome === 'success') {
        pending.resolve(new Blob(['PK']))
      } else {
        pending.resolve(
          new Blob(
            [
              JSON.stringify({
                status: 404,
                data: null,
                message: '备份记录不存在',
                error_code: 'BACKUP_NOT_FOUND',
                instance: '/request-errors/ComponentTestFailure0001',
              }),
            ],
            { type: 'application/json' },
          ),
        )
      }
      await flushPromises()
      expect(createURL).not.toHaveBeenCalled()
      expect(ElMessage.error).not.toHaveBeenCalled()
      createURL.mockRestore()
    }

    const clearMessages = () => {
      vi.mocked(ElMessage.info).mockClear()
      vi.mocked(ElMessage.success).mockClear()
      vi.mocked(ElMessage.warning).mockClear()
      vi.mocked(ElMessage.error).mockClear()
    }

    // 3. AppBackupRecords: 恢复确认框在途卸载后不发起恢复；恢复请求已受理卸载保留全局进度轮询但跳过提示
    clearMessages()
    const confirmPending = createDeferred<MessageBoxData>()
    vi.mocked(ElMessageBox.confirm).mockReturnValueOnce(confirmPending.promise)
    const recConfirm = await setup(AppBackupRecords)
    await recConfirm.wrapper
      .findAll('button')
      .find((entry) => entry.text() === '恢复')!
      .trigger('click')
    recConfirm.wrapper.unmount()
    confirmPending.resolve('confirm' as MessageBoxData)
    await flushPromises()
    expect(recConfirm.reply).not.toHaveBeenCalled()
    expect(recConfirm.poll).not.toHaveBeenCalled()
    expect(ElMessage.info).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()

    for (const outcome of ['success', 'failure'] as const) {
      clearMessages()
      const recRestore = await setup(AppBackupRecords)
      const pending = createDeferred<APIResponse<unknown>>()
      recRestore.reply.mockReturnValueOnce(pending.promise)
      await recRestore.wrapper
        .findAll('button')
        .find((entry) => entry.text() === '恢复')!
        .trigger('click')
      await flushPromises()
      clearMessages()
      recRestore.wrapper.unmount()
      pending.resolve(
        outcome === 'success'
          ? { status: 202, message: '恢复已启动', data: { restore_receipt: 'rec-unmount' } }
          : {
              status: 500,
              message: '恢复失败',
              data: null,
              error_code: 'TEST_REQUEST_FAILED',
              instance: '/request-errors/ComponentTestFailure0001',
            },
      )
      await flushPromises()
      if (outcome === 'success') {
        expect(recRestore.poll).toHaveBeenCalledWith('restore', expect.anything(), 'rec-unmount')
        expect(ElMessage.success).not.toHaveBeenCalled()
        expect(ElMessage.warning).not.toHaveBeenCalled()
      } else {
        expect(recRestore.poll).not.toHaveBeenCalled()
        expect(ElMessage.error).not.toHaveBeenCalled()
      }
    }

    // 4. AppBackupRestore: 确认框在途卸载不触发上传/恢复；上传恢复已受理卸载保留轮询并跳过提示与文件清理
    clearMessages()
    const restoreConfirmPending = createDeferred<MessageBoxData>()
    vi.mocked(ElMessageBox.confirm).mockReturnValueOnce(restoreConfirmPending.promise)
    const restoreConfirm = await setup(AppBackupRestore)
    await selectFile(restoreConfirm.wrapper)
    await restoreConfirm.wrapper
      .findAll('button')
      .find((entry) => entry.text() === '开始恢复')!
      .trigger('click')
    restoreConfirm.wrapper.unmount()
    restoreConfirmPending.resolve('confirm' as MessageBoxData)
    await flushPromises()
    expect(restoreConfirm.reply).not.toHaveBeenCalled()
    expect(restoreConfirm.poll).not.toHaveBeenCalled()
    expect(ElMessage.info).not.toHaveBeenCalled()
    expect(ElMessage.error).not.toHaveBeenCalled()

    for (const outcome of ['success', 'failure'] as const) {
      clearMessages()
      const uploadRestore = await setup(AppBackupRestore)
      await selectFile(uploadRestore.wrapper)
      const pending = createDeferred<APIResponse<unknown>>()
      uploadRestore.reply.mockReturnValueOnce(pending.promise)
      await uploadRestore.wrapper
        .findAll('button')
        .find((entry) => entry.text() === '开始恢复')!
        .trigger('click')
      await flushPromises()
      clearMessages()
      uploadRestore.wrapper.unmount()
      pending.resolve(
        outcome === 'success'
          ? { status: 202, message: '上传恢复已启动', data: { restore_receipt: 'up-unmount' } }
          : {
              status: 500,
              message: '上传恢复失败',
              data: null,
              error_code: 'TEST_REQUEST_FAILED',
              instance: '/request-errors/ComponentTestFailure0001',
            },
      )
      await flushPromises()
      if (outcome === 'success') {
        expect(uploadRestore.poll).toHaveBeenCalledWith('restore', expect.anything(), 'up-unmount')
        expect(ElMessage.success).not.toHaveBeenCalled()
        expect(ElMessage.info).not.toHaveBeenCalled()
      } else {
        expect(uploadRestore.poll).not.toHaveBeenCalled()
        expect(ElMessage.error).not.toHaveBeenCalled()
      }
    }
  })
})
