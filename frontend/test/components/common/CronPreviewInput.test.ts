import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import CronPreviewInput, {
  DEFAULT_CRON_PRESET_EXAMPLES,
} from '@/components/common/CronPreviewInput.vue'

describe('CronPreviewInput', () => {
  it('导出 4 个标准 Cron 常用示例预设', () => {
    expect(DEFAULT_CRON_PRESET_EXAMPLES).toHaveLength(4)
    expect(DEFAULT_CRON_PRESET_EXAMPLES.map((item) => item.expr)).toEqual([
      '0 0 * * *',
      '0 */6 * * *',
      '0 2 * * *',
      '0 0 * * 0',
    ])
  })
  it('透传输入值与 blur/change 事件，展示示例与下次执行时间', async () => {
    const wrapper = mount(CronPreviewInput, {
      props: {
        modelValue: '0 2 * * *',
        placeholder: '输入 Cron',
        examples: [{ expr: '0 0 * * *', desc: '每天 0 点' }],
        times: ['2026-08-01 02:00:00', '2026-08-02 02:00:00'],
        timesLabel: '接下来 2 次执行时间：',
      },
      slots: {
        help: '<p class="custom-help">帮助提示</p>',
      },
    })

    const input = wrapper.get('input')
    expect(wrapper.get('.el-input').classes()).toContain('setting-short-input')
    expect((input.element as HTMLInputElement).value).toBe('0 2 * * *')
    await input.setValue('0 3 * * *')
    await wrapper.setProps({ modelValue: '0 3 * * *' })
    await input.trigger('blur')

    expect(wrapper.emitted('update:modelValue')).toEqual([['0 3 * * *']])
    expect(wrapper.emitted('change')).toEqual([['0 3 * * *']])
    expect(wrapper.emitted('blur')).toHaveLength(1)
    expect(wrapper.get('.custom-help').text()).toBe('帮助提示')
    expect(
      wrapper
        .find(
          '.qms-cron-preview__example-list.qms-code-example-list.qms-code-example-list--with-action',
        )
        .exists(),
    ).toBe(true)
    expect(wrapper.find('.qms-cron-preview__example-item.qms-code-example-row').exists()).toBe(true)
    expect(wrapper.get('.qms-code-example-code').text()).toBe('0 0 * * *')
    expect(wrapper.get('.qms-code-example-desc').text()).toBe('每天 0 点')
    expect(wrapper.get('.qms-code-example-desc').text()).not.toContain('- ')
    expect(wrapper.get('.qms-cron-preview__examples').text()).toContain('0 0 * * *')
    expect(wrapper.get('.qms-cron-preview__examples').text()).toContain('每天 0 点')
    expect(wrapper.get('.qms-cron-preview__times').text()).toContain('接下来 2 次执行时间：')
    expect(wrapper.get('.qms-cron-preview__times').text()).toContain('2026-08-01 02:00:00')
  })

  it('支持通过 #input 插槽替换默认输入框并保留预览区域', () => {
    const wrapper = mount(CronPreviewInput, {
      props: {
        modelValue: '0 3 * * *',
        times: ['2026-08-01 03:00:00'],
      },
      slots: {
        input:
          '<select class="custom-cron-select"><option value="0 3 * * *">03:00</option></select>',
      },
    })

    expect(wrapper.find('.custom-cron-select').exists()).toBe(true)
    expect(wrapper.find('input').exists()).toBe(false)
    expect(wrapper.get('.qms-cron-preview__times').text()).toContain('2026-08-01 03:00:00')
  })
})
