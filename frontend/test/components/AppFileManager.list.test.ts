// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, shallowMount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { nextTick } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ElMessage } from 'element-plus'
import AppFileManager from '@/views/files/AppFileManager.vue'
import BrowseSortControl from '@/components/files/BrowseSortControl.vue'
import { httpKey } from '@/http/client'
import { browseSortOptions } from '../support/browseSort'
import { createDeferred } from '../support/deferred'

const storageKey = 'qmediasync-page-state'

function primePaginationState() {
  sessionStorage.setItem(
    storageKey,
    JSON.stringify({
      'file-manager': {
        currentPage: 1,
        pageSize: 100,
        filters: {
          currentPath: '',
          pathItems: '[]',
          selectedAccountId: 1,
        },
        expandedRowKeys: [],
        scrollTop: 0,
      },
    }),
  )
}

function createFilesResponse(page: number, total = 305) {
  return {
    data: {
      status: 200,
      data: {
        list: Array.from({ length: 100 }, (_, index) => {
          const fileIndex = (page - 1) * 100 + index + 1
          return {
            id: String(fileIndex),
            name: `file-${fileIndex}.mkv`,
            size: 1024,
            modified_time: 1,
            is_directory: false,
          }
        }),
        total,
        page,
        page_size: 100,
      },
    },
    status: 200,
  }
}

const sortPage = (name = '文件', sort_by = 'name') => ({
  data: {
    status: 200,
    data: {
      list: [{ id: 'file', name, is_directory: false, size: 1 }],
      total: 1,
      sort_by,
      sort_order: 'asc',
    },
  },
  status: 200,
})

function mountSortPage(source = '115') {
  sessionStorage.setItem(
    storageKey,
    JSON.stringify({
      'file-manager': {
        currentPage: 2,
        pageSize: 50,
        filters: {
          selectedAccountId: 1,
          currentPath: '',
          pathItems: '[]',
          sortBy: 'size',
          sortOrder: 'desc',
        },
      },
    }),
  )
  const list = vi.fn(async () => sortPage())
  const http = {
    get: vi.fn((url: string, config?: { params?: Record<string, unknown> }) => {
      if (url.endsWith('/account/list'))
        return Promise.resolve({
          data: {
            status: 200,
            data: [
              { id: 1, source_type: source },
              { id: 2, source_type: source },
            ],
          },
          status: 200,
        })
      if (url.endsWith('/path/sort-options'))
        return Promise.resolve({
          data: { status: 200, data: browseSortOptions(source) },
          status: 200,
        })
      if (url.endsWith('/path/files')) return list()
      return Promise.reject(new Error(`unexpected URL ${url} ${Boolean(config)}`))
    }),
  }
  const wrapper = shallowMount(AppFileManager, {
    global: {
      plugins: [createPinia()],
      provide: { [httpKey]: http },
      stubs: { ElCard: { template: '<section><slot name="header" /><slot /></section>' } },
    },
  })
  return { wrapper, http, list }
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  vi.restoreAllMocks()
})

