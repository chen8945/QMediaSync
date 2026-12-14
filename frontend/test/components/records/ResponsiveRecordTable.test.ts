// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { h, ref } from 'vue'
import { afterEach, describe, expect, it } from 'vitest'

import CopyTextButton from '@/components/common/CopyTextButton.vue'
import RecordActionButtons from '@/components/records/RecordActionButtons.vue'
import RecordDetailDescriptions from '@/components/records/RecordDetailDescriptions.vue'
import ResponsiveRecordTable from '@/components/records/ResponsiveRecordTable.vue'
import { useResponsiveRecordTable } from '@/composables/useResponsiveRecordTable'
import type { RecordAction, RecordColumn, RecordDetailField } from '@/types/recordTable'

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

  it('遇到超出行剩余宽度的 span: 2 / span: 3 长字段时自动补全前序字段跨度，不夹窄全宽行（含 1 列回退）', async () => {
    const getRowCell = (wrapper: VueWrapper, labelText: string) => {
      const rows = wrapper.findAll('tbody tr')
      for (let i = 0; i < rows.length; i += 2) {
        const labels = rows[i]!.findAll('.el-descriptions__label')
        const contents = rows[i + 1]!.findAll('.el-descriptions__content')
        const index = labels.findIndex((cell) => cell.text().includes(labelText))
        if (index >= 0) {
          return {
            labelCell: labels[index]!,
            contentCell: contents[index]!,
            rowSize: contents.length,
          }
        }
      }
      throw new Error(`未找到详情字段: ${labelText}`)
    }

    const textField = (
      key: string,
      label: string,
      extra?: Partial<RecordDetailField<unknown>>,
    ): RecordDetailField<unknown> => ({
      key,
      label,
      value: (row) => (row as Record<string, string>)[key] ?? '-',
      ...extra,
    })

    const scrapeFields: RecordDetailField<unknown>[] = [
      textField('status', '文件状态'),
      textField('path', '文件路径', { span: 2, isLongText: true }),
      textField('tmdb_id', 'TMDB ID'),
      textField('year', '年份'),
      textField('failed_reason', '失败原因', { span: 2, isLongText: true }),
    ]

    const twoColWrapper = mount(RecordDetailDescriptions, {
      props: {
        row: {
          status: '刮削失败',
          path: '/media/movies/Inception.2010.mkv',
          tmdb_id: '27205',
          year: '2010',
          failed_reason: '超时',
        },
        fields: scrapeFields,
        columns: 2,
      },
      global: { plugins: [ElementPlus] },
    })

    const scrapeStatus = getRowCell(twoColWrapper, '文件状态')
    expect(scrapeStatus.rowSize).toBe(1)
    expect((scrapeStatus.contentCell.element as HTMLTableCellElement).colSpan).toBe(2)

    const scrapePath = getRowCell(twoColWrapper, '文件路径')
    expect(scrapePath.rowSize).toBe(1)
    expect((scrapePath.labelCell.element as HTMLTableCellElement).colSpan).toBe(2)
    expect((scrapePath.contentCell.element as HTMLTableCellElement).colSpan).toBe(2)

    const tmdb = getRowCell(twoColWrapper, 'TMDB ID')
    const year = getRowCell(twoColWrapper, '年份')
    expect(tmdb.rowSize).toBe(2)
    expect((tmdb.contentCell.element as HTMLTableCellElement).colSpan).toBe(1)
    expect((year.contentCell.element as HTMLTableCellElement).colSpan).toBe(1)

    const scrapeReason = getRowCell(twoColWrapper, '失败原因')
    expect(scrapeReason.rowSize).toBe(1)
    expect((scrapeReason.contentCell.element as HTMLTableCellElement).colSpan).toBe(2)

    const backupFields: RecordDetailField<unknown>[] = [
      textField('id', 'ID'),
      textField('status', '任务状态'),
      textField('backup_type', '类型'),
      textField('file_status', '备份文件'),
      textField('file_path', '文件路径', { span: 3, isLongText: true }),
      textField('created_reason', '原因', { span: 3, isLongText: true }),
    ]

    const threeColWrapper = mount(RecordDetailDescriptions, {
      props: {
        row: {
          id: '12',
          status: '已完成',
          backup_type: '手动',
          file_status: '有效',
          file_path: '/data/backups/backup-12.zip',
          created_reason: '手动备份',
        },
        fields: backupFields,
        columns: 3,
      },
      global: { plugins: [ElementPlus] },
    })

    for (const label of ['ID', '任务状态', '类型']) {
      const cell = getRowCell(threeColWrapper, label)
      expect(cell.rowSize).toBe(3)
      expect((cell.contentCell.element as HTMLTableCellElement).colSpan).toBe(1)
    }

    const fileStatus = getRowCell(threeColWrapper, '备份文件')
    expect(fileStatus.rowSize).toBe(1)
    expect((fileStatus.contentCell.element as HTMLTableCellElement).colSpan).toBe(3)

    const backupPath = getRowCell(threeColWrapper, '文件路径')
    expect(backupPath.rowSize).toBe(1)
    expect((backupPath.labelCell.element as HTMLTableCellElement).colSpan).toBe(3)
    expect((backupPath.contentCell.element as HTMLTableCellElement).colSpan).toBe(3)

    const reason = getRowCell(threeColWrapper, '原因')
    expect(reason.rowSize).toBe(1)
    expect((reason.contentCell.element as HTMLTableCellElement).colSpan).toBe(3)

    // 1 列模式全部回退为 span = 1
    await threeColWrapper.setProps({ columns: 1 })
    for (const field of backupFields) {
      const cell = getRowCell(threeColWrapper, field.label)
      expect(cell.rowSize).toBe(1)
      expect((cell.contentCell.element as HTMLTableCellElement).colSpan).toBe(1)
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

  it('桌面端 .hidden-columns 探测渲染不挂载展开详情体与自定义 #cell-* 插槽', async () => {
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
        rows: [{ id: 1, name: '记录 1', detail: '可见详情' }],
        columns,
        rowKey: (row: unknown) => (row as { id: number }).id,
      },
      slots: {
        'cell-name': ({ row }: { row: { name?: string } }) =>
          h('span', { class: 'custom-cell-name' }, row?.name ?? 'ghost'),
      },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()

    expect(wrapper.find('.hidden-columns').exists()).toBe(true)
    expect(wrapper.find('.hidden-columns .record-table-expand-body').exists()).toBe(false)
    expect(wrapper.find('.hidden-columns .custom-cell-name').exists()).toBe(false)
    expect(wrapper.findAll('.custom-cell-name')).toHaveLength(1)
    expect(wrapper.get('.custom-cell-name').text()).toBe('记录 1')

    await wrapper.get('.el-table__expand-icon').trigger('click')
    await flushPromises()
    expect(wrapper.find('.hidden-columns .record-table-expand-body').exists()).toBe(false)
    expect(wrapper.get('.el-table__body-wrapper .record-table-expand-body').text()).toContain(
      '可见详情',
    )
  })

  it('移动端切换为 100% 单流体摘要列，防止幽灵按钮并保留勾选清理与展开能力', async () => {
    const columns: RecordColumn<unknown>[] = [
      { key: 'id', label: 'ID', priority: 'primary', width: 80 },
      { key: 'status', label: '状态', priority: 'primary', width: 110 },
      {
        key: 'path',
        label: '路径',
        priority: 'primary',
        minWidth: 260,
        detailField: {
          key: 'path',
          label: '路径',
          value: (row) => (row as { path: string }).path,
          isLongText: true,
        },
      },
      {
        key: 'detail',
        label: '附加说明',
        priority: 'detail',
        detailField: {
          key: 'detail',
          label: '附加说明',
          value: (row) => (row as { detail: string }).detail,
        },
      },
    ]

    const wrapper = mount(ResponsiveRecordTable, {
      props: {
        rows: [{ id: 7, status: '已完成', path: '/media/long/movie.mkv', detail: '单列详情内容' }],
        columns,
        actions: [{ key: 'view', label: '查看' }],
        rowKey: (row: unknown) => (row as { id: number }).id,
        isMobile: true,
        showSelection: true,
      },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()

    expect(wrapper.get('.record-table').classes()).toContain('record-table--mobile')
    const tableStyle = wrapper.get('.el-table').attributes('style') ?? ''
    expect(tableStyle).toContain('width: 100%')

    expect(wrapper.find('.hidden-columns button').exists()).toBe(false)
    expect(wrapper.findAll('.record-mobile-row')).toHaveLength(1)
    expect(wrapper.get('.record-mobile-row__head').text()).toContain('已完成')
    expect(wrapper.get('.record-mobile-row__body').text()).toContain('/media/long/movie.mkv')
    expect(
      wrapper.findAll('.record-mobile-row__actions button').map((btn) => btn.text().trim()),
    ).toEqual(['查看'])

    const checkbox = wrapper.findAll('.el-table__body-wrapper .el-checkbox__original')[0]!
    await checkbox.setValue(true)
    expect((checkbox.element as HTMLInputElement).checked).toBe(true)

    const exposed = wrapper.vm as unknown as { clearSelection?: () => void }
    exposed.clearSelection!()
    await wrapper.vm.$nextTick()
    expect((checkbox.element as HTMLInputElement).checked).toBe(false)

    await wrapper.get('.el-table__expand-icon').trigger('click')
    await flushPromises()
    expect(wrapper.get('.record-table-expand-body').text()).toContain('单列详情内容')
    expect(wrapper.find('.record-detail--single-column').exists()).toBe(true)
  })

  it('移动端无多选时隐藏冗余表头，支持无宽主标题列样式、空头隐藏与 mobile-row 插槽', async () => {
    const columnsWithTitle: RecordColumn<unknown>[] = [
      { key: 'title', label: '任务名称', priority: 'primary' },
      { key: 'status', label: '状态', priority: 'primary', width: 90 },
    ]
    const wrapper = mount(ResponsiveRecordTable, {
      props: {
        rows: [{ id: 1, title: '示例任务', status: '进行中' }],
        columns: columnsWithTitle,
        rowKey: (row: unknown) => (row as { id: number }).id,
        isMobile: true,
        showSelection: false,
      },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()

    expect(wrapper.find('.el-table__header-wrapper').exists()).toBe(false)
    expect(wrapper.get('.record-mobile-row__head-item--title').text()).toBe('示例任务')
    expect(wrapper.get('.record-mobile-row__body').text()).toContain('进行中')

    const customSlotWrapper = mount(ResponsiveRecordTable, {
      props: {
        rows: [{ id: 2, title: '自定义行' }],
        columns: [{ key: 'title', label: '名称', priority: 'primary' }],
        actions: [{ key: 'view', label: '查看' }],
        rowKey: (row: unknown) => (row as { id: number }).id,
        isMobile: true,
        showSelection: false,
      },
      slots: {
        'mobile-row': ({
          row,
          columns,
          actions,
        }: {
          row: { title: string }
          columns: RecordColumn<unknown>[]
          actions: RecordAction<unknown>[]
        }) =>
          h(
            'div',
            { class: 'custom-mobile-row' },
            `${row.title}|${columns.length}|${actions.length}`,
          ),
      },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()
    expect(customSlotWrapper.get('.custom-mobile-row').text()).toBe('自定义行|1|1')
    expect(customSlotWrapper.find('.record-mobile-row__head').exists()).toBe(false)

    // 首列有宽但超出头列阈值且无行操作时，不渲染空的 .record-mobile-row__head 容器
    const headlessWrapper = mount(ResponsiveRecordTable, {
      props: {
        rows: [{ id: 3, note: '仅正文内容' }],
        columns: [{ key: 'note', label: '备注', priority: 'primary', width: 200 }],
        rowKey: (row: unknown) => (row as { id: number }).id,
        isMobile: true,
        showSelection: false,
      },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()
    expect(headlessWrapper.find('.record-mobile-row__head').exists()).toBe(false)
    expect(headlessWrapper.get('.record-mobile-row__body').text()).toContain('仅正文内容')
  })

  it('refreshing 降暗态渲染顶部进度条并阻断旧行点击展开、行操作与勾选事件', async () => {
    const columns: RecordColumn<unknown>[] = [
      {
        key: 'name',
        label: '名称',
        priority: 'primary',
        detailField: { key: 'name', label: '名称', value: (row) => (row as { name: string }).name },
      },
    ]
    const wrapper = mount(ResponsiveRecordTable, {
      props: {
        rows: [{ id: 1, name: '旧页记录' }],
        columns,
        actions: [{ key: 'detail', label: '详情' }],
        rowKey: (row: unknown) => (row as { id: number }).id,
        showSelection: true,
        refreshing: true,
      },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()

    expect(wrapper.find('.qms-refresh-bar').exists()).toBe(true)
    expect(wrapper.get('.el-table').classes()).toContain('qms-refresh-dimmed')
    expect(wrapper.get('.el-table').attributes('inert')).toBeDefined()

    await wrapper.get('.el-table__body-wrapper .el-table__row').trigger('click')
    await wrapper.get('.el-table__body-wrapper button').trigger('click')
    await flushPromises()
    expect(wrapper.emitted('action')).toBeUndefined()
    expect(wrapper.emitted('expandChange')).toBeUndefined()

    await wrapper.setProps({ refreshing: false })
    await flushPromises()
    expect(wrapper.find('.qms-refresh-bar').exists()).toBe(false)
    expect(wrapper.get('.el-table').classes()).not.toContain('qms-refresh-dimmed')
    expect(wrapper.get('.el-table').attributes('inert')).toBeUndefined()
  })

  it('移动端头部最多展示 2 个紧凑徽章列，超出列顺延到正文区域避免拥挤', async () => {
    const columns: RecordColumn<unknown>[] = [
      { key: 'id', label: 'ID', priority: 'primary', width: 70 },
      { key: 'status', label: '状态', priority: 'primary', width: 100 },
      { key: 'source', label: '来源', priority: 'primary', width: 90 },
      { key: 'path', label: '路径', priority: 'primary', minWidth: 240 },
    ]
    const wrapper = mount(ResponsiveRecordTable, {
      props: {
        rows: [{ id: 9, status: '已完成', source: '115', path: '/media/test.mkv' }],
        columns,
        rowKey: (row: unknown) => (row as { id: number }).id,
        isMobile: true,
      },
      global: { plugins: [ElementPlus] },
    })
    await flushPromises()

    expect(wrapper.findAll('.record-mobile-row__head-item')).toHaveLength(2)
    expect(wrapper.get('.record-mobile-row__head').text()).toContain('已完成')
    expect(wrapper.get('.record-mobile-row__body').text()).toContain('来源')
    expect(wrapper.get('.record-mobile-row__body').text()).toContain('115')
  })
})
