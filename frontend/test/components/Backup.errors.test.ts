import axios, { AxiosError, CanceledError, type AxiosInstance } from 'axios'
import { isVNode, nextTick } from 'vue'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { ElMessage, ElMessageBox, ElSelect, type MessageBoxData } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppBackupSettings from '@/views/backup/AppBackupSettings.vue'
import AppBackupRestore from '@/views/backup/AppBackupRestore.vue'
import AppBackupRecords from '@/views/backup/AppBackupRecords.vue'
import CronSelector from '@/components/common/CronSelector.vue'
import { httpKey } from '@/http/client'
import { useBackupStore } from '@/stores/backup'
import { HttpResponseError, markAuthInvalidationHandled } from '@/http/errors'
import type { APIResponse } from '@/api/types'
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
  created_at: 1,
  status: 'completed',
  file_path: '/backups/kept-name.zip',
  file_size: 100,
  file_status: 'available',
  backup_type: 'manual',
  backup_duration: 1,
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
  vi.spyOn(ElMessageBox, 'confirm').mockResolvedValue('confirm' as MessageBoxData)
  vi.spyOn(console, 'error').mockImplementation(() => {})
})
afterEach(() => {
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
    expect(wrapper.get('.backup-save-status').text()).toContain(message)
    expect(ElMessage.success).not.toHaveBeenCalled()
    const warning = '测试备份配置应用需要重试'
    reply.mockResolvedValueOnce({ status: 200, data: null, message, warnings: [warning] })
    await click(wrapper, '保存配置')
    const alert = wrapper.get('.backup-save-status')
    expect(alert.text()).toContain(message)
    expect(alert.text()).toContain(warning)
    expect(alert.find('.el-alert--warning').exists()).toBe(true)
    expect(ElMessage.success).not.toHaveBeenCalled()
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
      if (!upload) {
        expect(lastCall?.[2]).not.toHaveProperty('dangerouslyUseHTMLString', true)
      }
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
    expect(wrapper.get('.backup-save-status').text()).toContain('备份目录不可写')
    expect(wrapper.get('.backup-save-status').find('.el-alert--error').exists()).toBe(true)
    expect(ElMessage.success).not.toHaveBeenCalled()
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
    expect(wrapper.get('.backup-save-status').text()).toContain('备份配置保存成功')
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
    const page1 = Array.from({ length: 20 }, (_, idx) => ({
      ...record,
      id: idx + 1,
      file_path: `/backups/p1-${idx + 1}.zip`,
    }))
    const { wrapper, read, reply } = await setup(AppBackupRecords, page1)

    // 行级删除防重入锁
    const pendingDelete = createDeferred<APIResponse<unknown>>()
    reply.mockReturnValueOnce(pendingDelete.promise)
    const firstDeleteBtn = () =>
      wrapper.findAll('button').find((button) => button.text() === '删除')!
    await firstDeleteBtn().trigger('click')
    await flushPromises()
    expect(firstDeleteBtn().attributes('disabled')).toBeDefined()
    await firstDeleteBtn().trigger('click')
    await flushPromises()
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
    await click(wrapper, label)
    await vi.advanceTimersByTimeAsync(2000)
    expect(poll).not.toHaveBeenCalled()
    expect(read).not.toHaveBeenCalled()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.error).toHaveBeenCalledTimes(1)
  })

  it('下载错误 JSON 不生成文件，正常 ZIP 沿用记录文件名', async () => {
    const { wrapper, read } = await setup(AppBackupRecords)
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
    await click(wrapper, '下载')
    expect(createURL).toHaveBeenCalledTimes(1)
    expect((clickLink.mock.instances[0] as HTMLAnchorElement).download).toBe('kept-name.zip')
    expect(revokeURL).toHaveBeenCalledWith('blob:backup')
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

  it('手动备份请求在途卸载时仍启动全局进度轮询，但不再调度延迟列表刷新', async () => {
    const { wrapper, reply, read, poll } = await setup(AppBackupRecords)
    const pending = createDeferred<APIResponse<unknown>>()
    reply.mockReturnValueOnce(pending.promise)
    read.mockClear()
    const button = wrapper.findAll('button').find((entry) => entry.text() === '手动备份')!
    await button.trigger('click')
    wrapper.unmount()
    pending.resolve({ status: 200, message: '', data: null })
    await flushPromises()
    expect(poll).toHaveBeenCalledWith('backup', expect.anything())
    await vi.advanceTimersByTimeAsync(2500)
    expect(read).not.toHaveBeenCalled()
  })
})