describe('AppFileManager 分页总数', () => {
  it('使用后端返回的总数渲染分页页码，而不是当前页条数', async () => {
    primePaginationState()

    const http = {
      get: vi.fn((url: string) => {
        if (url.endsWith('/path/sort-options'))
          return Promise.resolve({ data: { status: 200, data: browseSortOptions() }, status: 200 })
        if (url.endsWith('/account/list')) {
          return Promise.resolve({
            data: {
              status: 200,
              data: [
                {
                  id: 1,
                  name: 'media',
                  username: 'media',
                  user_id: 'u1',
                  source_type: '115',
                  authorized: true,
                  created_at: 1,
                },
              ],
            },
            status: 200,
          })
        }

        if (url.endsWith('/path/files')) {
          return Promise.resolve(createFilesResponse(1, 305))
        }

        return Promise.reject(new Error(`unexpected url: ${url}`))
      }),
    }

    const wrapper = shallowMount(AppFileManager, {
      global: {
        plugins: [createPinia()],
        provide: { [httpKey]: http },
        stubs: {
          ElCard: { template: '<section><slot name="header" /><slot /></section>' },
          ResponsivePagination: {
            props: ['currentPage', 'pageSize', 'pageSizes', 'total', 'isMobile'],
            template:
              '<div data-testid="responsive-pagination" :data-total="total" :data-current-page="currentPage" :data-page-size="pageSize"></div>',
          },
        },
      },
    })

    await flushPromises()
    await flushPromises()

    const pagination = wrapper.find('[data-testid="responsive-pagination"]')
    expect(pagination.exists()).toBe(true)
    expect(pagination.attributes('data-total')).toBe('305')
  })

  it('切换页码时保留上一份总数，避免分页组件回退到第一页', async () => {
    primePaginationState()

    const requestedPages: number[] = []
    const pageTwoResponse = createDeferred<ReturnType<typeof createFilesResponse>>()
    const http = {
      get: vi.fn((url: string, config?: { params?: { page?: number } }) => {
        if (url.endsWith('/path/sort-options'))
          return Promise.resolve({ data: { status: 200, data: browseSortOptions() }, status: 200 })
        if (url.endsWith('/account/list')) {
          return Promise.resolve({
            data: {
              status: 200,
              data: [
                {
                  id: 1,
                  name: 'media',
                  username: 'media',
                  user_id: 'u1',
                  source_type: '115',
                  authorized: true,
                  created_at: 1,
                },
              ],
            },
            status: 200,
          })
        }

        if (url.endsWith('/path/files')) {
          const page = config?.params?.page ?? 1
          requestedPages.push(page)

          if (page === 2) {
            return pageTwoResponse.promise
          }

          return Promise.resolve(createFilesResponse(page))
        }

        return Promise.reject(new Error(`unexpected url: ${url}`))
      }),
    }

    const wrapper = shallowMount(AppFileManager, {
      global: {
        plugins: [createPinia()],
        provide: { [httpKey]: http },
        stubs: {
          ElCard: { template: '<section><slot name="header" /><slot /></section>' },
          ResponsivePagination: {
            props: ['currentPage', 'pageSize', 'pageSizes', 'total', 'isMobile'],
            emits: ['currentChange', 'sizeChange', 'update:currentPage', 'update:pageSize'],
            watch: {
              total(value: number) {
                if (value === 0 && this.currentPage > 1) {
                  this.$emit('update:currentPage', 1)
                  this.$emit('currentChange', 1)
                }
              },
            },
            template: `
              <div
                data-testid="responsive-pagination"
                :data-total="total"
                :data-current-page="currentPage"
                :data-page-size="pageSize"
              >
                <button
                  data-testid="page-2"
                  @click="$emit('update:currentPage', 2); $emit('currentChange', 2)"
                >
                  2
                </button>
              </div>
            `,
          },
        },
      },
    })

    await flushPromises()
    await flushPromises()

    expect(requestedPages).toEqual([1])

    await wrapper.find('[data-testid="page-2"]').trigger('click')
    await nextTick()

    const paginationWhileLoading = wrapper.find('[data-testid="responsive-pagination"]')
    const totalWhileLoading = paginationWhileLoading.attributes('data-total')

    pageTwoResponse.resolve(createFilesResponse(2))
    await flushPromises()
    await flushPromises()
    await flushPromises()

    const pagination = wrapper.find('[data-testid="responsive-pagination"]')
    expect(totalWhileLoading).toBe('305')
    expect(requestedPages).toEqual([1, 2])
    expect(pagination.attributes('data-current-page')).toBe('2')
    expect(pagination.attributes('data-total')).toBe('305')
  })
})

