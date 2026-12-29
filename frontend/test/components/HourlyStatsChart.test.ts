import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import HourlyStatsChart from '@/components/dashboard/HourlyStatsChart.vue'
import type { HourlyStatsData } from '@/api/dashboard'
import { httpKey } from '@/http/client'

enableAutoUnmount(afterEach)
const start = Date.UTC(2026, 10, 30, 18)
const firstHour = '2026-11-30 23:30:00'
const secondHour = '2026-12-01 00:30:00'
const data = (hours: HourlyStatsData['hourly_stats']): HourlyStatsData => ({
  start_date: '2026-11-30',
  end_date: '2026-12-01',
  total_requests: 1200,
  total_throttled: 8,
  hourly_stats: hours,
  query_time_range_days: 1,
})
const hours = [
  {
    hour_ts: start,
    hour_local: '2026-11-30T23:30:00+05:30',
    total_requests: 12,
    throttled_requests: 2,
    avg_duration: 80.4,
  },
  {
    hour_ts: start + 3600000,
    hour_local: '2026-12-01T00:30:00+05:30',
    total_requests: 40,
    throttled_requests: 6,
    avg_duration: 200,
  },
]
const response = (value: HourlyStatsData | null) => ({
  status: 200,
  data: { status: 200, data: value },
})
let resize: ResizeObserverCallback
beforeEach(() => {
  vi.stubGlobal(
    'ResizeObserver',
    class {
      constructor(callback: ResizeObserverCallback) {
        resize = callback
      }
      observe() {}
      disconnect() {}
    },
  )
  vi.spyOn(console, 'error').mockImplementation(() => undefined)
})
afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})
const render = async (value: HourlyStatsData | null = data(hours)) => {
  const get = vi.fn().mockResolvedValue(response(value))
  const wrapper = mount(HourlyStatsChart, {
    global: {
      provide: { [httpKey]: { get } },
      directives: { loading: () => undefined },
    },
  })
  await flushPromises()
  return { wrapper, get }
}
const resizeTo = async (width: number) => {
  resize([{ contentRect: { width } } as ResizeObserverEntry], {} as ResizeObserver)
  await nextTick()
}

const flushAnimationFrame = async () => {
  await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()))
  await nextTick()
}

