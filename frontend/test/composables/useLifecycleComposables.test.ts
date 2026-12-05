// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElNotification, type NotificationHandle } from 'element-plus'
import { defineComponent, h, KeepAlive, nextTick, onActivated, ref, type VNode } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useOperationContext } from '@/composables/useOperationContext'
import { useScopedSettingsFeedback } from '@/composables/useScopedSettingsFeedback'
import { useVirtualTooltip } from '@/composables/useVirtualTooltip'
import { closeSettingsNotification } from '@/utils/settingsFeedback'

enableAutoUnmount(afterEach)
afterEach(() => {
  closeSettingsNotification()
  vi.restoreAllMocks()
})

function mountInKeepAlive<T>(setupTarget: () => T, renderTarget?: () => VNode) {
  let exposed!: T
  const Target = defineComponent({
    setup() {
      exposed = setupTarget()
      return renderTarget ?? (() => h('div', 'target'))
    },
  })
  const Other = defineComponent({ setup: () => () => h('div', 'other') })
  const active = ref(true)
  const wrapper = mount(
    {
      setup: () => () => h(KeepAlive, { max: 2 }, () => (active.value ? h(Target) : h(Other))),
    },
    { attachTo: document.body },
  )
  return { wrapper, active, exposed }
}

describe('生命周期与反竞态组合函数', () => {
  it('useActiveRequestGate 失活与卸载自动失效旧请求，重激活先于业务 onActivated 恢复', async () => {
    const activatedIds: number[] = []
    const { wrapper, active, exposed } = mountInKeepAlive(() => {
      const gate = useActiveRequestGate()
      const persistentGate = useActiveRequestGate({ invalidateOnDeactivate: false })
      onActivated(() => {
        activatedIds.push(gate.next())
      })
      return { gate, persistentGate }
    })

    const firstId = activatedIds[0]
    const persistentId = exposed.persistentGate.next()
    expect(exposed.gate.isCurrent(firstId)).toBe(true)
    expect(exposed.persistentGate.isCurrent(persistentId)).toBe(true)

    active.value = false
    await nextTick()
    expect(exposed.gate.isCurrent(firstId)).toBe(false)
    expect(exposed.persistentGate.isCurrent(persistentId)).toBe(true)

    active.value = true
    await nextTick()
    const secondId = activatedIds[1]
    expect(exposed.gate.isCurrent(firstId)).toBe(false)
    expect(exposed.gate.isCurrent(secondId)).toBe(true)

    wrapper.unmount()
    expect(exposed.gate.isCurrent(secondId)).toBe(false)
    expect(exposed.persistentGate.isCurrent(persistentId)).toBe(false)
  })

  it('useScopedSettingsFeedback 在 Tab 失活、KeepAlive 失活与卸载时自动关闭并静默拦截通知', async () => {
    const closeSpies: Array<ReturnType<typeof vi.fn>> = []
    const handles: NotificationHandle[] = []
    vi.spyOn(ElNotification, 'success').mockImplementation(() => {
      const closeSpy = vi.fn()
      const handle: NotificationHandle = { close: closeSpy }
      closeSpies.push(closeSpy)
      handles.push(handle)
      return handle
    })
    const tabActive = ref(true)

    const { wrapper, active, exposed } = mountInKeepAlive(() =>
      useScopedSettingsFeedback(['ai', 'ai:readback'], { active: () => tabActive.value }),
    )

    expect(exposed.notify({ title: '已保存', type: 'success', description: 'ok' })).toBe(handles[0])
    expect(
      exposed.notify(
        { title: '回读完成', type: 'success', description: 'ok' },
        { scope: 'ai:readback' },
      ),
    ).toBe(handles[1])
    tabActive.value = false
    expect(closeSpies[0]).toHaveBeenCalledTimes(1)
    expect(closeSpies[1]).toHaveBeenCalledTimes(1)
    expect(exposed.notify({ title: '忽略', type: 'success', description: 'skip' })).toBeNull()

    tabActive.value = true
    expect(exposed.notify({ title: '恢复', type: 'success', description: 'ok' })).toBe(handles[2])
    active.value = false
    await nextTick()
    expect(closeSpies[2]).toHaveBeenCalledTimes(1)
    expect(exposed.notify({ title: '失活忽略', type: 'success', description: 'skip' })).toBeNull()

    active.value = true
    await nextTick()
    expect(exposed.notify({ title: '重载', type: 'success', description: 'ok' })).toBe(handles[3])
    wrapper.unmount()
    expect(closeSpies[3]).toHaveBeenCalledTimes(1)
    expect(exposed.isMounted()).toBe(false)
    expect(exposed.isActive()).toBe(false)
  })

  it('useOperationContext 并发 start 覆盖旧操作，失活与卸载自动触发 onInvalidate', async () => {
    const onInvalidate = vi.fn()
    const { wrapper, active, exposed } = mountInKeepAlive(() =>
      useOperationContext<{ id: number }>({ onInvalidate }),
    )

    const s1 = exposed.start({ id: 1 })
    const s2 = exposed.start({ id: 2 })
    expect(onInvalidate).toHaveBeenCalledTimes(2)
    expect(exposed.isCurrent(s1)).toBe(false)
    expect(exposed.isCurrent(s2)).toBe(true)
    expect(exposed.isCurrent(s2, (cur) => cur.id === 999)).toBe(false)
    expect(exposed.finish(s1)).toBe(false)

    active.value = false
    await nextTick()
    expect(onInvalidate).toHaveBeenCalledTimes(3)
    expect(exposed.active.value).toBeNull()
    expect(exposed.isCurrent(s2)).toBe(false)

    active.value = true
    await nextTick()
    const s3 = exposed.start({ id: 3 })
    expect(exposed.finish(s3)).toBe(true)
    const s4 = exposed.start({ id: 4 })
    const beforeUnmount = onInvalidate.mock.calls.length
    wrapper.unmount()
    expect(exposed.isCurrent(s4)).toBe(false)
    expect(onInvalidate.mock.calls.length).toBeGreaterThan(beforeUnmount)
  })

  it('useVirtualTooltip 支持 clearOn、pruneOn 断连清理及失活 / 卸载自动清空', async () => {
    const clearFlag = ref(false)
    const rows = ref(['a', 'b'])
    const { wrapper, active, exposed } = mountInKeepAlive(
      () => useVirtualTooltip<string>({ clearOn: clearFlag, pruneOn: rows }),
      () =>
        h(
          'div',
          rows.value.map((r) => h('span', { key: r, 'data-row': r }, `item-${r}`)),
        ),
    )

    const elA = wrapper.get('[data-row="a"]').element as HTMLElement
    expect(elA.isConnected).toBe(true)
    exposed.show({ currentTarget: elA }, 'tip-a')
    expect(exposed.active.value?.data).toBe('tip-a')
    clearFlag.value = true
    expect(exposed.active.value).toBeNull()

    exposed.show({ currentTarget: elA }, 'tip-a')
    rows.value = ['a', 'b', 'c']
    await flushPromises()
    expect(elA.isConnected).toBe(true)
    expect(exposed.active.value?.data).toBe('tip-a')

    rows.value = ['b', 'c']
    await flushPromises()
    expect(elA.isConnected).toBe(false)
    expect(exposed.active.value).toBeNull()

    const elB = wrapper.get('[data-row="b"]').element as HTMLElement
    exposed.show({ currentTarget: elB }, 'tip-b')
    active.value = false
    await nextTick()
    expect(exposed.active.value).toBeNull()

    active.value = true
    await nextTick()
    exposed.show({ currentTarget: elB }, 'tip-b')
    wrapper.unmount()
    expect(exposed.active.value).toBeNull()
  })
})
