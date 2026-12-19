// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { defineAsyncComponent, defineComponent, h, ref } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  BENTO_MIN_CONTAINER_WIDTH,
  BENTO_ROW_GAP_PX,
  BENTO_ROW_UNIT_PX,
  computeHomeBentoPlacements,
  useHomeBentoLayout,
  type HomeBentoCardSpec,
} from '@/composables/useHomeBentoLayout'

enableAutoUnmount(afterEach)

class MockResizeObserver {
  static instances: MockResizeObserver[] = []
  readonly callback: ResizeObserverCallback
  readonly observed = new Set<Element>()
  disconnected = false

  constructor(callback: ResizeObserverCallback) {
    this.callback = callback
    MockResizeObserver.instances.push(this)
  }

  observe(target: Element) {
    this.observed.add(target)
  }

  unobserve(target: Element) {
    this.observed.delete(target)
  }

  disconnect() {
    this.disconnected = true
    this.observed.clear()
  }

  trigger(target: Element, width: number, height: number, borderBoxBlockSize?: number) {
    const entry: ResizeObserverEntry = {
      target,
      contentRect: { width, height } as DOMRectReadOnly,
      borderBoxSize:
        borderBoxBlockSize !== undefined
          ? [{ inlineSize: width, blockSize: borderBoxBlockSize }]
          : [],
      contentBoxSize: [],
      devicePixelContentBoxSize: [],
    }
    this.callback([entry], this as unknown as ResizeObserver)
  }
}

const mockElementRect = (el: HTMLElement, width: number, height: number) => {
  el.getBoundingClientRect = () =>
    ({
      x: 0,
      y: 0,
      left: 0,
      top: 0,
      right: width,
      bottom: height,
      width,
      height,
      toJSON: () => ({}),
    }) as DOMRect
}

