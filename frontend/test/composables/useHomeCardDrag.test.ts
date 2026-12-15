// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h, ref } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { useHomeCardDrag } from '@/composables/useHomeCardDrag'
import type { HomeCardId } from '@/utils/homeLayoutPrefs'

enableAutoUnmount(afterEach)

interface RectBox {
  left: number
  top: number
  width: number
  height: number
}

const makeDomRect = (box: RectBox): DOMRect =>
  ({
    x: box.left,
    y: box.top,
    left: box.left,
    top: box.top,
    right: box.left + box.width,
    bottom: box.top + box.height,
    width: box.width,
    height: box.height,
    toJSON: () => ({}),
  }) as DOMRect

const parseTranslate = (transform: string): { tx: number; ty: number } => {
  const match = /translate3d\((-?[\d.]+)px,\s*(-?[\d.]+)px/.exec(transform)
  if (!match?.[1] || !match[2]) return { tx: 0, ty: 0 }
  return { tx: Number.parseFloat(match[1]), ty: Number.parseFloat(match[2]) }
}

const dispatchPointerMove = (clientX: number, clientY: number, buttons = 1, pointerId = 1) => {
  const event = new PointerEvent('pointermove', {
    pointerId,
    pointerType: 'mouse',
    clientX,
    clientY,
    buttons,
  })
  window.dispatchEvent(event)
}

describe('useHomeCardDrag 2D 拖拽、防误换与 FLIP 稳定坐标', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('不等高同排配对卡微移不误触发换位，水平越过中点正常互换，FLIP 过渡中不发生乒乓回弹', async () => {
    let order: HomeCardId[] = ['recent-activities', 'upcoming-schedules']
    const isEditing = ref(true)
    const flowRects: Record<'recent-activities' | 'upcoming-schedules', RectBox> = {
      'recent-activities': { left: 0, top: 0, width: 500, height: 420 },
      'upcoming-schedules': { left: 516, top: 0, width: 500, height: 170 },
    }

    const syncFlowRects = () => {
      const first = order[0]! as 'recent-activities' | 'upcoming-schedules'
      const second = order[1]! as 'recent-activities' | 'upcoming-schedules'
      flowRects[first] = { ...flowRects[first], left: 0, top: 0 }
      flowRects[second] = { ...flowRects[second], left: 516, top: 0 }
    }

    let api!: ReturnType<typeof useHomeCardDrag>
    const Host = defineComponent({
      setup() {
        api = useHomeCardDrag({
          isEditing,
          getFullOrder: () => order,
          getVisibleIds: () => order,
          onReorder: (next) => {
            order = next
            syncFlowRects()
          },
        })
        return () => h('div')
      },
    })
    mount(Host)

    const leftEl = document.createElement('div')
    const rightEl = document.createElement('div')
    leftEl.getBoundingClientRect = () => {
      const { tx, ty } = parseTranslate(leftEl.style.transform)
      const base = flowRects['recent-activities']
      return makeDomRect({ ...base, left: base.left + tx, top: base.top + ty })
    }
    rightEl.getBoundingClientRect = () => {
      const { tx, ty } = parseTranslate(rightEl.style.transform)
      const base = flowRects['upcoming-schedules']
      return makeDomRect({ ...base, left: base.left + tx, top: base.top + ty })
    }
    api.setCardElement('recent-activities', leftEl)
    api.setCardElement('upcoming-schedules', rightEl)

    // 1. 按住高卡（420px）微移 1px（即使其中心 Y=210 > 右侧矮卡 bottom=170），绝不应误触互换
    api.onHandlePointerDown(
      'recent-activities',
      new PointerEvent('pointerdown', {
        pointerId: 1,
        pointerType: 'mouse',
        button: 0,
        clientX: 20,
        clientY: 20,
      }),
    )
    dispatchPointerMove(21, 21)
    await flushPromises()
    expect(order).toEqual(['recent-activities', 'upcoming-schedules'])

    // 2. 向右拖动越过右侧卡片中点（516 + 250 = 766），触发互换
    dispatchPointerMove(560, 20)
    await flushPromises()
    expect(order).toEqual(['upcoming-schedules', 'recent-activities'])

    // 3. 互换后兄弟卡正处于 FLIP 过渡中（style.transform 仍在右侧旧位），此时微小左抖不得触发乒乓回弹
    rightEl.style.transform = 'translate3d(516px, 0px, 0)'
    dispatchPointerMove(555, 20)
    await flushPromises()
    expect(order).toEqual(['upcoming-schedules', 'recent-activities'])

    // 4. 继续明显向左拖回越过左侧矮卡中点（0 + 250 = 250），高卡应可正常换回左侧
    dispatchPointerMove(-10, 20)
    await flushPromises()
    expect(order).toEqual(['recent-activities', 'upcoming-schedules'])

    window.dispatchEvent(new PointerEvent('pointerup', { pointerId: 1 }))
  })

  it('拖拽期间触发 window.blur 或鼠标按键已释放时立即结束拖拽并解绑全部监听', () => {
    let order: HomeCardId[] = ['version', 'usage-tips']
    const isEditing = ref(true)
    const removeSpy = vi.spyOn(window, 'removeEventListener')

    let api!: ReturnType<typeof useHomeCardDrag>
    mount(
      defineComponent({
        setup() {
          api = useHomeCardDrag({
            isEditing,
            getFullOrder: () => order,
            getVisibleIds: () => order,
            onReorder: (next) => {
              order = next
            },
          })
          return () => h('div')
        },
      }),
    )

    const cardEl = document.createElement('div')
    api.setCardElement('version', cardEl)

    api.onHandlePointerDown(
      'version',
      new PointerEvent('pointerdown', {
        pointerId: 2,
        pointerType: 'mouse',
        button: 0,
        clientX: 10,
        clientY: 10,
      }),
    )
    expect(api.draggingId.value).toBe('version')

    // 窗口失焦应立即结束拖拽、清理内联样式并解绑监听
    window.dispatchEvent(new Event('blur'))
    expect(api.draggingId.value).toBeNull()
    expect(cardEl.style.transform).toBe('')
    expect(removeSpy.mock.calls.some(([type]) => type === 'blur')).toBe(true)
    expect(removeSpy.mock.calls.some(([type]) => type === 'pointermove')).toBe(true)

    // 鼠标在外部松开后回到窗口移动（buttons === 0）同样立即收敛
    api.onHandlePointerDown(
      'version',
      new PointerEvent('pointerdown', {
        pointerId: 3,
        pointerType: 'mouse',
        button: 0,
        clientX: 10,
        clientY: 10,
      }),
    )
    expect(api.draggingId.value).toBe('version')
    dispatchPointerMove(40, 40, 0, 3)
    expect(api.draggingId.value).toBeNull()
  })
})
