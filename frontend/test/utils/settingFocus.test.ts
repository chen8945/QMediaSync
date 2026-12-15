// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import {
  cancelActiveSettingFocus,
  focusSettingByQuery,
  SETTING_HIGHLIGHT_CLASS,
  SETTING_HIGHLIGHT_DURATION_MS,
  SETTING_HIGHLIGHT_FALLBACK_BUFFER_MS,
  useSettingFocusOnRoute,
} from '@/utils/settingFocus'

enableAutoUnmount(afterEach)

const dispatchAnimationEnd = (el: HTMLElement, animationName: string, bubbles = true) => {
  const event = new Event('animationend', { bubbles })
  Object.defineProperty(event, 'animationName', { value: animationName })
  el.dispatchEvent(event)
}

const advanceTwoFrames = async () => {
  vi.advanceTimersToNextFrame()
  await flushPromises()
  vi.advanceTimersToNextFrame()
  await flushPromises()
}

const mockReducedMotion = (matches: boolean) => {
  vi.stubGlobal(
    'matchMedia',
    vi.fn().mockImplementation((query: string) => ({
      matches: query === '(prefers-reduced-motion: reduce)' ? matches : false,
      media: query,
      onchange: null,
      addListener: vi.fn(),
      removeListener: vi.fn(),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      dispatchEvent: vi.fn(),
    })),
  )
}

const createTestRouter = async (initialLocation: string) => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      {
        path: '/settings/operations',
        name: 'settings-operations',
        component: { template: '<div />' },
      },
      {
        path: '/settings/media-library',
        name: 'settings-media-library',
        component: { template: '<div />' },
      },
      { path: '/other', name: 'other', component: { template: '<div />' } },
    ],
  })
  await router.push(initialLocation)
  await router.isReady()
  return router
}

