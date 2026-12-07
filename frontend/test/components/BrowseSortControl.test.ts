import { enableAutoUnmount, shallowMount } from '@vue/test-utils'
import { afterEach, describe, expect, it } from 'vitest'
import type { BrowseSortOptions, BrowseSortValue } from '@/api/files'
import BrowseSortControl from '@/components/files/BrowseSortControl.vue'
import { browseSortOptions } from '../support/browseSort'

enableAutoUnmount(afterEach)

const mountControl = (props: {
  options: BrowseSortOptions
  modelValue: BrowseSortValue
  disabled?: boolean
}) =>
  shallowMount(BrowseSortControl, {
    props,
    global: { renderStubDefaultSlot: true },
  })

describe('共享排序控件', () => {
  it('只展示上游能力支持的选项，default 隐藏方向和置顶，并按字段切换方向文案', async () => {
    const options = browseSortOptions()
    const wrapper = mountControl({ options, modelValue: options.default })

    const group = wrapper.get('.browse-sort-control')
    expect(group.attributes('role')).toBe('group')
    expect(group.attributes('aria-label')).toBe('列表排序')
    expect(wrapper.findComponent({ name: 'ElCheckbox' }).exists()).toBe(true)

    const selects = wrapper.findAllComponents({ name: 'ElSelect' })
    expect(selects).toHaveLength(2)
    expect(
      selects[0]!.findAllComponents({ name: 'ElOption' }).map((item) => item.props('value')),
    ).toEqual(['name', 'time', 'size', 'type', 'default'])
    expect(
      selects[1]!
        .findAllComponents({ name: 'ElOption' })
        .map((item) => [item.props('value'), item.props('label')]),
    ).toEqual([
      ['asc', '升序'],
      ['desc', '降序'],
    ])

    selects[0]!.vm.$emit('change', 'time')
    expect(wrapper.emitted('change')?.[0]).toEqual([
      { sort_by: 'time', sort_order: 'desc', folders_first: true },
    ])

    await wrapper.setProps({
      modelValue: { sort_by: 'time', sort_order: 'desc', folders_first: true },
    })
    expect(
      wrapper
        .findAllComponents({ name: 'ElSelect' })[1]!
        .findAllComponents({ name: 'ElOption' })
        .map((item) => [item.props('value'), item.props('label')]),
    ).toEqual([
      ['asc', '从旧到新'],
      ['desc', '从新到旧'],
    ])

    await wrapper.setProps({
      modelValue: { sort_by: 'size', sort_order: 'desc', folders_first: true },
    })
    expect(
      wrapper
        .findAllComponents({ name: 'ElSelect' })[1]!
        .findAllComponents({ name: 'ElOption' })
        .map((item) => [item.props('value'), item.props('label')]),
    ).toEqual([
      ['asc', '从小到大'],
      ['desc', '从大到小'],
    ])

    await wrapper.setProps({ modelValue: { sort_by: 'default', sort_order: 'asc' } })
    expect(wrapper.find('.browse-sort-order').exists()).toBe(false)
    expect(wrapper.findComponent({ name: 'ElCheckbox' }).exists()).toBe(false)

    await wrapper.setProps({
      options: browseSortOptions('115', 'directories'),
      modelValue: { sort_by: 'name', sort_order: 'asc' },
    })
    expect(wrapper.findComponent({ name: 'ElCheckbox' }).exists()).toBe(false)
    const directoryFieldOptions = wrapper
      .findAllComponents({ name: 'ElSelect' })[0]!
      .findAllComponents({ name: 'ElOption' })
      .map((item) => item.props('value'))
    expect(directoryFieldOptions).toEqual(['name', 'time', 'default'])
    expect(directoryFieldOptions).not.toContain('size')

    await wrapper.setProps({
      options: browseSortOptions('openlist'),
      modelValue: { sort_by: 'default', sort_order: 'asc' },
    })
    expect(wrapper.find('.browse-sort-control').exists()).toBe(false)
    expect(wrapper.text()).toContain('跟随服务端顺序')
  })

  it('处于默认排序时隐藏「恢复默认」按钮，缺省 folders_first 默认按 true 处理，禁用态透传到子控件', async () => {
    const options = browseSortOptions('115', 'files')
    const wrapper = mountControl({ options, modelValue: { ...options.default } })

    expect(wrapper.find('.browse-sort-reset').exists()).toBe(false)

    // options.default 未显式指定 folders_first 时默认按 true 处理
    await wrapper.setProps({
      options: {
        fields: ['name', 'time', 'default'],
        folders_first: true,
        default: { sort_by: 'name', sort_order: 'asc' },
      },
      modelValue: { sort_by: 'name', sort_order: 'asc' },
    })
    expect(wrapper.findComponent({ name: 'ElCheckbox' }).props('modelValue')).toBe(true)
    expect(wrapper.find('.browse-sort-reset').exists()).toBe(false)

    await wrapper.setProps({
      options,
      modelValue: { sort_by: 'name', sort_order: 'asc', folders_first: false },
    })
    expect(wrapper.find('.browse-sort-reset').exists()).toBe(true)

    await wrapper.setProps({
      modelValue: { sort_by: 'name', sort_order: 'asc', folders_first: true },
    })
    expect(wrapper.find('.browse-sort-reset').exists()).toBe(false)

    // 偏离默认后验证方向、置顶、disabled 透传与恢复默认
    await wrapper.setProps({
      modelValue: { sort_by: 'size', sort_order: 'desc', folders_first: true },
      disabled: true,
    })
    const [fieldSelect, orderSelect] = wrapper.findAllComponents({ name: 'ElSelect' })
    const checkbox = wrapper.findComponent({ name: 'ElCheckbox' })
    const resetButton = wrapper.findComponent({ name: 'ElButton' })
    expect(fieldSelect!.props('disabled')).toBe(true)
    expect(orderSelect!.props('disabled')).toBe(true)
    expect(checkbox.props('disabled')).toBe(true)
    expect(resetButton.props('disabled')).toBe(true)

    await wrapper.setProps({ disabled: false })
    orderSelect!.vm.$emit('change', 'asc')
    checkbox.vm.$emit('change', false)
    expect(wrapper.emitted('change')?.slice(-2)).toEqual([
      [{ sort_by: 'size', sort_order: 'asc', folders_first: true }],
      [{ sort_by: 'size', sort_order: 'desc', folders_first: false }],
    ])

    await wrapper.get('.browse-sort-reset').trigger('click')
    expect(wrapper.emitted('change')?.at(-1)).toEqual([options.default])
  })
})
