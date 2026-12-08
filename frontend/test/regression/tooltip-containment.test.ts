// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElTooltip } from 'element-plus'
import { createPinia } from 'pinia'
import { defineComponent } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'

import DirectorySelector from '@/components/files/DirectorySelector.vue'
import TreeNode from '@/components/files/TreeNode.vue'
import ResponsiveRecordTable from '@/components/records/ResponsiveRecordTable.vue'
import LoginSessions from '@/views/settings/tabs/LoginSessions.vue'
import { httpKey } from '@/http/client'
import { browseSortOptions } from '../support/browseSort'

const ElTableCaptureStub = defineComponent({
  name: 'ElTable',
  props: {
    data: { type: Array, default: () => [] },
    showOverflowTooltip: { type: [Boolean, Object], default: false },
    tooltipOptions: { type: Object, default: undefined },
  },
  template: '<div class="el-table-capture"><slot /></div>',
})

const ElTableColumnCaptureStub = defineComponent({
  name: 'ElTableColumn',
  props: {
    label: { type: String, default: '' },
    prop: { type: String, default: '' },
    showOverflowTooltip: { type: [Boolean, Object], default: false },
  },
  template: '<div class="el-table-column-capture" :data-label="label" />',
})

enableAutoUnmount(afterEach)

describe('长文本 Tooltip 容器约束', () => {
  it('ResponsiveRecordTable 向 ElTable 透传 qms-contained-tooltip 与 fixed 定位策略', () => {
    const wrapper = mount(ResponsiveRecordTable, {
      props: {
        rows: [{ id: 1, name: '长名称测试记录' }],
        columns: [{ key: 'name', label: '名称', priority: 'primary' }],
        rowKey: (row: unknown) => (row as { id: number }).id,
      },
      global: {
        directives: { loading: {} },
        stubs: {
          ElTable: ElTableCaptureStub,
          ElTableColumn: ElTableColumnCaptureStub,
        },
      },
    })

    const table = wrapper.getComponent(ElTableCaptureStub)
    expect(table.props('showOverflowTooltip')).toBe(true)
    expect(table.props('tooltipOptions')).toEqual({
      popperClass: 'qms-contained-tooltip',
      strategy: 'fixed',
    })
  })

  it('LoginSessions 的客户端列透传 qms-contained-tooltip 与 fixed 定位策略', async () => {
    const http = {
      get: vi.fn().mockResolvedValue({
        status: 200,
        data: {
          status: 200,
          data: [
            {
              session_id: 'sid-1',
              current: true,
              ip_address: '127.0.0.1',
              user_agent: 'Mozilla/5.0 Very Long User Agent String',
              created_at: 1710000000,
              last_seen_at: 1710000000,
              expires_at: 1710003600,
            },
          ],
        },
      }),
    }

    const wrapper = mount(LoginSessions, {
      global: {
        provide: { [httpKey]: http },
        directives: { loading: {} },
        stubs: {
          PageHeader: true,
          ElAlert: true,
          ElButton: true,
          ElTable: ElTableCaptureStub,
          ElTableColumn: ElTableColumnCaptureStub,
        },
      },
    })
    await flushPromises()

    const columns = wrapper.findAllComponents(ElTableColumnCaptureStub)
    const uaColumn = columns.find((col) => col.props('prop') === 'user_agent')
    expect(uaColumn).toBeDefined()
    expect(uaColumn!.props('showOverflowTooltip')).toEqual({
      popperClass: 'qms-contained-tooltip',
      strategy: 'fixed',
    })
  })

  it('TreeNode 与 DirectorySelector 不渲染原生 title 或 ElTooltip 路径提示', async () => {
    const treeWrapper = mount(TreeNode, {
      props: {
        node: {
          id: 'dir-1',
          name: '非常长的媒体目录名称',
          path: '/media/非常长的媒体目录名称',
          expanded: false,
          loadState: 'loaded',
          latestChildLoadId: 0,
          children: [],
          isLeaf: true,
        },
        sourceType: 'local',
      },
    })

    expect(treeWrapper.find('[title]').exists()).toBe(false)
    expect(treeWrapper.findComponent(ElTooltip).exists()).toBe(false)

    const http = {
      get: vi.fn(async (url: string, config?: { params?: Record<string, unknown> }) => {
        if (url.endsWith('/path/is-fn-os')) {
          return { status: 200, data: { status: 200, data: false } }
        }
        if (url.endsWith('/path/sort-options')) {
          return {
            status: 200,
            data: {
              status: 200,
              data: browseSortOptions(String(config?.params?.source_type ?? '115'), 'directories'),
            },
          }
        }
        return {
          status: 200,
          data: {
            status: 200,
            data: [{ id: 'dir-1', name: '媒体库目录', path: '/media/媒体库目录' }],
          },
        }
      }),
    }

    const selectorWrapper = mount(DirectorySelector, {
      props: {
        sourceType: '115',
        accountId: 1,
      },
      global: {
        plugins: [createPinia()],
        provide: { [httpKey]: http },
        directives: { loading: {} },
        stubs: {
          BrowseSortControl: true,
          ElDialog: true,
        },
      },
    })
    await flushPromises()

    const treeItem = selectorWrapper.get('[role="treeitem"]')
    expect(treeItem.attributes('title')).toBeUndefined()
    expect(treeItem.find('[title]').exists()).toBe(false)
    expect(selectorWrapper.findComponent(ElTooltip).exists()).toBe(false)
  })
})
