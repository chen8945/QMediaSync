// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia } from 'pinia'
import { browseSortOptions } from '../support/browseSort'

import DirectorySelector from '@/components/files/DirectorySelector.vue'
import BrowseSortControl from '@/components/files/BrowseSortControl.vue'
import { ElButton, ElDialog, ElMessage } from 'element-plus'
import { httpKey } from '@/http/client'
import { HttpResponseError } from '@/http/errors'

const emptyDirectory = {
  id: 'empty',
  name: '空目录',
  path: '/empty',
}

const createDeferred = <T>() => {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((resolvePromise) => {
    resolve = resolvePromise
  })
  return { promise, resolve }
}

const mountSelector = (
  get = vi.fn(),
  additionalProps: Record<string, unknown> = {},
  post = vi.fn(),
  platformGet = vi.fn().mockResolvedValue({ data: { status: 200, data: false }, status: 200 }),
) =>
  mount(DirectorySelector, {
    props: {
      sourceType: 'local',
      accountId: 0,
      ...additionalProps,
    },
    global: {
      plugins: [createPinia()],
      provide: {
        [httpKey]: {
          get: (url: string, config: { params: Record<string, unknown> }) => {
            if (url.endsWith('/path/is-fn-os')) return platformGet()
            if (url.endsWith('/path/sort-options')) {
              return Promise.resolve({
                data: {
                  status: 200,
                  data: browseSortOptions(String(config.params.source_type), 'directories'),
                },
                status: 200,
              })
            }
            return get(url, config)
          },
          post,
        },
      },
    },
  })

enableAutoUnmount(afterEach)
beforeEach(() => {
  localStorage.clear()
})
afterEach(() => {
  vi.restoreAllMocks()
})

