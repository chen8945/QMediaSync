// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { ref } from 'vue'
import { afterEach, describe, expect, it } from 'vitest'

import CopyTextButton from '@/components/common/CopyTextButton.vue'
import RecordActionButtons from '@/components/records/RecordActionButtons.vue'
import RecordDetailDescriptions from '@/components/records/RecordDetailDescriptions.vue'
import ResponsiveRecordTable from '@/components/records/ResponsiveRecordTable.vue'
import { useResponsiveRecordTable } from '@/composables/useResponsiveRecordTable'
import type { RecordAction, RecordColumn } from '@/types/recordTable'

interface ActionRow {
  id: number
  locked: boolean
}

enableAutoUnmount(afterEach)

describe('响应式记录表', () => {
  it('完整详情模式包含当前已显示的列', () => {
    const columns = ref<RecordColumn<{ id: number }>[]>([
      {
        key: 'id',
        label: 'ID',
        priority: 'primary',
        detailField: { key: 'id', label: 'ID', value: (row) => row.id },
      },
      {
        key: 'reason',
        label: '原因',
        priority: 'detail',
        detailField: { key: 'reason', label: '原因', value: () => '手动备份' },
      },
    ])

    const { detailFields } = useResponsiveRecordTable({
      columns,
      density: ref('compact'),
      isMobile: ref(false),
      showAllDetails: ref(true),
    })

    expect(detailFields.value.map((field) => field.key)).toEqual(['id', 'reason'])
  })

  it('详情将空字符串显示为占位符', () => {
    const wrapper = mount(RecordDetailDescriptions, {
      props: {
        row: { file_path: '' },
        fields: [
          {
            key: 'file_path',
            label: '文件路径',
            value: (row) => (row as { file_path: string }).file_path,
          },
        ],
      },
      global: {
        stubs: {
          ElDescriptions: { template: '<section><slot /></section>' },
          ElDescriptionsItem: { template: '<div><slot /></div>' },
        },
      },
    })

    expect(wrapper.find('.record-detail__value').text()).toBe('-')
  })

  it('将可复制详情字段的复制按钮紧邻字段标签渲染而非放在值行内', () => {
    const wrapper = mount(RecordDetailDescriptions, {
      props: {
        row: { file_path: '/media/movie.mkv', fail_reason: '', status: '已完成' },
        copyableKeys: ['file_path', 'fail_reason'],
        fields: [
          {
            key: 'file_path',
            label: '文件路径',
            value: (row) => (row as { file_path: string }).file_path,
          },
          {
            key: 'fail_reason',
            label: '失败原因',
            value: (row) => (row as { fail_reason: string }).fail_reason,
          },
          {
            key: 'status',
            label: '状态',
            value: (row) => (row as { status: string }).status,
          },
        ],
      },
      global: {
        plugins: [ElementPlus],
      },
    })

    const labels = wrapper.findAll('.el-descriptions__label')
    const contents = wrapper.findAll('.el-descriptions__content')

    const pathLabel = labels.find((cell) => cell.text().includes('文件路径'))!
    const reasonLabel = labels.find((cell) => cell.text().includes('失败原因'))!
    const statusLabel = labels.find((cell) => cell.text().includes('状态'))!

    const pathCopy = pathLabel.findComponent(CopyTextButton)
    expect(pathCopy.exists()).toBe(true)
    expect(pathCopy.props('iconOnly')).toBe(true)
    expect(pathCopy.props('ariaLabel')).toBe('复制文件路径')
    expect(pathCopy.props('text')).toBe('/media/movie.mkv')
    expect(pathLabel.find('.record-detail__label').exists()).toBe(true)

    expect(reasonLabel.findComponent(CopyTextButton).exists()).toBe(false)
    expect(statusLabel.findComponent(CopyTextButton).exists()).toBe(false)

    expect(wrapper.findAll('.record-detail__row')).toHaveLength(3)
    for (const content of contents) {
      expect(content.findComponent(CopyTextButton).exists()).toBe(false)
    }
  })

  it('行操作只渲染可见按钮，禁用项不可触发，点击回传操作键与当前行', async () => {
    const row: ActionRow = { id: 1, locked: true }
    const actions: RecordAction<unknown>[] = [
      { key: 'detail', label: '详情' },
      { key: 'retry', label: '重试', visible: (item) => !(item as ActionRow).locked },
      {
        key: 'delete',
        label: '删除',
        type: 'danger',
        disabled: (item) => (item as ActionRow).locked,
      },
    ]
    const wrapper = mount(RecordActionButtons, {
      props: { row, actions },
      global: { plugins: [ElementPlus] },
    })

    const buttons = wrapper.findAll('button')
    expect(buttons.map((button) => button.text())).toEqual(['详情', '删除'])
    expect(buttons[1]?.attributes('disabled')).toBeDefined()

    await buttons[1]?.trigger('click')
    expect(wrapper.emitted('action')).toBeUndefined()

    await buttons[0]?.trigger('click')
    expect(wrapper.emitted('action')).toEqual([[{ actionKey: 'detail', row }]])
  })

  it('内置 .qms-table 挂在内层 el-table 上并暴露 clearSelection 清除真实选中态', async () => {
    const rows = [
      { id: 1, name: '记录 1' },
      { id: 2, name: '记录 2' },
    ]
    const columns: RecordColumn<unknown>[] = [{ key: 'name', label: '名称', priority: 'primary' }]
    const wrapper = mount(ResponsiveRecordTable, {
      props: {
        rows,
        columns,
        rowKey: (row: unknown) => (row as { id: number }).id,
        showSelection: true,
      },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()

    expect(wrapper.classes()).not.toContain('qms-table')
    expect(wrapper.get('.el-table').classes()).toContain('qms-table')

    const checkbox = wrapper.findAll('.el-table__body-wrapper .el-checkbox__original')[0]!
    await checkbox.setValue(true)
    expect((checkbox.element as HTMLInputElement).checked).toBe(true)

    const exposed = wrapper.vm as unknown as { clearSelection?: () => void }
    expect(typeof exposed.clearSelection).toBe('function')
    exposed.clearSelection!()
    await wrapper.vm.$nextTick()

    expect((checkbox.element as HTMLInputElement).checked).toBe(false)
    const selectionEvents = wrapper.emitted('selectionChange')
    expect(selectionEvents?.at(-1)).toEqual([[]])
  })

  it('支持 #actions 与 #empty 自定义插槽并阻止行内确认浮层点击误触展开', async () => {
    const columns: RecordColumn<unknown>[] = [
      {
        key: 'name',
        label: '名称',
        priority: 'primary',
        detailField: { key: 'name', label: '名称', value: (row) => (row as { name: string }).name },
      },
    ]

    const emptyWrapper = mount(ResponsiveRecordTable, {
      props: {
        rows: [],
        columns,
        rowKey: (row: unknown) => (row as { id: number }).id,
      },
      slots: {
        empty: '<div class="custom-empty">空态<button type="button">查看全部</button></div>',
      },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()
    expect(emptyWrapper.find('.custom-empty').exists()).toBe(true)
    expect(emptyWrapper.text()).toContain('查看全部')

    const actionWrapper = mount(ResponsiveRecordTable, {
      props: {
        rows: [{ id: 1, name: '记录 1' }],
        columns,
        rowKey: (row: unknown) => (row as { id: number }).id,
        showAllDetails: true,
      },
      slots: {
        actions:
          '<div class="qms-inline-confirm"><button type="button" class="custom-action">自定义删除</button></div>',
      },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()
    expect(actionWrapper.find('.hidden-columns button').exists()).toBe(false)
    expect(actionWrapper.findAll('.custom-action')).toHaveLength(1)
    expect(actionWrapper.find('.custom-action').exists()).toBe(true)
    await actionWrapper.get('.qms-inline-confirm').trigger('click')
    await flushPromises()
    expect(actionWrapper.emitted('expandChange')).toBeUndefined()

    const defaultActionsWrapper = mount(ResponsiveRecordTable, {
      props: {
        rows: [{ id: 1, name: '记录 1' }],
        columns,
        actions: [{ key: 'restore', label: '恢复' }],
        rowKey: (row: unknown) => (row as { id: number }).id,
      },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()
    expect(defaultActionsWrapper.find('.hidden-columns button').exists()).toBe(false)
    expect(defaultActionsWrapper.findAll('button').map((btn) => btn.text().trim())).toEqual([
      '恢复',
    ])
  })

  it('未传 expandedRowKeys 时采用非受控模式，数据刷新后保留已展开行', async () => {
    const columns: RecordColumn<unknown>[] = [
      {
        key: 'name',
        label: '名称',
        priority: 'primary',
      },
      {
        key: 'detail',
        label: '说明',
        priority: 'detail',
        detailField: {
          key: 'detail',
          label: '说明',
          value: (row) => (row as { detail: string }).detail,
        },
      },
    ]

    const wrapper = mount(ResponsiveRecordTable, {
      props: {
        rows: [
          { id: 1, name: '备份 1', detail: '首次加载详情' },
          { id: 2, name: '备份 2', detail: '第二条详情' },
        ],
        columns,
        rowKey: (row: unknown) => (row as { id: number }).id,
      },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()

    await wrapper.findAll('.el-table__expand-icon')[0]!.trigger('click')
    await flushPromises()
    expect(wrapper.find('.record-table-expand-body').exists()).toBe(true)
    expect(wrapper.get('.record-table-expand-body').text()).toContain('首次加载详情')

    // 刷新列表为新对象引用但保留相同 rowKey 时，已展开行不应被默认空数组收起
    await wrapper.setProps({
      rows: [
        { id: 1, name: '备份 1', detail: '刷新后详情' },
        { id: 2, name: '备份 2', detail: '第二条详情' },
      ],
    })
    await flushPromises()
    expect(wrapper.find('.record-table-expand-body').exists()).toBe(true)
    expect(wrapper.get('.record-table-expand-body').text()).toContain('刷新后详情')
  })
})
