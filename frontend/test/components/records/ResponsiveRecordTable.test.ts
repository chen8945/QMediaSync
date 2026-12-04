// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { ref } from 'vue'
import { afterEach, describe, expect, it } from 'vitest'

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
})