describe('useHomeBentoLayout 零依赖 Dense Bento 12 列 Skyline 选位与空槽位自动隐藏', () => {
  afterEach(() => {
    MockResizeObserver.instances = []
    vi.unstubAllGlobals()
  })

  it('容器宽于 820px 时激活 Dense Bento 并计算 gridColumn / gridRow，缩窄后回退并在卸载时断开观测', async () => {
    vi.stubGlobal('ResizeObserver', MockResizeObserver)

    let api!: ReturnType<typeof useHomeBentoLayout>
    const hostEl = document.createElement('div')
    mockElementRect(hostEl, 1200, 800)
    const specs: HomeBentoCardSpec[] = [{ id: 'version', span: 4 }]

    const Host = defineComponent({
      setup() {
        const hostRef = ref<HTMLElement | null>(hostEl)
        api = useHomeBentoLayout(hostRef, () => specs)
        return () => h('div')
      },
    })
    const wrapper = mount(Host)

    expect(api.isBentoActive.value).toBe(true)

    const cardInner = document.createElement('div')
    cardInner.appendChild(document.createElement('section'))
    mockElementRect(cardInner, 360, 200)
    api.setInnerElement('version', cardInner)

    const expectedSpan = Math.ceil((200 + BENTO_ROW_GAP_PX) / BENTO_ROW_UNIT_PX)
    expect(api.rowSpans.version).toBe(expectedSpan)
    expect(api.getSlotBentoStyle('version')).toEqual({
      gridColumn: '1 / span 4',
      gridRow: `1 / span ${expectedSpan}`,
    })

    // 内容增高后由 itemObserver 优先采用 borderBoxSize.blockSize 触发重测（忽略缩放后 rect）
    mockElementRect(cardInner, 360, 320)
    const itemObserver = MockResizeObserver.instances[0]!
    itemObserver.trigger(cardInner, 360, 320, 344)
    const tallerSpan = Math.ceil((344 + BENTO_ROW_GAP_PX) / BENTO_ROW_UNIT_PX)
    expect(api.getSlotBentoStyle('version')).toEqual({
      gridColumn: '1 / span 4',
      gridRow: `1 / span ${tallerSpan}`,
    })

    // 容器缩窄至低于阈值时退出 Dense Bento 紧密模式
    const hostObserver = MockResizeObserver.instances[1]!
    hostObserver.trigger(hostEl, BENTO_MIN_CONTAINER_WIDTH - 20, 800)
    expect(api.isBentoActive.value).toBe(false)
    expect(api.getSlotBentoStyle('version')).toBeUndefined()

    wrapper.unmount()
    expect(itemObserver.disconnected).toBe(true)
    expect(hostObserver.disconnected).toBe(true)
  })

  it('右列高卡展开超出左列总高时，其下方 8 列宽卡留在右列紧贴下方不横跳至左侧；4 列小卡仍补进左列', () => {
    const specs: HomeBentoCardSpec[] = [
      { id: 'upcoming-schedules', span: 4 },
      { id: 'recent-activities', span: 8 },
      { id: 'version', span: 4 },
      { id: 'usage-tips', span: 8 },
    ]

    // 收起态：左列（55 + 48 = 103）高于右列（70），使用提示落在右列 5..12
    const collapsed = computeHomeBentoPlacements(
      specs,
      {
        'upcoming-schedules': 55,
        'recent-activities': 70,
        version: 48,
        'usage-tips': 65,
      },
      {},
    )
    expect(collapsed['usage-tips']).toEqual({
      colStart: 4,
      span: 8,
      rowStart: 70,
      rowSpan: 65,
    })

    // 展开态：右列最近活动增高至 115（高于左列 103），使用提示在 5..12 接缝落差为 0，留在右列不横跳
    const expanded = computeHomeBentoPlacements(
      specs,
      {
        'upcoming-schedules': 55,
        'recent-activities': 115,
        version: 48,
        'usage-tips': 65,
      },
      {},
    )
    expect(expanded['usage-tips']).toEqual({
      colStart: 4,
      span: 8,
      rowStart: 115,
      rowSpan: 65,
    })

    // 若下方是一张 4 列小卡，依然优先补入左列空位（colStart: 0, rowStart: 103）
    const withSmallTail = computeHomeBentoPlacements(
      [...specs, { id: 'v115-monitor', span: 4 }],
      {
        'upcoming-schedules': 55,
        'recent-activities': 115,
        version: 48,
        'usage-tips': 65,
        'v115-monitor': 50,
      },
      {},
    )
    expect(withSmallTail['v115-monitor']).toEqual({
      colStart: 0,
      span: 4,
      rowStart: 103,
      rowSpan: 50,
    })

    // 尚未测出高度的非空卡片应安全暂落底部，不穿插到中段空洞
    const withUnmeasured = computeHomeBentoPlacements(
      [...specs, { id: 'v115-chart', span: 8 }],
      {
        'upcoming-schedules': 55,
        'recent-activities': 115,
        version: 48,
        'usage-tips': 65,
      },
      {},
    )
    expect(withUnmeasured['v115-chart']).toEqual({
      colStart: 0,
      span: 8,
      rowStart: 180,
      rowSpan: 1,
    })
  })

  it('全宽折叠提示下方左列略高于空态右列时，小卡留在左列不劈裂右轨，对称 8+4 及 6+6 / 4+4+4 组合均稳定', () => {
    // 无 115 账号折叠提示（span=12）拉平列高后，左列 upcoming(30) 略高于空态 recent(24)
    const collapsed48 = computeHomeBentoPlacements(
      [
        { id: 'v115-monitor', span: 12 },
        { id: 'upcoming-schedules', span: 4 },
        { id: 'recent-activities', span: 8 },
        { id: 'version', span: 4 },
        { id: 'usage-tips', span: 8 },
      ],
      {
        'v115-monitor': 16,
        'upcoming-schedules': 30,
        'recent-activities': 24,
        version: 35,
        'usage-tips': 55,
      },
      { 'v115-chart': true },
    )
    expect(collapsed48.version).toEqual({ colStart: 0, span: 4, rowStart: 46, rowSpan: 35 })
    expect(collapsed48['usage-tips']).toEqual({ colStart: 4, span: 8, rowStart: 40, rowSpan: 55 })

    // 对称自定义 8+4 布局：左侧宽卡略矮时，后续 4 列卡留在右轨不切入左侧宽轨
    const mirrored84 = computeHomeBentoPlacements(
      [
        { id: 'recent-activities', span: 8 },
        { id: 'upcoming-schedules', span: 4 },
        { id: 'version', span: 4 },
        { id: 'usage-tips', span: 8 },
      ],
      {
        'recent-activities': 24,
        'upcoming-schedules': 30,
        version: 35,
        'usage-tips': 55,
      },
      {},
    )
    expect(mirrored84.version).toEqual({ colStart: 8, span: 4, rowStart: 30, rowSpan: 35 })
    expect(mirrored84['usage-tips']).toEqual({ colStart: 0, span: 8, rowStart: 24, rowSpan: 55 })

    // 自定义 6+6 与 4+4+4 瀑布流按最矮列自然续接
    const twoColumn = computeHomeBentoPlacements(
      [
        { id: 'upcoming-schedules', span: 6 },
        { id: 'recent-activities', span: 6 },
        { id: 'version', span: 6 },
        { id: 'usage-tips', span: 6 },
      ],
      {
        'upcoming-schedules': 40,
        'recent-activities': 24,
        version: 30,
        'usage-tips': 20,
      },
      {},
    )
    expect(twoColumn.version).toEqual({ colStart: 6, span: 6, rowStart: 24, rowSpan: 30 })
    expect(twoColumn['usage-tips']).toEqual({ colStart: 0, span: 6, rowStart: 40, rowSpan: 20 })

    const threeColumn = computeHomeBentoPlacements(
      [
        { id: 'v115-monitor', span: 4 },
        { id: 'upcoming-schedules', span: 4 },
        { id: 'version', span: 4 },
        { id: 'usage-tips', span: 4 },
      ],
      {
        'v115-monitor': 30,
        'upcoming-schedules': 50,
        version: 20,
        'usage-tips': 40,
      },
      {},
    )
    expect(threeColumn['usage-tips']).toEqual({ colStart: 8, span: 4, rowStart: 20, rowSpan: 40 })
  })

  it('存在大高度差或两张小卡可拼满宽低谷时仍允许合理跨轨补位，不过度防御', () => {
    // 左列 120、右列 8 列低谷 24，后续两张 4 列卡正好拼满 8 列再承接 8 列卡
    const twinSmallFill = computeHomeBentoPlacements(
      [
        { id: 'v115-monitor', span: 4 },
        { id: 'recent-activities', span: 8 },
        { id: 'upcoming-schedules', span: 4 },
        { id: 'version', span: 4 },
        { id: 'usage-tips', span: 8 },
      ],
      {
        'v115-monitor': 120,
        'recent-activities': 24,
        'upcoming-schedules': 35,
        version: 40,
        'usage-tips': 55,
      },
      {},
    )
    expect(twinSmallFill['upcoming-schedules']).toEqual({
      colStart: 4,
      span: 4,
      rowStart: 24,
      rowSpan: 35,
    })
    expect(twinSmallFill.version).toEqual({
      colStart: 8,
      span: 4,
      rowStart: 24,
      rowSpan: 40,
    })
    expect(twinSmallFill['usage-tips']).toEqual({
      colStart: 4,
      span: 8,
      rowStart: 64,
      rowSpan: 55,
    })

    // 左列 160 远高于右列 24，单张 4 列卡跨入右轨可显著压缩整页总高（160 vs 195）时允许补位
    const hugeHeightGap = computeHomeBentoPlacements(
      [
        { id: 'v115-monitor', span: 4 },
        { id: 'recent-activities', span: 8 },
        { id: 'version', span: 4 },
        { id: 'usage-tips', span: 8 },
      ],
      {
        'v115-monitor': 160,
        'recent-activities': 24,
        version: 35,
        'usage-tips': 55,
      },
      {},
    )
    expect(hugeHeightGap.version).toEqual({
      colStart: 4,
      span: 4,
      rowStart: 24,
      rowSpan: 35,
    })
  })

  it('后序卡片小幅或大幅增高不影响前序卡片位置，且不为 6 列卡切出 2 列死缝', () => {
    const customSpecs: HomeBentoCardSpec[] = [
      { id: 'v115-monitor', span: 8 },
      { id: 'v115-chart', span: 6 },
      { id: 'upcoming-schedules', span: 4 },
      { id: 'recent-activities', span: 6 },
      { id: 'version', span: 4 },
    ]
    const baseHeights = {
      'v115-monitor': 59,
      'v115-chart': 130,
      'upcoming-schedules': 61,
      'recent-activities': 76,
    }

    const before = computeHomeBentoPlacements(customSpecs, { ...baseHeights, version: 127 }, {})
    const afterOneRow = computeHomeBentoPlacements(
      customSpecs,
      { ...baseHeights, version: 128 },
      {},
    )
    const afterLargeGrow = computeHomeBentoPlacements(
      customSpecs,
      { ...baseHeights, version: 320 },
      {},
    )

    expect(before['v115-chart']).toEqual({ colStart: 0, span: 6, rowStart: 59, rowSpan: 130 })
    expect(before['recent-activities']).toEqual({
      colStart: 6,
      span: 6,
      rowStart: 61,
      rowSpan: 76,
    })
    const precedingIds = [
      'v115-monitor',
      'v115-chart',
      'upcoming-schedules',
      'recent-activities',
    ] as const
    for (const id of precedingIds) {
      expect(afterOneRow[id]).toEqual(before[id])
      expect(afterLargeGrow[id]).toEqual(before[id])
    }

    // 后序非空宽卡尚未测出高度时也参与防劈裂，首次测高完成后前序小卡不横跳
    const asyncWideSpecs: HomeBentoCardSpec[] = [
      { id: 'upcoming-schedules', span: 4 },
      { id: 'recent-activities', span: 8 },
      { id: 'version', span: 4 },
      { id: 'v115-chart', span: 8 },
    ]
    const beforeChartMeasured = computeHomeBentoPlacements(
      asyncWideSpecs,
      { 'upcoming-schedules': 30, 'recent-activities': 24, version: 35 },
      {},
    )
    const afterChartMeasured = computeHomeBentoPlacements(
      asyncWideSpecs,
      { 'upcoming-schedules': 30, 'recent-activities': 24, version: 35, 'v115-chart': 55 },
      {},
    )
    expect(beforeChartMeasured.version).toEqual({ colStart: 0, span: 4, rowStart: 30, rowSpan: 35 })
    expect(afterChartMeasured.version).toEqual(beforeChartMeasured.version)
    expect(afterChartMeasured['v115-chart']).toEqual({
      colStart: 4,
      span: 8,
      rowStart: 24,
      rowSpan: 55,
    })
  })

  it('带加载占位的异步宽卡在 chunk 加载前后均不触发前序卡片换列', async () => {
    vi.stubGlobal('ResizeObserver', MockResizeObserver)

    let resolveAsyncChart!: (comp: ReturnType<typeof defineComponent>) => void
    const AsyncChart = defineAsyncComponent({
      loader: () =>
        new Promise<ReturnType<typeof defineComponent>>((resolve) => {
          resolveAsyncChart = resolve
        }),
      loadingComponent: defineComponent({
        name: 'AsyncChartLoading',
        setup: () => () => h('section', { class: 'async-chart-placeholder' }),
      }),
      delay: 0,
    })

    const specs: HomeBentoCardSpec[] = [
      { id: 'upcoming-schedules', span: 4 },
      { id: 'recent-activities', span: 8 },
      { id: 'version', span: 4 },
      { id: 'v115-chart', span: 8 },
    ]
    const heights: Record<string, number> = {
      'upcoming-schedules': 104,
      'recent-activities': 80,
      version: 124,
      'v115-chart': 204,
    }

    let api!: ReturnType<typeof useHomeBentoLayout>
    const Host = defineComponent({
      setup() {
        const hostRef = ref<HTMLElement | null>(null)
        api = useHomeBentoLayout(hostRef, () => specs)
        return () =>
          h(
            'div',
            {
              ref: (el) => {
                const node = el as HTMLElement | null
                if (node) mockElementRect(node, 1200, 800)
                hostRef.value = node
              },
            },
            specs.map((spec) =>
              h(
                'div',
                {
                  key: spec.id,
                  ref: (el) => {
                    const node = el as HTMLElement | null
                    if (node && spec.id !== 'v115-chart') {
                      mockElementRect(node, 400, heights[spec.id]!)
                    }
                    api.setInnerElement(spec.id, node)
                  },
                },
                spec.id === 'v115-chart' ? [h(AsyncChart)] : [h('section', spec.id)],
              ),
            ),
          )
      },
    })

    mount(Host)
    await flushPromises()

    // 异步 chunk 加载中：占位节点使 emptySlots 为 false，version 从首帧起稳留左列
    expect(api.emptySlots['v115-chart']).toBe(false)
    const beforeStyle = api.getSlotBentoStyle('version')
    expect(beforeStyle).toEqual({
      gridColumn: '1 / span 4',
      gridRow: `31 / span ${Math.ceil((124 + BENTO_ROW_GAP_PX) / BENTO_ROW_UNIT_PX)}`,
    })

    // 异步 chunk 就绪挂载真实组件并测出高度后，version 位置保持零变动
    resolveAsyncChart(
      defineComponent({
        name: 'AsyncChartResolved',
        setup: () => () => h('section', { class: 'async-chart-ready' }),
      }),
    )
    await flushPromises()
    const itemObserver = MockResizeObserver.instances[0]!
    const chartInner = [...itemObserver.observed].find((el) =>
      Boolean(el.querySelector('.async-chart-ready')),
    ) as HTMLElement
    expect(chartInner).toBeDefined()
    mockElementRect(chartInner, 800, heights['v115-chart']!)
    itemObserver.trigger(chartInner, 800, heights['v115-chart']!, heights['v115-chart']!)
    await flushPromises()

    expect(api.getSlotBentoStyle('version')).toEqual(beforeStyle)
    expect(api.getSlotBentoStyle('v115-chart')).toEqual({
      gridColumn: '5 / span 8',
      gridRow: `25 / span ${Math.ceil((204 + BENTO_ROW_GAP_PX) / BENTO_ROW_UNIT_PX)}`,
    })
  })

  it('条件空卡（无子元素）自动标记 emptySlots 实现零高度零间距，子节点挂载后立即恢复测算', async () => {
    vi.stubGlobal('ResizeObserver', MockResizeObserver)

    let api!: ReturnType<typeof useHomeBentoLayout>
    const hostEl = document.createElement('div')
    mockElementRect(hostEl, 1200, 800)
    const specs: HomeBentoCardSpec[] = [{ id: 'announcement', span: 12 }]

    mount(
      defineComponent({
        setup() {
          const hostRef = ref<HTMLElement | null>(hostEl)
          api = useHomeBentoLayout(hostRef, () => specs)
          return () => h('div')
        },
      }),
    )

    const conditionalInner = document.createElement('div')
    mockElementRect(conditionalInner, 0, 0)
    api.setInnerElement('announcement', conditionalInner)

    expect(api.emptySlots.announcement).toBe(true)
    expect(api.getSlotBentoStyle('announcement')).toBeUndefined()

    // 异步公告渲染出子元素时，模拟 display: none 刚解除瞬间仍返回 0，随后在 nextTick 拿到真实高度
    let readCount = 0
    conditionalInner.getBoundingClientRect = () => {
      readCount += 1
      const height = readCount === 1 ? 0 : 96
      return {
        x: 0,
        y: 0,
        left: 0,
        top: 0,
        right: 1200,
        bottom: height,
        width: 1200,
        height,
        toJSON: () => ({}),
      } as DOMRect
    }
    conditionalInner.appendChild(document.createElement('div'))
    await flushPromises()

    expect(readCount).toBeGreaterThanOrEqual(2)
    expect(api.emptySlots.announcement).toBe(false)
    expect(api.getSlotBentoStyle('announcement')).toEqual({
      gridColumn: '1 / span 12',
      gridRow: `1 / span ${Math.ceil((96 + BENTO_ROW_GAP_PX) / BENTO_ROW_UNIT_PX)}`,
    })
  })

  it('全部隐藏后恢复重建宿主、编辑态缩放测高及失活 width=0 均能保持准确 Bento 状态', async () => {
    vi.stubGlobal('ResizeObserver', MockResizeObserver)

    let api!: ReturnType<typeof useHomeBentoLayout>
    const hostRef = ref<HTMLElement | null>(null)
    const specs: HomeBentoCardSpec[] = [{ id: 'recent-activities', span: 8 }]
    mount(
      defineComponent({
        setup() {
          api = useHomeBentoLayout(hostRef, () => specs)
          return () => h('div')
        },
      }),
    )

    // 初始全部隐藏（hostRef 为 null），随后恢复显示挂载新宿主节点
    expect(api.isBentoActive.value).toBe(false)
    const mountedHost = document.createElement('div')
    mockElementRect(mountedHost, 1200, 800)
    hostRef.value = mountedHost
    await flushPromises()
    expect(api.isBentoActive.value).toBe(true)

    // 模拟编辑态入场 transform: scale(0.98) 导致 getBoundingClientRect 缩水，但 offsetHeight 保持真实高度
    const cardInner = document.createElement('div')
    cardInner.appendChild(document.createElement('section'))
    Object.defineProperty(cardInner, 'offsetHeight', { configurable: true, value: 450 })
    mockElementRect(cardInner, 360, 441)
    api.setInnerElement('recent-activities', cardInner)
    expect(api.rowSpans['recent-activities']).toBe(
      Math.ceil((450 + BENTO_ROW_GAP_PX) / BENTO_ROW_UNIT_PX),
    )

    // KeepAlive / v-show 隐藏时收到 width=0 不应清除 isBentoActive，避免切回首帧跳动
    const hostObserver = MockResizeObserver.instances[1]!
    hostObserver.trigger(mountedHost, 0, 0)
    expect(api.isBentoActive.value).toBe(true)
  })
})
