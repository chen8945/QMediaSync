import { browseSortOptions } from '../support/browseSort'
// @vitest-environment happy-dom
import axios from 'axios'
import {
  DOMWrapper,
  enableAutoUnmount,
  flushPromises,
  mount,
  type VueWrapper,
} from '@vue/test-utils'
import {
  ElDialog,
  ElDropdown,
  ElEmpty,
  ElForm,
  ElMessage,
  ElMessageBox,
  type MessageBoxData,
} from 'element-plus'
import { createPinia } from 'pinia'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import AppFileManager from '@/views/files/AppFileManager.vue'
import ResponsivePagination from '@/components/common/ResponsivePagination.vue'
import BrowseSortControl from '@/components/files/BrowseSortControl.vue'
import { httpKey } from '@/http/client'
import { createDeferred } from '../support/deferred'

const envelope = (data: unknown, status = 200, message = '') => ({
  status,
  data,
  message,
  ...(status >= 400
    ? { error_code: 'TEST_REQUEST_FAILED', instance: '/request-errors/ComponentTestFailure0001' }
    : {}),
})
const file = { id: 'file', name: 'movie.mkv', size: 1024, modified_time: 1, is_directory: false }
const secondFile = {
  id: 'file-2',
  name: 'backup.mkv',
  size: 2048,
  modified_time: 2,
  is_directory: false,
}
const filesPage = { list: [file, secondFile], total: 2, page: 1, page_size: 50 }
const directory = { id: '/strm', name: '目标目录', path: '/strm' }

const button = (wrapper: VueWrapper, label: string) =>
  wrapper.findAll('button').find((item) => item.text().trim() === label)!
const click = async (wrapper: VueWrapper, label: string) => {
  await button(wrapper, label).trigger('click')
  await flushPromises()
}
const toggleBatchMode = async (wrapper: VueWrapper) => {
  await wrapper.get('.file-manager-batch-toggle').trigger('click')
  await flushPromises()
}
const selectRow = async (wrapper: VueWrapper, index: number) => {
  await wrapper.findAll('.el-table__body-wrapper .el-checkbox__original')[index]!.setValue(true)
  await flushPromises()
}
const batchSummary = (wrapper: VueWrapper) => wrapper.get('.file-manager-batch-summary').text()
const renameBox = () =>
  new DOMWrapper(document.body).findAll('.el-message-box').find((box) => box.isVisible())!
const confirmRename = async (name: string) => {
  await renameBox().get('input').setValue(name)
  await renameBox().get('.el-message-box__btns .el-button--primary').trigger('click')
  await flushPromises()
}
const waitMessageBoxTransition = async () => {
  await new Promise<void>((resolve) =>
    requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
  )
  await flushPromises()
}

const resize = async (width: number) => {
  Object.defineProperty(window, 'innerWidth', { value: width, configurable: true })
  window.dispatchEvent(new Event('resize'))
  await flushPromises()
}

const mountPage = async (
  sourceType = '115',
  parentId = '',
  realDialogs = false,
  initialFilesPage = filesPage,
) => {
  const readReply = vi.fn(
    async (url: string, params?: Record<string, unknown>): Promise<unknown> => {
      void params
      if (url.endsWith('/path/sort-options'))
        return envelope(
          browseSortOptions(
            String(params?.source_type),
            params?.scope === 'directories' ? 'directories' : 'files',
          ),
        )
      if (url.endsWith('/account/list')) return envelope([{ id: 1, source_type: sourceType }])
      if (url.endsWith('/path/files')) return envelope(initialFilesPage)
      if (url.endsWith('/path/list')) return envelope([directory])
      return envelope(null)
    },
  )
  const writeReply = vi.fn(async (): Promise<unknown> => envelope(null))
  const adapter = vi.fn(async (config) => {
    const responseBody =
      config.method === 'get' ? await readReply(config.url, config.params) : await writeReply()
    return {
      config,
      status: (responseBody as { status: number }).status,
      statusText: 'OK',
      headers: {},
      data: responseBody,
    }
  })
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/', component: { template: '<div />' } }],
  })
  await router.push('/')
  await router.isReady()
  sessionStorage.setItem(
    'qmediasync-page-state',
    JSON.stringify({
      'file-manager': {
        currentPage: 1,
        pageSize: 50,
        filters: {
          selectedAccountId: 1,
          currentPath: parentId ? 'source' : '',
          pathItems: JSON.stringify(
            parentId ? [{ id: parentId, name: 'source', path: '/source', is_directory: true }] : [],
          ),
        },
        expandedRowKeys: [],
        scrollTop: 0,
      },
    }),
  )
  const wrapper = mount(AppFileManager, {
    attachTo: realDialogs ? document.body : undefined,
    global: {
      plugins: [createPinia(), router],
      provide: { [httpKey]: axios.create({ adapter }) },
      stubs: {
        PageHeader: true,
        ElDialog: realDialogs
          ? false
          : {
              props: ['modelValue', 'title'],
              template:
                '<section v-if="modelValue" role="dialog" :aria-label="title"><slot /><slot name="footer" /></section>',
            },
        ResponsivePagination: true,
      },
    },
  })
  await flushPromises()
  await flushPromises()
  return { wrapper, adapter, readReply, writeReply }
}

const writeCall = (adapter: ReturnType<typeof vi.fn>, urlSuffix: string) => {
  const call = adapter.mock.calls.find(
    ([config]) => config.method === 'post' && config.url?.endsWith(urlSuffix),
  )
  expect(call, `缺少 POST ${urlSuffix} 请求`).toBeTruthy()
  return JSON.parse(call![0].data as string)
}

const allWriteCalls = (adapter: ReturnType<typeof vi.fn>, urlSuffix: string) =>
  adapter.mock.calls
    .filter(([config]) => config.method === 'post' && config.url?.endsWith(urlSuffix))
    .map(([config]) => JSON.parse(config.data as string))

// element-plus 的 toggleAllSelection 有 10ms debounce，等待真实定时器触发。
const waitDebounce = async () => {
  await new Promise((resolve) => setTimeout(resolve, 20))
  await flushPromises()
}

const fileAction = async (wrapper: VueWrapper, command: string, rowIndex = 0) => {
  await wrapper.findAll('.file-operation-trigger')[rowIndex]!.trigger('click')
  await flushPromises()
  wrapper.findComponent(ElDropdown).vm.$emit('command', command)
  await flushPromises()
}

enableAutoUnmount(afterEach)

