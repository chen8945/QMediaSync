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

  it('立即剥离 query.setting（保留 hash 与其他 query），滚动居中、通过 animationend 精准清理高亮并忽略无关动画', async () => {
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

    // query.setting 被立即剥离，同时保留 hash 与其他 query 参数
    expect(router.currentRoute.value.query.setting).toBeUndefined()
    expect(router.currentRoute.value.query.tab).toBe('1')
    expect(router.currentRoute.value.hash).toBe('#network')

    await expect(handle!.done).resolves.toBe(true)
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

  it('未触发 animationend 时在 2600ms + 500ms 兜底定时器到期后清理高亮与监听', async () => {
    const router = await createTestRouter('/settings/operations?setting=出站代理地址#network')

    const row = document.createElement('div')
    row.dataset.settingLabel = '出站代理地址'
    row.scrollIntoView = vi.fn()
    document.body.appendChild(row)

    const removeListenerSpy = vi.spyOn(row, 'removeEventListener')
    const handle = focusSettingByQuery(router, router.currentRoute.value)
    await flushPromises()
    await expect(handle!.done).resolves.toBe(true)

    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)

    // 2600ms 时仍由兜底窗口保护，尚未提前强拆
    vi.advanceTimersByTime(SETTING_HIGHLIGHT_DURATION_MS)
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)

    // 兜底缓冲到期后清理类名与 animationend 监听
    vi.advanceTimersByTime(SETTING_HIGHLIGHT_FALLBACK_BUFFER_MS)
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(false)
    expect(removeListenerSpy).toHaveBeenCalledWith('animationend', expect.any(Function))
  })

  it('减弱动效模式使用 auto 滚动并在 2600ms 定时清理高亮（不依赖 animationend）', async () => {
    mockReducedMotion(true)
    const router = await createTestRouter('/settings/operations?setting=出站代理地址#network')

    const row = document.createElement('div')
    row.dataset.settingLabel = '出站代理地址'
    const scrollIntoView = vi.fn()
    row.scrollIntoView = scrollIntoView
    document.body.appendChild(row)

    const addListenerSpy = vi.spyOn(row, 'addEventListener')
    const handle = focusSettingByQuery(router, router.currentRoute.value)
    await flushPromises()
    await expect(handle!.done).resolves.toBe(true)

    expect(scrollIntoView).toHaveBeenCalledWith({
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

  it('取消进行中的设置定位高亮时同步解绑 animationend 监听并清除兜底定时器', async () => {
    const router = await createTestRouter('/settings/operations?setting=出站代理地址#network')

    const row = document.createElement('div')
    row.dataset.settingLabel = '出站代理地址'
    row.scrollIntoView = vi.fn()
    document.body.appendChild(row)

    const removeListenerSpy = vi.spyOn(row, 'removeEventListener')
    const handle = focusSettingByQuery(router, router.currentRoute.value)
    await flushPromises()
    await expect(handle!.done).resolves.toBe(true)

    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)
    expect(vi.getTimerCount()).toBe(1)

    handle!.cancel()
    expect(row.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(false)
    expect(removeListenerSpy).toHaveBeenCalledWith('animationend', expect.any(Function))
    expect(vi.getTimerCount()).toBe(0)
  })

  it('跳过 v-show 隐藏标签页中的同名设置行，命中当前可见面板并支持异步挂载重试', async () => {
    const router = await createTestRouter(
      '/settings/media-library?setting=同步后刷新媒体库#jellyfin',
    )

    // 隐藏的 Emby 面板已存在于 DOM
    const hiddenPanel = document.createElement('div')
    hiddenPanel.style.display = 'none'
    const hiddenRow = document.createElement('div')
    hiddenRow.dataset.settingLabel = '同步后刷新媒体库'
    hiddenPanel.appendChild(hiddenRow)
    document.body.appendChild(hiddenPanel)

    const handle = focusSettingByQuery(router, router.currentRoute.value)
    expect(handle).not.toBeNull()
    await flushPromises()

    // 100ms 后异步渲染出可见的 Jellyfin 面板
    vi.advanceTimersByTime(50)
    const visiblePanel = document.createElement('div')
    const visibleRow = document.createElement('div')
    visibleRow.dataset.settingLabel = '同步后刷新媒体库'
    const switchBtn = document.createElement('button')
    switchBtn.type = 'button'
    switchBtn.setAttribute('role', 'switch')
    visibleRow.appendChild(switchBtn)
    visiblePanel.appendChild(visibleRow)
    document.body.appendChild(visiblePanel)

    const scrollIntoView = vi.fn()
    visibleRow.scrollIntoView = scrollIntoView

    vi.advanceTimersByTime(50)
    await expect(handle!.done).resolves.toBe(true)

    expect(hiddenRow.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(false)
    expect(visibleRow.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)
    expect(scrollIntoView).toHaveBeenCalledTimes(1)
    expect(document.activeElement).toBe(switchBtn)
  })

  it('行内无可用交互控件时临时赋予 tabindex=-1 聚焦，且组件卸载时清理进行中的高亮', async () => {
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

    expect(readonlyRow.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(true)
    expect(readonlyRow.getAttribute('tabindex')).toBe('-1')
    expect(document.activeElement).toBe(readonlyRow)

    wrapper.unmount()
    expect(readonlyRow.classList.contains(SETTING_HIGHLIGHT_CLASS)).toBe(false)
    expect(readonlyRow.hasAttribute('tabindex')).toBe(false)
  })
})