describe('首页小时趋势', () => {
  it('分别绘制次数和响应时间，图例可切换三组数据并恢复', async () => {
    const { wrapper } = await render()
    expect(wrapper.get('[aria-label="请求汇总"]').text()).toContain('1,200')
    expect(wrapper.findAll('rect.requests')).toHaveLength(2)
    expect(wrapper.findAll('defs linearGradient')).toHaveLength(2)
    expect(wrapper.find('path.trend-area').exists()).toBe(true)
    expect(wrapper.find('polyline').exists()).toBe(true)
    expect(wrapper.findAll('rect.throttled')).toHaveLength(2)
    const buttons = wrapper.findAll('.chart-legend button[aria-pressed]')
    for (const button of buttons) {
      await button.trigger('click')
      expect(button.attributes('aria-pressed')).toBe('false')
    }
    expect(wrapper.findAll('rect.requests, rect.throttled, polyline')).toHaveLength(0)
    for (const button of buttons) await button.trigger('click')
    expect(wrapper.findAll('rect.requests, rect.throttled')).toHaveLength(4)
    expect(wrapper.find('polyline').exists()).toBe(true)
  })

  it('键盘选择首尾小时，展示对应精确值和单位，Escape 和失焦清除明细', async () => {
    const { wrapper } = await render()
    const plot = wrapper.get('.chart-plot[role="group"]')
    await plot.trigger('keydown', { key: 'ArrowRight' })
    expect(wrapper.get('time').text()).toBe(firstHour)
    await plot.trigger('keydown', { key: 'End' })
    const detail = wrapper.get('[aria-live="polite"]')
    expect(detail.get('time').text()).toBe(secondHour)
    expect(detail.findAll('dd').map((item) => item.text())).toEqual(['40 次', '6 次', '200 ms'])
    await plot.trigger('keydown', { key: 'ArrowLeft' })
    expect(detail.get('time').text()).toBe(firstHour)
    await plot.trigger('keydown', { key: 'Home' })
    await plot.trigger('keydown', { key: 'ArrowLeft' })
    expect(detail.findAll('dd')[2]!.text()).toBe('80.4 ms')
    await plot.trigger('keydown', { key: 'Escape' })
    expect(wrapper.find('time').exists()).toBe(false)
    await plot.trigger('keydown', { key: 'End' })
    await plot.trigger('blur')
    expect(wrapper.find('time').exists()).toBe(false)
  })

  it('按实际容器宽度定位鼠标和触屏选择，触屏移出后保留明细', async () => {
    const { wrapper } = await render()
    await resizeTo(300)
    const plot = wrapper.get('.chart-plot[role="group"]')
    vi.spyOn(plot.element, 'getBoundingClientRect').mockReturnValue({
      left: 10,
      width: 300,
    } as DOMRect)
    const svg = wrapper.get('svg[role="img"]')
    await svg.trigger('pointermove', { clientX: 80, pointerType: 'mouse' })
    await flushAnimationFrame()
    expect(wrapper.get('time').text()).toBe(firstHour)
    await svg.trigger('pointerleave', { pointerType: 'mouse' })
    expect(wrapper.find('time').exists()).toBe(false)
    await svg.trigger('pointerdown', { clientX: 240, pointerType: 'touch' })
    await svg.trigger('pointerleave', { pointerType: 'touch' })
    expect(wrapper.get('time').text()).toBe(secondHour)
  })

  it('鼠标 pointermove 使用 rAF 节流合并同帧读取，并在移出或卸载时取消待执行帧', async () => {
    const queuedFrames = new Map<number, FrameRequestCallback>()
    let nextFrameId = 1
    const rafSpy = vi.fn((cb: FrameRequestCallback) => {
      const id = nextFrameId++
      queuedFrames.set(id, cb)
      return id
    })
    const cafSpy = vi.fn((id: number) => {
      queuedFrames.delete(id)
    })
    vi.stubGlobal('requestAnimationFrame', rafSpy)
    vi.stubGlobal('cancelAnimationFrame', cafSpy)

    const { wrapper } = await render()
    await resizeTo(300)
    // 排除初始加载阶段 v-loading 独立 Transition 触发的 rAF，仅统计后续 pointermove 节流行为。
    queuedFrames.clear()
    rafSpy.mockClear()
    cafSpy.mockClear()
    const plot = wrapper.get('.chart-plot[role="group"]')
    const rectSpy = vi.spyOn(plot.element, 'getBoundingClientRect').mockReturnValue({
      left: 10,
      width: 300,
    } as DOMRect)
    const svg = wrapper.get('svg[role="img"]')

    await svg.trigger('pointermove', { clientX: 80, pointerType: 'mouse' })
    await svg.trigger('pointermove', { clientX: 120, pointerType: 'mouse' })
    await svg.trigger('pointermove', { clientX: 240, pointerType: 'mouse' })
    expect(rafSpy).toHaveBeenCalledTimes(1)
    expect(rectSpy).not.toHaveBeenCalled()

    const firstCallback = [...queuedFrames.values()][0]!
    queuedFrames.clear()
    firstCallback(16)
    await nextTick()
    expect(rectSpy).toHaveBeenCalledTimes(1)
    expect(wrapper.get('time').text()).toBe(secondHour)

    // 同一帧内移动后立刻移出图表，应取消尚未执行的 rAF，不复活悬停态
    await svg.trigger('pointermove', { clientX: 80, pointerType: 'mouse' })
    expect(queuedFrames.size).toBe(1)
    await svg.trigger('pointerleave', { pointerType: 'mouse' })
    expect(cafSpy).toHaveBeenCalledTimes(1)
    expect(queuedFrames.size).toBe(0)
    expect(wrapper.find('time').exists()).toBe(false)

    // 卸载时也取消待执行 rAF
    await svg.trigger('pointermove', { clientX: 80, pointerType: 'mouse' })
    expect(queuedFrames.size).toBe(1)
    wrapper.unmount()
    expect(cafSpy).toHaveBeenCalledTimes(2)
    expect(queuedFrames.size).toBe(0)
  })

  it('空小时数据展示空态并支持重新加载恢复，不生成无效键盘入口', async () => {
    const { wrapper, get } = await render(data([]))
    expect(wrapper.find('svg[role="img"]').exists()).toBe(false)
    expect(wrapper.find('[tabindex="0"]').exists()).toBe(false)
    const empty = wrapper.get('.chart-empty')
    expect(empty.text()).toContain('暂无请求趋势数据')

    get.mockResolvedValueOnce(response(data(hours)))
    await empty.get('button').trigger('click')
    await flushPromises()
    expect(get).toHaveBeenCalledTimes(2)
    expect(wrapper.find('.chart-empty').exists()).toBe(false)
    expect(wrapper.find('svg[role="img"]').exists()).toBe(true)
  })

  it('单点、全零及无效指标生成有限坐标，不把零请求画成柱形', async () => {
    const { wrapper } = await render(
      data([
        {
          ...hours[0]!,
          total_requests: 0,
          throttled_requests: -1,
          avg_duration: Number.POSITIVE_INFINITY,
        },
      ]),
    )
    expect(wrapper.findAll('rect.requests, rect.throttled')).toHaveLength(0)
    expect(wrapper.find('circle').exists()).toBe(true)
    for (const node of wrapper.findAll('svg *')) {
      expect(Object.values(node.attributes()).join(' ')).not.toMatch(/NaN|Infinity/)
    }
    await wrapper.get('.chart-plot[role="group"]').trigger('keydown', { key: 'Home' })
    expect(wrapper.findAll('dd').map((item) => item.text())).toEqual(['0 次', '0 次', '0 ms'])
  })

  it('刷新进行中保留图表并阻止重复请求，失败保留明细，成功 null 清空', async () => {
    const { wrapper, get } = await render()
    await wrapper.get('.chart-plot[role="group"]').trigger('keydown', { key: 'End' })
    let reject!: (error: Error) => void
    get.mockImplementationOnce(
      () =>
        new Promise((_, fail) => {
          reject = fail
        }),
    )
    const refresh = wrapper.get('button[aria-label="刷新请求趋势"]')
    await refresh.trigger('click')
    await refresh.trigger('click')
    expect(get).toHaveBeenCalledTimes(2)
    expect(refresh.attributes('disabled')).toBeDefined()
    expect(wrapper.find('svg[role="img"]').exists()).toBe(true)
    reject(new Error('offline'))
    await flushPromises()
    expect(wrapper.find('svg[role="img"]').exists()).toBe(true)
    expect(wrapper.get('time').text()).toBe(secondHour)
    expect(refresh.attributes('disabled')).toBeUndefined()
    get.mockResolvedValueOnce(response(null))
    await refresh.trigger('click')
    await flushPromises()
    expect(wrapper.find('svg[role="img"]').exists()).toBe(false)
    expect(wrapper.find('time').exists()).toBe(false)
  })

  it('明细槽位常驻占位避免悬停跳动，点击柱条可锁定并在再次点击时解除锁定', async () => {
    const { wrapper } = await render()
    await resizeTo(300)
    const plot = wrapper.get('.chart-plot[role="group"]')
    vi.spyOn(plot.element, 'getBoundingClientRect').mockReturnValue({
      left: 10,
      width: 300,
    } as DOMRect)

    expect(wrapper.find('.chart-detail').exists()).toBe(true)
    expect(wrapper.find('time').exists()).toBe(false)

    const svg = wrapper.get('svg[role="img"]')
    await svg.trigger('pointerdown', { clientX: 80, pointerType: 'mouse' })
    expect(wrapper.get('time').text()).toBe(firstHour)
    expect(wrapper.get('.chart-detail-lock').text()).toBe('已锁定 · 再点取消')

    // 锁定态下鼠标滑过其他柱条或移出图表不改变已锁定读数
    await svg.trigger('pointermove', { clientX: 240, pointerType: 'mouse' })
    await svg.trigger('pointerleave', { pointerType: 'mouse' })
    expect(wrapper.get('time').text()).toBe(firstHour)

    // 点击其他柱条切换锁定，再次点击同一柱条解除锁定
    await svg.trigger('pointerdown', { clientX: 240, pointerType: 'mouse' })
    expect(wrapper.get('time').text()).toBe(secondHour)
    await svg.trigger('pointerdown', { clientX: 240, pointerType: 'mouse' })
    expect(wrapper.find('time').exists()).toBe(false)
    expect(wrapper.find('.chart-detail').exists()).toBe(true)
  })

  it('失焦仅清除悬停态并保留已锁定时段，悬停或锁定时非选中柱条降暗', async () => {
    const { wrapper } = await render()
    await resizeTo(300)
    const plot = wrapper.get('.chart-plot[role="group"]')
    vi.spyOn(plot.element, 'getBoundingClientRect').mockReturnValue({
      left: 10,
      width: 300,
    } as DOMRect)

    const svg = wrapper.get('svg[role="img"]')
    await svg.trigger('pointerdown', { clientX: 80, pointerType: 'mouse' })
    expect(wrapper.get('time').text()).toBe(firstHour)

    const requestBars = wrapper.findAll('rect.requests.bar')
    expect(requestBars[0]!.classes()).toContain('is-active')
    expect(requestBars[1]!.classes()).toContain('is-dimmed')

    // 切换图例或点击刷新导致图表失焦时，保留已锁定读数
    await plot.trigger('blur')
    expect(wrapper.get('time').text()).toBe(firstHour)
    expect(wrapper.get('.chart-detail-lock').text()).toBe('已锁定 · 再点取消')

    // Escape 仍可显式清除锁定态
    await plot.trigger('keydown', { key: 'Escape' })
    expect(wrapper.find('time').exists()).toBe(false)
    expect(wrapper.findAll('.bar.is-dimmed')).toHaveLength(0)
  })

  it('首次加载播一次入场动画，后续刷新不再重播', async () => {
    vi.useFakeTimers()
    try {
      const { wrapper, get } = await render()
      const svg = wrapper.get('svg.chart-svg')
      expect(svg.classes()).toContain('is-entry-animating')

      await vi.advanceTimersByTimeAsync(400)
      expect(svg.classes()).not.toContain('is-entry-animating')

      get.mockResolvedValueOnce(response(data(hours)))
      await wrapper.get('button[aria-label="刷新请求趋势"]').trigger('click')
      await flushPromises()
      expect(wrapper.get('svg.chart-svg').classes()).not.toContain('is-entry-animating')
    } finally {
      vi.useRealTimers()
    }
  })

  it('窄屏加宽 Y 轴边距避免刻度裁切，移动端使用触控提示文案并抑制加载期空态闪烁', async () => {
    vi.stubGlobal('innerWidth', 375)
    let resolveStats!: (value: ReturnType<typeof response>) => void
    const get = vi.fn(
      () =>
        new Promise<ReturnType<typeof response>>((resolve) => {
          resolveStats = resolve
        }),
    )
    const wrapper = mount(HourlyStatsChart, {
      global: {
        provide: { [httpKey]: { get } },
        directives: { loading: () => undefined },
      },
    })
    await nextTick()
    expect(wrapper.find('.el-empty').exists()).toBe(false)

    resolveStats(response(data(hours)))
    await flushPromises()
    await resizeTo(320)

    const gridLine = wrapper.get('line.grid-line')
    const x1 = Number(gridLine.attributes('x1'))
    const x2 = Number(gridLine.attributes('x2'))
    expect(x1).toBeGreaterThanOrEqual(44)
    expect(320 - x2).toBeGreaterThanOrEqual(46)
    expect(wrapper.get('.chart-detail-placeholder').text()).toBe('点击柱条查看详情')
  })

  it('支持 24 小时与 7 天分段切换，请求按天接口并渲染明细与空态', async () => {
    const dailyPayload = {
      start_date: '2026-11-25',
      end_date: '2026-12-01',
      total_requests: 3500,
      total_throttled: 12,
      daily_stats: [
        { date: '2026-11-25', total_requests: 0, throttled_requests: 0, avg_duration: null },
        { date: '2026-11-26', total_requests: 500, throttled_requests: 1, avg_duration: 125 },
        { date: '2026-11-27', total_requests: 0, throttled_requests: 0, avg_duration: null },
        { date: '2026-11-28', total_requests: 0, throttled_requests: 0, avg_duration: null },
        { date: '2026-11-29', total_requests: 1000, throttled_requests: 4, avg_duration: 110.5 },
        { date: '2026-11-30', total_requests: 0, throttled_requests: 0, avg_duration: null },
        { date: '2026-12-01', total_requests: 2000, throttled_requests: 7, avg_duration: 95.2 },
      ],
      query_time_range_days: 6,
    }
    const { wrapper, get } = await render()
    expect(wrapper.get('h2').text()).toBe('24 小时请求趋势')

    get.mockResolvedValueOnce({
      status: 200,
      data: { status: 200, data: dailyPayload },
    })

    const sevenDaysTab = wrapper
      .findAll('.chart-range-switch button[aria-pressed]')
      .find((button) => button.text().trim() === '7 天')!
    await sevenDaysTab.trigger('click')
    await flushPromises()

    expect(get).toHaveBeenCalledTimes(2)
    expect(get.mock.calls[1]?.[0]).toBe('/api/115/stats/daily')
    expect(get.mock.calls[0]?.[1]?.params).toEqual({ range: '24h' })
    expect(get.mock.calls[1]?.[1]?.params).toEqual({ range: '7d' })
    expect(wrapper.get('h2').text()).toBe('7 天请求趋势')
    expect(wrapper.get('[aria-label="请求汇总"]').text()).toContain('3,500')
    expect(wrapper.findAll('rect.requests')).toHaveLength(3)
    const dots = wrapper.findAll('.trend-dot')
    expect(dots).toHaveLength(3)
    const [before, after] = dots
      .slice(1)
      .map((dot) => `${dot.attributes('cx')},${dot.attributes('cy')}`)
    expect(wrapper.get('path.trend-gap').attributes('d')).toBe(`M${before} L${after}`)
    expect(wrapper.find('.trend-line').exists()).toBe(false)
    expect(wrapper.find('.trend-area').exists()).toBe(false)

    const plot = wrapper.get('.chart-plot[role="group"]')
    await plot.trigger('keydown', { key: 'Home' })
    expect(wrapper.get('time').text()).toBe('2026-11-25')
    expect(wrapper.get('dd.duration').text()).toBe('—')
    await plot.trigger('keydown', { key: 'End' })
    await plot.trigger('keydown', { key: 'ArrowLeft' })
    expect(wrapper.get('time').text()).toBe('2026-11-30')
    expect(wrapper.get('dd.duration').text()).toBe('—')

    await wrapper.get('.chart-plot[role="group"]').trigger('keydown', { key: 'End' })
    expect(wrapper.get('time').text()).toBe('2026-12-01')
    expect(wrapper.get('[aria-live="polite"]').findAll('dd')[0]?.text()).toBe('2,000 次')
  })

  it('骨架屏加载结束及首次切换 7 天重建 plot 后重新绑定 ResizeObserver 并更新 viewBox 宽度', async () => {
    const observeSpy = vi.fn()
    const disconnectSpy = vi.fn()
    let latestResize: ResizeObserverCallback | undefined
    vi.stubGlobal(
      'ResizeObserver',
      class {
        constructor(callback: ResizeObserverCallback) {
          latestResize = callback
        }
        observe(target: Element) {
          observeSpy(target)
        }
        disconnect() {
          disconnectSpy()
        }
      },
    )

    const origGetRect = HTMLElement.prototype.getBoundingClientRect
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (
      this: HTMLElement,
    ) {
      if (this.classList?.contains('chart-plot')) {
        return { left: 0, width: 960 } as DOMRect
      }
      return origGetRect.call(this)
    })

    let resolveHourly!: (value: ReturnType<typeof response>) => void
    let resolveDaily!: (value: unknown) => void
    const get = vi
      .fn()
      .mockImplementationOnce(
        () =>
          new Promise<ReturnType<typeof response>>((resolve) => {
            resolveHourly = resolve
          }),
      )
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveDaily = resolve
          }),
      )

    const wrapper = mount(HourlyStatsChart, {
      global: {
        provide: { [httpKey]: { get } },
        directives: { loading: () => undefined },
      },
    })
    await nextTick()
    expect(wrapper.find('.chart-plot').exists()).toBe(false)
    expect(observeSpy).not.toHaveBeenCalled()

    // 首载完成后新挂载的 plot 立即同步真实宽度并绑定 ResizeObserver
    resolveHourly(response(data(hours)))
    await flushPromises()

    const firstPlot = wrapper.get('.chart-plot[role="group"]').element
    expect(observeSpy).toHaveBeenCalledTimes(1)
    expect(observeSpy).toHaveBeenLastCalledWith(firstPlot)
    expect(wrapper.get('svg[role="img"]').attributes('viewBox')).toBe('0 0 960 216')

    latestResize!([{ contentRect: { width: 820 } } as ResizeObserverEntry], {} as ResizeObserver)
    await nextTick()
    expect(wrapper.get('svg[role="img"]').attributes('viewBox')).toBe('0 0 820 216')

    // 首次切换 7 天进入骨架屏销毁旧 plot 时断开旧观察器，数据就绪后重新绑定新 plot
    const sevenDaysTab = wrapper
      .findAll('.chart-range-switch button[aria-pressed]')
      .find((button) => button.text().trim() === '7 天')!
    await sevenDaysTab.trigger('click')
    await nextTick()
    expect(wrapper.find('.chart-plot').exists()).toBe(false)
    expect(disconnectSpy).toHaveBeenCalled()

    resolveDaily({
      status: 200,
      data: {
        status: 200,
        data: {
          start_date: '2026-11-25',
          end_date: '2026-12-01',
          total_requests: 3500,
          total_throttled: 12,
          daily_stats: [
            { date: '2026-11-30', total_requests: 1500, throttled_requests: 5, avg_duration: 110 },
            { date: '2026-12-01', total_requests: 2000, throttled_requests: 7, avg_duration: 95 },
          ],
          query_time_range_days: 6,
        },
      },
    })
    await flushPromises()

    const secondPlot = wrapper.get('.chart-plot[role="group"]').element
    expect(secondPlot).not.toBe(firstPlot)
    expect(observeSpy).toHaveBeenCalledTimes(2)
    expect(observeSpy).toHaveBeenLastCalledWith(secondPlot)

    latestResize!([{ contentRect: { width: 480 } } as ResizeObserverEntry], {} as ResizeObserver)
    await nextTick()
    expect(wrapper.get('svg[role="img"]').attributes('viewBox')).toBe('0 0 480 216')
  })

  it('触屏与手写笔点按不阻断默认事件且紧随聚焦时立即失焦并保留锁定，键盘直接聚焦保持焦点与导航', async () => {
    const get = vi.fn().mockResolvedValue(response(data(hours)))
    const wrapper = mount(HourlyStatsChart, {
      attachTo: document.body,
      global: {
        provide: { [httpKey]: { get } },
        directives: { loading: () => undefined },
      },
    })
    await flushPromises()
    await resizeTo(300)

    const plot = wrapper.get('.chart-plot[role="group"]')
    const plotEl = plot.element as HTMLElement
    vi.spyOn(plotEl, 'getBoundingClientRect').mockReturnValue({
      left: 10,
      width: 300,
    } as DOMRect)

    const svg = wrapper.get('svg[role="img"]')

    // 触屏点按：不阻断默认兼容鼠标事件，紧随发生 focus 时立即失焦，且保留锁定明细
    const touchLock = new PointerEvent('pointerdown', {
      clientX: 80,
      pointerType: 'touch',
      bubbles: true,
      cancelable: true,
    })
    svg.element.dispatchEvent(touchLock)
    plotEl.focus()
    await nextTick()
    expect(touchLock.defaultPrevented).toBe(false)
    expect(document.activeElement).not.toBe(plotEl)
    expect(wrapper.get('time').text()).toBe(firstHour)
    expect(wrapper.get('.chart-detail-lock').text()).toBe('已锁定 · 再点取消')

    // 再次触屏点按同一柱条：仍不阻断默认事件、立即失焦并解除锁定
    const touchUnlock = new PointerEvent('pointerdown', {
      clientX: 80,
      pointerType: 'touch',
      bubbles: true,
      cancelable: true,
    })
    svg.element.dispatchEvent(touchUnlock)
    plotEl.focus()
    await nextTick()
    expect(touchUnlock.defaultPrevented).toBe(false)
    expect(document.activeElement).not.toBe(plotEl)
    expect(wrapper.find('time').exists()).toBe(false)

    // 手写笔点按同样不阻断默认事件，聚焦后立即失焦并保留锁定
    const penLock = new PointerEvent('pointerdown', {
      clientX: 240,
      pointerType: 'pen',
      bubbles: true,
      cancelable: true,
    })
    svg.element.dispatchEvent(penLock)
    plotEl.focus()
    await nextTick()
    expect(penLock.defaultPrevented).toBe(false)
    expect(document.activeElement).not.toBe(plotEl)
    expect(wrapper.get('time').text()).toBe(secondHour)
    expect(wrapper.get('.chart-detail-lock').text()).toBe('已锁定 · 再点取消')

    // 触屏点按未触发 focus 后结束点击，不污染后续键盘 Tab 直接聚焦与方向键导航
    const touchNoFocus = new PointerEvent('pointerdown', {
      clientX: 240,
      pointerType: 'touch',
      bubbles: true,
      cancelable: true,
    })
    svg.element.dispatchEvent(touchNoFocus)
    await svg.trigger('click')
    expect(wrapper.find('time').exists()).toBe(false)

    plotEl.focus()
    await nextTick()
    expect(document.activeElement).toBe(plotEl)
    await plot.trigger('keydown', { key: 'ArrowRight' })
    expect(wrapper.get('time').text()).toBe(firstHour)
    plotEl.blur()
    await nextTick()

    // 鼠标点击不阻断默认事件，聚焦后保持焦点并正常锁定
    const mouseLock = new PointerEvent('pointerdown', {
      clientX: 240,
      pointerType: 'mouse',
      bubbles: true,
      cancelable: true,
    })
    svg.element.dispatchEvent(mouseLock)
    plotEl.focus()
    await nextTick()
    expect(mouseLock.defaultPrevented).toBe(false)
    expect(document.activeElement).toBe(plotEl)
    expect(wrapper.get('time').text()).toBe(secondHour)
  })

  it('非鼠标指针在 pointercancel、无 click 的 pointerup 与 pointerleave 后不吞掉后续键盘焦点', async () => {
    vi.useFakeTimers()
    try {
      const get = vi.fn().mockResolvedValue(response(data(hours)))
      const wrapper = mount(HourlyStatsChart, {
        attachTo: document.body,
        global: {
          provide: { [httpKey]: { get } },
          directives: { loading: () => undefined },
        },
      })
      await flushPromises()
      await resizeTo(300)

      const plot = wrapper.get('.chart-plot[role="group"]')
      const plotEl = plot.element as HTMLElement
      vi.spyOn(plotEl, 'getBoundingClientRect').mockReturnValue({
        left: 10,
        width: 300,
      } as DOMRect)
      const svg = wrapper.get('svg[role="img"]')

      // 1. pointerdown(touch) -> pointercancel -> focus 保持焦点
      svg.element.dispatchEvent(
        new PointerEvent('pointerdown', {
          clientX: 80,
          pointerType: 'touch',
          bubbles: true,
          cancelable: true,
        }),
      )
      svg.element.dispatchEvent(
        new PointerEvent('pointercancel', {
          pointerType: 'touch',
          bubbles: true,
        }),
      )
      plotEl.focus()
      await nextTick()
      expect(document.activeElement).toBe(plotEl)
      plotEl.blur()
      await nextTick()

      // 2. pointerdown(touch) -> pointerup（无 click）后键盘 Tab 触发 window 捕获期清理，focus 保持焦点
      svg.element.dispatchEvent(
        new PointerEvent('pointerdown', {
          clientX: 240,
          pointerType: 'touch',
          bubbles: true,
          cancelable: true,
        }),
      )
      svg.element.dispatchEvent(
        new PointerEvent('pointerup', {
          clientX: 240,
          pointerType: 'touch',
          bubbles: true,
        }),
      )
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Tab', bubbles: true }))
      plotEl.focus()
      await nextTick()
      expect(document.activeElement).toBe(plotEl)
      plotEl.blur()
      await nextTick()

      // 3. pointerdown(touch) -> pointerup（无 click）兜底计时窗口内仍可吸收延迟兼容 focus，到期后自动自洁保持焦点
      svg.element.dispatchEvent(
        new PointerEvent('pointerdown', {
          clientX: 80,
          pointerType: 'touch',
          bubbles: true,
          cancelable: true,
        }),
      )
      svg.element.dispatchEvent(
        new PointerEvent('pointerup', {
          clientX: 80,
          pointerType: 'touch',
          bubbles: true,
        }),
      )
      await vi.advanceTimersByTimeAsync(100)
      plotEl.focus()
      await nextTick()
      expect(document.activeElement).not.toBe(plotEl)

      svg.element.dispatchEvent(
        new PointerEvent('pointerdown', {
          clientX: 240,
          pointerType: 'touch',
          bubbles: true,
          cancelable: true,
        }),
      )
      svg.element.dispatchEvent(
        new PointerEvent('pointerup', {
          clientX: 240,
          pointerType: 'touch',
          bubbles: true,
        }),
      )
      await vi.advanceTimersByTimeAsync(400)
      plotEl.focus()
      await nextTick()
      expect(document.activeElement).toBe(plotEl)
      plotEl.blur()
      await nextTick()

      // 4. pointerdown(pen) -> pointerleave 保留明细，兜底定时到期自动自洁且保持焦点
      svg.element.dispatchEvent(
        new PointerEvent('pointerdown', {
          clientX: 80,
          pointerType: 'pen',
          bubbles: true,
          cancelable: true,
        }),
      )
      svg.element.dispatchEvent(
        new PointerEvent('pointerleave', {
          pointerType: 'pen',
          bubbles: true,
        }),
      )
      await nextTick()
      expect(wrapper.get('time').text()).toBe(firstHour)
      await vi.advanceTimersByTimeAsync(400)
      plotEl.focus()
      await nextTick()
      expect(document.activeElement).toBe(plotEl)
      plotEl.blur()
      await nextTick()

      // 5. pointerdown(touch) 后尚未收到 pointerup/click，刷新变空卸载 <svg> 应立即清理抑制标志
      svg.element.dispatchEvent(
        new PointerEvent('pointerdown', {
          clientX: 80,
          pointerType: 'touch',
          bubbles: true,
          cancelable: true,
        }),
      )
      get.mockResolvedValueOnce(response(data([])))
      await wrapper.get('button[aria-label="刷新请求趋势"]').trigger('click')
      await flushPromises()
      expect(wrapper.find('svg[role="img"]').exists()).toBe(false)
      get.mockResolvedValueOnce(response(data(hours)))
      await wrapper.get('.chart-empty button').trigger('click')
      await flushPromises()
      expect(wrapper.find('svg[role="img"]').exists()).toBe(true)
      // 不推进 400ms 定时器也直接保持焦点，证明由 watch(points) 立即完成清理
      plotEl.focus()
      await nextTick()
      expect(document.activeElement).toBe(plotEl)
      plotEl.blur()
      await nextTick()
    } finally {
      vi.useRealTimers()
    }
  })
})