describe('settingFocus 定位、高亮与聚焦', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    document.body.innerHTML = ''
    mockReducedMotion(false)
  })

  afterEach(() => {
    cancelActiveSettingFocus()
    vi.useRealTimers()
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
    document.body.innerHTML = ''
  })

  it('双帧稳定后滚动居中并聚焦，错峰剥离 query.setting，且通过 animationend 精准清理高亮', async () => {
    const router = await createTestRouter('/settings/operations?tab=1&setting=出站代理地址#network')

    const row = document.createElement('div')
    row.dataset.settingLabel = '出站代理地址'
    const disabledInput = document.createElement('input')
    disabledInput.disabled = true
    const activeInput = document.createElement('input')
    activeInput.type = 'text'
    row.appendChild(disabledInput)
    row.appendChild(activeInput)
    document.body.appendChild(row)

    const scrollIntoView = vi.fn()
    row.scrollIntoView = scrollIntoView
    const removeListenerSpy = vi.spyOn(row, 'removeEventListener')

    const handle = focusSettingByQuery(router, router.currentRoute.value)
    expect(handle).not.toBeNull()
    await flushPromises()

    // 错峰剥离：首帧定位阶段尚未调用 router.replace 抢占并发渲染
    expect(router.currentRoute.value.query.setting).toBe('出站代理地址')
    expect(scrollIntoView).not.toHaveBeenCalled()

    await advanceTwoFrames()
    await expect(handle!.done).resolves.toBe(true)
    await flushPromises()

    expect(router.currentRoute.value.query.setting).toBeUndefined()
    expect(router.currentRoute.value.query.tab).toBe('1')
    expect(router.currentRoute.value.hash).toBe('#network')
    expect(scrollIntoView).toHaveBeenCalledWith({
      behavior: 'smooth',
      block: 'center',
    })
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)
    expect(document.activeElement).toBe(activeInput)
    expect(SETTING_HIGHLIGHT_DURATION_MS).toBe(2600)
    expect(SETTING_HIGHLIGHT_FALLBACK_BUFFER_MS).toBe(500)

    // 无关 animationName 或子节点冒泡的 animationend 不应提前移除高亮
    dispatchAnimationEnd(row, 'other-animation')
    dispatchAnimationEnd(activeInput, SETTING_HIGHLIGHT_CLASS)
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)

    // 目标高亮动画结束时立即移除类名并解绑监听
    dispatchAnimationEnd(row, SETTING_HIGHLIGHT_CLASS)
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(false)
    expect(removeListenerSpy).toHaveBeenCalledWith('animationend', expect.any(Function))
    expect(vi.getTimerCount()).toBe(0)
  })

  it('支持 2600ms+500ms 兜底清理与减弱动效模式（auto 滚动并按 2600ms 定时清理）', async () => {
    // 1. 兜底定时器保护（未触发 animationend 时）
    const router = await createTestRouter('/settings/operations?setting=出站代理地址#network')
    const row = document.createElement('div')
    row.dataset.settingLabel = '出站代理地址'
    row.scrollIntoView = vi.fn()
    document.body.appendChild(row)

    const removeListenerSpy = vi.spyOn(row, 'removeEventListener')
    const handle = focusSettingByQuery(router, router.currentRoute.value)
    await flushPromises()
    await advanceTwoFrames()
    await expect(handle!.done).resolves.toBe(true)

    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)
    vi.advanceTimersByTime(SETTING_HIGHLIGHT_DURATION_MS)
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)

    vi.advanceTimersByTime(SETTING_HIGHLIGHT_FALLBACK_BUFFER_MS)
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(false)
    expect(removeListenerSpy).toHaveBeenCalledWith('animationend', expect.any(Function))

    // 2. 减弱动效模式
    mockReducedMotion(true)
    const reducedRouter = await createTestRouter(
      '/settings/operations?setting=出站代理地址#network',
    )
    const reducedScroll = vi.fn()
    row.scrollIntoView = reducedScroll
    const addListenerSpy = vi.spyOn(row, 'addEventListener')

    const reducedHandle = focusSettingByQuery(reducedRouter, reducedRouter.currentRoute.value)
    await flushPromises()
    await advanceTwoFrames()
    await expect(reducedHandle!.done).resolves.toBe(true)

    expect(reducedScroll).toHaveBeenCalledWith({
      behavior: 'auto',
      block: 'center',
    })
    expect(addListenerSpy).not.toHaveBeenCalledWith('animationend', expect.any(Function))
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)

    vi.advanceTimersByTime(SETTING_HIGHLIGHT_DURATION_MS - 1)
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)
    vi.advanceTimersByTime(1)
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(false)
  })

  it('取消定位或宿主组件卸载时彻底清理监听、临时 tabindex 与定时器', async () => {
    const router = await createTestRouter('/settings/operations')

    const Host = defineComponent({
      setup() {
        useSettingFocusOnRoute()
        return () => h('div')
      },
    })
    const wrapper = mount(Host, {
      global: { plugins: [router] },
    })
    const baselineTimers = vi.getTimerCount()

    const readonlyRow = document.createElement('div')
    readonlyRow.dataset.settingKey = 'readonly-info'
    readonlyRow.scrollIntoView = vi.fn()
    document.body.appendChild(readonlyRow)

    await router.push({
      path: '/settings/operations',
      hash: '#log',
      query: { setting: 'readonly-info' },
    })
    await flushPromises()
    await advanceTwoFrames()

    expect(readonlyRow.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)
    expect(readonlyRow.getAttribute('tabindex')).toBe('-1')
    expect(document.activeElement).toBe(readonlyRow)
    expect(vi.getTimerCount()).toBe(baselineTimers + 1)

    wrapper.unmount()
    expect(readonlyRow.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(false)
    expect(readonlyRow.hasAttribute('tabindex')).toBe(false)
    expect(vi.getTimerCount()).toBe(baselineTimers)

    // 显式取消同样不残留定时器或监听
    const cancelRouter = await createTestRouter('/settings/operations?setting=readonly-info#log')
    const removeListenerSpy = vi.spyOn(readonlyRow, 'removeEventListener')
    const cancelHandle = focusSettingByQuery(cancelRouter, cancelRouter.currentRoute.value)
    await flushPromises()
    await advanceTwoFrames()
    await expect(cancelHandle!.done).resolves.toBe(true)

    cancelHandle!.cancel()
    expect(readonlyRow.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(false)
    expect(removeListenerSpy).toHaveBeenCalledWith('animationend', expect.any(Function))
    expect(vi.getTimerCount()).toBe(baselineTimers)
  })

  it('跳过 v-show 隐藏面板同名项，通过 MutationObserver 捕获超 600ms 的跨页异步渲染并聚焦', async () => {
    const router = await createTestRouter(
      '/settings/media-library?setting=同步后刷新媒体库#jellyfin',
    )

    const hiddenPanel = document.createElement('div')
    hiddenPanel.style.display = 'none'
    const hiddenRow = document.createElement('div')
    hiddenRow.dataset.settingLabel = '同步后刷新媒体库'
    hiddenPanel.appendChild(hiddenRow)
    document.body.appendChild(hiddenPanel)

    const handle = focusSettingByQuery(router, router.currentRoute.value)
    expect(handle).not.toBeNull()
    await flushPromises()

    // 超过原 600ms 轮询上限，模拟跨页分包加载或懒挂载标签页于 900ms 才渲染完成
    vi.advanceTimersByTime(900)
    await flushPromises()

    const visiblePanel = document.createElement('div')
    const visibleRow = document.createElement('div')
    visibleRow.dataset.settingLabel = '同步后刷新媒体库'
    const switchBtn = document.createElement('button')
    switchBtn.type = 'button'
    switchBtn.setAttribute('role', 'switch')
    visibleRow.appendChild(switchBtn)
    visiblePanel.appendChild(visibleRow)
    const scrollIntoView = vi.fn()
    visibleRow.scrollIntoView = scrollIntoView
    document.body.appendChild(visiblePanel)

    await flushPromises()
    // 1 帧 MutationObserver 合帧查找 + 2 帧布局稳定
    vi.advanceTimersToNextFrame()
    await flushPromises()
    await advanceTwoFrames()

    await expect(handle!.done).resolves.toBe(true)
    expect(hiddenRow.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(false)
    expect(visibleRow.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)
    expect(scrollIntoView).toHaveBeenCalledTimes(1)
    expect(document.activeElement).toBe(switchBtn)
  })

  it('视口外靠下设置项等待入视口后点亮高亮，且上方异步撑高导致再次偏出视口时自动补滚一次', async () => {
    const router = await createTestRouter('/settings/media-library?setting=联动删除网盘#emby')

    const row = document.createElement('div')
    row.dataset.settingLabel = '联动删除网盘'
    const toggle = document.createElement('button')
    toggle.type = 'button'
    row.appendChild(toggle)
    document.body.appendChild(row)

    let rowRect: DOMRect = {
      x: 0,
      y: 1200,
      top: 1200,
      bottom: 1260,
      left: 0,
      right: 400,
      width: 400,
      height: 60,
      toJSON: () => ({}),
    } as DOMRect
    row.getBoundingClientRect = vi.fn(() => rowRect)
    const scrollIntoView = vi.fn()
    row.scrollIntoView = scrollIntoView

    let ioCallback: IntersectionObserverCallback | null = null
    const observeSpy = vi.fn()
    const disconnectSpy = vi.fn()
    class MockIntersectionObserver {
      constructor(cb: IntersectionObserverCallback) {
        ioCallback = cb
      }
      observe = observeSpy
      disconnect = disconnectSpy
      unobserve = vi.fn()
      takeRecords = () => []
      root = null
      rootMargin = ''
      thresholds = [0.15]
    }
    vi.stubGlobal('IntersectionObserver', MockIntersectionObserver)

    const handle = focusSettingByQuery(router, router.currentRoute.value)
    await flushPromises()
    await advanceTwoFrames()

    // 初次滚向靠下项，但尚未进入视口时不提前空播高亮
    expect(scrollIntoView).toHaveBeenCalledTimes(1)
    expect(observeSpy).toHaveBeenCalledWith(row)
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(false)

    // 模拟滚动进入视口
    rowRect = {
      ...rowRect,
      y: 260,
      top: 260,
      bottom: 320,
    } as DOMRect
    ioCallback!(
      [{ isIntersecting: true, target: row } as unknown as IntersectionObserverEntry],
      {} as IntersectionObserver,
    )

    await expect(handle!.done).resolves.toBe(true)
    expect(disconnectSpy).toHaveBeenCalledTimes(1)
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)

    // 模拟 260ms 后上方异步内容加载把目标行重新顶出视口
    rowRect = {
      ...rowRect,
      y: 1180,
      top: 1180,
      bottom: 1240,
    } as DOMRect
    vi.advanceTimersByTime(260)

    expect(scrollIntoView).toHaveBeenCalledTimes(2)
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)
  })

  it('目标位于可见折叠面板内时自动展开并聚焦，不误展开隐藏标签页内的折叠面板', async () => {
    const router = await createTestRouter('/settings/operations?setting=自动检查更新')

    // 隐藏标签页内的同名折叠项：不得触发点击
    const hiddenTab = document.createElement('div')
    hiddenTab.style.display = 'none'
    const hiddenCollapseItem = document.createElement('div')
    hiddenCollapseItem.className = 'el-collapse-item'
    const hiddenHeader = document.createElement('button')
    hiddenHeader.type = 'button'
    hiddenHeader.className = 'el-collapse-item__header'
    const hiddenHeaderClick = vi.fn()
    hiddenHeader.addEventListener('click', hiddenHeaderClick)
    const hiddenWrap = document.createElement('div')
    hiddenWrap.className = 'el-collapse-item__wrap'
    hiddenWrap.style.display = 'none'
    const hiddenRow = document.createElement('div')
    hiddenRow.dataset.settingLabel = '自动检查更新'
    hiddenWrap.appendChild(hiddenRow)
    hiddenCollapseItem.append(hiddenHeader, hiddenWrap)
    hiddenTab.appendChild(hiddenCollapseItem)
    document.body.appendChild(hiddenTab)

    // 当前可见页面内的默认收起折叠项
    const collapseItem = document.createElement('div')
    collapseItem.className = 'el-collapse-item'
    const header = document.createElement('button')
    header.type = 'button'
    header.className = 'el-collapse-item__header'
    const wrap = document.createElement('div')
    wrap.className = 'el-collapse-item__wrap'
    wrap.style.display = 'none'
    const row = document.createElement('div')
    row.dataset.settingLabel = '自动检查更新'
    const switchBtn = document.createElement('button')
    switchBtn.type = 'button'
    switchBtn.setAttribute('role', 'switch')
    row.appendChild(switchBtn)
    const scrollIntoView = vi.fn()
    row.scrollIntoView = scrollIntoView
    wrap.appendChild(row)
    collapseItem.append(header, wrap)
    document.body.appendChild(collapseItem)

    // 模拟 Element Plus 异步响应式展开
    const headerClick = vi.fn(() => {
      Promise.resolve().then(() => {
        collapseItem.classList.add('is-active')
        wrap.style.display = ''
      })
    })
    header.addEventListener('click', headerClick)

    const handle = focusSettingByQuery(router, router.currentRoute.value)
    await flushPromises()
    vi.advanceTimersToNextFrame()
    await flushPromises()
    await advanceTwoFrames()

    await expect(handle!.done).resolves.toBe(true)
    expect(hiddenHeaderClick).not.toHaveBeenCalled()
    expect(headerClick).toHaveBeenCalledTimes(1)
    expect(collapseItem.classList.contains('is-active')).toBe(true)
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)
    expect(scrollIntoView).toHaveBeenCalledTimes(1)
    expect(document.activeElement).toBe(switchBtn)
  })

  it('自动展开的折叠面板存在高度过渡时，等待 transitionend 完成后再一次性滚动聚焦', async () => {
    const router = await createTestRouter('/settings/operations?setting=自动更新')

    const collapseItem = document.createElement('div')
    collapseItem.className = 'el-collapse-item'
    const header = document.createElement('button')
    header.type = 'button'
    header.className = 'el-collapse-item__header'
    const wrap = document.createElement('div')
    wrap.className = 'el-collapse-item__wrap'
    wrap.style.display = 'none'
    const row = document.createElement('div')
    row.dataset.settingLabel = '自动更新'
    const switchBtn = document.createElement('button')
    switchBtn.type = 'button'
    switchBtn.setAttribute('role', 'switch')
    row.appendChild(switchBtn)
    const scrollIntoView = vi.fn()
    row.scrollIntoView = scrollIntoView
    wrap.appendChild(row)
    collapseItem.append(header, wrap)
    document.body.appendChild(collapseItem)

    // 模拟 Element Plus 展开过渡：先去掉 display:none 并开启 max-height 过渡
    header.addEventListener('click', () => {
      Promise.resolve().then(() => {
        collapseItem.classList.add('is-active')
        wrap.style.display = ''
        wrap.style.overflow = 'hidden'
        wrap.style.maxHeight = '280px'
      })
    })

    const handle = focusSettingByQuery(router, router.currentRoute.value)
    await flushPromises()
    vi.advanceTimersToNextFrame()
    await flushPromises()
    await advanceTwoFrames()

    // 过渡尚未结束时不得提前滚动聚焦
    expect(scrollIntoView).not.toHaveBeenCalled()
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(false)

    // 模拟 max-height 过渡结束
    wrap.style.overflow = ''
    wrap.style.maxHeight = ''
    const transitionEvent = new Event('transitionend', { bubbles: true })
    Object.defineProperty(transitionEvent, 'propertyName', { value: 'max-height' })
    wrap.dispatchEvent(transitionEvent)
    await flushPromises()
    await advanceTwoFrames()

    await expect(handle!.done).resolves.toBe(true)
    expect(scrollIntoView).toHaveBeenCalledTimes(1)
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)
    expect(document.activeElement).toBe(switchBtn)
  })
})