describe('文件管理排序', () => {
  beforeEach(() => {
    vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    vi.spyOn(console, 'error').mockImplementation(() => {})
  })

  it.each(['115', 'baidupan', 'openlist'])(
    '按 %s 能力初始化请求，不恢复失效的会话排序',
    async (source) => {
      const { wrapper, http } = mountSortPage(source)
      await flushPromises()
      await flushPromises()
      const control = wrapper.findComponent(BrowseSortControl)
      expect(control.props('options')).toEqual(browseSortOptions(source))
      const params = http.get.mock.calls.find(([url]) => url.endsWith('/path/files'))?.[1]?.params
      expect(params).toMatchObject(
        source === 'openlist' ? { sort_by: 'default' } : { sort_by: 'name', sort_order: 'asc' },
      )
      if (source !== '115') expect(params).not.toHaveProperty('folders_first')
    },
  )

  it('跟随网盘意图不被响应回显覆盖，失败恢复最近成功选择', async () => {
    const { wrapper, http, list } = mountSortPage()
    await flushPromises()
    await flushPromises()
    const control = wrapper.findComponent(BrowseSortControl)
    control.vm.$emit('change', { sort_by: 'default', sort_order: 'asc' })
    await flushPromises()
    expect(control.props('modelValue')).toEqual({ sort_by: 'default', sort_order: 'asc' })
    const last = http.get.mock.calls
      .filter(([url]) => url.endsWith('/path/files'))
      .at(-1)?.[1]?.params
    expect(last).toMatchObject({ page: 1, sort_by: 'default' })
    expect(last).not.toHaveProperty('sort_order')
    expect(last).not.toHaveProperty('folders_first')
    list.mockRejectedValueOnce(new Error('failed'))
    control.vm.$emit('change', { sort_by: 'size', sort_order: 'desc', folders_first: false })
    await flushPromises()
    expect(control.props('modelValue')).toEqual({ sort_by: 'default', sort_order: 'asc' })
    expect(
      Object.keys(localStorage)
        .filter((key) => key.startsWith('qmediasync-browse-sort'))
        .map((key) => JSON.parse(localStorage.getItem(key)!)),
    ).toEqual([{ sort_by: 'default', sort_order: 'asc' }])
  })

  it('快速切换排序或账号时旧结果不能覆盖，卸载后的失败不提示', async () => {
    const { wrapper, list, http } = mountSortPage()
    await flushPromises()
    await flushPromises()
    const old = createDeferred<ReturnType<typeof sortPage>>()
    list.mockReturnValueOnce(old.promise)
    const control = wrapper.findComponent(BrowseSortControl)
    control.vm.$emit('change', { sort_by: 'time', sort_order: 'desc', folders_first: true })
    await flushPromises()
    control.vm.$emit('change', { sort_by: 'size', sort_order: 'desc', folders_first: false })
    old.resolve(sortPage('旧顺序'))
    await flushPromises()
    await flushPromises()
    expect(control.props('modelValue')).toEqual({
      sort_by: 'size',
      sort_order: 'desc',
      folders_first: false,
    })
    const params = http.get.mock.calls
      .filter(([url]) => url.endsWith('/path/files'))
      .at(-1)?.[1]?.params
    expect(params).toMatchObject({ sort_by: 'size', folders_first: false })
    await wrapper.findAll('.account-item')[1]!.trigger('click')
    await flushPromises()
    expect(wrapper.findComponent(BrowseSortControl).props('modelValue')).toMatchObject({
      sort_by: 'name',
      sort_order: 'asc',
    })
    const late = createDeferred<ReturnType<typeof sortPage>>()
    list.mockReturnValueOnce(late.promise)
    wrapper
      .findComponent(BrowseSortControl)
      .vm.$emit('change', { sort_by: 'time', sort_order: 'desc' })
    await flushPromises()
    wrapper.unmount()
    const failed = sortPage()
    failed.data.status = 500
    late.resolve(failed)
    await flushPromises()
    expect(ElMessage.error).not.toHaveBeenCalled()
  })
})