describe('DirectorySelector', () => {
  it('选择特殊根时透传已有组件和本地路径，不补查目录详情', async () => {
    const literal = {
      id: 'root',
      name: 'Movies/A',
      path: 'Media/Movies/A',
      root_path_parts: [
        { file_id: 'parent', file_name: 'Media' },
        { file_id: 'root', file_name: 'Movies/A' },
      ],
      local_relative_path: 'Media/Movies／A',
    }
    const get = vi
      .fn()
      .mockResolvedValueOnce({ data: { status: 200, data: [literal] }, status: 200 })
      .mockResolvedValue({ data: { status: 200, data: [] }, status: 200 })
    const wrapper = mountSelector(get, { sourceType: '115', accountId: 1 })
    await flushPromises()
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual(literal)
    expect(get).toHaveBeenCalledTimes(2)
    expect(get.mock.calls.every(([url]) => url.endsWith('/path/list'))).toBe(true)
  })

  it('原生 fnOS 本地目录显示授权说明，刷新仍重新读取目录', async () => {
    const get = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: [emptyDirectory] }, status: 200 })
    const platformGet = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: true }, status: 200 })
    const wrapper = mountSelector(get, {}, vi.fn(), platformGet)
    await flushPromises()

    expect(wrapper.get('[role="alert"]').text()).toContain('请到 fnOS 应用设置检查目录授权')
    expect(wrapper.get('[role="tree"]').text()).toContain('空目录')
    await wrapper.get('[aria-label="刷新目录"]').trigger('click')
    await flushPromises()

    expect(get).toHaveBeenCalledTimes(2)
    expect(get).toHaveBeenLastCalledWith(
      expect.any(String),
      expect.objectContaining({ params: expect.objectContaining({ refresh: 1 }) }),
    )
    expect(platformGet).toHaveBeenCalledOnce()
  })

  it('非原生 fnOS 不显示授权说明', async () => {
    const get = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: [emptyDirectory] }, status: 200 })
    const wrapper = mountSelector(get)
    await flushPromises()

    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.get('[role="tree"]').text()).toContain('空目录')
  })

  it('网盘目录不请求 fnOS 环境，也不显示本地授权说明', async () => {
    const get = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: [emptyDirectory] }, status: 200 })
    const platformGet = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: true }, status: 200 })
    const wrapper = mountSelector(get, { sourceType: '115', accountId: 1 }, vi.fn(), platformGet)
    await flushPromises()

    expect(platformGet).not.toHaveBeenCalled()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.get('[role="tree"]').text()).toContain('空目录')
  })

  it('环境识别失败不阻断目录加载，也不增加错误提示', async () => {
    const error = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    const get = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: [emptyDirectory] }, status: 200 })
    const platformGet = vi.fn().mockRejectedValue(new Error('环境识别失败'))
    const wrapper = mountSelector(get, {}, vi.fn(), platformGet)
    await flushPromises()

    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.get('[role="tree"]').text()).toContain('空目录')
    expect(error).not.toHaveBeenCalled()
    await wrapper.get('[aria-label="刷新目录"]').trigger('click')
    await flushPromises()
    expect(get).toHaveBeenCalledTimes(2)
  })

  it('环境识别失败时仍显示目录请求的原始业务错误', async () => {
    const error = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const get = vi.fn().mockRejectedValue(
      new HttpResponseError({
        status: 500,
        data: {
          status: 500,
          message: '无权读取这个目录',
          data: null,
          instance: '/request-errors/ComponentTestFailure0001',
          error_code: 'TEST_REQUEST_FAILED',
        },
      }),
    )
    const platformGet = vi.fn().mockRejectedValue(new Error('环境识别失败'))
    const wrapper = mountSelector(get, {}, vi.fn(), platformGet)
    await flushPromises()

    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(error).toHaveBeenCalledExactlyOnceWith('无权读取这个目录')
  })

  it('切换来源后旧环境识别不能回写，再切回本地只接受当前结果', async () => {
    const oldPlatform = createDeferred<{
      status: number
      data: { status: number; data: boolean }
    }>()
    const newPlatform = createDeferred<{
      status: number
      data: { status: number; data: boolean }
    }>()
    const platformGet = vi
      .fn()
      .mockReturnValueOnce(oldPlatform.promise)
      .mockReturnValueOnce(newPlatform.promise)
    const get = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: [emptyDirectory] }, status: 200 })
    const wrapper = mountSelector(get, {}, vi.fn(), platformGet)
    await flushPromises()
    await wrapper.setProps({ sourceType: '115', accountId: 1 })
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)

    await wrapper.setProps({ sourceType: 'local', accountId: 0 })
    newPlatform.resolve({ data: { status: 200, data: false }, status: 200 })
    await flushPromises()
    oldPlatform.resolve({ data: { status: 200, data: true }, status: 200 })
    await flushPromises()

    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.get('[role="tree"]').text()).toContain('空目录')
  })

  it('有根目录 ID 时从该目录加载初始和刷新列表', async () => {
    const get = vi.fn().mockResolvedValue({ data: { status: 200, data: [] }, status: 200 })
    const wrapper = mountSelector(get, {
      rootId: 'source-root',
      rootPath: '/source',
    })

    await flushPromises()

    expect(get).toHaveBeenLastCalledWith(
      expect.any(String),
      expect.objectContaining({
        params: expect.objectContaining({
          parent_id: 'source-root',
          parent_path: '/source',
        }),
      }),
    )

    await wrapper.get('[aria-label="刷新目录"]').trigger('click')
    await flushPromises()

    expect(get).toHaveBeenLastCalledWith(
      expect.any(String),
      expect.objectContaining({
        params: expect.objectContaining({
          parent_id: 'source-root',
          parent_path: '/source',
        }),
      }),
    )
  })

  it('目录上下文变化后忽略较晚返回的旧根目录请求', async () => {
    const oldRootRequest = createDeferred<{
      status: number
      data: { status: number; data: (typeof emptyDirectory)[] }
    }>()
    const restrictedRootDirectory = {
      id: 'restricted',
      name: '受限目录',
      path: '/source/restricted',
    }
    const restrictedRootRequest = createDeferred<{
      status: number
      data: { status: number; data: (typeof restrictedRootDirectory)[] }
    }>()
    const get = vi.fn((_url: string, { params }: { params: { parent_id: string } }) =>
      params.parent_id === 'source-root' ? restrictedRootRequest.promise : oldRootRequest.promise,
    )
    const wrapper = mountSelector(get)

    await flushPromises()
    await wrapper.setProps({ rootId: 'source-root', rootPath: '/source' })
    await flushPromises()

    restrictedRootRequest.resolve({
      data: { status: 200, data: [restrictedRootDirectory] },
      status: 200,
    })
    await flushPromises()
    oldRootRequest.resolve({ data: { status: 200, data: [emptyDirectory] }, status: 200 })
    await flushPromises()

    expect(wrapper.text()).toContain('受限目录')
    expect(wrapper.text()).not.toContain('空目录')
  })

  it('空目录首次加载后不再重复请求子目录', async () => {
    const get = vi
      .fn()
      .mockResolvedValueOnce({ data: { status: 200, data: [emptyDirectory] }, status: 200 })
      .mockResolvedValue({ data: { status: 200, data: [] }, status: 200 })
    const wrapper = mountSelector(get)

    await flushPromises()

    const treeItem = wrapper.get('[role="treeitem"]')
    await treeItem.trigger('click')
    await flushPromises()

    expect(treeItem.attributes('aria-expanded')).toBeUndefined()

    await treeItem.trigger('click')
    await treeItem.trigger('click')
    await flushPromises()

    expect(get).toHaveBeenCalledTimes(2)
  })

  it('展示刷新入口，并在未选择父目录时禁用新建文件夹', async () => {
    const get = vi.fn().mockResolvedValue({ data: { status: 200, data: [] }, status: 200 })
    const wrapper = mountSelector(get)

    await flushPromises()

    expect(wrapper.find('[aria-label="刷新目录"]').exists()).toBe(true)
    const createButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('新建文件夹'))
    expect(createButton?.attributes('disabled')).toBeDefined()
  })

  it('空的受限根目录允许新建第一个文件夹', async () => {
    const get = vi.fn().mockResolvedValue({ data: { status: 200, data: [] }, status: 200 })
    const wrapper = mountSelector(get, {
      rootId: 'source-root',
      rootPath: '/source',
    })

    await flushPromises()

    const createButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('新建文件夹'))
    expect(createButton?.attributes('disabled')).toBeUndefined()
    expect(wrapper.get('[role="tree"]').find('[role="treeitem"]').exists()).toBe(false)
  })

  it('仅通过面包屑反馈选择位置，并保持简短的新建文案', async () => {
    const get = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: [emptyDirectory] }, status: 200 })
    const wrapper = mountSelector(get)

    await flushPromises()
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="selected-directory-path"]').exists()).toBe(false)
    const createButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('新建文件夹'))
    expect(createButton?.text()).toBe('新建文件夹')
  })

  it('将加载反馈固定在目录滚动区域之外', async () => {
    const get = vi.fn().mockResolvedValue({ data: { status: 200, data: [] }, status: 200 })
    const wrapper = mountSelector(get)

    await flushPromises()

    const loadingContainer = wrapper.find('[data-testid="directory-loading-container"]')
    expect(loadingContainer.exists()).toBe(true)
    expect(loadingContainer.find('[role="tree"]').exists()).toBe(true)
  })

  it('刷新后保留仍存在的选择，并在子目录消失时回退到父目录', async () => {
    const parent = { id: 'parent', name: '父目录', path: '/parent' }
    const child = { id: 'child', name: '子目录', path: '/parent/child' }
    let refreshed = false
    const get = vi.fn((_url: string, { params }: { params: { parent_id: string } }) => {
      if (params.parent_id === '')
        return Promise.resolve({ data: { status: 200, data: [parent] }, status: 200 })
      if (params.parent_id === 'parent') {
        return Promise.resolve({
          data: { status: 200, data: refreshed ? [] : [child] },
          status: 200,
        })
      }
      return Promise.resolve({ data: { status: 200, data: [] }, status: 200 })
    })
    const wrapper = mountSelector(get)

    await flushPromises()
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    await wrapper.findAll('[role="treeitem"]')[1].trigger('click')
    await flushPromises()

    expect(wrapper.get('.directory-breadcrumb').text()).toContain('子目录')

    await wrapper.get('[aria-label="刷新目录"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('.directory-breadcrumb').text()).toContain('子目录')

    refreshed = true
    await wrapper.get('[aria-label="刷新目录"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('.directory-breadcrumb').text()).toContain('父目录')
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toMatchObject(parent)
  })

  it('顶层选中目录在刷新后缺失时清空临时选择', async () => {
    const rootDirectory = { id: 'root-directory', name: '根目录下的目录', path: '/root-directory' }
    let removed = false
    const get = vi.fn(() =>
      Promise.resolve({ data: { status: 200, data: removed ? [] : [rootDirectory] }, status: 200 }),
    )
    const wrapper = mountSelector(get)

    await flushPromises()
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()

    removed = true
    await wrapper.get('[aria-label="刷新目录"]').trigger('click')
    await flushPromises()

    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([null])
  })

  it('刷新已选中目录时重载其直接子目录', async () => {
    const parent = { id: 'parent', name: '父目录', path: '/parent' }
    const initialChild = { id: 'initial-child', name: '旧子目录', path: '/parent/old' }
    const refreshedChild = { id: 'refreshed-child', name: '新子目录', path: '/parent/new' }
    let refreshed = false
    const get = vi.fn((_url: string, { params }: { params: { parent_id: string } }) => {
      if (params.parent_id === '')
        return Promise.resolve({ data: { status: 200, data: [parent] }, status: 200 })
      return Promise.resolve({
        data: { status: 200, data: refreshed ? [refreshedChild] : [initialChild] },
        status: 200,
      })
    })
    const wrapper = mountSelector(get)

    await flushPromises()
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()

    refreshed = true
    await wrapper.get('[aria-label="刷新目录"]').trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('新子目录')
    expect(wrapper.text()).not.toContain('旧子目录')
  })

  it('点击面包屑目录时只切换临时选择并展开该目录', async () => {
    const parent = { id: 'parent', name: '父目录', path: '/parent' }
    const child = { id: 'child', name: '子目录', path: '/parent/child' }
    const get = vi.fn((_url: string, { params }: { params: { parent_id: string } }) => {
      if (params.parent_id === '')
        return Promise.resolve({ data: { status: 200, data: [parent] }, status: 200 })
      return Promise.resolve({ data: { status: 200, data: [child] }, status: 200 })
    })
    const wrapper = mountSelector(get)

    await flushPromises()
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    await wrapper.findAll('[role="treeitem"]')[1].trigger('click')
    await flushPromises()

    await wrapper.get('[data-testid="directory-breadcrumb-parent"]').trigger('click')

    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toMatchObject(parent)
    expect(wrapper.emitted('select')).toBeUndefined()
  })

  it('目录加载失败时提供行内重试', async () => {
    const get = vi
      .fn()
      .mockResolvedValueOnce({ data: { status: 200, data: [emptyDirectory] }, status: 200 })
      .mockResolvedValueOnce({
        data: {
          status: 500,
          message: '上游异常',
          data: [],
          instance: '/request-errors/ComponentTestFailure0001',
          error_code: 'TEST_REQUEST_FAILED',
        },
        status: 500,
      })
      .mockResolvedValueOnce({ data: { status: 200, data: [] }, status: 200 })
    const wrapper = mountSelector(get)

    await flushPromises()
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[aria-label="重试加载目录"]').exists()).toBe(true)

    await wrapper.get('[aria-label="重试加载目录"]').trigger('click')
    await flushPromises()

    expect(get).toHaveBeenCalledTimes(3)
    expect(wrapper.find('[aria-label="重试加载目录"]').exists()).toBe(false)
  })

  it('刷新目录期间不允许确认仍在校验的选择', async () => {
    const selectedDirectory = { id: 'selected', name: '待校验目录', path: '/selected' }
    const pendingRefresh = createDeferred<{
      status: number
      data: { status: number; data: (typeof selectedDirectory)[] }
    }>()
    let rootRequestCount = 0
    const get = vi.fn((_url: string, { params }: { params: { parent_id: string } }) => {
      if (params.parent_id !== '') {
        return Promise.resolve({ data: { status: 200, data: [] }, status: 200 })
      }

      rootRequestCount += 1
      return rootRequestCount === 1
        ? Promise.resolve({ data: { status: 200, data: [selectedDirectory] }, status: 200 })
        : pendingRefresh.promise
    })
    const wrapper = mountSelector(get)

    await flushPromises()
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    await wrapper.get('[aria-label="刷新目录"]').trigger('click')
    await flushPromises()

    const selectButton = wrapper.findAll('button').find((button) => button.text().trim() === '选择')
    expect(selectButton?.attributes('disabled')).toBeDefined()

    await selectButton?.trigger('click')
    expect(wrapper.emitted('select')).toBeUndefined()

    pendingRefresh.resolve({ data: { status: 200, data: [] }, status: 200 })
    await flushPromises()
  })

  it('刷新受限根目录期间不允许新建文件夹', async () => {
    const pendingRefresh = createDeferred<{ status: number; data: { status: number; data: [] } }>()
    let rootRequestCount = 0
    const get = vi.fn(() => {
      rootRequestCount += 1
      return rootRequestCount === 1
        ? Promise.resolve({ data: { status: 200, data: [] }, status: 200 })
        : pendingRefresh.promise
    })
    const wrapper = mountSelector(get, { rootId: 'source-root', rootPath: '/source' })

    await flushPromises()
    await wrapper.get('[aria-label="刷新目录"]').trigger('click')
    await flushPromises()

    const createButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('新建文件夹'))
    expect(createButton?.attributes('disabled')).toBeDefined()

    pendingRefresh.resolve({ data: { status: 200, data: [] }, status: 200 })
    await flushPromises()
  })

  it('刷新开始后禁止确认已打开的新建文件夹弹窗', async () => {
    const pendingRefresh = createDeferred<{ status: number; data: { status: number; data: [] } }>()
    let rootRequestCount = 0
    const get = vi.fn(() => {
      rootRequestCount += 1
      return rootRequestCount === 1
        ? Promise.resolve({ data: { status: 200, data: [] }, status: 200 })
        : pendingRefresh.promise
    })
    const post = vi.fn()
    const wrapper = mountSelector(get, { rootId: 'source-root', rootPath: '/source' }, post)

    await flushPromises()
    const createButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('新建文件夹'))
    await createButton?.trigger('click')
    await flushPromises()

    const createDialog = Array.from(document.body.querySelectorAll<HTMLElement>('.el-dialog')).at(
      -1,
    )
    const confirmButton = Array.from(createDialog?.querySelectorAll('button') || []).find(
      (button) => button.textContent?.includes('创建'),
    )
    expect(confirmButton).toBeDefined()

    await wrapper.get('[aria-label="刷新目录"]').trigger('click')
    await flushPromises()

    expect(confirmButton?.disabled).toBe(true)
    confirmButton?.click()
    expect(post).not.toHaveBeenCalled()

    pendingRefresh.resolve({ data: { status: 200, data: [] }, status: 200 })
    await flushPromises()
  })

  it('新建文件夹请求进行期间不允许启动刷新', async () => {
    const pendingCreate = createDeferred<{
      status: number
      data: { status: number; data: typeof emptyDirectory }
    }>()
    const get = vi.fn().mockResolvedValue({ data: { status: 200, data: [] }, status: 200 })
    const post = vi.fn().mockReturnValue(pendingCreate.promise)
    const wrapper = mountSelector(get, { rootId: 'source-root', rootPath: '/source' }, post)

    await flushPromises()
    const createButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('新建文件夹'))
    await createButton?.trigger('click')
    await flushPromises()

    const createDialog = Array.from(document.body.querySelectorAll<HTMLElement>('.el-dialog')).at(
      -1,
    )
    const createInput = createDialog?.querySelector<HTMLInputElement>('.el-input__inner')
    const confirmButton = Array.from(createDialog?.querySelectorAll('button') || []).find(
      (button) => button.textContent?.includes('创建'),
    )
    expect(createInput).not.toBeNull()
    expect(confirmButton).toBeDefined()

    createInput!.value = '新建目录'
    createInput!.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    confirmButton!.click()

    const refreshButton = wrapper.get('[aria-label="刷新目录"]')
    const refreshButtonElement = refreshButton.element as HTMLButtonElement
    refreshButtonElement.click()
    expect(get).toHaveBeenCalledTimes(1)

    await flushPromises()
    expect(refreshButton.attributes('disabled')).toBeDefined()

    pendingCreate.resolve({ data: { status: 200, data: emptyDirectory }, status: 200 })
    await flushPromises()
  })

  it('新建文件夹后忽略父目录较晚返回的旧子目录列表', async () => {
    const parent = { id: 'parent', name: '父目录', path: '/parent' }
    const createdDirectory = { id: 'created', name: '新建目录', path: '/parent/created' }
    const pendingChildListing = createDeferred<{
      status: number
      data: { status: number; data: (typeof createdDirectory)[] }
    }>()
    const get = vi.fn(
      (_url: string, { params }: { params: { parent_id: string; refresh?: number } }) => {
        if (params.parent_id === '') {
          return Promise.resolve({ data: { status: 200, data: [parent] }, status: 200 })
        }
        if (params.refresh)
          return Promise.resolve({ data: { status: 200, data: [createdDirectory] }, status: 200 })
        return pendingChildListing.promise
      },
    )
    const post = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: createdDirectory }, status: 200 })
    const wrapper = mountSelector(get, {}, post)

    await flushPromises()
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()

    const createButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('新建文件夹'))
    await createButton?.trigger('click')
    await flushPromises()

    const createDialog = Array.from(document.body.querySelectorAll<HTMLElement>('.el-dialog')).at(
      -1,
    )
    const createInput = createDialog?.querySelector<HTMLInputElement>('.el-input__inner')
    const confirmButton = Array.from(createDialog?.querySelectorAll('button') || []).find(
      (button) => button.textContent?.includes('创建'),
    )
    expect(createInput).not.toBeNull()
    expect(confirmButton).toBeDefined()

    createInput!.value = '新建目录'
    createInput!.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    confirmButton!.click()
    await flushPromises()
    await flushPromises()

    expect(post).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('新建目录')

    pendingChildListing.resolve({ data: { status: 200, data: [] }, status: 200 })
    await flushPromises()

    expect(wrapper.text()).toContain('新建目录')
  })
  it('远程目录保留上游顺序，切换排序保留当前选择并丢弃旧子节点', async () => {
    const parent = { id: 'parent', name: '父目录', path: '/parent' }
    const child = { id: 'child', name: '子目录', path: '/parent/child' }
    const sibling = { id: 'sibling', name: '另一个目录', path: '/sibling' }
    const get = vi.fn(
      (_url: string, { params }: { params: { parent_id: string; sort_by: string } }) =>
        Promise.resolve({
          data: {
            status: 200,
            data:
              params.parent_id === ''
                ? params.sort_by === 'time'
                  ? [sibling, parent]
                  : [parent, sibling]
                : params.parent_id === 'parent'
                  ? [child]
                  : [],
          },
          status: 200,
        }),
    )
    const wrapper = mountSelector(get, { sourceType: '115', accountId: 1 })
    await flushPromises()
    await wrapper.findAll('[role="treeitem"]')[0]!.trigger('click')
    await flushPromises()
    await wrapper.findAll('[role="treeitem"]')[1]!.trigger('click')
    await flushPromises()
    wrapper
      .findComponent(BrowseSortControl)
      .vm.$emit('change', { sort_by: 'time', sort_order: 'desc' })
    await flushPromises()
    expect(
      wrapper
        .findAll('.tree-container > div > .tree-node > .node-content .node-label')
        .map((item) => item.text()),
    ).toEqual(['另一个目录', '父目录'])
    expect(wrapper.find('[data-testid="directory-breadcrumb-child"]').exists()).toBe(true)
    expect(wrapper.emitted('select')).toBeUndefined()
    expect(get.mock.calls.at(-1)?.[1].params).toMatchObject({
      sort_by: 'time',
      sort_order: 'desc',
      parent_id: 'child',
    })
  })

  it('排序失败回滚控件并保留旧目录，旧排序请求不能覆盖最新结果', async () => {
    const delayed = createDeferred<{
      status: number
      data: { status: number; data: (typeof emptyDirectory)[] }
    }>()
    const get = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: [emptyDirectory] }, status: 200 })
    const wrapper = mountSelector(get, { sourceType: '115', accountId: 1 })
    await flushPromises()
    const control = wrapper.findComponent(BrowseSortControl)
    get.mockReturnValueOnce(delayed.promise)
    control.vm.$emit('change', { sort_by: 'time', sort_order: 'desc' })
    await flushPromises()
    control.vm.$emit('change', { sort_by: 'name', sort_order: 'desc' })
    await flushPromises()
    delayed.resolve({ data: { status: 200, data: [] }, status: 200 })
    await flushPromises()
    expect(wrapper.text()).toContain('空目录')
    expect(control.props('modelValue')).toEqual({ sort_by: 'name', sort_order: 'desc' })
    vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(console, 'error').mockImplementation(() => {})
    get.mockRejectedValueOnce(new Error('sort failed'))
    control.vm.$emit('change', { sort_by: 'time', sort_order: 'desc' })
    await flushPromises()
    expect(wrapper.text()).toContain('空目录')
    expect(control.props('modelValue')).toEqual({ sort_by: 'name', sort_order: 'desc' })
    expect(ElMessage.error).toHaveBeenCalledTimes(1)
  })

  it.each(['受限根目录', '已选子目录'])(
    '%s 新建成功后刷新失败不会误报为创建失败',
    async (location) => {
      const success = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
      const warning = vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
      const error = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
      vi.spyOn(console, 'error').mockImplementation(() => {})
      const parent = { id: 'source', name: '父目录', path: '/source' }
      const get = vi.fn().mockResolvedValue({ data: { status: 200, data: [] }, status: 200 })
      if (location === '已选子目录') {
        get.mockResolvedValueOnce({ data: { status: 200, data: [parent] }, status: 200 })
      }
      const post = vi.fn().mockResolvedValue({
        data: {
          status: 200,
          data: { id: 'new', name: '新目录', path: '/source/new' },
          message: '服务端目录反馈',
          ...(location === '受限根目录' ? { warnings: ['测试目录警告'] } : {}),
        },
        status: 200,
      })
      const wrapper = mountSelector(
        get,
        location === '受限根目录' ? { rootId: 'source', rootPath: '/source' } : {},
        post,
      )
      await flushPromises()
      if (location === '已选子目录') {
        await wrapper.get('[role="treeitem"]').trigger('click')
        await flushPromises()
      }
      await wrapper
        .findAll('button')
        .find((button) => button.text() === '新建文件夹')!
        .trigger('click')
      await flushPromises()
      const dialog = Array.from(document.body.querySelectorAll<HTMLElement>('.el-dialog')).at(-1)!
      const input = dialog.querySelector<HTMLInputElement>('input')!
      input.value = '新目录'
      input.dispatchEvent(new Event('input', { bubbles: true }))
      await flushPromises()
      get.mockRejectedValueOnce(new Error('refresh failed'))
      Array.from(dialog.querySelectorAll('button'))
        .find((button) => button.textContent?.includes('创建'))!
        .click()
      await flushPromises()
      await flushPromises()
      if (location === '受限根目录') {
        expect(warning).toHaveBeenCalledWith('服务端目录反馈；测试目录警告')
        expect(success).not.toHaveBeenCalled()
      } else expect(success).toHaveBeenCalledWith('服务端目录反馈')
      expect(error).toHaveBeenCalledWith(expect.stringContaining('文件夹已创建，但刷新目录失败'))
      expect(post).toHaveBeenCalledTimes(1)
      expect(get.mock.calls.at(-1)?.[1].params).toMatchObject({
        refresh: 1,
        sort_by: 'name',
        sort_order: 'asc',
      })
    },
  )

  it('新建文件夹空名提交只展示字段校验，不误弹创建文件夹失败', async () => {
    const error = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    const get = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: [emptyDirectory] }, status: 200 })
    const post = vi.fn()
    const wrapper = mountSelector(get, {}, post)

    await flushPromises()
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()

    await wrapper
      .findAll('button')
      .find((button) => button.text().includes('新建文件夹'))!
      .trigger('click')
    await flushPromises()

    const dialog = Array.from(document.body.querySelectorAll<HTMLElement>('.el-dialog')).at(-1)!
    Array.from(dialog.querySelectorAll('button'))
      .find((button) => button.textContent?.includes('创建'))!
      .click()
    await flushPromises()

    expect(post).not.toHaveBeenCalled()
    await vi.waitFor(() => expect(dialog.textContent).toContain('请输入文件夹名称'))
    expect(error).not.toHaveBeenCalled()
    expect(consoleError).not.toHaveBeenCalled()
  })

  it('新建文件夹空名校验失败后取消并重开弹窗会清除残留校验错误', async () => {
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    const get = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: [emptyDirectory] }, status: 200 })
    const post = vi.fn()
    const wrapper = mountSelector(get, {}, post)

    await flushPromises()
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()

    const createButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('新建文件夹'))!
    await createButton.trigger('click')
    await flushPromises()

    const dialogComponent = wrapper.findComponent(ElDialog)
    const dialog = Array.from(document.body.querySelectorAll<HTMLElement>('.el-dialog')).at(-1)!
    Array.from(dialog.querySelectorAll('button'))
      .find((button) => button.textContent?.includes('创建'))!
      .click()
    await flushPromises()

    expect(post).not.toHaveBeenCalled()
    await vi.waitFor(() =>
      expect(dialog.querySelector('.el-form-item__error')?.textContent).toContain(
        '请输入文件夹名称',
      ),
    )

    Array.from(dialog.querySelectorAll('button'))
      .find((button) => button.textContent?.trim() === '取消')!
      .click()
    await flushPromises()
    expect(dialogComponent.props('modelValue')).toBe(false)

    await createButton.trigger('click')
    await flushPromises()
    expect(dialogComponent.props('modelValue')).toBe(true)

    const reopenedDialog = Array.from(document.body.querySelectorAll<HTMLElement>('.el-dialog')).at(
      -1,
    )!
    expect(reopenedDialog.querySelector('.el-form-item.is-error')).toBeNull()
    expect(reopenedDialog.textContent).not.toContain('请输入文件夹名称')
    await vi.waitFor(() => expect(reopenedDialog.querySelector('.el-form-item__error')).toBeNull())
  })

  it('新建文件夹提交期间禁用取消并阻止关闭弹窗，表单回车走异步提交', async () => {
    const pendingCreate = createDeferred<{
      status: number
      data: { status: number; data: typeof emptyDirectory }
    }>()
    const get = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: [emptyDirectory] }, status: 200 })
    const post = vi.fn().mockReturnValue(pendingCreate.promise)
    const wrapper = mountSelector(get, {}, post)

    await flushPromises()
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()

    await wrapper
      .findAll('button')
      .find((button) => button.text().includes('新建文件夹'))!
      .trigger('click')
    await flushPromises()

    const dialog = Array.from(document.body.querySelectorAll<HTMLElement>('.el-dialog')).at(-1)!
    const form = dialog.querySelector('form')!
    const input = dialog.querySelector<HTMLInputElement>('.el-input__inner')!
    const cancelButton = Array.from(dialog.querySelectorAll('button')).find(
      (button) => button.textContent?.trim() === '取消',
    )!

    input.value = '提交中目录'
    input.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()

    const submitEvent = new Event('submit', { bubbles: true, cancelable: true })
    form.dispatchEvent(submitEvent)
    await flushPromises()

    expect(submitEvent.defaultPrevented).toBe(true)
    expect(post).toHaveBeenCalledTimes(1)
    expect(cancelButton.disabled).toBe(true)
    expect(dialog.querySelector('.el-dialog__headerbtn')).toBeNull()

    cancelButton.click()
    dialog.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await flushPromises()
    expect(dialog.style.display).not.toBe('none')

    pendingCreate.resolve({ data: { status: 200, data: emptyDirectory }, status: 200 })
    await flushPromises()
  })

  it('submitting 为 true 时锁定面包屑、树节点、重试与排序，阻止变更选择或重发目录请求', async () => {
    vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const parent = { id: 'parent', name: '父目录', path: '/parent' }
    const child = { id: 'child', name: '子目录', path: '/parent/child' }
    const broken = { id: 'broken', name: '异常目录', path: '/broken' }
    let brokenFail = true
    const get = vi.fn((_url: string, { params }: { params: { parent_id: string } }) => {
      if (params.parent_id === '') {
        return Promise.resolve({ data: { status: 200, data: [parent, broken] }, status: 200 })
      }
      if (params.parent_id === 'parent') {
        return Promise.resolve({ data: { status: 200, data: [child] }, status: 200 })
      }
      if (params.parent_id === 'broken' && brokenFail) {
        return Promise.reject(new Error('broken child'))
      }
      return Promise.resolve({ data: { status: 200, data: [] }, status: 200 })
    })
    const wrapper = mountSelector(get, { sourceType: '115', accountId: 1 })
    await flushPromises()

    // 触发 broken 加载失败以展示重试按钮，再选中 parent -> child 展示面包屑
    await wrapper.findAll('[role="treeitem"]')[1]!.trigger('click')
    await flushPromises()
    expect(wrapper.find('[aria-label="重试加载目录"]').exists()).toBe(true)

    await wrapper.findAll('[role="treeitem"]')[0]!.trigger('click')
    await flushPromises()
    await wrapper.findAll('[role="treeitem"]')[1]!.trigger('click')
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toMatchObject(child)

    const getCountBeforeSubmitting = get.mock.calls.length
    const emittedBeforeSubmitting = (wrapper.emitted('update:modelValue') || []).length

    await wrapper.setProps({ submitting: true })
    await flushPromises()

    const parentBreadcrumb = wrapper.get('[data-testid="directory-breadcrumb-parent"]')
    const retryButton = wrapper.get('[aria-label="重试加载目录"]')
    expect(parentBreadcrumb.attributes('disabled')).toBeDefined()
    expect(retryButton.attributes('disabled')).toBeDefined()
    expect(wrapper.findAll('[role="treeitem"]')[0]!.attributes('aria-disabled')).toBe('true')

    await parentBreadcrumb.trigger('click')
    await wrapper.findAll('[role="treeitem"]')[0]!.trigger('click')
    await wrapper.findAll('[role="treeitem"]')[0]!.trigger('keydown', { key: 'Enter' })
    await retryButton.trigger('click')
    wrapper
      .findComponent(BrowseSortControl)
      .vm.$emit('change', { sort_by: 'time', sort_order: 'desc' })
    await flushPromises()

    expect(get).toHaveBeenCalledTimes(getCountBeforeSubmitting)
    expect(wrapper.emitted('update:modelValue') || []).toHaveLength(emittedBeforeSubmitting)

    // 解除 submitting 后恢复交互
    brokenFail = false
    await wrapper.setProps({ submitting: false })
    await flushPromises()
    expect(parentBreadcrumb.attributes('disabled')).toBeUndefined()
    expect(retryButton.attributes('disabled')).toBeUndefined()

    await parentBreadcrumb.trigger('click')
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toMatchObject(parent)
    await retryButton.trigger('click')
    await flushPromises()
    expect(get).toHaveBeenCalledTimes(getCountBeforeSubmitting + 1)
  })

  it('新建文件夹后目录刷新期间禁用新建按钮并阻止重开锁定弹窗，刷新完成后恢复', async () => {
    vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    const createdDirectory = { id: 'created', name: '新建目录', path: '/source/created' }
    const pendingRefresh = createDeferred<{
      status: number
      data: { status: number; data: (typeof createdDirectory)[] }
    }>()
    const get = vi.fn((_url: string, { params }: { params: { refresh?: number } }) =>
      params.refresh
        ? pendingRefresh.promise
        : Promise.resolve({ data: { status: 200, data: [] }, status: 200 }),
    )
    const post = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: createdDirectory }, status: 200 })
    const wrapper = mountSelector(get, { rootId: 'source-root', rootPath: '/source' }, post)

    await flushPromises()
    const createButton = wrapper
      .findAllComponents(ElButton)
      .find((button) => button.text().includes('新建文件夹'))!
    await createButton.trigger('click')
    await flushPromises()

    const dialogComponent = wrapper.findComponent(ElDialog)
    expect(dialogComponent.props('modelValue')).toBe(true)

    const dialog = Array.from(document.body.querySelectorAll<HTMLElement>('.el-dialog')).at(-1)!
    const input = dialog.querySelector<HTMLInputElement>('.el-input__inner')!
    const confirmButton = Array.from(dialog.querySelectorAll('button')).find((button) =>
      button.textContent?.includes('创建'),
    )!

    input.value = '新建目录'
    input.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    confirmButton.click()
    await flushPromises()
    await flushPromises()

    expect(post).toHaveBeenCalledTimes(1)
    expect(get).toHaveBeenCalledTimes(2)
    expect(dialogComponent.props('modelValue')).toBe(false)
    expect(createButton.attributes('disabled')).toBeDefined()

    await createButton.trigger('click')
    createButton.vm.$emit('click', new MouseEvent('click'))
    await flushPromises()
    expect(dialogComponent.props('modelValue')).toBe(false)

    pendingRefresh.resolve({ data: { status: 200, data: [createdDirectory] }, status: 200 })
    await flushPromises()

    expect(wrapper.text()).toContain('新建目录')
    expect(createButton.attributes('disabled')).toBeUndefined()

    await createButton.trigger('click')
    await flushPromises()
    expect(dialogComponent.props('modelValue')).toBe(true)
    const reopenedDialog = Array.from(document.body.querySelectorAll<HTMLElement>('.el-dialog')).at(
      -1,
    )!
    const reopenedCancel = Array.from(reopenedDialog.querySelectorAll('button')).find(
      (button) => button.textContent?.trim() === '取消',
    )!
    expect(reopenedCancel.disabled).toBe(false)
    expect(reopenedDialog.querySelector('.el-dialog__headerbtn')).not.toBeNull()
  })

  it('新建文件夹关闭弹窗后的刷新窗口内禁用面包屑、树节点、取消与选择，刷新结束后恢复', async () => {
    vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    const parent = { id: 'parent', name: '父目录', path: '/parent' }
    const other = { id: 'other', name: '其他目录', path: '/other' }
    const createdDirectory = { id: 'created', name: '新建目录', path: '/parent/created' }
    const pendingPostCreateRefresh = createDeferred<{
      status: number
      data: { status: number; data: (typeof createdDirectory)[] }
    }>()
    const get = vi.fn(
      (_url: string, { params }: { params: { parent_id: string; refresh?: number } }) => {
        if (params.parent_id === '') {
          return Promise.resolve({ data: { status: 200, data: [parent, other] }, status: 200 })
        }
        if (params.parent_id === 'parent' && params.refresh) {
          return pendingPostCreateRefresh.promise
        }
        return Promise.resolve({ data: { status: 200, data: [] }, status: 200 })
      },
    )
    const post = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: createdDirectory }, status: 200 })
    const wrapper = mountSelector(get, {}, post)

    const findTreeItem = (label: string) =>
      wrapper
        .findAll('[role="treeitem"]')
        .find((item) => item.get('.node-label').text().trim() === label)!

    await flushPromises()
    await findTreeItem('父目录').trigger('click')
    await flushPromises()

    const createButton = wrapper
      .findAllComponents(ElButton)
      .find((button) => button.text().includes('新建文件夹'))!
    await createButton.trigger('click')
    await flushPromises()

    const dialog = Array.from(document.body.querySelectorAll<HTMLElement>('.el-dialog')).at(-1)!
    const input = dialog.querySelector<HTMLInputElement>('.el-input__inner')!
    input.value = '新建目录'
    input.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    Array.from(dialog.querySelectorAll('button'))
      .find((button) => button.textContent?.includes('创建'))!
      .click()
    await flushPromises()
    await flushPromises()

    const breadcrumbBtn = wrapper.get('[data-testid="directory-breadcrumb-parent"]')
    const cancelBtn = wrapper.findAll('button').find((button) => button.text().trim() === '取消')!
    const selectBtn = wrapper.findAll('button').find((button) => button.text().trim() === '选择')!

    expect(breadcrumbBtn.attributes('aria-current')).toBe('page')
    expect(findTreeItem('其他目录').attributes('aria-disabled')).toBe('true')
    expect(cancelBtn.attributes('disabled')).toBeDefined()
    expect(selectBtn.attributes('disabled')).toBeDefined()

    const emittedBefore = (wrapper.emitted('update:modelValue') || []).length
    await findTreeItem('其他目录').trigger('click')
    await cancelBtn.trigger('click')
    await selectBtn.trigger('click')
    expect(wrapper.emitted('update:modelValue') || []).toHaveLength(emittedBefore)
    expect(wrapper.emitted('cancel')).toBeUndefined()
    expect(wrapper.emitted('select')).toBeUndefined()

    pendingPostCreateRefresh.resolve({
      data: { status: 200, data: [createdDirectory] },
      status: 200,
    })
    await flushPromises()

    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toMatchObject(createdDirectory)
    expect(breadcrumbBtn.attributes('disabled')).toBeUndefined()
    expect(cancelBtn.attributes('disabled')).toBeUndefined()
    expect(selectBtn.attributes('disabled')).toBeUndefined()
  })

  it('受限根目录新建成功后刷新前使此前根目录请求失效，迟到旧响应不得覆盖新目录', async () => {
    vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))
    const createdDirectory = { id: 'created', name: '新建目录', path: '/source/created' }
    const staleDirectory = { id: 'stale', name: '过期目录', path: '/source/stale' }
    const pendingPostCreateRefresh = createDeferred<{
      status: number
      data: { status: number; data: (typeof createdDirectory)[] }
    }>()
    let refreshCallCount = 0
    const get = vi.fn((_url: string, { params }: { params: { refresh?: number } }) => {
      if (params.refresh) {
        refreshCallCount += 1
        return pendingPostCreateRefresh.promise
      }
      return Promise.resolve({ data: { status: 200, data: [] }, status: 200 })
    })
    const post = vi
      .fn()
      .mockResolvedValue({ data: { status: 200, data: createdDirectory }, status: 200 })
    const wrapper = mountSelector(get, { rootId: 'source-root', rootPath: '/source' }, post)

    await flushPromises()

    const createButton = wrapper
      .findAllComponents(ElButton)
      .find((button) => button.text().includes('新建文件夹'))!
    await createButton.trigger('click')
    await flushPromises()

    const dialog = Array.from(document.body.querySelectorAll<HTMLElement>('.el-dialog')).at(-1)!
    const input = dialog.querySelector<HTMLInputElement>('.el-input__inner')!
    input.value = '新建目录'
    input.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    Array.from(dialog.querySelectorAll('button'))
      .find((button) => button.textContent?.includes('创建'))!
      .click()
    await flushPromises()
    await flushPromises()

    expect(refreshCallCount).toBe(1)

    // 切换上下文（触发新根目录加载并使在途新建刷新失效）后，迟到的旧刷新不得回写且 createLoading 正常复位
    const nextRootDir = { id: 'next-root-dir', name: '新根子目录', path: '/next/dir' }
    get.mockResolvedValueOnce({ data: { status: 200, data: [nextRootDir] }, status: 200 })
    await wrapper.setProps({ rootId: 'next-root', rootPath: '/next' })
    await flushPromises()

    pendingPostCreateRefresh.resolve({ data: { status: 200, data: [staleDirectory] }, status: 200 })
    await flushPromises()

    expect(wrapper.text()).toContain('新根子目录')
    expect(wrapper.text()).not.toContain('过期目录')
    expect(createButton.attributes('disabled')).toBeUndefined()
  })

  it('点击取消仅重置选择并触发 cancel/reset，不发出额外 /path/list 请求；默认 resetOnSelect 选择仍会重载根目录', async () => {
    const dir = { id: 'dir-1', name: '影视目录', path: '/media' }
    const get = vi.fn((_url: string, { params }: { params: { parent_id: string } }) =>
      Promise.resolve({
        data: { status: 200, data: params.parent_id === '' ? [dir] : [] },
        status: 200,
      }),
    )
    const wrapper = mountSelector(get)

    await flushPromises()
    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([dir])
    expect(get).toHaveBeenCalledTimes(2)

    const cancelBtn = wrapper
      .get('.footer-actions-right')
      .findAll('button')
      .find((button) => button.text().trim() === '取消')!
    await cancelBtn.trigger('click')
    await flushPromises()

    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([null])
    expect(wrapper.emitted('reset')).toHaveLength(1)
    expect(wrapper.emitted('cancel')).toHaveLength(1)
    expect(get).toHaveBeenCalledTimes(2)

    await wrapper.get('[role="treeitem"]').trigger('click')
    await flushPromises()
    expect(get).toHaveBeenCalledTimes(2)

    const selectBtn = wrapper
      .get('.footer-actions-right')
      .findAll('button')
      .find((button) => button.text().trim() === '选择')!
    await selectBtn.trigger('click')
    await flushPromises()

    expect(wrapper.emitted('select')).toHaveLength(1)
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([null])
    expect(wrapper.emitted('reset')).toHaveLength(2)
    expect(get).toHaveBeenCalledTimes(3)
    expect(get.mock.calls.at(-1)?.[0]).toMatch(/\/path\/list$/)
    expect(get.mock.calls.at(-1)?.[1].params.parent_id).toBe('')
  })

  it('支持 WAI-ARIA roving tabindex 与方向键、Home、End、Enter、Space 键盘导航', async () => {
    const dirA = { id: 'dir-a', name: 'A 电影', path: '/a' }
    const childA1 = { id: 'dir-a-1', name: 'A1 科幻', path: '/a/1' }
    const childA2 = { id: 'dir-a-2', name: 'A2 动画', path: '/a/2' }
    const dirB = { id: 'dir-b', name: 'B 剧集', path: '/b' }
    const get = vi.fn((_url: string, { params }: { params: Record<string, unknown> }) => {
      if (params.parent_id === '') {
        return Promise.resolve({ data: { status: 200, data: [dirA, dirB] }, status: 200 })
      }
      if (params.parent_id === 'dir-a') {
        return Promise.resolve({ data: { status: 200, data: [childA1, childA2] }, status: 200 })
      }
      return Promise.resolve({ data: { status: 200, data: [] }, status: 200 })
    })

    const wrapper = mount(DirectorySelector, {
      attachTo: document.body,
      props: { sourceType: 'local', accountId: 0 },
      global: {
        plugins: [createPinia()],
        provide: {
          [httpKey]: {
            get: (url: string, config: { params: Record<string, unknown> }) => {
              if (url.endsWith('/path/is-fn-os')) {
                return Promise.resolve({ data: { status: 200, data: false }, status: 200 })
              }
              if (url.endsWith('/path/sort-options')) {
                return Promise.resolve({
                  data: {
                    status: 200,
                    data: browseSortOptions(String(config.params.source_type), 'directories'),
                  },
                  status: 200,
                })
              }
              return get(url, config)
            },
            post: vi.fn(),
          },
        },
      },
    })
    await flushPromises()

    const itemById = (id: string) => wrapper.get(`[role="treeitem"][data-tree-node-id="${id}"]`)
    const expectSingleTabStop = (expectedId: string) => {
      const items = wrapper.findAll('[role="treeitem"]')
      const focusableIds = items
        .filter((item) => item.attributes('tabindex') === '0')
        .map((item) => item.attributes('data-tree-node-id'))
      expect(focusableIds).toEqual([expectedId])
      expect(
        items
          .filter((item) => item.attributes('data-tree-node-id') !== expectedId)
          .every((item) => item.attributes('tabindex') === '-1'),
      ).toBe(true)
    }

    // 初始仅首节点可 Tab 聚焦
    expectSingleTabStop('dir-a')

    // ArrowDown -> dir-b，ArrowUp -> dir-a
    await itemById('dir-a').trigger('keydown', { key: 'ArrowDown' })
    await flushPromises()
    expectSingleTabStop('dir-b')
    expect(document.activeElement).toBe(itemById('dir-b').element)

    await itemById('dir-b').trigger('keydown', { key: 'ArrowUp' })
    await flushPromises()
    expectSingleTabStop('dir-a')
    expect(document.activeElement).toBe(itemById('dir-a').element)

    // ArrowRight 首次展开 dir-a，焦点留在 dir-a
    await itemById('dir-a').trigger('keydown', { key: 'ArrowRight' })
    await flushPromises()
    expect(itemById('dir-a').attributes('aria-expanded')).toBe('true')
    expectSingleTabStop('dir-a')

    // ArrowRight 再次按键移入首个子节点 dir-a-1
    await itemById('dir-a').trigger('keydown', { key: 'ArrowRight' })
    await flushPromises()
    expectSingleTabStop('dir-a-1')
    expect(document.activeElement).toBe(itemById('dir-a-1').element)

    // ArrowDown -> dir-a-2，End -> dir-b，Home -> dir-a
    await itemById('dir-a-1').trigger('keydown', { key: 'ArrowDown' })
    await flushPromises()
    expectSingleTabStop('dir-a-2')

    await itemById('dir-a-2').trigger('keydown', { key: 'End' })
    await flushPromises()
    expectSingleTabStop('dir-b')
    expect(document.activeElement).toBe(itemById('dir-b').element)

    await itemById('dir-b').trigger('keydown', { key: 'Home' })
    await flushPromises()
    expectSingleTabStop('dir-a')
    expect(document.activeElement).toBe(itemById('dir-a').element)

    // 进入 dir-a-1 后按 ArrowLeft 回到父节点 dir-a，再按 ArrowLeft 收起 dir-a
    await itemById('dir-a').trigger('keydown', { key: 'ArrowRight' })
    await flushPromises()
    expectSingleTabStop('dir-a-1')

    await itemById('dir-a-1').trigger('keydown', { key: 'ArrowLeft' })
    await flushPromises()
    expectSingleTabStop('dir-a')
    expect(document.activeElement).toBe(itemById('dir-a').element)
    expect(itemById('dir-a').attributes('aria-expanded')).toBe('true')

    await itemById('dir-a').trigger('keydown', { key: 'ArrowLeft' })
    await flushPromises()
    expect(itemById('dir-a').attributes('aria-expanded')).toBe('false')
    expectSingleTabStop('dir-a')

    // Space 选中节点（保持原有选中+展开语义）
    await itemById('dir-a').trigger('keydown', { key: ' ' })
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toMatchObject(dirA)
    expect(itemById('dir-a').attributes('aria-selected')).toBe('true')
  })

  it('根目录加载失败不显示为空目录，且支持重新加载恢复', async () => {
    vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const get = vi
      .fn()
      .mockRejectedValueOnce(new Error('root unavailable'))
      .mockResolvedValueOnce({ data: { status: 200, data: [emptyDirectory] }, status: 200 })

    const wrapper = mountSelector(get, { rootId: 'source-root', rootPath: '/source' })
    await flushPromises()

    expect(wrapper.text()).toContain('加载目录失败')
    expect(wrapper.text()).not.toContain('暂无目录')
    const createButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('新建文件夹'))
    expect(createButton?.attributes('disabled')).toBeDefined()

    const reloadButton = wrapper
      .findAll('button')
      .find((button) => button.text().trim() === '重新加载')
    expect(reloadButton).toBeDefined()
    await reloadButton!.trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('空目录')
    expect(createButton?.attributes('disabled')).toBeUndefined()
  })
})
