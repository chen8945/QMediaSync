// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { defineComponent, h, KeepAlive, nextTick, ref, type Component } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useBackgroundRefresh } from '@/composables/useBackgroundRefresh'
import { usePageScrollRestore } from '@/composables/usePageScrollRestore'
import { createAsyncRouteComponent } from '@/router/asyncRoute'
import { useAuthStore } from '@/stores/auth'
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
        const pageStateStore = usePageStateStore()
        pageStateStore.getPageState('cached-list')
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

  it('声明式上下文切换在挂起阶段取消恢复并归零 store.scrollTop，在已加载阶段仅清 store.scrollTop 不改 DOM', async () => {
    const pinia = createPinia()
    const pageStateStore = usePageStateStore(pinia)
    pageStateStore.setScrollTop('context-list', 640)

    const delayedRows = createDeferred<string[]>()
    const isMerged = ref(false)

    const ListPage = defineComponent({
      name: 'ContextSwitchListPage',
      setup() {
        const containerRef = ref<HTMLElement | null>(null)
        const rows = ref<string[]>([])
        const { hasLoaded, runRefresh } = useBackgroundRefresh()
        usePageScrollRestore({
          pageKey: 'context-list',
          getScrollContainer: containerRef,
          isReady: () => hasLoaded.value,
          getExtraContextKey: () => String(isMerged.value),
        })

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

    const OtherPage = defineComponent({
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

    await nextTick()
    await nextTick()
    expect(mainContent.scrollTop).toBe(0)

    // 挂起阶段变更筛选，应自动取消恢复并将 store.scrollTop 归零
    pageStateStore.setFilter('context-list', 'status', 'failed')
    expect(pageStateStore.getPageState('context-list').scrollTop).toBe(0)

    delayedRows.resolve(createRows(30))
    await flushPromises()
    expect(mainContent.scrollTop).toBe(0)

    // 已加载阶段先保存并切走再回到本页，使 DOM 与 store.scrollTop 均为 520
    mainContent.scrollTop = 520
    activeView.value = 'other'
    await flushPromises()
    activeView.value = 'list'
    await nextTick()
    await nextTick()
    expect(pageStateStore.getPageState('context-list').scrollTop).toBe(520)
    expect(mainContent.scrollTop).toBe(520)

    // 仅 expandedRowKeys 变化不清空 scrollTop；extraContextKey 变化仅清 store.scrollTop 不强改 DOM
    pageStateStore.setExpandedRowKeys('context-list', ['row-1'])
    expect(pageStateStore.getPageState('context-list').scrollTop).toBe(520)

    isMerged.value = true
    expect(pageStateStore.getPageState('context-list').scrollTop).toBe(0)
    expect(mainContent.scrollTop).toBe(520)
  })

  it('pendingRestore 期间触发 wheel / touchmove 手势会立即取消恢复并解绑监听，保留用户滚动位置', async () => {
    for (const gestureEvent of ['wheel', 'touchmove'] as const) {
      const pinia = createPinia()
      const pageStateStore = usePageStateStore(pinia)
      pageStateStore.setScrollTop('gesture-list', 640)

      const delayedRows = createDeferred<string[]>()
      const activeView = ref<'other' | 'list'>('other')

      const ListPage = defineComponent({
        name: 'GestureYieldListPage',
        setup() {
          const containerRef = ref<HTMLElement | null>(null)
          const rows = ref<string[]>([])
          const { hasLoaded, runRefresh } = useBackgroundRefresh()
          usePageScrollRestore({
            pageKey: 'gesture-list',
            getScrollContainer: containerRef,
            isReady: () => hasLoaded.value,
          })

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

      const OtherPage = defineComponent({
        setup() {
          return () => h('div', { 'data-other-tall': 'true' }, 'other')
        },
      })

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
      setupClampableMainContent(mainContent, {
        computeScrollHeight: () => 1200,
      })

      const addSpy = vi.spyOn(mainContent, 'addEventListener')
      const removeSpy = vi.spyOn(mainContent, 'removeEventListener')

      activeView.value = 'list'
      await nextTick()
      await nextTick()

      const boundTypes = addSpy.mock.calls.map(([type]) => type)
      expect(boundTypes).toContain('wheel')
      expect(boundTypes).toContain('touchmove')
      expect(boundTypes).not.toContain('scroll')
      for (const [, , opts] of addSpy.mock.calls) {
        expect(opts).toEqual({ passive: true })
      }

      mainContent.scrollTop = 120
      mainContent.dispatchEvent(new Event(gestureEvent))

      const removedTypes = removeSpy.mock.calls.map(([type]) => type)
      expect(removedTypes).toContain('wheel')
      expect(removedTypes).toContain('touchmove')

      delayedRows.resolve(createRows(30))
      await flushPromises()
      expect(mainContent.scrollTop).toBe(120)

      wrapper.unmount()
    }
  })

  it('先调用 usePageScrollRestore 不覆盖业务默认值，动态切换滚动容器后会重绑手势并在失活时保存新容器偏移', async () => {
    const pinia = createPinia()
    const pageStateStore = usePageStateStore(pinia)

    const delayedRows = createDeferred<string[]>()
    const useAltContainer = ref(false)
    const activeView = ref<'list' | 'other'>('list')
    let registeredDefaults!: ReturnType<typeof pageStateStore.getPageState>

    const ListPage = defineComponent({
      name: 'DynamicContainerListPage',
      setup() {
        const rows = ref<string[]>([])
        const { hasLoaded, runRefresh } = useBackgroundRefresh()
        const primaryRef = ref<HTMLElement | null>(null)
        const secondaryRef = ref<HTMLElement | null>(null)

        usePageScrollRestore({
          pageKey: 'dynamic-container',
          getScrollContainer: () => (useAltContainer.value ? secondaryRef.value : primaryRef.value),
          isReady: () => hasLoaded.value,
        })

        // 刻意晚于 usePageScrollRestore 声明业务默认值，确保不先创建空占位吞掉 defaults
        registeredDefaults = pageStateStore.getPageState('dynamic-container', {
          pageSize: 50,
          filters: { status: 'failed' },
        })
        pageStateStore.setScrollTop('dynamic-container', 640)

        void runRefresh(async () => {
          rows.value = await delayedRows.promise
        })

        return () =>
          useAltContainer.value
            ? h(
                'div',
                { key: 'b', ref: secondaryRef, class: 'scroll-box-b' },
                rows.value.map((row) => h('div', { key: row, 'data-scroll-row': 'true' }, row)),
              )
            : h(
                'div',
                { key: 'a', ref: primaryRef, class: 'scroll-box-a' },
                rows.value.map((row) => h('div', { key: row, 'data-scroll-row': 'true' }, row)),
              )
      },
    })

    const OtherPage = defineComponent({
      setup() {
        return () => h('div', { 'data-other-tall': 'true' }, 'other')
      },
    })

    const Host = defineComponent({
      setup() {
        return () =>
          h(KeepAlive, { max: 2 }, () => (activeView.value === 'list' ? h(ListPage) : h(OtherPage)))
      },
    })

    const wrapper = mount(Host, { global: { plugins: [pinia] } })
    await nextTick()

    expect(registeredDefaults.pageSize).toBe(50)
    expect(registeredDefaults.filters).toEqual({ status: 'failed' })

    const boxA = wrapper.get('.scroll-box-a').element as HTMLElement
    setupClampableMainContent(boxA, { computeScrollHeight: () => 1200 })

    const protoAddSpy = vi.spyOn(HTMLElement.prototype, 'addEventListener')
    useAltContainer.value = true
    await flushPromises()

    const boxB = wrapper.get('.scroll-box-b').element as HTMLElement
    setupClampableMainContent(boxB, { computeScrollHeight: () => 1200 })
    expect(protoAddSpy.mock.instances).toContain(boxB)
    protoAddSpy.mockRestore()

    const removeSpyB = vi.spyOn(boxB, 'removeEventListener')

    boxB.scrollTop = 180
    boxB.dispatchEvent(new Event('wheel'))
    expect(removeSpyB.mock.calls.map(([type]) => type)).toContain('wheel')

    delayedRows.resolve(createRows(30))
    await flushPromises()
    expect(boxB.scrollTop).toBe(180)

    activeView.value = 'other'
    await flushPromises()
    expect(pageStateStore.getPageState('dynamic-container').scrollTop).toBe(180)

    wrapper.unmount()
  })

  it('退出登录或 401 清空认证后，当前活跃的 KeepAlive 页面停用或卸载不会复活 pageState 与 sessionStorage', async () => {
    const pinia = createPinia()
    const authStore = useAuthStore(pinia)
    const pageStateStore = usePageStateStore(pinia)

    const ListPage = defineComponent({
      name: 'LogoutCleanupListPage',
      setup() {
        pageStateStore.getPageState('logout-list', { currentPage: 2 })
        const containerRef = ref<HTMLElement | null>(null)
        const rows = ref<string[]>([])
        const { hasLoaded, runRefresh } = useBackgroundRefresh()
        usePageScrollRestore({
          pageKey: 'logout-list',
          getScrollContainer: containerRef,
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

    const showShell = ref(true)
    const Host = defineComponent({
      setup() {
        return () =>
          showShell.value
            ? h('div', { class: 'main-content' }, [h(KeepAlive, { max: 2 }, () => h(ListPage))])
            : h('div', { class: 'login-layout' }, 'login')
      },
    })

    const wrapper = mount(Host, { global: { plugins: [pinia] } })
    const mainContent = wrapper.get('.main-content').element as HTMLElement
    setupClampableMainContent(mainContent, { computeScrollHeight: computeMainContentScrollHeight })

    await flushPromises()
    mainContent.scrollTop = 480
    expect(sessionStorage.getItem('qmediasync-page-state')).not.toBeNull()

    // 模拟退出登录 / 401 认证失效：先清认证，再切换至登录布局卸载 KeepAlive
    authStore.clearAuth()
    await nextTick()
    expect(pageStateStore.peekPageState('logout-list')).toBeUndefined()
    expect(sessionStorage.getItem('qmediasync-page-state')).toBeNull()

    showShell.value = false
    await flushPromises()
    expect(pageStateStore.peekPageState('logout-list')).toBeUndefined()
    expect(sessionStorage.getItem('qmediasync-page-state')).toBeNull()
  })

  it('KeepAlive 包裹 createAsyncRouteComponent 异步首载时仍完成 F5 恢复、首次离页保存与上下文变更归零', async () => {
    const pinia = createPinia()
    const pageStateStore = usePageStateStore(pinia)
    pageStateStore.setScrollTop('async-first-load', 640)

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/',
          component: { template: '<div />' },
          meta: { title: '异步列表', requiresAuth: false },
        },
      ],
    })
    await router.push('/')
    await router.isReady()

    const chunkDeferred = createDeferred<Component>()
    const rowsDeferred = createDeferred<string[]>()

    const RealListPage = defineComponent({
      name: 'RealAsyncListPage',
      setup() {
        const containerRef = ref<HTMLElement | null>(null)
        const rows = ref<string[]>([])
        const { hasLoaded, runRefresh } = useBackgroundRefresh()
        pageStateStore.getPageState('async-first-load')
        usePageScrollRestore({
          pageKey: 'async-first-load',
          getScrollContainer: containerRef,
          isReady: () => hasLoaded.value,
        })

        void runRefresh(async () => {
          rows.value = await rowsDeferred.promise
        })

        return () =>
          h(
            'div',
            { ref: containerRef, class: 'test-list-page' },
            rows.value.map((row) => h('div', { key: row, 'data-scroll-row': 'true' }, row)),
          )
      },
    })

    const AsyncListRoute = createAsyncRouteComponent(
      'AsyncScrollListPage',
      () => chunkDeferred.promise,
    )
    const OtherPage = defineComponent({
      name: 'AsyncScrollOtherPage',
      setup: () => () => h('div', { 'data-other-tall': 'true' }, 'other'),
    })

    const activeView = ref<'other' | 'list'>('other')
    const Host = defineComponent({
      setup: () => () =>
        h('div', { class: 'main-content' }, [
          h(KeepAlive, { include: ['AsyncScrollListPage'], max: 2 }, () =>
            activeView.value === 'list' ? h(AsyncListRoute) : h(OtherPage),
          ),
        ]),
    })

    const wrapper = mount(Host, { global: { plugins: [pinia, router] } })
    const mainContent = wrapper.get('.main-content').element as HTMLElement
    setupClampableMainContent(mainContent, { computeScrollHeight: computeMainContentScrollHeight })

    mainContent.scrollTop = 220
    expect(mainContent.scrollTop).toBe(220)

    // 首次进入懒加载路由：先显示 RouteLoading，模块就绪后挂载真实页面（Vue 3.5 仅触发 onMounted）
    activeView.value = 'list'
    await nextTick()
    expect(wrapper.find('[data-testid="route-loading"]').exists()).toBe(true)

    chunkDeferred.resolve(RealListPage)
    await flushPromises()

    // 首刷未完成前先清零前序页面滚动偏移，并保留待恢复的 640
    expect(mainContent.scrollTop).toBe(0)
    expect(pageStateStore.getPageState('async-first-load').scrollTop).toBe(640)

    // 列表就绪后准确完成 F5 恢复
    rowsDeferred.resolve(createRows(30))
    await flushPromises()
    expect(mainContent.scrollTop).toBe(640)

    // 首次懒加载访问滚动到 720 后离页，onDeactivated 必须准确保存 720 而非 0
    mainContent.scrollTop = 720
    activeView.value = 'other'
    await flushPromises()
    expect(pageStateStore.getPageState('async-first-load').scrollTop).toBe(720)

    // 返回缓存页恢复到 720
    mainContent.scrollTop = 100
    activeView.value = 'list'
    await nextTick()
    await nextTick()
    expect(mainContent.scrollTop).toBe(720)

    // 验证异步首载期间的上下文切换会取消挂起恢复并归零 store.scrollTop
    pageStateStore.setScrollTop('async-context-reset', 520)
    const contextChunk = createDeferred<Component>()
    const contextRows = createDeferred<string[]>()
    const AsyncContextRoute = createAsyncRouteComponent(
      'AsyncContextResetPage',
      () => contextChunk.promise,
    )
    const contextWrapper = mount(
      defineComponent({
        setup: () => () =>
          h('div', { class: 'main-content' }, [
            h(KeepAlive, { include: ['AsyncContextResetPage'], max: 2 }, () =>
              h(AsyncContextRoute),
            ),
          ]),
      }),
      { global: { plugins: [pinia, router] } },
    )
    const contextMain = contextWrapper.get('.main-content').element as HTMLElement
    setupClampableMainContent(contextMain, { computeScrollHeight: computeMainContentScrollHeight })

    contextChunk.resolve(
      defineComponent({
        name: 'RealAsyncContextResetPage',
        setup() {
          const containerRef = ref<HTMLElement | null>(null)
          const rows = ref<string[]>([])
          const { hasLoaded, runRefresh } = useBackgroundRefresh()
          pageStateStore.getPageState('async-context-reset')
          usePageScrollRestore({
            pageKey: 'async-context-reset',
            getScrollContainer: containerRef,
            isReady: () => hasLoaded.value,
          })
          void runRefresh(async () => {
            rows.value = await contextRows.promise
          })
          return () =>
            h(
              'div',
              { ref: containerRef, class: 'test-list-page' },
              rows.value.map((row) => h('div', { key: row, 'data-scroll-row': 'true' }, row)),
            )
        },
      }),
    )
    await flushPromises()

    pageStateStore.setFilter('async-context-reset', 'status', 'failed')
    expect(pageStateStore.getPageState('async-context-reset').scrollTop).toBe(0)

    contextRows.resolve(createRows(30))
    await flushPromises()
    expect(contextMain.scrollTop).toBe(0)
  })

  it('懒加载 KeepAlive 路由在模块就绪前离页并离屏挂载后，再次返回仍绑定 .main-content 恢复并保存滚动位置', async () => {
    const pinia = createPinia()
    const pageStateStore = usePageStateStore(pinia)
    pageStateStore.setScrollTop('async-offscreen-ready', 640)
    pageStateStore.setScrollTop('async-offscreen-pending', 520)
    pageStateStore.setScrollTop('async-offscreen-gesture', 480)

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/',
          component: { template: '<div />' },
          meta: { title: '离屏异步页', requiresAuth: false },
        },
      ],
    })
    await router.push('/')
    await router.isReady()

    const createAsyncCase = (pageKey: string, routeName: string) => {
      const chunkDeferred = createDeferred<Component>()
      const rowsDeferred = createDeferred<string[]>()
      const RealPage = defineComponent({
        name: `${routeName}Inner`,
        setup() {
          const containerRef = ref<HTMLElement | null>(null)
          const rows = ref<string[]>([])
          const { hasLoaded, runRefresh } = useBackgroundRefresh()
          pageStateStore.getPageState(pageKey)
          usePageScrollRestore({
            pageKey,
            getScrollContainer: containerRef,
            isReady: () => hasLoaded.value,
          })
          void runRefresh(async () => {
            rows.value = await rowsDeferred.promise
          })
          return () =>
            h(
              'div',
              { ref: containerRef, class: 'test-list-page' },
              rows.value.map((row) => h('div', { key: row, 'data-scroll-row': 'true' }, row)),
            )
        },
      })
      const AsyncRoute = createAsyncRouteComponent(routeName, () => chunkDeferred.promise)
      return { chunkDeferred, rowsDeferred, RealPage, AsyncRoute }
    }

    const readyCase = createAsyncCase('async-offscreen-ready', 'OffscreenReadyPage')
    const pendingCase = createAsyncCase('async-offscreen-pending', 'OffscreenPendingPage')
    const gestureCase = createAsyncCase('async-offscreen-gesture', 'OffscreenGesturePage')
    const OtherPage = defineComponent({
      name: 'OffscreenOtherPage',
      setup: () => () => h('div', { 'data-other-tall': 'true' }, 'other'),
    })

    const activeView = ref<'other' | 'ready' | 'pending' | 'gesture'>('ready')
    const Host = defineComponent({
      setup: () => () =>
        h('div', { class: 'main-content' }, [
          h(
            KeepAlive,
            {
              include: ['OffscreenReadyPage', 'OffscreenPendingPage', 'OffscreenGesturePage'],
              max: 3,
            },
            () => {
              if (activeView.value === 'ready') return h(readyCase.AsyncRoute)
              if (activeView.value === 'pending') return h(pendingCase.AsyncRoute)
              if (activeView.value === 'gesture') return h(gestureCase.AsyncRoute)
              return h(OtherPage)
            },
          ),
        ]),
    })

    const wrapper = mount(Host, { global: { plugins: [pinia, router] } })
    const mainContent = wrapper.get('.main-content').element as HTMLElement
    setupClampableMainContent(mainContent, { computeScrollHeight: computeMainContentScrollHeight })

    // 场景 1：进入懒加载页 -> 模块未就绪即切往 other -> 离屏完成模块与数据加载 -> 返回后恢复 640 且离页保存 780
    await nextTick()
    expect(wrapper.find('[data-testid="route-loading"]').exists()).toBe(true)

    activeView.value = 'other'
    await flushPromises()
    mainContent.scrollTop = 220
    expect(mainContent.scrollTop).toBe(220)

    readyCase.chunkDeferred.resolve(readyCase.RealPage)
    await flushPromises()
    readyCase.rowsDeferred.resolve(createRows(30))
    await flushPromises()
    // 离屏加载不得干扰当前 other 页的滚动位置
    expect(mainContent.scrollTop).toBe(220)

    activeView.value = 'ready'
    await nextTick()
    await nextTick()
    expect(mainContent.scrollTop).toBe(640)

    mainContent.scrollTop = 780
    activeView.value = 'other'
    await flushPromises()
    expect(pageStateStore.getPageState('async-offscreen-ready').scrollTop).toBe(780)

    // 场景 2：离屏挂载后数据尚未就绪 -> 返回时先清零前序偏移 -> 数据就绪后恢复 520
    activeView.value = 'pending'
    await nextTick()
    expect(wrapper.find('[data-testid="route-loading"]').exists()).toBe(true)

    activeView.value = 'other'
    await flushPromises()
    mainContent.scrollTop = 200
    pendingCase.chunkDeferred.resolve(pendingCase.RealPage)
    await flushPromises()

    activeView.value = 'pending'
    await nextTick()
    await nextTick()
    expect(mainContent.scrollTop).toBe(0)

    pendingCase.rowsDeferred.resolve(createRows(30))
    await flushPromises()
    expect(mainContent.scrollTop).toBe(520)

    // 场景 3：离屏挂载后数据尚未就绪 -> 返回时手势监听迁至 .main-content -> wheel 手势取消挂起恢复并解绑监听
    activeView.value = 'gesture'
    await nextTick()
    expect(wrapper.find('[data-testid="route-loading"]').exists()).toBe(true)

    activeView.value = 'other'
    await flushPromises()
    mainContent.scrollTop = 240
    const addSpy = vi.spyOn(mainContent, 'addEventListener')
    const removeSpy = vi.spyOn(mainContent, 'removeEventListener')
    gestureCase.chunkDeferred.resolve(gestureCase.RealPage)
    await flushPromises()
    expect(addSpy.mock.calls.map(([type]) => type)).not.toContain('wheel')

    activeView.value = 'gesture'
    await nextTick()
    await nextTick()
    expect(mainContent.scrollTop).toBe(0)
    expect(addSpy.mock.calls.map(([type]) => type)).toContain('wheel')

    mainContent.dispatchEvent(new Event('wheel'))
    expect(removeSpy.mock.calls.map(([type]) => type)).toContain('wheel')
    addSpy.mockRestore()
    removeSpy.mockRestore()

    gestureCase.rowsDeferred.resolve(createRows(30))
    await flushPromises()
    expect(mainContent.scrollTop).toBe(0)
  })
})
