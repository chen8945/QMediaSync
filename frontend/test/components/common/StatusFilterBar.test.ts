// @vitest-environment happy-dom
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { defineComponent, h, KeepAlive, nextTick, ref } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'

import StatusFilterBar, { type StatusFilterOption } from '@/components/common/StatusFilterBar.vue'
import { extractRule } from '../../support/css'

enableAutoUnmount(afterEach)

const primaryOptions: StatusFilterOption<number>[] = [
  { label: '全部', value: -1 },
  { label: '等待中', value: 0 },
  { label: '已完成', value: 2 },
]

const moreOptions: StatusFilterOption<number>[] = [
  { label: '待后处理', value: 5 },
  { label: '已取消', value: 6, disabled: true },
]

describe('StatusFilterBar', () => {
  it('桌面端选中更多状态时清除主分段高亮并激活下拉触发器，点回主分段后恢复', async () => {
    const wrapper = mount(StatusFilterBar, {
      props: {
        modelValue: -1,
        options: primaryOptions,
        moreOptions,
        moreLabel: '更多状态',
        isMobile: false,
      },
      global: { plugins: [ElementPlus] },
    })

    const segmented = wrapper.getComponent({ name: 'ElSegmented' })
    const dropdown = wrapper.getComponent({ name: 'ElDropdown' })
    expect(segmented.props('modelValue')).toBe(-1)
    expect(wrapper.get('.more-status-trigger').classes()).not.toContain('is-active')
    expect(wrapper.get('.more-status-trigger').text()).toContain('更多状态')
    expect(wrapper.get('.more-status-caret').classes()).not.toContain('is-open')

    dropdown.vm.$emit('visible-change', true)
    await nextTick()
    expect(wrapper.get('.more-status-caret').classes()).toContain('is-open')

    dropdown.vm.$emit('visible-change', false)
    await nextTick()
    expect(wrapper.get('.more-status-caret').classes()).not.toContain('is-open')

    dropdown.vm.$emit('command', 5)
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([5])
    expect(wrapper.emitted('change')?.at(-1)).toEqual([5])

    await wrapper.setProps({ modelValue: 5 })
    await nextTick()
    expect(segmented.props('modelValue')).toBeUndefined()
    expect(wrapper.get('.more-status-trigger').classes()).toContain('is-active')
    expect(wrapper.get('.more-status-trigger').text()).toContain('待后处理')

    const allItem = wrapper
      .findAll('.el-segmented__item')
      .find((item) => item.text().trim() === '全部')!
    await allItem.get('input').setValue(true)
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([-1])
    expect(wrapper.emitted('change')?.at(-1)).toEqual([-1])

    await wrapper.setProps({ modelValue: -1 })
    await nextTick()
    expect(segmented.props('modelValue')).toBe(-1)
    expect(wrapper.get('.more-status-trigger').classes()).not.toContain('is-active')
    expect(wrapper.get('.more-status-trigger').text()).toContain('更多状态')
  })

  it('移动端 select 模式合并主选项与更多选项并透传变更事件', async () => {
    const wrapper = mount(StatusFilterBar, {
      props: {
        modelValue: -1,
        options: primaryOptions,
        moreOptions,
        selectPrefix: '状态',
        isMobile: true,
        mobileMode: 'select',
      },
      global: { plugins: [ElementPlus] },
    })

    expect(wrapper.findComponent({ name: 'ElSegmented' }).exists()).toBe(false)
    expect(wrapper.findComponent({ name: 'ElDropdown' }).exists()).toBe(false)

    const select = wrapper.getComponent({ name: 'ElSelect' })
    expect(wrapper.get('.qms-status-filter-bar__prefix').text()).toBe('状态')
    const optionItems = wrapper.findAllComponents({ name: 'ElOption' })
    const optionValues = optionItems.map((option) => [option.props('value'), option.props('label')])
    expect(optionValues).toEqual([
      [-1, '全部'],
      [0, '等待中'],
      [2, '已完成'],
      [5, '待后处理'],
      [6, '已取消'],
    ])
    expect(optionItems[4]?.props('disabled')).toBe(true)

    select.vm.$emit('update:modelValue', 5)
    select.vm.$emit('change', 5)
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')).toEqual([[5]])
    expect(wrapper.emitted('change')).toEqual([[5]])
  })

  it('移动端 select 模式为空字符串选项映射哨兵值以展示「全部」，选中后还原空字符串', async () => {
    const stringOptions: StatusFilterOption<string>[] = [
      { label: '全部', value: '' },
      { label: '已整理', value: 'renamed' },
    ]
    const wrapper = mount(StatusFilterBar, {
      props: {
        modelValue: '',
        options: stringOptions,
        selectPrefix: '状态',
        isMobile: true,
        mobileMode: 'select',
      },
      global: { plugins: [ElementPlus] },
    })

    await nextTick()
    const select = wrapper.getComponent({ name: 'ElSelect' })
    const allOption = wrapper.findAllComponents({ name: 'ElOption' })[0]!
    const sentinel = allOption.props('value')

    expect(sentinel).not.toBe('')
    expect(select.props('modelValue')).toBe(sentinel)
    const selectedDisplay = wrapper.get('.el-select__placeholder')
    expect(selectedDisplay.classes()).not.toContain('is-transparent')
    expect(selectedDisplay.text().trim()).toBe('全部')

    select.vm.$emit('update:modelValue', sentinel)
    select.vm.$emit('change', sentinel)
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')).toEqual([['']])
    expect(wrapper.emitted('change')).toEqual([['']])
  })

  it('移动端 pills 模式以 radiogroup 渲染、遵守禁用态并切换选中状态', async () => {
    const wrapper = mount(StatusFilterBar, {
      props: {
        modelValue: 0,
        options: primaryOptions,
        moreOptions,
        isMobile: true,
        mobileMode: 'pills',
        ariaLabel: '任务状态筛选',
      },
      global: { plugins: [ElementPlus] },
    })

    const group = wrapper.get('[role="radiogroup"]')
    expect(group.attributes('aria-label')).toBe('任务状态筛选')

    const radios = wrapper.findAll('[role="radio"]')
    expect(radios.map((radio) => radio.text().trim())).toEqual([
      '全部',
      '等待中',
      '已完成',
      '待后处理',
      '已取消',
    ])
    expect(radios[1]?.attributes('aria-checked')).toBe('true')
    expect(radios[1]?.classes()).toContain('qms-status-filter-pills__item')
    expect(radios[1]?.classes()).toContain('is-active')
    expect(radios[0]?.classes()).toContain('qms-status-filter-pills__item')
    expect(radios[0]?.classes()).not.toContain('is-active')
    expect(radios[4]?.attributes('disabled')).toBeDefined()

    // 禁用项不触发变更
    await radios[4]!.trigger('click')
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()

    // 切到有效选项触发 update:modelValue 与 change
    await radios[3]!.trigger('click')
    expect(wrapper.emitted('update:modelValue')).toEqual([[5]])
    expect(wrapper.emitted('change')).toEqual([[5]])
  })

  it('移动端 pills 模式计算均衡列数消除右侧灰区，并随选中项变化以 2D 滑块动画平滑定位', async () => {
    let resizeCallback: ResizeObserverCallback | null = null
    const disconnectSpy = vi.fn()
    class MockResizeObserver {
      constructor(cb: ResizeObserverCallback) {
        resizeCallback = cb
      }
      observe() {}
      unobserve() {}
      disconnect() {
        disconnectSpy()
      }
    }
    vi.stubGlobal('ResizeObserver', MockResizeObserver)

    try {
      const fiveOptions: StatusFilterOption<number>[] = [
        { label: '全部 (2)', value: 0 },
        { label: '运行中 (0)', value: 1 },
        { label: '等待中 (0)', value: 2 },
        { label: '空闲 (2)', value: 3 },
        { label: '定时同步 (0)', value: 4 },
      ]

      const wrapper = mount(StatusFilterBar, {
        props: {
          modelValue: 0,
          options: fiveOptions,
          isMobile: true,
          mobileMode: 'pills',
        },
        global: { plugins: [ElementPlus] },
      })

      const track = wrapper.get('[role="radiogroup"]')
      const trackEl = track.element as HTMLElement
      let mockTrackWidth = 353
      Object.defineProperty(trackEl, 'clientWidth', {
        configurable: true,
        get: () => mockTrackWidth,
      })

      const radios = wrapper.findAll('[role="radio"]')
      const wrappedLayout = [
        { x: 3, y: 3, w: 113, h: 28 },
        { x: 119, y: 3, w: 113, h: 28 },
        { x: 235, y: 3, w: 115, h: 28 },
        { x: 3, y: 34, w: 172, h: 28 },
        { x: 178, y: 34, w: 172, h: 28 },
      ]
      const singleRowLayout = [
        { x: 3, y: 3, w: 116, h: 28 },
        { x: 122, y: 3, w: 116, h: 28 },
        { x: 241, y: 3, w: 116, h: 28 },
        { x: 360, y: 3, w: 116, h: 28 },
        { x: 479, y: 3, w: 118, h: 28 },
      ]

      let isWide = false
      radios.forEach((radio, index) => {
        const buttonEl = radio.element as HTMLElement
        const labelEl = buttonEl.querySelector('.qms-status-filter-pills__label') as HTMLElement
        Object.defineProperty(labelEl, 'offsetWidth', {
          configurable: true,
          get: () => 72,
        })
        Object.defineProperty(buttonEl, 'offsetLeft', {
          configurable: true,
          get: () => (isWide ? singleRowLayout : wrappedLayout)[index]!.x,
        })
        Object.defineProperty(buttonEl, 'offsetTop', {
          configurable: true,
          get: () => (isWide ? singleRowLayout : wrappedLayout)[index]!.y,
        })
        Object.defineProperty(buttonEl, 'offsetWidth', {
          configurable: true,
          get: () => (isWide ? singleRowLayout : wrappedLayout)[index]!.w,
        })
        Object.defineProperty(buttonEl, 'offsetHeight', {
          configurable: true,
          get: () => (isWide ? singleRowLayout : wrappedLayout)[index]!.h,
        })
      })

      expect(resizeCallback).not.toBeNull()
      resizeCallback!([], {} as ResizeObserver)
      await flushPromises()

      expect(track.classes()).toContain('qms-status-filter-pills--wrapped')
      expect(track.classes()).toContain('has-thumb')
      expect(trackEl.style.getPropertyValue('--qms-pills-cols')).toBe('3')

      const thumb = wrapper.get('.qms-status-filter-pills__thumb')
      expect(thumb.classes()).not.toContain('is-animated')
      expect((thumb.element as HTMLElement).style.width).toBe('113px')
      expect((thumb.element as HTMLElement).style.height).toBe('28px')
      expect((thumb.element as HTMLElement).style.transform).toBe('translate3d(3px, 3px, 0)')

      // 切换选中项到第二行第 5 项时，滑块开启过渡并滑向新位置
      await wrapper.setProps({ modelValue: 4 })
      await flushPromises()
      expect(thumb.classes()).toContain('is-animated')
      expect((thumb.element as HTMLElement).style.width).toBe('172px')
      expect((thumb.element as HTMLElement).style.height).toBe('28px')
      expect((thumb.element as HTMLElement).style.transform).toBe('translate3d(178px, 34px, 0)')

      // 容器拓宽至单行足够容纳时清除多列标记并取消缩放过渡
      isWide = true
      mockTrackWidth = 600
      resizeCallback!([], {} as ResizeObserver)
      await flushPromises()
      expect(track.classes()).not.toContain('qms-status-filter-pills--wrapped')
      expect(trackEl.style.getPropertyValue('--qms-pills-cols')).toBe('')
      expect(thumb.classes()).not.toContain('is-animated')
      expect((thumb.element as HTMLElement).style.transform).toBe('translate3d(479px, 3px, 0)')

      wrapper.unmount()
      expect(disconnectSpy).toHaveBeenCalledTimes(1)
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('移动端 pills 首次定位后通过帧回调预激活滑块过渡，且等价 options 重建引用不打断滑动动画', async () => {
    const rafQueue: FrameRequestCallback[] = []
    const cancelRafSpy = vi.fn()
    let nextFrameId = 1
    vi.stubGlobal('requestAnimationFrame', (cb: FrameRequestCallback) => {
      rafQueue.push(cb)
      return nextFrameId++
    })
    vi.stubGlobal('cancelAnimationFrame', cancelRafSpy)

    const flushRaf = async () => {
      const pending = rafQueue.splice(0, rafQueue.length)
      for (const cb of pending) {
        cb(16)
      }
      await nextTick()
    }

    let resizeCallback: ResizeObserverCallback | null = null
    class MockResizeObserver {
      constructor(cb: ResizeObserverCallback) {
        resizeCallback = cb
      }
      observe() {}
      unobserve() {}
      disconnect() {}
    }
    vi.stubGlobal('ResizeObserver', MockResizeObserver)

    try {
      const makeOptions = (): StatusFilterOption<number>[] => [
        { label: '全部 (3)', value: 0 },
        { label: '运行中 (1)', value: 1 },
        { label: '已完成 (2)', value: 2 },
      ]

      const wrapper = mount(StatusFilterBar, {
        props: {
          modelValue: 0,
          options: makeOptions(),
          isMobile: true,
          mobileMode: 'pills',
        },
        global: { plugins: [ElementPlus] },
      })

      const trackEl = wrapper.get('[role="radiogroup"]').element as HTMLElement
      Object.defineProperty(trackEl, 'clientWidth', { configurable: true, get: () => 320 })
      const radios = wrapper.findAll('[role="radio"]')
      radios.forEach((radio, index) => {
        const buttonEl = radio.element as HTMLElement
        const labelEl = buttonEl.querySelector('.qms-status-filter-pills__label') as HTMLElement
        Object.defineProperty(labelEl, 'offsetWidth', { configurable: true, get: () => 60 })
        Object.defineProperty(buttonEl, 'offsetLeft', {
          configurable: true,
          get: () => 3 + index * 105,
        })
        Object.defineProperty(buttonEl, 'offsetTop', { configurable: true, get: () => 3 })
        Object.defineProperty(buttonEl, 'offsetWidth', { configurable: true, get: () => 102 })
        Object.defineProperty(buttonEl, 'offsetHeight', { configurable: true, get: () => 28 })
      })

      resizeCallback!([], {} as ResizeObserver)
      await flushPromises()

      const thumb = wrapper.get('.qms-status-filter-pills__thumb')
      // 初始定位当帧无动画（避免挂载滑入抖动）
      expect(thumb.classes()).not.toContain('is-animated')

      // 两帧后自动预激活 .is-animated，使首次点击即可直接滑动
      await flushRaf()
      expect(thumb.classes()).not.toContain('is-animated')
      await flushRaf()
      expect(thumb.classes()).toContain('is-animated')

      // 重建等价 options 引用同时切换 modelValue，不应被 watch 重置为非动画态
      await wrapper.setProps({
        options: makeOptions(),
        modelValue: 2,
      })
      await flushPromises()
      expect(thumb.classes()).toContain('is-animated')
      expect((thumb.element as HTMLElement).style.transform).toBe('translate3d(213px, 3px, 0)')

      // 触发 resize 排队后立即卸载，应取消挂起帧回调
      resizeCallback!([], {} as ResizeObserver)
      await flushPromises()
      wrapper.unmount()
      expect(cancelRafSpy).toHaveBeenCalled()
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('从桌面切换到移动端 pills 模式（同帧双 watcher）与 KeepAlive 失活/重激活时滑块与观察器无竞态', async () => {
    const disconnectSpy = vi.fn()
    const observeSpy = vi.fn()
    const wrappedLayout = [
      { x: 3, y: 3, w: 113, h: 28 },
      { x: 119, y: 3, w: 113, h: 28 },
      { x: 235, y: 3, w: 115, h: 28 },
      { x: 3, y: 34, w: 172, h: 28 },
      { x: 178, y: 34, w: 172, h: 28 },
    ]
    const installGeometryMocks = (trackEl: HTMLElement) => {
      Object.defineProperty(trackEl, 'clientWidth', { configurable: true, get: () => 353 })
      const radios = Array.from(trackEl.querySelectorAll<HTMLElement>('[role="radio"]'))
      radios.forEach((buttonEl, index) => {
        const isWrapped = () => trackEl.classList.contains('qms-status-filter-pills--wrapped')
        const labelEl = buttonEl.querySelector('.qms-status-filter-pills__label') as HTMLElement
        Object.defineProperty(labelEl, 'offsetWidth', { configurable: true, get: () => 72 })
        Object.defineProperty(buttonEl, 'offsetLeft', {
          configurable: true,
          get: () => (isWrapped() ? wrappedLayout[index]!.x : 3 + index * 90),
        })
        Object.defineProperty(buttonEl, 'offsetTop', {
          configurable: true,
          get: () => (isWrapped() ? wrappedLayout[index]!.y : 3),
        })
        Object.defineProperty(buttonEl, 'offsetWidth', {
          configurable: true,
          get: () => (isWrapped() ? wrappedLayout[index]!.w : 88),
        })
        Object.defineProperty(buttonEl, 'offsetHeight', {
          configurable: true,
          get: () => (isWrapped() ? wrappedLayout[index]!.h : 28),
        })
      })
    }

    class MockResizeObserver {
      private watchingPills = false
      observe(target: Element) {
        if (!target.classList.contains('qms-status-filter-pills')) return
        this.watchingPills = true
        observeSpy(target)
        installGeometryMocks(target as HTMLElement)
      }
      unobserve() {}
      disconnect() {
        if (this.watchingPills) {
          this.watchingPills = false
          disconnectSpy()
        }
      }
    }
    vi.stubGlobal('ResizeObserver', MockResizeObserver)

    try {
      const fiveOptions: StatusFilterOption<number>[] = [
        { label: '全部 (2)', value: 0 },
        { label: '运行中 (0)', value: 1 },
        { label: '等待中 (0)', value: 2 },
        { label: '空闲 (2)', value: 3 },
        { label: '定时同步 (0)', value: 4 },
      ]
      const active = ref(true)
      const isMobile = ref(false)
      const modelValue = ref(4)

      const Host = defineComponent({
        setup: () => () =>
          h(KeepAlive, () =>
            active.value
              ? h(StatusFilterBar, {
                  modelValue: modelValue.value,
                  options: fiveOptions,
                  isMobile: isMobile.value,
                  mobileMode: 'pills',
                })
              : h('div', { class: 'other-view' }),
          ),
      })

      const wrapper = mount(Host, { global: { plugins: [ElementPlus] } })
      await flushPromises()
      expect(observeSpy).not.toHaveBeenCalled()

      // 同帧从桌面切换到移动端 pills：不应使用折行前的旧位置覆盖滑块
      isMobile.value = true
      await nextTick()
      await flushPromises()

      expect(observeSpy).toHaveBeenCalledTimes(1)
      const track = wrapper.get('[role="radiogroup"]')
      expect(track.classes()).toContain('qms-status-filter-pills--wrapped')
      expect((track.element as HTMLElement).style.getPropertyValue('--qms-pills-cols')).toBe('3')
      const thumbEl = wrapper.get('.qms-status-filter-pills__thumb').element as HTMLElement
      expect(thumbEl.style.width).toBe('172px')
      expect(thumbEl.style.transform).toBe('translate3d(178px, 34px, 0)')

      // KeepAlive 失活时断开 ResizeObserver，重激活时重新挂载观察器
      active.value = false
      await nextTick()
      await flushPromises()
      expect(disconnectSpy).toHaveBeenCalledTimes(1)

      active.value = true
      await nextTick()
      await flushPromises()
      expect(observeSpy).toHaveBeenCalledTimes(2)
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('保留 .more-status-trigger.is-active 按压品牌色变量与移动端胶囊焦点层叠契约', () => {
    const statusFilterBarVue = readFileSync(
      resolve(__dirname, '../../../src/components/common/StatusFilterBar.vue'),
      'utf8',
    )
    const activeTriggerRule = extractRule(statusFilterBarVue, '.more-status-trigger.is-active')
    expect(activeTriggerRule).toContain('--el-button-active-bg-color: var(--qms-brand-soft')
    expect(activeTriggerRule).toContain('--el-button-active-border-color: var(--qms-brand-border')
    expect(activeTriggerRule).toContain('--el-button-active-text-color: var(--qms-brand')

    const pillFocusRule = extractRule(
      statusFilterBarVue,
      '.qms-status-filter-pills__item:focus-visible',
    )
    expect(pillFocusRule).toContain('z-index: 2')
  })

  it('移动端 pills 模式遵循 WAI-ARIA radiogroup：支持 roving tabindex 与方向键循环跳过禁用项', async () => {
    const wrapper = mount(StatusFilterBar, {
      attachTo: document.body,
      props: {
        modelValue: 0,
        options: [
          { label: '全部', value: 0 },
          { label: '禁用项', value: 1, disabled: true },
          { label: '进行中', value: 2 },
          { label: '已完成', value: 3 },
        ],
        isMobile: true,
        mobileMode: 'pills',
      },
      global: { plugins: [ElementPlus] },
    })

    const getRadios = () => wrapper.findAll('[role="radio"]')
    const getTabIndexes = () => getRadios().map((item) => item.attributes('tabindex'))

    // 初始仅选中项 tabindex="0"，其余为 "-1"
    expect(getTabIndexes()).toEqual(['0', '-1', '-1', '-1'])

    // 从「全部」按 ArrowRight：跳过禁用项，聚焦并选中「进行中」(2)
    ;(getRadios()[0]!.element as HTMLButtonElement).focus()
    await getRadios()[0]!.trigger('keydown', { key: 'ArrowRight' })
    expect(document.activeElement).toBe(getRadios()[2]!.element)
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([2])
    expect(wrapper.emitted('change')?.at(-1)).toEqual([2])
    await wrapper.setProps({ modelValue: 2 })
    expect(getTabIndexes()).toEqual(['-1', '-1', '0', '-1'])

    // 从「进行中」按 ArrowDown：前进到末项「已完成」(3)
    await getRadios()[2]!.trigger('keydown', { key: 'ArrowDown' })
    expect(document.activeElement).toBe(getRadios()[3]!.element)
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([3])
    await wrapper.setProps({ modelValue: 3 })
    expect(getTabIndexes()).toEqual(['-1', '-1', '-1', '0'])

    // 从末项按 ArrowRight：循环回到首项「全部」(0)
    await getRadios()[3]!.trigger('keydown', { key: 'ArrowRight' })
    expect(document.activeElement).toBe(getRadios()[0]!.element)
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([0])
    await wrapper.setProps({ modelValue: 0 })

    // 从首项按 ArrowLeft / ArrowUp：反向循环至末项「已完成」(3)，再跳过禁用项回「全部」
    await getRadios()[0]!.trigger('keydown', { key: 'ArrowLeft' })
    expect(document.activeElement).toBe(getRadios()[3]!.element)
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([3])
    await wrapper.setProps({ modelValue: 3 })

    await getRadios()[3]!.trigger('keydown', { key: 'ArrowUp' })
    expect(document.activeElement).toBe(getRadios()[2]!.element)
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([2])
    await wrapper.setProps({ modelValue: 2 })

    await getRadios()[2]!.trigger('keydown', { key: 'ArrowLeft' })
    expect(document.activeElement).toBe(getRadios()[0]!.element)
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([0])
    await wrapper.setProps({ modelValue: 0 })

    // 带修饰键（如 Alt+ArrowLeft / Cmd+ArrowRight）时不拦截浏览器导航快捷键、不切换状态且焦点留在当前胶囊
    const updateCountBeforeModifier = wrapper.emitted('update:modelValue')?.length ?? 0
    const changeCountBeforeModifier = wrapper.emitted('change')?.length ?? 0
    const modifierKeyEvents: KeyboardEventInit[] = [
      { key: 'ArrowLeft', altKey: true, cancelable: true },
      { key: 'ArrowRight', metaKey: true, cancelable: true },
      { key: 'ArrowRight', ctrlKey: true, cancelable: true },
      { key: 'ArrowLeft', shiftKey: true, cancelable: true },
    ]
    for (const eventInit of modifierKeyEvents) {
      const event = new KeyboardEvent('keydown', eventInit)
      getRadios()[0]!.element.dispatchEvent(event)
      await nextTick()
      expect(event.defaultPrevented).toBe(false)
      expect(document.activeElement).toBe(getRadios()[0]!.element)
      expect(wrapper.emitted('update:modelValue')?.length ?? 0).toBe(updateCountBeforeModifier)
      expect(wrapper.emitted('change')?.length ?? 0).toBe(changeCountBeforeModifier)
    }

    // 选中项缺失或被禁用时，tabindex="0" 回退至首个可用项
    await wrapper.setProps({ modelValue: 1 })
    expect(getTabIndexes()).toEqual(['0', '-1', '-1', '-1'])
    await wrapper.setProps({ modelValue: 999 })
    expect(getTabIndexes()).toEqual(['0', '-1', '-1', '-1'])

    // 仅剩单个可用项时按方向键不重复触发事件
    const emitCountBefore = wrapper.emitted('change')?.length ?? 0
    await wrapper.setProps({
      modelValue: 2,
      options: [
        { label: '禁用 A', value: 0, disabled: true },
        { label: '唯一可用', value: 2 },
        { label: '禁用 B', value: 3, disabled: true },
      ],
    })
    expect(getTabIndexes()).toEqual(['-1', '0', '-1'])
    await getRadios()[1]!.trigger('keydown', { key: 'ArrowRight' })
    expect(wrapper.emitted('change')?.length ?? 0).toBe(emitCountBefore)
  })
})
