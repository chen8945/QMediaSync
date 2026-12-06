// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount, shallowMount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { afterEach, expect, it, vi } from 'vitest'
import CopyTextButton from '@/components/common/CopyTextButton.vue'
import SyncTaskFailures from '@/components/sync-task/SyncTaskFailures.vue'
import { fetchSyncTaskFailures } from '@/api/syncTasks'

vi.mock('@/api/syncTasks', () => ({ fetchSyncTaskFailures: vi.fn() }))
enableAutoUnmount(afterEach)
afterEach(() => vi.resetAllMocks())

it('翻页失败保留原有正文，重试实际失败的页码', async () => {
  const first = { kind: 'file' as const, path: '/第一页', reason: '读取失败' }
  const second = { kind: 'directory' as const, path: '/第二页', reason: '目录失败' }
  vi.mocked(fetchSyncTaskFailures)
    .mockResolvedValueOnce({ entries: [first], total: 300, recorded: true })
    .mockRejectedValueOnce(new TypeError('Failed to fetch'))
    .mockResolvedValueOnce({ entries: [second], total: 300, recorded: true })
  const wrapper = shallowMount(SyncTaskFailures, {
    props: { syncId: 8, status: 5 },
    global: { directives: { loading: () => {} }, stubs: { ResponsivePagination: false } },
  })
  await flushPromises()
  wrapper.findComponent({ name: 'ElPagination' }).vm.$emit('current-change', 2)
  await flushPromises()
  expect(wrapper.text()).toContain('/第一页')
  await wrapper.findComponent({ name: 'ElButton' }).trigger('click')
  await flushPromises()
  expect(vi.mocked(fetchSyncTaskFailures).mock.calls.map((call) => call[1])).toEqual([0, 100, 100])
  expect(wrapper.text()).toContain('/第二页')
  expect(wrapper.text()).not.toContain('/第一页')
})

it('失败范围按页加载，不把总数误用为文件失败数', async () => {
  const entries = Array.from({ length: 100 }, (_, i) => ({
    kind: 'directory' as const,
    path: `/目录${i}`,
    reason: '读取失败',
  }))
  vi.mocked(fetchSyncTaskFailures)
    .mockResolvedValueOnce({ entries, total: 10001, recorded: true })
    .mockResolvedValueOnce({ entries: entries.slice(0, 1), total: 10001, recorded: true })
  const wrapper = shallowMount(SyncTaskFailures, {
    props: { syncId: 8, status: 5 },
    global: { directives: { loading: () => {} }, stubs: { ResponsivePagination: false } },
  })
  await flushPromises()
  expect(wrapper.findAll('li')).toHaveLength(100)
  const pagination = wrapper.findComponent({ name: 'ElPagination' })
  expect(pagination.props('total')).toBe(10001)
  pagination.vm.$emit('current-change', 101)
  await flushPromises()
  expect(fetchSyncTaskFailures).toHaveBeenLastCalledWith(8, 10000, expect.any(AbortSignal))
  expect(wrapper.findAll('li')).toHaveLength(1)
  wrapper.unmount()
})

it('为本页全部失败记录和每条失败范围提供 CopyTextButton', async () => {
  const entries = [
    { kind: 'directory' as const, path: '/云盘/电影', reason: '权限不足' },
    { kind: 'file' as const, path: '/云盘/电影/a.mkv', reason: '读取超时' },
  ]
  vi.mocked(fetchSyncTaskFailures).mockResolvedValueOnce({ entries, total: 2, recorded: true })
  const wrapper = shallowMount(SyncTaskFailures, {
    props: { syncId: 12, status: 4 },
    global: { directives: { loading: () => {} }, stubs: { ResponsivePagination: false } },
  })
  await flushPromises()

  const copyButtons = wrapper.findAllComponents(CopyTextButton)
  expect(copyButtons).toHaveLength(3)
  expect(copyButtons[0]!.props('ariaLabel')).toBe('复制本页失败记录')
  expect(copyButtons[0]!.props('text')).toBe(
    '目录 /云盘/电影：权限不足\n文件 /云盘/电影/a.mkv：读取超时',
  )
  expect(copyButtons[1]!.props('ariaLabel')).toBe('复制失败记录 /云盘/电影')
  expect(copyButtons[1]!.props('text')).toBe('目录 /云盘/电影：权限不足')
  expect(copyButtons[2]!.props('ariaLabel')).toBe('复制失败记录 /云盘/电影/a.mkv')
  expect(copyButtons[2]!.props('text')).toBe('文件 /云盘/电影/a.mkv：读取超时')

  const items = wrapper.findAll('li.scan-failure-item')
  expect(items).toHaveLength(2)
  for (const item of items) {
    expect(item.find('.scan-failure-text').exists()).toBe(true)
    const itemCopy = item.findComponent(CopyTextButton)
    expect(itemCopy.exists()).toBe(true)
    expect(itemCopy.props('iconOnly')).toBe(true)
  }
})

it('真实分页器翻页失败后高亮停留在上一成功页，并允许直接再次点击失败页重试', async () => {
  const first = { kind: 'file' as const, path: '/第一页', reason: '读取失败' }
  const second = { kind: 'directory' as const, path: '/第二页', reason: '目录失败' }
  vi.mocked(fetchSyncTaskFailures)
    .mockResolvedValueOnce({ entries: [first], total: 300, recorded: true })
    .mockRejectedValueOnce(new TypeError('Failed to fetch'))
    .mockResolvedValueOnce({ entries: [second], total: 300, recorded: true })
  const wrapper = mount(SyncTaskFailures, {
    props: { syncId: 8, status: 5 },
    global: { plugins: [ElementPlus] },
  })
  await flushPromises()

  const clickPage = async (pageNumber: string) => {
    const target = wrapper
      .findAll('.el-pager li.number')
      .find((item) => item.text().trim() === pageNumber)
    expect(target, `页码 ${pageNumber}`).toBeDefined()
    await target!.trigger('click')
    await flushPromises()
  }

  expect(wrapper.get('.el-pager li.number.is-active').text().trim()).toBe('1')
  await clickPage('2')
  expect(wrapper.text()).toContain('/第一页')
  expect(wrapper.get('.el-pager li.number.is-active').text().trim()).toBe('1')

  await clickPage('2')
  expect(vi.mocked(fetchSyncTaskFailures).mock.calls.map((call) => call[1])).toEqual([0, 100, 100])
  expect(wrapper.get('.el-pager li.number.is-active').text().trim()).toBe('2')
  expect(wrapper.text()).toContain('/第二页')
  expect(wrapper.text()).not.toContain('/第一页')
})
