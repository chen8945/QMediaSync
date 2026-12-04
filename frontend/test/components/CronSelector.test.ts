// @vitest-environment happy-dom
import { defineComponent, nextTick, ref } from 'vue'
import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'

import CronSelector from '@/components/common/CronSelector.vue'

const globalStubs = {
  ElSelect: {
    props: ['modelValue'],
    emits: ['update:modelValue', 'change'],
    template: `
      <select
        data-test="cron-preset"
        :value="modelValue"
        @change="$emit('update:modelValue', $event.target.value); $emit('change', $event.target.value)"
      >
        <slot />
      </select>
    `,
  },
  ElOption: {
    props: ['label', 'value'],
    template: '<option :value="value">{{ label }}</option>',
  },
  ElInput: {
    props: ['modelValue'],
    emits: ['update:modelValue', 'input'],
    template: `
      <input
        data-test="custom-cron"
        :value="modelValue"
        @input="$emit('update:modelValue', $event.target.value); $emit('input', $event.target.value)"
      />
    `,
  },
}

describe('CronSelector', () => {
  it('切换预设后再切回自定义时恢复父组件保存的自定义 Cron', async () => {
    const Harness = defineComponent({
      components: { CronSelector },
      setup() {
        const cron = ref('15 1 * * *')
        const customCron = ref('15 1 * * *')
        return { cron, customCron }
      },
      template: '<CronSelector v-model="cron" v-model:custom-value="customCron" />',
    })

    const wrapper = mount(Harness, {
      global: { stubs: globalStubs },
    })
    await nextTick()

    await wrapper.get('[data-test="custom-cron"]').setValue('10 5 * * *')
    expect((wrapper.vm as unknown as { cron: string; customCron: string }).customCron).toBe(
      '10 5 * * *',
    )

    await wrapper.get('[data-test="cron-preset"]').setValue('0 3 * * *')
    expect((wrapper.vm as unknown as { cron: string; customCron: string }).cron).toBe('0 3 * * *')

    await wrapper.get('[data-test="cron-preset"]').setValue('custom')

    expect((wrapper.vm as unknown as { cron: string; customCron: string }).cron).toBe('10 5 * * *')
  })

  it('自定义草稿等于预设值时切回自定义也同步实际 Cron', async () => {
    const Harness = defineComponent({
      components: { CronSelector },
      setup() {
        const cron = ref('0 3 * * *')
        const customCron = ref('0 3 * * *')
        return { cron, customCron }
      },
      template: '<CronSelector v-model="cron" v-model:custom-value="customCron" />',
    })

    const wrapper = mount(Harness, {
      global: { stubs: globalStubs },
    })
    await nextTick()

    await wrapper.get('[data-test="cron-preset"]').setValue('0 */4 * * *')
    expect((wrapper.vm as unknown as { cron: string; customCron: string }).cron).toBe('0 */4 * * *')

    await wrapper.get('[data-test="cron-preset"]').setValue('custom')

    expect((wrapper.vm as unknown as { cron: string; customCron: string }).cron).toBe('0 3 * * *')
  })

  it('调用 syncFromModel 可将自定义态还原回预设下拉态，并支持无参同步当前 modelValue', async () => {
    const Harness = defineComponent({
      components: { CronSelector },
      setup() {
        const cron = ref('0 3 * * *')
        const customCron = ref('0 3 * * *')
        const selectorRef = ref<InstanceType<typeof CronSelector> | null>(null)
        return { cron, customCron, selectorRef }
      },
      template:
        '<CronSelector ref="selectorRef" v-model="cron" v-model:custom-value="customCron" />',
    })

    const wrapper = mount(Harness, {
      global: { stubs: globalStubs },
    })
    await nextTick()

    const vm = wrapper.vm as unknown as {
      cron: string
      customCron: string
      selectorRef: { syncFromModel: (value?: string) => void } | null
    }

    // 切到自定义并修改
    await wrapper.get('[data-test="cron-preset"]').setValue('custom')
    await wrapper.get('[data-test="custom-cron"]').setValue('15 4 * * *')
    expect(wrapper.find('[data-test="custom-cron"]').exists()).toBe(true)

    // 模拟放弃更改：同步改回预设值并带参调用 syncFromModel
    vm.cron = '0 3 * * *'
    vm.customCron = '0 3 * * *'
    vm.selectorRef?.syncFromModel('0 3 * * *')
    await nextTick()

    expect((wrapper.get('[data-test="cron-preset"]').element as HTMLSelectElement).value).toBe(
      '0 3 * * *',
    )
    expect(wrapper.find('[data-test="custom-cron"]').exists()).toBe(false)

    // 仅切到自定义（未改变 modelValue），无参调用 syncFromModel 也应还原回预设态
    await wrapper.get('[data-test="cron-preset"]').setValue('custom')
    expect(wrapper.find('[data-test="custom-cron"]').exists()).toBe(true)
    vm.selectorRef?.syncFromModel()
    await nextTick()

    expect((wrapper.get('[data-test="cron-preset"]').element as HTMLSelectElement).value).toBe(
      '0 3 * * *',
    )
    expect(wrapper.find('[data-test="custom-cron"]').exists()).toBe(false)

    // 传非预设值应切回自定义并同步 customValue
    vm.selectorRef?.syncFromModel('30 6 * * *')
    await nextTick()
    expect((wrapper.get('[data-test="cron-preset"]').element as HTMLSelectElement).value).toBe(
      'custom',
    )
    expect(vm.customCron).toBe('30 6 * * *')
  })
})
