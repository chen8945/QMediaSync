// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h, ref } from 'vue'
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
