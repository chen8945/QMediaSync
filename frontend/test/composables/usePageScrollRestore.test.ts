// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { defineComponent, h, KeepAlive, nextTick, ref } from 'vue'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { useBackgroundRefresh } from '@/composables/useBackgroundRefresh'
import { usePageScrollRestore } from '@/composables/usePageScrollRestore'
import { usePageStateStore } from '@/stores/pageState'
import { createDeferred } from '../support/deferred'

function setupClampableMainContent(
  el: HTMLElement,
  options: {
    clientHeight?: number
    computeScrollHeight: (container: HTMLElement) => number
  },
) {
  const clientHeight = options.clientHeight ?? 400
  let storedScrollTop = 0

  const clampScrollTop = (value: number) => {
    const maxScrollTop = Math.max(0, options.computeScrollHeight(el) - clientHeight)
    if (!Number.isFinite(value)) return 0
    return Math.max(0, Math.min(value, maxScrollTop))
  }

  Object.defineProperties(el, {
    clientHeight: {
      configurable: true,
      get: () => clientHeight,
    },
    scrollHeight: {
      configurable: true,
      get: () => options.computeScrollHeight(el),
    },
    scrollTop: {
      configurable: true,
      get: () => clampScrollTop(storedScrollTop),
      set: (value: number) => {
        storedScrollTop = clampScrollTop(Number(value))
      },
    },
  })
}

const createRows = (count = 30) => Array.from({ length: count }, (_, index) => `row-${index + 1}`)

const computeMainContentScrollHeight = (container: HTMLElement) => {
  if (container.querySelector('.test-list-page')) {
    const rowCount = container.querySelectorAll('[data-scroll-row]').length
    return 160 + rowCount * 40
  }
  if (container.querySelector('[data-other-tall]')) {
    return 1200
  }
  return 160
}

enableAutoUnmount(afterEach)

describe('usePageScrollRestore', () => {
  beforeEach(() => {
    sessionStorage.clear()
  })

  it('KeepAlive 命中缓存且 hasLoaded 已为 true 时，在 onActivated nextTick 立即恢复', async () => {
    const pinia = createPinia()
    let mountCount = 0

    const ListPage = defineComponent({
      name: 'CachedListPage',
      setup() {
        mountCount += 1
        const containerRef = ref<HTMLElement | null>(null)
        const rows = ref<string[]>([])
        const { hasLoaded, runRefresh } = useBackgroundRefresh()
        usePageScrollRestore({
          pageKey: 'cached-list',
          getScrollContainer: () =>
            containerRef.value?.closest<HTMLElement>('.main-content') ?? null,
          isReady: () => hasLoaded.value,
        })

        void runRefresh(async () => {
          rows.value = createRows(30)
        })

        return () =>
          h(
            'div',
            { ref: containerRef, class: 'test-list-page' },
            rows.value.map((row) => h('div', { key: row, 'data-scroll-row': 'true' }, row)),
          )
      },
    })

    const OtherPage = defineComponent({
      name: 'CachedOtherPage',
      setup() {
        return () => h('div', { 'data-other-tall': 'true' }, 'other')
      },
    })

    const activeView = ref<'list' | 'other'>('list')
    const Host = defineComponent({
      setup() {
        return () =>
          h('div', { class: 'main-content' }, [
            h(KeepAlive, { max: 2 }, () =>
              activeView.value === 'list' ? h(ListPage) : h(OtherPage),
            ),
          ])
      },
    })

    const wrapper = mount(Host, { global: { plugins: [pinia] } })
    const mainContent = wrapper.get('.main-content').element as HTMLElement
    setupClampableMainContent(mainContent, { computeScrollHeight: computeMainContentScrollHeight })

    await flushPromises()
    mainContent.scrollTop = 640

    activeView.value = 'other'
    await flushPromises()
    mainContent.scrollTop = 180
    expect(mainContent.scrollTop).toBe(180)

    activeView.value = 'list'
    await nextTick()
    await nextTick()

    expect(mountCount).toBe(1)
    expect(mainContent.scrollTop).toBe(640)
  })

  it('cancelPendingRestore() 会取消挂起及排入 nextTick 的过期恢复', async () => {
    const pinia = createPinia()
    const pageStateStore = usePageStateStore(pinia)
    pageStateStore.setScrollTop('cancel-list', 640)

    const delayedRows = createDeferred<string[]>()
    let triggerCancel!: () => void

    const ListPage = defineComponent({
      name: 'CancelRestoreListPage',
      setup() {
        const containerRef = ref<HTMLElement | null>(null)
        const rows = ref<string[]>([])
        const { hasLoaded, runRefresh } = useBackgroundRefresh()
        const { cancelPendingRestore } = usePageScrollRestore({
          pageKey: 'cancel-list',
          getScrollContainer: () =>
            containerRef.value?.closest<HTMLElement>('.main-content') ?? null,
          isReady: () => hasLoaded.value,
        })
        triggerCancel = cancelPendingRestore

        void runRefresh(async () => {
          rows.value = await delayedRows.promise
        })

        return () =>
          h(
            'div',
            { ref: containerRef, class: 'test-list-page' },
            rows.value.map((row) => h('div', { key: row, 'data-scroll-row': 'true' }, row)),
          )
      },
    })

    const Host = defineComponent({
      setup() {
        return () =>
          h('div', { class: 'main-content' }, [h(KeepAlive, { max: 1 }, () => h(ListPage))])
      },
    })

    const wrapper = mount(Host, { global: { plugins: [pinia] } })
    const mainContent = wrapper.get('.main-content').element as HTMLElement
    setupClampableMainContent(mainContent, { computeScrollHeight: computeMainContentScrollHeight })

    await nextTick()
    await nextTick()
    expect(mainContent.scrollTop).toBe(0)

    // 切页 / 切筛选触发取消后，列表渲染完成不再恢复旧页的 640
    triggerCancel()
    delayedRows.resolve(createRows(30))
    await flushPromises()

    expect(wrapper.findAll('[data-scroll-row]')).toHaveLength(30)
    expect(mainContent.scrollTop).toBe(0)
  })
})