describe('AppFileManager 批量操作', () => {
  beforeEach(() => {
    Object.defineProperty(window, 'innerWidth', { value: 1200, configurable: true })
    window.dispatchEvent(new Event('resize'))
    sessionStorage.clear()
    localStorage.clear()
    vi.restoreAllMocks()
    vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(ElMessage, 'info').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(ElMessageBox, 'confirm').mockResolvedValue('confirm' as MessageBoxData)
    vi.spyOn(ElMessageBox, 'close').mockImplementation(() => {})
    vi.spyOn(ElMessageBox, 'prompt')
    vi.spyOn(console, 'error').mockImplementation(() => {})
  })

  afterEach(async () => {
    vi.mocked(ElMessageBox.close).mockRestore()
    ElMessageBox.close()
    await waitMessageBoxTransition()
    sessionStorage.clear()
    localStorage.clear()
  })

  it('文件删除使用服务端反馈和警告，同时刷新已提交结果', async () => {
    const { wrapper, writeReply, readReply } = await mountPage()
    writeReply.mockResolvedValueOnce({
      ...envelope(null, 200, '服务端操作反馈'),
      warnings: ['测试应用警告'],
    })
    await fileAction(wrapper, 'DELETE')
    expect(ElMessage.warning).toHaveBeenCalledWith('服务端操作反馈；测试应用警告')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(readReply).toHaveBeenLastCalledWith(
      expect.stringContaining('/path/files'),
      expect.objectContaining({ refresh: 1 }),
    )
  })

  it.each(['移动', '复制'])('%s受理反馈保留服务端消息、应用警告和任务查看说明', async (action) => {
    const { wrapper, writeReply } = await mountPage('openlist', '/source')
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await click(wrapper, action)
    writeReply.mockResolvedValueOnce({
      ...envelope({ status: 'submitted', task_ids: ['task-1'] }, 202, '服务端受理反馈'),
      warnings: ['测试应用警告'],
    })
    await click(wrapper, `${action}到根目录`)
    expect(ElMessage.warning).toHaveBeenCalledWith(expect.stringContaining('服务端受理反馈'))
    expect(vi.mocked(ElMessage.warning).mock.calls.at(-1)?.[0]).toContain('测试应用警告')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(batchSummary(wrapper)).toBe('已选 0 项')
  })

  it.each([1200, 600])('宽度 %s 下根目录不显示返回上级入口', async (width) => {
    await resize(width)
    const { wrapper } = await mountPage()
    expect(button(wrapper, '返回上级目录')).toBeUndefined()
  })

  it.each([
    [1200, '115', '100', '101'],
    [600, '115', '100', '101'],
    [1200, 'baidupan', '/source', '/source/child'],
    [600, 'baidupan', '/source', '/source/child'],
    [1200, 'openlist', '/source', '/source/child'],
    [600, 'openlist', '/source', '/source/child'],
  ] as const)(
    '宽度 %s 的 %s 从空子目录逐层返回，导航不计入全选和分页',
    async (width, source, parentId, childId) => {
      await resize(width)
      const child = { ...file, id: childId, name: 'child', is_directory: true }
      const parentPage = { ...filesPage, list: [child], total: 1 }
      const { wrapper, readReply } = await mountPage(source, parentId, false, parentPage)
      expect(button(wrapper, '返回上级目录').element.tagName).toBe('BUTTON')
      expect(wrapper.get('.el-table').text()).not.toContain('返回上级目录')
      expect(wrapper.findComponent(ResponsivePagination).props('total')).toBe(1)
      await toggleBatchMode(wrapper)
      await click(wrapper, '全选')
      await waitDebounce()
      expect(batchSummary(wrapper)).toBe('已选 1 项')

      readReply.mockResolvedValueOnce(envelope({ ...filesPage, list: [], total: 0 }))
      await wrapper.get('.el-table__row').trigger('dblclick')
      await flushPromises()
      expect(readReply).toHaveBeenLastCalledWith(
        expect.stringContaining('/path/files'),
        expect.objectContaining({ path: childId, page: 1 }),
      )
      expect(wrapper.text()).toContain('当前目录为空')
      expect(button(wrapper, '返回上级目录').exists()).toBe(true)
      expect(wrapper.findComponent(ResponsivePagination).props('total')).toBe(0)
      expect(batchSummary(wrapper)).toBe('已选 0 项')

      const pendingParent = createDeferred<unknown>()
      readReply.mockReturnValueOnce(pendingParent.promise)
      await click(wrapper, '返回上级目录')
      expect(readReply).toHaveBeenLastCalledWith(
        expect.stringContaining('/path/files'),
        expect.objectContaining({ path: parentId, page: 1 }),
      )
      const requestCount = readReply.mock.calls.length
      expect(button(wrapper, '返回上级目录').attributes('disabled')).toBeDefined()
      ;(button(wrapper, '返回上级目录').element as HTMLButtonElement).click()
      await flushPromises()
      expect(readReply).toHaveBeenCalledTimes(requestCount)
      pendingParent.resolve(envelope(parentPage))
      await flushPromises()
      expect(button(wrapper, '返回上级目录').attributes('disabled')).toBeUndefined()
      expect(wrapper.findComponent(ResponsivePagination).props('total')).toBe(1)

      await click(wrapper, '返回上级目录')
      expect(readReply).toHaveBeenLastCalledWith(
        expect.stringContaining('/path/files'),
        expect.objectContaining({ path: '', page: 1 }),
      )
      expect(button(wrapper, '返回上级目录')).toBeUndefined()
    },
  )

  it('进入批量模式后展示批量操作栏，全选后按选择数汇总', async () => {
    const { wrapper } = await mountPage()
    expect(wrapper.find('.file-manager-batch-bar').exists()).toBe(false)

    await toggleBatchMode(wrapper)
    expect(wrapper.find('.file-manager-batch-bar').exists()).toBe(true)
    expect(batchSummary(wrapper)).toBe('已选 0 项')
    expect(button(wrapper, '删除')!.attributes('disabled')).toBeDefined()

    await click(wrapper, '全选')
    await waitDebounce()
    expect(batchSummary(wrapper)).toBe('已选 2 项')
  })

  it.each([
    {
      initialWidth: 390,
      nextWidth: 1200,
      initialOrder: [
        'file-manager-batch-summary',
        'file-manager-batch-exit',
        'file-manager-batch-actions',
      ],
      nextOrder: [
        'file-manager-batch-summary',
        'file-manager-batch-actions',
        'file-manager-batch-exit',
      ],
    },
    {
      initialWidth: 1200,
      nextWidth: 768,
      initialOrder: [
        'file-manager-batch-summary',
        'file-manager-batch-actions',
        'file-manager-batch-exit',
      ],
      nextOrder: [
        'file-manager-batch-summary',
        'file-manager-batch-exit',
        'file-manager-batch-actions',
      ],
    },
  ])(
    '批量操作栏按视口宽度（$initialWidth -> $nextWidth）保持 DOM 与视觉顺序一致',
    async ({ initialWidth, nextWidth, initialOrder, nextOrder }) => {
      const batchBarOrder = (wrapper: VueWrapper) => {
        const bar = wrapper.get('.file-manager-batch-bar').element
        return Array.from(bar.children).map((child) =>
          [
            'file-manager-batch-summary',
            'file-manager-batch-actions',
            'file-manager-batch-exit',
          ].find((cls) => child.classList.contains(cls)),
        )
      }
      const setViewport = async (width: number) => {
        vi.stubGlobal('innerWidth', width)
        window.dispatchEvent(new Event('resize'))
        await flushPromises()
      }

      try {
        await setViewport(initialWidth)
        const { wrapper } = await mountPage()
        await toggleBatchMode(wrapper)

        expect(batchBarOrder(wrapper)).toEqual(initialOrder)
        expect(wrapper.findAll('.file-manager-batch-exit')).toHaveLength(1)

        await setViewport(nextWidth)
        expect(batchBarOrder(wrapper)).toEqual(nextOrder)
        expect(wrapper.findAll('.file-manager-batch-exit')).toHaveLength(1)
      } finally {
        vi.unstubAllGlobals()
        window.dispatchEvent(new Event('resize'))
      }
    },
  )

  it.each([1200, 600])('宽度 %s 下切换批量模式复用图标与菜单且不请求列表', async (width) => {
    await resize(width)
    const { wrapper, adapter } = await mountPage()
    const icons = wrapper.findAll('.file-item-icon svg').map((icon) => icon.element)
    const triggers = wrapper.findAll('.file-operation-trigger').map((trigger) => trigger.element)
    const menus = wrapper.findAllComponents(ElDropdown).map((menu) => menu.element)
    const checkboxes = wrapper
      .findAll('.el-table__body-wrapper .el-checkbox__original')
      .map((checkbox) => checkbox.element)
    const requestCount = adapter.mock.calls.length
    expect(icons).toHaveLength(2)
    expect(checkboxes).toHaveLength(2)
    expect(triggers).toHaveLength(width === 1200 ? 2 : 0)
    expect(menus).toHaveLength(width === 1200 ? 1 : 0)
    expect(wrapper.get('.el-table').classes()).toContain('batch-selection-hidden')

    const expectStableCells = () => {
      wrapper.findAll('.file-item-icon svg').forEach((icon, index) => {
        expect(icon.element).toBe(icons[index])
      })
      wrapper.findAll('.file-operation-trigger').forEach((trigger, index) => {
        expect(trigger.element).toBe(triggers[index])
      })
      wrapper.findAllComponents(ElDropdown).forEach((menu, index) => {
        expect(menu.element).toBe(menus[index])
      })
      wrapper
        .findAll('.el-table__body-wrapper .el-checkbox__original')
        .forEach((checkbox, index) => expect(checkbox.element).toBe(checkboxes[index]))
      expect(adapter.mock.calls).toHaveLength(requestCount)
    }

    await toggleBatchMode(wrapper)
    expect(wrapper.get('.el-table').classes()).not.toContain('batch-selection-hidden')
    expectStableCells()
    await selectRow(wrapper, 0)
    await click(wrapper, '退出批量')
    expect(wrapper.get('.el-table').classes()).toContain('batch-selection-hidden')
    expectStableCells()
    await toggleBatchMode(wrapper)
    expect(batchSummary(wrapper)).toBe('已选 0 项')
    expectStableCells()
  })

  it('复用的行内菜单在刷新后使用当前文件信息', async () => {
    const { wrapper, readReply } = await mountPage()
    readReply.mockResolvedValueOnce(
      envelope({ ...filesPage, list: [{ ...file, name: 'renamed.mkv' }, secondFile] }),
    )
    await click(wrapper, '刷新')
    expect(wrapper.find('[aria-label="操作 renamed.mkv"]').exists()).toBe(true)
    await fileAction(wrapper, 'DELETE')
    expect(ElMessageBox.confirm).toHaveBeenCalledWith(
      '确认删除“renamed.mkv”吗？',
      '确认删除',
      expect.any(Object),
    )
  })

  it('共享单例操作菜单支持切换目标行，并响应 Escape 与外部点击关闭', async () => {
    const flushDropdownTimer = async () => {
      await new Promise((resolve) => setTimeout(resolve, 0))
      await flushPromises()
    }
    const { wrapper } = await mountPage('115', '', true)
    const triggers = wrapper.findAll('.file-operation-trigger')
    expect(triggers).toHaveLength(2)
    expect(wrapper.findAllComponents(ElDropdown)).toHaveLength(1)

    await triggers[0]!.trigger('pointerdown')
    await triggers[0]!.trigger('click')
    await flushDropdownTimer()
    expect(triggers[0]!.attributes('aria-expanded')).toBe('true')

    await triggers[1]!.trigger('pointerdown')
    await triggers[1]!.trigger('click')
    await flushDropdownTimer()
    expect(triggers[0]!.attributes('aria-expanded')).toBeUndefined()
    expect(triggers[1]!.attributes('aria-expanded')).toBe('true')

    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushDropdownTimer()
    expect(triggers[1]!.attributes('aria-expanded')).toBe('false')

    await triggers[0]!.trigger('pointerdown')
    await triggers[0]!.trigger('click')
    await flushDropdownTimer()
    expect(triggers[0]!.attributes('aria-expanded')).toBe('true')
    document.body.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }))
    await flushDropdownTimer()
    expect(triggers[0]!.attributes('aria-expanded')).toBe('false')

    await triggers[0]!.trigger('pointerdown')
    await triggers[0]!.trigger('click')
    await flushDropdownTimer()
    expect(triggers[0]!.attributes('aria-expanded')).toBe('true')
    await triggers[0]!.trigger('pointerdown')
    await triggers[0]!.trigger('click')
    await flushDropdownTimer()
    expect(triggers[0]!.attributes('aria-expanded')).toBe('false')

    await triggers[1]!.trigger('pointerdown')
    await triggers[1]!.trigger('click')
    await flushDropdownTimer()
    expect(triggers[1]!.attributes('aria-expanded')).toBe('true')
    const deleteItem = new DOMWrapper(document.body)
      .findAll('.el-dropdown-menu__item')
      .find((item) => item.text().trim() === '删除')!
    expect(deleteItem).toBeDefined()
    await deleteItem.trigger('pointerdown')
    await deleteItem.trigger('click')
    await flushDropdownTimer()
    expect(triggers[1]!.attributes('aria-expanded')).toBe('false')
    expect(ElMessageBox.confirm).toHaveBeenCalledWith(
      '确认删除“backup.mkv”吗？',
      '确认删除',
      expect.any(Object),
    )
  })

  it('退出批量模式清空选择', async () => {
    const { wrapper } = await mountPage()
    await toggleBatchMode(wrapper)
    await click(wrapper, '全选')
    await waitDebounce()
    expect(batchSummary(wrapper)).toBe('已选 2 项')

    await click(wrapper, '退出批量')
    expect(wrapper.find('.file-manager-batch-bar').exists()).toBe(false)

    await toggleBatchMode(wrapper)
    expect(batchSummary(wrapper)).toBe('已选 0 项')
  })

  it.each([1200, 600])('宽度 %s 下退出批量后忽略尚未执行的全选', async (width) => {
    await resize(width)
    const { wrapper } = await mountPage()
    await toggleBatchMode(wrapper)
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] })
    try {
      await click(wrapper, '全选')
      expect(batchSummary(wrapper)).toBe('已选 0 项')
      await click(wrapper, '退出批量')
      await vi.advanceTimersByTimeAsync(20)
      await flushPromises()
      expect(
        wrapper
          .findAll('.el-table__body-wrapper .el-checkbox__original')
          .some((checkbox) => (checkbox.element as HTMLInputElement).checked),
      ).toBe(false)
      await toggleBatchMode(wrapper)
      expect(batchSummary(wrapper)).toBe('已选 0 项')
    } finally {
      vi.useRealTimers()
    }
  })

  it.each([
    [1200, 600, '移动'],
    [600, 1200, '移动'],
    [1200, 600, '复制'],
    [600, 1200, '复制'],
    [1200, 600, 'STRM 生成'],
    [600, 1200, 'STRM 生成'],
  ] as const)(
    '从 %s 切至 %s 清空真实表格选择并关闭待提交的批量%s弹窗',
    async (from, to, action) => {
      await resize(from)
      const { wrapper, adapter } = await mountPage()
      await toggleBatchMode(wrapper)
      await selectRow(wrapper, 0)
      await click(wrapper, action)
      expect(wrapper.find('[role="dialog"]').exists()).toBe(true)

      await resize(to)

      expect(batchSummary(wrapper)).toBe('已选 0 项')
      expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
      expect(
        wrapper
          .findAll('.el-table__body-wrapper .el-checkbox__original')
          .some((checkbox) => (checkbox.element as HTMLInputElement).checked),
      ).toBe(false)
      for (const label of ['移动', '复制', 'STRM 生成', '删除']) {
        expect(button(wrapper, label).attributes('disabled')).toBeDefined()
      }
      expect(adapter.mock.calls.some(([config]) => config.method === 'post')).toBe(false)

      await selectRow(wrapper, 1)
      await click(wrapper, '删除')
      expect(writeCall(adapter, '/path/delete-batch').file_ids).toEqual(['file-2'])
    },
  )

  it('布局切换关闭待确认的批量删除，晚到确认不能删除隐藏选择', async () => {
    const confirmation = createDeferred<MessageBoxData>()
    vi.mocked(ElMessageBox.confirm).mockReturnValueOnce(confirmation.promise)
    const { wrapper, adapter } = await mountPage()
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await click(wrapper, '删除')

    await resize(600)
    expect(ElMessageBox.close).toHaveBeenCalledOnce()
    await resize(1200)
    expect(ElMessageBox.close).toHaveBeenCalledOnce()
    confirmation.resolve('confirm' as MessageBoxData)
    await flushPromises()

    expect(batchSummary(wrapper)).toBe('已选 0 项')
    expect(allWriteCalls(adapter, '/path/delete-batch')).toEqual([])
    expect(ElMessage.success).not.toHaveBeenCalled()
  })

  it('布局切换不丢弃已经提交的批量删除结果', async () => {
    const result = createDeferred<unknown>()
    const { wrapper, adapter, writeReply, readReply } = await mountPage()
    writeReply.mockReturnValueOnce(result.promise)
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await click(wrapper, '删除')
    expect(allWriteCalls(adapter, '/path/delete-batch')).toHaveLength(1)

    await resize(600)
    expect(button(wrapper, '全选').attributes('disabled')).toBeDefined()
    result.resolve(envelope(null))
    await flushPromises()

    expect(ElMessage.success).toHaveBeenCalledWith('已删除 1 项')
    expect(readReply.mock.calls.filter(([url]) => url.endsWith('/path/files'))).toHaveLength(2)
    expect(button(wrapper, '全选').attributes('disabled')).toBeUndefined()
  })

  it('批量删除提交选中项并在成功后清空选择刷新列表', async () => {
    const { wrapper, adapter, readReply } = await mountPage()
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    expect(batchSummary(wrapper)).toBe('已选 1 项')

    await click(wrapper, '删除')
    expect(writeCall(adapter, '/path/delete-batch')).toEqual({
      parent_id: '',
      file_ids: ['file'],
      account_id: 1,
    })
    expect(ElMessage.success).toHaveBeenCalledWith('已删除 1 项')
    expect(batchSummary(wrapper)).toBe('已选 0 项')
    const refreshCall = readReply.mock.calls.filter(([url]) => url.endsWith('/path/files'))
    expect(refreshCall.length).toBeGreaterThan(1)
  })

  it('批量删除部分失败时保留错误并重新读取列表，清理已失效选择', async () => {
    const { wrapper, writeReply, readReply, adapter } = await mountPage()
    writeReply.mockResolvedValueOnce(envelope(null, 500, '文件正在使用'))
    readReply.mockResolvedValueOnce(envelope({ ...filesPage, list: [secondFile], total: 1 }))
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await selectRow(wrapper, 1)

    await click(wrapper, '删除')
    expect(ElMessage.error).toHaveBeenCalledWith('文件正在使用')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(batchSummary(wrapper)).toBe('已选 0 项')
    expect(wrapper.text()).not.toContain(file.name)
    expect(wrapper.text()).toContain(secondFile.name)
    expect(readReply.mock.calls.filter(([url]) => url.endsWith('/path/files'))).toHaveLength(2)
    expect(readReply).toHaveBeenLastCalledWith(
      expect.stringContaining('/path/files'),
      expect.objectContaining({ refresh: 1 }),
    )
    expect(allWriteCalls(adapter, '/path/delete-batch')).toHaveLength(1)
  })

  it('取消删除确认不会清理选择或重新加载列表', async () => {
    const { wrapper, readReply, adapter } = await mountPage()
    vi.mocked(ElMessageBox.confirm).mockRejectedValueOnce('cancel')
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await click(wrapper, '删除')
    expect(batchSummary(wrapper)).toBe('已选 1 项')
    expect(allWriteCalls(adapter, '/path/delete-batch')).toHaveLength(0)
    expect(readReply.mock.calls.filter(([url]) => url.endsWith('/path/files'))).toHaveLength(1)
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('删除在途时切换上下文，旧错误不能刷新或清除新选择', async () => {
    const result = createDeferred<unknown>()
    const { wrapper, writeReply, readReply } = await mountPage()
    writeReply.mockReturnValueOnce(result.promise)
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await click(wrapper, '删除')
    await wrapper.get('.account-item').trigger('click')
    await flushPromises()
    await selectRow(wrapper, 1)
    const readCount = readReply.mock.calls.length
    result.resolve(envelope(null, 500, '旧请求失败'))
    await flushPromises()
    expect(batchSummary(wrapper)).toBe('已选 1 项')
    expect(readReply.mock.calls).toHaveLength(readCount)
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('删除报错后的刷新也失败时保留两类错误且不重试写入', async () => {
    const { wrapper, writeReply, readReply, adapter } = await mountPage()
    writeReply.mockResolvedValueOnce(envelope(null, 500, '删除中断'))
    readReply.mockResolvedValueOnce(envelope(null, 500, '列表暂不可读'))
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await click(wrapper, '删除')
    expect(ElMessage.error).toHaveBeenCalledWith('删除中断')
    expect(ElMessage.error).toHaveBeenCalledWith(expect.stringContaining('列表暂不可读'))
    expect(batchSummary(wrapper)).toBe('已选 0 项')
    expect(allWriteCalls(adapter, '/path/delete-batch')).toHaveLength(1)
  })

  it('批量移动选择目标目录后提交移动请求', async () => {
    const { wrapper, adapter } = await mountPage()
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 1)

    await click(wrapper, '移动')
    const dialog = wrapper.find('[role="dialog"][aria-label="批量移动"]')
    expect(dialog.exists()).toBe(true)

    await dialog.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    await click(wrapper, '选择')

    expect(writeCall(adapter, '/path/move')).toEqual({
      parent_id: '',
      file_ids: ['file-2'],
      target_parent_id: '/strm',
      account_id: 1,
    })
    expect(ElMessage.success).toHaveBeenCalledWith('移动成功')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it.each([
    ['移动', false],
    ['移动', true],
    ['复制', false],
    ['复制', true],
  ] as const)('%s提交期间不能关闭弹窗，失败=%s 时仍处理结果', async (action, failure) => {
    const result = createDeferred<unknown>()
    const { wrapper, writeReply, readReply, adapter } = await mountPage('115', '123', true)
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await click(wrapper, action)
    const dialog = wrapper.get('.el-dialog')
    writeReply.mockReturnValueOnce(result.promise)
    await click(wrapper, `${action}到根目录`)

    expect(dialog.find('.el-dialog__headerbtn').exists()).toBe(false)
    expect(dialog.isVisible()).toBe(true)
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()
    expect(dialog.isVisible()).toBe(true)
    await click(wrapper, '取消')
    expect(dialog.isVisible()).toBe(true)

    result.resolve(
      failure ? envelope(null, 500, '操作中断') : envelope({ status: 'completed', task_ids: [] }),
    )
    await flushPromises()
    expect(dialog.isVisible()).toBe(false)
    expect(batchSummary(wrapper)).toBe('已选 0 项')
    expect(readReply.mock.calls.filter(([url]) => url.endsWith('/path/files'))).toHaveLength(2)
    expect(readReply).toHaveBeenLastCalledWith(
      expect.stringContaining('/path/files'),
      expect.objectContaining({ refresh: 1 }),
    )
    expect(allWriteCalls(adapter, action === '移动' ? '/path/move' : '/path/copy')).toHaveLength(1)
    if (failure) {
      expect(ElMessage.error).toHaveBeenCalledWith('操作中断')
      expect(ElMessage.success).not.toHaveBeenCalled()
    } else {
      expect(ElMessage.success).toHaveBeenCalledWith(`${action}成功`)
    }
  })

  it('移动提交前仍可通过关闭按钮或取消退出弹窗', async () => {
    const { wrapper, adapter, readReply } = await mountPage('115', '123', true)
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await click(wrapper, '移动')
    await wrapper.get('.el-dialog__headerbtn').trigger('click')
    await flushPromises()
    expect(wrapper.get('.el-dialog').isVisible()).toBe(false)
    await click(wrapper, '移动')
    await click(wrapper, '取消')
    expect(wrapper.get('.el-dialog').isVisible()).toBe(false)
    expect(allWriteCalls(adapter, '/path/move')).toHaveLength(0)
    expect(readReply.mock.calls.filter(([url]) => url.endsWith('/path/files'))).toHaveLength(1)
    expect(batchSummary(wrapper)).toBe('已选 1 项')
  })

  it('批量移动成功后不发空 source_type 目录请求且批量按钮恢复可用', async () => {
    const { wrapper, readReply } = await mountPage()
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)

    await click(wrapper, '移动')
    const dialog = wrapper.find('[role="dialog"][aria-label="批量移动"]')
    await dialog.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    await click(wrapper, '选择')
    expect(ElMessage.success).toHaveBeenCalledWith('移动成功')

    // 弹窗关闭后目录选择器的来源信息保持快照不变，
    // 不能触发以空 source_type 重新加载目录的请求（会误报“未知的同步源类型”）。
    const directoryCalls = readReply.mock.calls.filter(([url]) => url.endsWith('/path/list'))
    expect(directoryCalls.length).toBeGreaterThan(0)
    for (const [, params] of directoryCalls) {
      expect(String(params?.source_type ?? '')).not.toBe('')
    }

    // 成功后批量操作 loading 必须复位，重新勾选即可继续使用批量按钮。
    await selectRow(wrapper, 1)
    expect(batchSummary(wrapper)).toBe('已选 1 项')
    expect(button(wrapper, '删除')!.attributes('disabled')).toBeUndefined()
    expect(button(wrapper, '移动')!.attributes('disabled')).toBeUndefined()
  })

  it('批量复制选择目标目录后提交复制请求', async () => {
    const { wrapper, adapter } = await mountPage()
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)

    await click(wrapper, '复制')
    const dialog = wrapper.find('[role="dialog"][aria-label="批量复制"]')
    expect(dialog.exists()).toBe(true)

    await dialog.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    await click(wrapper, '选择')

    expect(writeCall(adapter, '/path/copy')).toEqual({
      parent_id: '',
      file_ids: ['file'],
      target_parent_id: '/strm',
      account_id: 1,
    })
    expect(ElMessage.success).toHaveBeenCalledWith('复制成功')
  })

  it.each([
    ['115', '123', '0'],
    ['baidupan', '/source', '/'],
    ['openlist', '/source', '/'],
  ])('%s 的单个移动和批量复制可以从子目录提交到根目录', async (source, parentId, rootId) => {
    const { wrapper, adapter } = await mountPage(source, parentId)
    await fileAction(wrapper, 'MOVE')
    await click(wrapper, '移动到根目录')
    expect(writeCall(adapter, '/path/move')).toEqual({
      account_id: 1,
      parent_id: parentId,
      file_ids: ['file'],
      target_parent_id: rootId,
    })

    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 1)
    await click(wrapper, '复制')
    await click(wrapper, '复制到根目录')
    expect(writeCall(adapter, '/path/copy')).toEqual({
      account_id: 1,
      parent_id: parentId,
      file_ids: ['file-2'],
      target_parent_id: rootId,
    })
  })

  it.each(['移动', '复制'])(
    'OpenList %s失败后清理旧选择，重新选择后可提交异步任务',
    async (action) => {
      const { wrapper, writeReply, readReply, adapter } = await mountPage('openlist', '/source')
      await toggleBatchMode(wrapper)
      await selectRow(wrapper, 0)
      await click(wrapper, action)
      writeReply.mockResolvedValueOnce(envelope(null, 400, 'transfer rejected'))
      await click(wrapper, `${action}到根目录`)
      expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
      expect(batchSummary(wrapper)).toBe('已选 0 项')
      expect(ElMessage.error).toHaveBeenCalledWith('transfer rejected')
      expect(readReply).toHaveBeenLastCalledWith(
        expect.stringContaining('/path/files'),
        expect.objectContaining({ refresh: 1 }),
      )
      expect(allWriteCalls(adapter, action === '移动' ? '/path/move' : '/path/copy')).toHaveLength(
        1,
      )

      await selectRow(wrapper, 0)
      await click(wrapper, action)
      writeReply.mockResolvedValueOnce(envelope({ status: 'submitted', task_ids: ['task-1'] }))
      await click(wrapper, `${action}到根目录`)
      expect(ElMessage.info).toHaveBeenCalledWith(
        '已提交到 OpenList，请查看任务结果，完成后点击刷新更新文件列表',
      )
      expect(ElMessage.success).not.toHaveBeenCalled()
      expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
      expect(batchSummary(wrapper)).toBe('已选 0 项')
    },
  )

  it('批量 STRM 生成逐项提交选中项并显示批量弹窗', async () => {
    const { wrapper, adapter } = await mountPage()
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await selectRow(wrapper, 1)

    await click(wrapper, 'STRM 生成')
    const dialog = wrapper.find('[role="dialog"][aria-label="批量 STRM 生成"]')
    expect(dialog.exists()).toBe(true)
    expect(dialog.text()).toContain('已选')
    expect(dialog.text()).toContain('2 项')
    // 批量模式不展示单项路径预览
    expect(dialog.text()).not.toContain('/strm/movie.mkv')

    await dialog.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    await click(wrapper, '选择')

    const requests = allWriteCalls(adapter, '/sync/manual')
    expect(requests).toEqual([
      { path_id: 'file', target_path: '/strm', account_id: 1 },
      { path_id: 'file-2', target_path: '/strm', account_id: 1 },
    ])
    expect(ElMessage.success).toHaveBeenCalledWith('已提交 2 项 STRM 生成任务')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it('批量 STRM 生成部分失败时汇总成功与失败数量', async () => {
    const { wrapper, writeReply, adapter } = await mountPage()
    writeReply.mockResolvedValueOnce(envelope(null, 500, '任务队列已满'))
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await selectRow(wrapper, 1)

    await click(wrapper, 'STRM 生成')
    const dialog = wrapper.find('[role="dialog"][aria-label="批量 STRM 生成"]')
    await dialog.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    await click(wrapper, '选择')

    expect(allWriteCalls(adapter, '/sync/manual')).toHaveLength(2)
    expect(ElMessage.warning).toHaveBeenCalledWith('STRM 生成任务提交：成功 1 项，失败 1 项')
    expect(ElMessage.success).not.toHaveBeenCalled()
    // 部分成功时已入队任务无法撤回，弹窗关闭并结束本次提交
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it('批量 STRM 生成全部失败时保留弹窗与目标目录', async () => {
    const { wrapper, writeReply } = await mountPage()
    writeReply.mockResolvedValue(envelope(null, 500, '任务队列已满'))
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await selectRow(wrapper, 1)

    await click(wrapper, 'STRM 生成')
    const dialog = wrapper.find('[role="dialog"][aria-label="批量 STRM 生成"]')
    await dialog.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    await click(wrapper, '选择')

    expect(ElMessage.error).toHaveBeenCalledWith('任务队列已满')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.warning).not.toHaveBeenCalled()
    // 与单个提交一致：全部失败保留弹窗和已选目标，便于修正后重试
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
    expect(dialog.text()).toContain('2 项')
  })

  it('批量 STRM 生成提交在途期间禁用按钮、拦截关闭按钮/Esc/取消，完成后关闭弹窗', async () => {
    const first = createDeferred<unknown>()
    const second = createDeferred<unknown>()
    const { wrapper, writeReply, adapter } = await mountPage('115', '123', true)
    writeReply.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await selectRow(wrapper, 1)

    await click(wrapper, 'STRM 生成')
    const dialog = wrapper.get('.el-dialog')
    await dialog.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    await click(wrapper, '选择')

    // 提交在途：选择/取消按钮禁用，隐藏关闭按钮且 Esc、取消均不能关闭弹窗或中断提交
    expect(button(wrapper, '选择').attributes('disabled')).toBeDefined()
    expect(button(wrapper, '取消').attributes('disabled')).toBeDefined()
    expect(dialog.find('.el-dialog__headerbtn').exists()).toBe(false)
    expect(dialog.isVisible()).toBe(true)
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()
    expect(dialog.isVisible()).toBe(true)
    await click(wrapper, '取消')
    expect(dialog.isVisible()).toBe(true)

    first.resolve(envelope(null))
    await flushPromises()
    expect(dialog.isVisible()).toBe(true)

    second.resolve(envelope(null))
    await flushPromises()
    expect(allWriteCalls(adapter, '/sync/manual')).toEqual([
      { path_id: 'file', target_path: '/strm', account_id: 1 },
      { path_id: 'file-2', target_path: '/strm', account_id: 1 },
    ])
    expect(ElMessage.success).toHaveBeenCalledWith('已提交 2 项 STRM 生成任务')
    expect(dialog.isVisible()).toBe(false)
  })

  it('账号项与面包屑均为原生按钮，操作菜单使用 fixed 定位，空态与建目录弹窗遵守尺寸约定', async () => {
    await resize(390)
    const { wrapper, readReply } = await mountPage('115', '123', true, {
      ...filesPage,
      list: [],
      total: 0,
    })

    // 账号侧栏为原生 button
    const accountItem = wrapper.get('.account-item')
    expect(accountItem.element.tagName).toBe('BUTTON')
    expect(accountItem.attributes('type')).toBe('button')

    // 面包屑为原生 button 且可导航
    const breadcrumbButtons = wrapper.findAll('.file-manager-breadcrumb-btn')
    expect(breadcrumbButtons.length).toBeGreaterThanOrEqual(2)
    expect(breadcrumbButtons[0]!.element.tagName).toBe('BUTTON')
    expect(breadcrumbButtons[0]!.attributes('type')).toBe('button')
    await breadcrumbButtons[0]!.trigger('click')
    await flushPromises()
    expect(readReply).toHaveBeenLastCalledWith(
      expect.stringContaining('/path/files'),
      expect.objectContaining({ path: '', page: 1 }),
    )

    // 空态尺寸 80
    const empty = wrapper.findComponent(ElEmpty)
    expect(empty.exists()).toBe(true)
    expect(empty.props('imageSize')).toBe(80)

    // 新建目录弹窗：窄屏宽度与 top 标签
    await click(wrapper, '新建文件夹')
    const createDialog = wrapper
      .findAllComponents(ElDialog)
      .find((d) => d.props('title') === '新建文件夹')!
    expect(createDialog.props('width')).toBe('var(--qms-dialog-width-sm)')
    expect(createDialog.findComponent(ElForm).props('labelPosition')).toBe('top')

    // 切回桌面检查弹窗标签宽与 FileOperationMenu 的 fixed popper 策略
    await resize(1200)
    expect(createDialog.findComponent(ElForm).props('labelWidth')).toBe('100px')
    const dropdown = wrapper.findComponent(ElDropdown)
    expect(dropdown.props('popperOptions')).toEqual({ strategy: 'fixed' })
  })

  it('通过行内菜单移动单个文件', async () => {
    const { wrapper, adapter } = await mountPage()
    await fileAction(wrapper, 'MOVE')

    const dialog = wrapper.find('[role="dialog"][aria-label="移动到"]')
    expect(dialog.exists()).toBe(true)
    expect(dialog.text()).toContain('movie.mkv')

    await dialog.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    await click(wrapper, '选择')

    expect(writeCall(adapter, '/path/move')).toEqual({
      parent_id: '',
      file_ids: ['file'],
      target_parent_id: '/strm',
      account_id: 1,
    })
    expect(ElMessage.success).toHaveBeenCalledWith('移动成功')
  })

  it('通过行内菜单复制单个文件', async () => {
    const { wrapper, adapter } = await mountPage()
    await fileAction(wrapper, 'COPY')

    const dialog = wrapper.find('[role="dialog"][aria-label="复制到"]')
    expect(dialog.exists()).toBe(true)

    await dialog.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    await click(wrapper, '选择')

    expect(writeCall(adapter, '/path/copy')).toEqual({
      parent_id: '',
      file_ids: ['file'],
      target_parent_id: '/strm',
      account_id: 1,
    })
    expect(ElMessage.success).toHaveBeenCalledWith('复制成功')
  })

  it('通过行内菜单重命名并提交新名称', async () => {
    const { wrapper, adapter } = await mountPage()
    await fileAction(wrapper, 'RENAME')

    expect(ElMessageBox.prompt).toHaveBeenCalled()
    await confirmRename('renamed.mkv')
    expect(writeCall(adapter, '/path/rename')).toEqual({
      parent_id: '',
      file_id: 'file',
      new_name: 'renamed.mkv',
      account_id: 1,
    })
    expect(ElMessage.success).toHaveBeenCalledWith('重命名成功')
  })

  it.each(['名称冲突', '网络失败'])('重命名%s后保留输入，修正后可提交', async (failure) => {
    const { wrapper, writeReply, adapter } = await mountPage()
    if (failure === '名称冲突') {
      writeReply.mockResolvedValueOnce(envelope(null, 500, '名称已存在'))
    } else {
      writeReply.mockRejectedValueOnce(new Error('Network Error'))
    }
    await fileAction(wrapper, 'RENAME')
    await confirmRename('renamed.mkv')
    expect(ElMessage.error).toHaveBeenCalledOnce()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect((renameBox().get('input').element as HTMLInputElement).value).toBe('renamed.mkv')
    expect(allWriteCalls(adapter, '/path/rename')).toHaveLength(1)

    await confirmRename('fixed.mkv')
    expect(allWriteCalls(adapter, '/path/rename').map((body) => body.new_name)).toEqual([
      'renamed.mkv',
      'fixed.mkv',
    ])
    expect(ElMessage.success).toHaveBeenCalledWith('重命名成功')
    await waitMessageBoxTransition()
    expect(renameBox()).toBeUndefined()
  })

  it.each([1200, 600])('宽度 %s 下单项复制保留其他批量选择', async (width) => {
    await resize(width)
    const { wrapper } = await mountPage('115', '123')
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 1)
    if (width === 1200) {
      await fileAction(wrapper, 'COPY')
    } else {
      await wrapper.get('.el-table__expand-icon').trigger('click')
      await flushPromises()
      await wrapper
        .get('.file-manager-row-actions')
        .findAll('button')
        .find((b) => b.text() === '复制')!
        .trigger('click')
      await flushPromises()
    }
    await click(wrapper, '复制到根目录')
    expect(batchSummary(wrapper)).toBe('已选 1 项')
    expect(
      (
        wrapper.findAll('.el-table__body-wrapper .el-checkbox__original')[1]!
          .element as HTMLInputElement
      ).checked,
    ).toBe(true)
    await click(wrapper, '刷新')
    expect(batchSummary(wrapper)).toBe('已选 0 项')
  })

  it('移动后仅移除已消失的选中项', async () => {
    const { wrapper, readReply, adapter } = await mountPage('115', '123')
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await selectRow(wrapper, 1)
    await fileAction(wrapper, 'MOVE')
    readReply.mockResolvedValueOnce(envelope({ ...filesPage, list: [secondFile], total: 1 }))
    await click(wrapper, '移动到根目录')
    expect(wrapper.text()).not.toContain(file.name)
    expect(batchSummary(wrapper)).toBe('已选 1 项')
    await click(wrapper, '删除')
    expect(writeCall(adapter, '/path/delete-batch').file_ids).toEqual(['file-2'])
  })

  it('部分移动失败后刷新源列表，清理已失效选择且不重发', async () => {
    const { wrapper, writeReply, readReply, adapter } = await mountPage('115', '123')
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await selectRow(wrapper, 1)
    await click(wrapper, '移动')
    writeReply.mockResolvedValueOnce(envelope(null, 500, '第二项移动失败'))
    readReply.mockResolvedValueOnce(envelope({ ...filesPage, list: [secondFile], total: 1 }))
    await click(wrapper, '移动到根目录')
    expect(ElMessage.error).toHaveBeenCalledWith('第二项移动失败')
    expect(wrapper.text()).not.toContain(file.name)
    expect(batchSummary(wrapper)).toBe('已选 0 项')
    expect(allWriteCalls(adapter, '/path/move')).toHaveLength(1)
  })

  it('移动失败后的刷新再次失败时保留两类错误', async () => {
    const { wrapper, writeReply, readReply } = await mountPage()
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await click(wrapper, '移动')
    writeReply.mockResolvedValueOnce(envelope(null, 500, '移动中断'))
    readReply.mockResolvedValueOnce(envelope(null, 500, '列表暂不可读'))
    await click(wrapper, '移动到根目录')
    expect(ElMessage.error).toHaveBeenCalledWith('移动中断')
    expect(ElMessage.error).toHaveBeenCalledWith(expect.stringContaining('列表暂不可读'))
    expect(batchSummary(wrapper)).toBe('已选 0 项')
  })

  it('移动在途时切换账号，旧失败不得刷新或清理新选择', async () => {
    const result = createDeferred<unknown>()
    const { wrapper, writeReply, readReply } = await mountPage()
    writeReply.mockReturnValueOnce(result.promise)
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await click(wrapper, '移动')
    await click(wrapper, '移动到根目录')
    await wrapper.get('.account-item').trigger('click')
    await flushPromises()
    await selectRow(wrapper, 1)
    const readCount = readReply.mock.calls.length
    result.resolve(envelope(null, 500, '旧移动失败'))
    await flushPromises()
    expect(batchSummary(wrapper)).toBe('已选 1 项')
    expect(readReply.mock.calls).toHaveLength(readCount)
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('重命名提交期间拒绝重复确认和关闭，完成后仍提示成功', async () => {
    const result = createDeferred<unknown>()
    const { wrapper, writeReply, adapter } = await mountPage()
    writeReply.mockReturnValueOnce(result.promise)
    await fileAction(wrapper, 'RENAME')
    await confirmRename('renamed.mkv')
    await renameBox().get('input').trigger('keydown', { key: 'Enter' })
    await renameBox().get('.el-message-box__headerbtn').trigger('click')
    await flushPromises()
    expect(renameBox()).toBeDefined()
    expect(allWriteCalls(adapter, '/path/rename')).toHaveLength(1)
    result.resolve(envelope(null))
    await flushPromises()
    expect(ElMessage.success).toHaveBeenCalledWith('重命名成功')
    await waitMessageBoxTransition()
    expect(renameBox()).toBeUndefined()
  })

  it('取消重命名不提交或刷新', async () => {
    const { wrapper, adapter, readReply } = await mountPage()
    await fileAction(wrapper, 'RENAME')
    await renameBox().get('.el-message-box__headerbtn').trigger('click')
    await flushPromises()
    expect(allWriteCalls(adapter, '/path/rename')).toEqual([])
    expect(readReply.mock.calls.filter(([url]) => url.endsWith('/path/files'))).toHaveLength(1)
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('新建文件夹空名提交只展示字段校验，不误弹创建文件夹失败', async () => {
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    const { wrapper, adapter } = await mountPage('115', '123', true)
    await click(wrapper, '新建文件夹')
    const dialog = wrapper
      .findAllComponents(ElDialog)
      .find((item) => item.props('title') === '新建文件夹')!
    expect(dialog.props('modelValue')).toBe(true)

    await click(wrapper, '确定')
    expect(allWriteCalls(adapter, '/path/create')).toEqual([])
    await vi.waitFor(() => expect(dialog.text()).toContain('请输入文件夹名称'))
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(console.error).not.toHaveBeenCalled()
    expect(dialog.props('modelValue')).toBe(true)

    // 取消后重新打开新建文件夹弹窗，不得残留上次的空名校验红字
    await click(wrapper, '取消')
    await flushPromises()
    expect(dialog.props('modelValue')).toBe(false)

    await click(wrapper, '新建文件夹')
    await flushPromises()
    expect(dialog.props('modelValue')).toBe(true)
    expect(dialog.text()).not.toContain('请输入文件夹名称')
  })

  it('移动完成后在列表刷新期间重开弹窗不锁定，且旧刷新结束不清除新提交的加载态', async () => {
    const { wrapper, readReply, writeReply } = await mountPage('115', '123', true)
    await fileAction(wrapper, 'MOVE', 0)

    const refreshAfterFirstMove = createDeferred<unknown>()
    readReply.mockImplementationOnce(async () => refreshAfterFirstMove.promise)
    await click(wrapper, '移动到根目录')

    const moveDialog = () =>
      wrapper
        .findAllComponents(ElDialog)
        .find((item) => item.props('title') === '移动到' || item.props('title') === '批量移动')!

    expect(ElMessage.success).toHaveBeenCalledWith('移动成功')
    expect(moveDialog().props('modelValue')).toBe(false)

    // 在列表刷新尚未完成时立即通过行内菜单重开移动弹窗：必须处于可操作未锁定态
    await fileAction(wrapper, 'MOVE', 1)
    const dialogEl = moveDialog().get('.el-dialog')
    const dialogBtn = (label: string) =>
      dialogEl.findAll('button').find((item) => item.text().trim() === label)!
    expect(dialogEl.isVisible()).toBe(true)
    expect(dialogBtn('取消').attributes('disabled')).toBeUndefined()
    expect(dialogBtn('移动到根目录').attributes('disabled')).toBeUndefined()

    // 发起第二次移动（挂起），此时第一次移动后的列表刷新落地不得清除第二次移动的 loading 锁
    const secondMove = createDeferred<unknown>()
    writeReply.mockReturnValueOnce(secondMove.promise)
    await dialogBtn('移动到根目录').trigger('click')
    await flushPromises()
    expect(dialogBtn('取消').attributes('disabled')).toBeDefined()

    refreshAfterFirstMove.resolve(envelope(filesPage))
    await flushPromises()
    expect(dialogBtn('取消').attributes('disabled')).toBeDefined()
    expect(dialogEl.isVisible()).toBe(true)

    secondMove.resolve(envelope({ status: 'completed', task_ids: [] }))
    await flushPromises()
    expect(dialogEl.isVisible()).toBe(false)
  })

  it('批量删除在途切换账号立即解除批量锁，旧请求返回不干扰新上下文中的批量提交', async () => {
    const firstDelete = createDeferred<unknown>()
    const secondDelete = createDeferred<unknown>()
    const { wrapper, writeReply } = await mountPage()
    writeReply.mockReturnValueOnce(firstDelete.promise).mockReturnValueOnce(secondDelete.promise)

    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await click(wrapper, '删除')
    expect(button(wrapper, '全选').attributes('disabled')).toBeDefined()

    // 切换账号使旧上下文失效，批量加载锁立即复位
    await wrapper.get('.account-item').trigger('click')
    await flushPromises()
    expect(button(wrapper, '全选').attributes('disabled')).toBeUndefined()

    // 在新上下文发起新的批量删除（挂起），旧请求此时落地不得提前解开新删除的锁
    await selectRow(wrapper, 1)
    await click(wrapper, '删除')
    expect(button(wrapper, '全选').attributes('disabled')).toBeDefined()

    firstDelete.resolve(envelope(null))
    await flushPromises()
    expect(button(wrapper, '全选').attributes('disabled')).toBeDefined()
    expect(ElMessage.success).not.toHaveBeenCalled()

    secondDelete.resolve(envelope(null))
    await flushPromises()
    expect(ElMessage.success).toHaveBeenCalledWith('已删除 1 项')
    expect(button(wrapper, '全选').attributes('disabled')).toBeUndefined()
  })

  it('批量删除在途期间打开新建文件夹或行内操作，不解除批量锁、不误锁移动弹窗且保留删除结果', async () => {
    const pendingDelete = createDeferred<unknown>()
    const { wrapper, writeReply, readReply } = await mountPage('115', '123', true)
    writeReply.mockReturnValueOnce(pendingDelete.promise)

    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await click(wrapper, '删除')
    expect(button(wrapper, '全选').attributes('disabled')).toBeDefined()
    expect(button(wrapper, '删除').attributes('disabled')).toBeDefined()

    // 打开工具栏「新建文件夹」弹窗不得解除批量删除锁
    await click(wrapper, '新建文件夹')
    const createDialog = wrapper
      .findAllComponents(ElDialog)
      .find((item) => item.props('title') === '新建文件夹')!
    expect(createDialog.props('modelValue')).toBe(true)
    expect(button(wrapper, '全选').attributes('disabled')).toBeDefined()
    expect(button(wrapper, '删除').attributes('disabled')).toBeDefined()

    // 切到行内单项「移动」弹窗：批量删除锁保持生效，且单项移动弹窗不被批量删除误锁
    await fileAction(wrapper, 'MOVE', 1)
    expect(createDialog.props('modelValue')).toBe(false)
    const moveDialog = wrapper
      .findAllComponents(ElDialog)
      .find((item) => item.props('title') === '移动到')!
    expect(moveDialog.props('modelValue')).toBe(true)
    const moveDialogEl = moveDialog.get('.el-dialog')
    const moveDialogBtn = (label: string) =>
      moveDialogEl.findAll('button').find((item) => item.text().trim() === label)!
    expect(moveDialogBtn('取消').attributes('disabled')).toBeUndefined()
    expect(moveDialogBtn('移动到根目录').attributes('disabled')).toBeUndefined()
    expect(button(wrapper, '全选').attributes('disabled')).toBeDefined()
    expect(button(wrapper, '删除').attributes('disabled')).toBeDefined()

    // 行内发起「重命名」同样不得使同目录在途批量删除失效或解除批量锁
    let rejectRename!: (reason?: unknown) => void
    const renamePrompt = new Promise<MessageBoxData>((_, reject) => {
      rejectRename = reject
    })
    vi.mocked(ElMessageBox.prompt).mockReturnValueOnce(renamePrompt)
    await fileAction(wrapper, 'RENAME', 1)
    expect(button(wrapper, '全选').attributes('disabled')).toBeDefined()
    rejectRename('cancel')
    await flushPromises()
    expect(button(wrapper, '全选').attributes('disabled')).toBeDefined()

    // 在途批量删除完成后仍须反馈结果、清空选择、刷新列表并解除批量锁
    const fileReadsBeforeResolve = readReply.mock.calls.filter(([url]) =>
      url.endsWith('/path/files'),
    ).length
    pendingDelete.resolve(envelope(null))
    await flushPromises()

    expect(ElMessage.success).toHaveBeenCalledWith('已删除 1 项')
    expect(batchSummary(wrapper)).toBe('已选 0 项')
    expect(readReply.mock.calls.filter(([url]) => url.endsWith('/path/files'))).toHaveLength(
      fileReadsBeforeResolve + 1,
    )
    expect(readReply).toHaveBeenLastCalledWith(
      expect.stringContaining('/path/files'),
      expect.objectContaining({ refresh: 1 }),
    )
    expect(button(wrapper, '全选').attributes('disabled')).toBeUndefined()
  })

  it('新建文件夹提交在途期间禁用取消与关闭并阻断重复提交，完成后提示成功并刷新列表', async () => {
    const pending = createDeferred<unknown>()
    const { wrapper, writeReply, readReply, adapter } = await mountPage('115', '123', true)
    writeReply.mockReturnValueOnce(pending.promise)

    await click(wrapper, '新建文件夹')
    const dialogComp = wrapper
      .findAllComponents(ElDialog)
      .find((item) => item.props('title') === '新建文件夹')!
    const dialog = dialogComp.get('.el-dialog')
    const form = dialog.get('form')
    await dialog.get('input[placeholder="请输入文件夹名称"]').setValue('新建目录')
    const submitEvent = new Event('submit', { bubbles: true, cancelable: true })
    form.element.dispatchEvent(submitEvent)
    await flushPromises()
    expect(submitEvent.defaultPrevented).toBe(true)

    expect(button(wrapper, '取消').attributes('disabled')).toBeDefined()
    expect(button(wrapper, '确定').attributes('disabled')).toBeDefined()
    expect(dialogComp.props('showClose')).toBe(false)
    expect(dialogComp.props('closeOnPressEscape')).toBe(false)
    expect(dialog.find('.el-dialog__headerbtn').exists()).toBe(false)

    // 提交在途期间重复确认、点击取消、按 Esc 和直接触发 beforeClose 均不关闭弹窗或重发请求
    await click(wrapper, '确定')
    await click(wrapper, '取消')
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    const done = vi.fn()
    dialogComp.props('beforeClose')?.(done)
    await flushPromises()
    expect(done).not.toHaveBeenCalled()
    expect(dialog.isVisible()).toBe(true)
    expect(allWriteCalls(adapter, '/path/create')).toHaveLength(1)

    pending.resolve(envelope({ id: 'new-dir', name: '新建目录', path: '/source/新建目录' }))
    await flushPromises()
    expect(ElMessage.success).toHaveBeenCalledWith('创建文件夹成功')
    expect(dialog.isVisible()).toBe(false)
    expect(readReply).toHaveBeenLastCalledWith(
      expect.stringContaining('/path/files'),
      expect.objectContaining({ refresh: 1 }),
    )
  })

  it('移动提交在途期间向目录选择器透传 submitting，禁用内部取消、新建、刷新与排序', async () => {
    const pending = createDeferred<unknown>()
    const { wrapper, writeReply, readReply } = await mountPage('115', '123', true)
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    await click(wrapper, '移动')

    const dialogComp = wrapper
      .findAllComponents(ElDialog)
      .find((item) => item.props('title') === '批量移动')!
    const dialog = dialogComp.get('.el-dialog')
    await dialog.get('[role="treeitem"]').trigger('click')
    await flushPromises()

    const listCallsBeforeSubmit = readReply.mock.calls.filter(([url]) =>
      url.endsWith('/path/list'),
    ).length
    writeReply.mockReturnValueOnce(pending.promise)
    await click(wrapper, '选择')

    const dialogButton = (label: string) =>
      dialog.findAll('button').find((item) => item.text().trim() === label)!
    expect(dialogButton('取消').attributes('disabled')).toBeDefined()
    expect(dialogButton('新建文件夹').attributes('disabled')).toBeDefined()
    expect(dialogButton('选择').attributes('disabled')).toBeDefined()
    expect(dialog.get('[aria-label="刷新目录"]').attributes('disabled')).toBeDefined()
    expect(dialogComp.findComponent(BrowseSortControl).props('disabled')).toBe(true)

    // 点击被禁用的目录选择器内部取消不应触发 resetState 并发出无谓 /path/list 请求
    await dialogButton('取消').trigger('click')
    await flushPromises()
    expect(dialog.isVisible()).toBe(true)
    expect(readReply.mock.calls.filter(([url]) => url.endsWith('/path/list'))).toHaveLength(
      listCallsBeforeSubmit,
    )

    pending.resolve(envelope({ status: 'completed', task_ids: [] }))
    await flushPromises()
    expect(ElMessage.success).toHaveBeenCalledWith('移动成功')
    expect(dialog.isVisible()).toBe(false)
  })

  it('行内操作按钮为中性默认样式，品牌蓝仅留给新建文件夹', async () => {
    const { wrapper } = await mountPage()
    const triggers = wrapper.findAll('.file-operation-trigger')
    expect(triggers).toHaveLength(2)
    for (const trigger of triggers) {
      expect(trigger.classes()).not.toContain('el-button--primary')
    }
    expect(button(wrapper, '新建文件夹').classes()).toContain('el-button--primary')
  })

  it.each([1200, 600])('宽度 %s 下单击文件夹名称可直接进入目录', async (width) => {
    await resize(width)
    const folder = { ...file, id: 'dir-1', name: 'Movies', is_directory: true }
    const { wrapper, readReply } = await mountPage('115', '', false, {
      ...filesPage,
      list: [folder, secondFile],
      total: 2,
    })
    readReply.mockResolvedValueOnce(envelope({ ...filesPage, list: [], total: 0 }))

    const dirLink = wrapper.get('button.file-directory-link')
    expect(dirLink.text().trim()).toBe('Movies')
    await dirLink.trigger('click')
    await flushPromises()

    expect(readReply).toHaveBeenLastCalledWith(
      expect.stringContaining('/path/files'),
      expect.objectContaining({ path: 'dir-1', page: 1 }),
    )
    expect(wrapper.get('.file-manager-breadcrumb-btn[aria-current="page"]').text().trim()).toBe(
      'Movies',
    )
  })

  it('面包屑末尾当前目录标记 aria-current="page" 且点击不重复刷新', async () => {
    const { wrapper, readReply } = await mountPage('115', 'parent-1')
    const currentBtn = wrapper.get('.file-manager-breadcrumb-btn[aria-current="page"]')
    expect(currentBtn.text().trim()).toBe('source')

    const readsBefore = readReply.mock.calls.filter(([url]) => url.endsWith('/path/files')).length
    await currentBtn.trigger('click')
    await flushPromises()
    expect(readReply.mock.calls.filter(([url]) => url.endsWith('/path/files'))).toHaveLength(
      readsBefore,
    )

    // 点击父级根目录仍正常导航并刷新
    await wrapper.findAll('.file-manager-breadcrumb-btn')[0]!.trigger('click')
    await flushPromises()
    expect(readReply.mock.calls.filter(([url]) => url.endsWith('/path/files'))).toHaveLength(
      readsBefore + 1,
    )
    expect(wrapper.get('.file-manager-breadcrumb-btn[aria-current="page"]').text().trim()).toBe(
      '根目录',
    )
  })

  it('移动端表格支持整行轻点展开并忽略按钮与文字拖选', async () => {
    await resize(600)
    const { wrapper } = await mountPage()
    const rows = wrapper.findAll('.el-table__row')
    expect(rows).toHaveLength(2)
    expect(wrapper.find('.file-manager-mobile-detail').exists()).toBe(false)

    // 文字选中时点击行不展开
    vi.spyOn(window, 'getSelection').mockReturnValueOnce({
      toString: () => 'movie.mkv',
    } as Selection)
    await rows[0]!.trigger('click')
    await flushPromises()
    expect(wrapper.find('.file-manager-mobile-detail').exists()).toBe(false)

    // 普通轻点整行展开详情卡
    await rows[0]!.trigger('click')
    await flushPromises()
    expect(wrapper.find('.file-manager-mobile-detail').exists()).toBe(true)

    // 再次轻点收起
    await rows[0]!.trigger('click')
    await flushPromises()
    expect(wrapper.find('.file-manager-mobile-detail').exists()).toBe(false)
  })

  it('桌面表格右键复用同一单例操作菜单，顶部展示文件名并阻止默认右键菜单', async () => {
    const flushDropdownTimer = async () => {
      await flushPromises()
      await new Promise((resolve) => setTimeout(resolve, 0))
      await flushPromises()
    }
    const { wrapper } = await mountPage('115', '', true)
    expect(wrapper.findAllComponents(ElDropdown)).toHaveLength(1)

    const rows = wrapper.findAll('.el-table__row')
    const event = new MouseEvent('contextmenu', {
      bubbles: true,
      cancelable: true,
      clientX: 160,
      clientY: 220,
    })
    rows[1]!.element.dispatchEvent(event)
    await flushDropdownTimer()

    expect(event.defaultPrevented).toBe(true)
    expect(wrapper.findAllComponents(ElDropdown)).toHaveLength(1)
    const header = new DOMWrapper(document.body).find('.file-operation-menu-name')
    expect(header.exists()).toBe(true)
    expect(header.text().trim()).toBe('backup.mkv')

    const deleteItem = new DOMWrapper(document.body)
      .findAll('.el-dropdown-menu__item')
      .find((item) => item.text().trim() === '删除')!
    expect(deleteItem).toBeDefined()
    await deleteItem.trigger('pointerdown')
    await deleteItem.trigger('click')
    await flushDropdownTimer()
    expect(ElMessageBox.confirm).toHaveBeenCalledWith(
      '确认删除“backup.mkv”吗？',
      '确认删除',
      expect.any(Object),
    )
  })

  it('打开行内操作菜单时高亮目标行并旋转触发箭头，关闭后复位', async () => {
    const flushDropdownTimer = async () => {
      await new Promise((resolve) => setTimeout(resolve, 0))
      await flushPromises()
    }
    const { wrapper } = await mountPage('115', '', true)
    const triggers = wrapper.findAll('.file-operation-trigger')
    const rows = wrapper.findAll('.el-table__row')

    await triggers[0]!.trigger('pointerdown')
    await triggers[0]!.trigger('click')
    await flushDropdownTimer()
    expect(triggers[0]!.classes()).toContain('is-menu-open')
    expect(triggers[1]!.classes()).not.toContain('is-menu-open')
    expect(rows[0]!.classes()).toContain('file-row-menu-active')
    expect(rows[1]!.classes()).not.toContain('file-row-menu-active')

    await triggers[1]!.trigger('pointerdown')
    await triggers[1]!.trigger('click')
    await flushDropdownTimer()
    expect(triggers[0]!.classes()).not.toContain('is-menu-open')
    expect(triggers[1]!.classes()).toContain('is-menu-open')
    expect(rows[0]!.classes()).not.toContain('file-row-menu-active')
    expect(rows[1]!.classes()).toContain('file-row-menu-active')

    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushDropdownTimer()
    expect(triggers[1]!.classes()).not.toContain('is-menu-open')
    expect(rows[1]!.classes()).not.toContain('file-row-menu-active')
  })

  it('无弹窗和菜单打开时按 Escape 退出批量模式，菜单或弹窗打开时优先保留批量模式', async () => {
    const flushDropdownTimer = async () => {
      await new Promise((resolve) => setTimeout(resolve, 0))
      await flushPromises()
    }
    const { wrapper } = await mountPage('115', '', true)
    await toggleBatchMode(wrapper)
    await selectRow(wrapper, 0)
    expect(wrapper.find('.file-manager-batch-bar').exists()).toBe(true)

    // 打开行菜单后按 Escape：只关菜单，不退出批量模式
    const trigger = wrapper.findAll('.file-operation-trigger')[0]!
    await trigger.trigger('pointerdown')
    await trigger.trigger('click')
    await flushDropdownTimer()
    expect(trigger.classes()).toContain('is-menu-open')

    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushDropdownTimer()
    expect(trigger.classes()).not.toContain('is-menu-open')
    expect(wrapper.find('.file-manager-batch-bar').exists()).toBe(true)

    // 打开新建目录弹窗后按 Escape：只关闭弹窗，不连带退出批量模式
    await click(wrapper, '新建文件夹')
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()
    expect(wrapper.find('.file-manager-batch-bar').exists()).toBe(true)

    // 弹窗已关闭后再次按 Escape：退出批量模式并清空选择
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()
    expect(wrapper.find('.file-manager-batch-bar').exists()).toBe(false)
    expect(wrapper.get('.el-table').classes()).toContain('batch-selection-hidden')
  })

  it('目录切换慢请求期间延迟展示顶部进度条并降暗旧行，且立即阻断旧行交互', async () => {
    const folder = { ...file, id: 'dir-1', name: 'Movies', is_directory: true }
    const { wrapper, readReply } = await mountPage('115', '', false, {
      ...filesPage,
      list: [folder, secondFile],
      total: 2,
    })

    const pendingDir = createDeferred<unknown>()
    readReply.mockReturnValueOnce(pendingDir.promise)

    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] })
    try {
      await wrapper.get('button.file-directory-link').trigger('click')
      await flushPromises()

      // 旧行仍在场但 200ms 延迟前不显示进度条，且点击旧行目录被立即拦截
      expect(wrapper.find('.qms-refresh-bar').exists()).toBe(false)
      expect(wrapper.get('.el-table').classes()).not.toContain('qms-refresh-dimmed')
      const readsBeforeStaleClick = readReply.mock.calls.length
      await wrapper.get('button.file-directory-link').trigger('click')
      await flushPromises()
      expect(readReply).toHaveBeenCalledTimes(readsBeforeStaleClick)

      // 超过 200ms 后显示顶部进度条并降暗旧行
      await vi.advanceTimersByTimeAsync(220)
      await flushPromises()
      expect(wrapper.find('.qms-refresh-bar').exists()).toBe(true)
      expect(wrapper.get('.el-table').classes()).toContain('qms-refresh-dimmed')

      pendingDir.resolve(envelope({ ...filesPage, list: [secondFile], total: 1 }))
      await flushPromises()
      await vi.advanceTimersByTimeAsync(320)
      await flushPromises()
      expect(wrapper.find('.qms-refresh-bar').exists()).toBe(false)
      expect(wrapper.get('.el-table').classes()).not.toContain('qms-refresh-dimmed')
    } finally {
      vi.useRealTimers()
    }
  })

  it('移动端切换账号时将当前选中账号项滚动至可视区域内', async () => {
    await resize(390)
    const scrollIntoView = vi.fn()
    const { wrapper } = await mountPage()
    const accountBtn = wrapper.get('.account-item').element as HTMLElement
    accountBtn.scrollIntoView = scrollIntoView

    await wrapper.get('.account-item').trigger('click')
    await flushPromises()
    // 切换设备宽度触发重新对齐验证
    await resize(1200)
    await resize(390)

    expect(scrollIntoView).toHaveBeenCalledWith({ inline: 'nearest', block: 'nearest' })
  })
})
