// @vitest-environment happy-dom
import { CanceledError, type AxiosInstance } from 'axios'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElMessage, ElNotification, type NotificationHandle } from 'element-plus'
import { defineComponent, h, KeepAlive, nextTick, onActivated, ref, type VNode } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { useActiveRequestGate } from '@/composables/useActiveRequestGate'
import { useCronPreview } from '@/composables/useCronPreview'
import { useDirectoryRelationDialog } from '@/composables/useDirectoryRelationDialog'
import { useOperationContext } from '@/composables/useOperationContext'
import { useScopedSettingsFeedback } from '@/composables/useScopedSettingsFeedback'
import { useVirtualTooltip } from '@/composables/useVirtualTooltip'
import { HttpResponseError } from '@/http/errors'
import { closeSettingsNotification } from '@/utils/settingsFeedback'
import { createDeferred } from '../support/deferred'

enableAutoUnmount(afterEach)
afterEach(() => {
  closeSettingsNotification()
  vi.useRealTimers()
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
  it('useActiveRequestGate 失活与卸载自动失效旧请求，isActive 与生命周期保持一致，重激活先于业务 onActivated 恢复', async () => {
    const activatedIds: number[] = []
    const { wrapper, active, exposed } = mountInKeepAlive(() => {
      const gate = useActiveRequestGate()
      onActivated(() => {
        activatedIds.push(gate.next())
      })
      return { gate }
    })

    const firstId = activatedIds[0]
    expect(exposed.gate.isActive()).toBe(true)
    expect(exposed.gate.isCurrent(firstId)).toBe(true)

    active.value = false
    await nextTick()
    expect(exposed.gate.isActive()).toBe(false)
    expect(exposed.gate.isCurrent(firstId)).toBe(false)

    active.value = true
    await nextTick()
    const secondId = activatedIds[1]
    expect(exposed.gate.isActive()).toBe(true)
    expect(exposed.gate.isCurrent(firstId)).toBe(false)
    expect(exposed.gate.isCurrent(secondId)).toBe(true)

    wrapper.unmount()
    expect(exposed.gate.isActive()).toBe(false)
    expect(exposed.gate.isCurrent(secondId)).toBe(false)
  })

  it('useScopedSettingsFeedback 在 KeepAlive 失活与卸载时自动关闭并静默拦截通知', async () => {
    const closeSpies: Array<ReturnType<typeof vi.fn>> = []
    const handles: NotificationHandle[] = []
    vi.spyOn(ElNotification, 'success').mockImplementation(() => {
      const closeSpy = vi.fn()
      const handle: NotificationHandle = { close: closeSpy }
      closeSpies.push(closeSpy)
      handles.push(handle)
      return handle
    })

    const { wrapper, active, exposed } = mountInKeepAlive(() =>
      useScopedSettingsFeedback(['ai', 'ai:readback']),
    )

    expect(exposed.notify({ title: '已保存', type: 'success', description: 'ok' })).toBe(handles[0])
    expect(
      exposed.notify(
        { title: '回读完成', type: 'success', description: 'ok' },
        { scope: 'ai:readback' },
      ),
    ).toBe(handles[1])

    active.value = false
    await nextTick()
    expect(closeSpies[0]).toHaveBeenCalledTimes(1)
    expect(closeSpies[1]).toHaveBeenCalledTimes(1)
    expect(exposed.notify({ title: '失活忽略', type: 'success', description: 'skip' })).toBeNull()

    active.value = true
    await nextTick()
    expect(exposed.notify({ title: '重载', type: 'success', description: 'ok' })).toBe(handles[2])
    wrapper.unmount()
    expect(closeSpies[2]).toHaveBeenCalledTimes(1)
    expect(exposed.isMounted()).toBe(false)
    expect(exposed.isActive()).toBe(false)
  })

  it('useScopedSettingsFeedback 在 v-show 标签失活时关闭旧通知并拦截迟到通知，持久告警待切回后展示', async () => {
    const closeSpies: Array<ReturnType<typeof vi.fn>> = []
    const handles: NotificationHandle[] = []
    const makeHandle = () => {
      const closeSpy = vi.fn()
      const handle: NotificationHandle = { close: closeSpy }
      closeSpies.push(closeSpy)
      handles.push(handle)
      return handle
    }
    vi.spyOn(ElNotification, 'success').mockImplementation(makeHandle)
    vi.spyOn(ElNotification, 'warning').mockImplementation(makeHandle)
    vi.spyOn(ElNotification, 'error').mockImplementation(makeHandle)

    const tabActive = ref(true)
    let exposed!: ReturnType<typeof useScopedSettingsFeedback<'tmdb' | 'tmdb:test'>>
    const TabPanel = defineComponent({
      setup() {
        exposed = useScopedSettingsFeedback(['tmdb', 'tmdb:test'], {
          isActive: () => tabActive.value,
        })
        return () => h('div', 'tmdb-panel')
      },
    })
    const wrapper = mount(TabPanel, { attachTo: document.body })

    expect(exposed.isMounted()).toBe(true)
    expect(exposed.isActive()).toBe(true)
    expect(exposed.notify({ title: '保存成功', type: 'success', description: 'ok' })).toBe(
      handles[0],
    )

    // 模拟 v-show 切换隐藏当前标签（组件未卸载也未触发 onDeactivated）
    tabActive.value = false
    await nextTick()
    expect(closeSpies[0]).toHaveBeenCalledTimes(1)
    expect(exposed.isMounted()).toBe(true)
    expect(exposed.isActive()).toBe(false)
    expect(
      exposed.notify(
        { title: '迟到成功', type: 'success', description: 'should not leak or replay' },
        { scope: 'tmdb:test' },
      ),
    ).toBeNull()
    expect(ElNotification.success).toHaveBeenCalledTimes(1)

    // 失活期间的持久 warning/error 不得跨标签泄漏，但切回当前标签后展示
    expect(exposed.notify({ title: '部分生效', type: 'warning', description: '需重试' })).toBeNull()
    expect(
      exposed.notify(
        { title: '回读失败', type: 'error', description: '网络不可达' },
        { scope: 'tmdb:test' },
      ),
    ).toBeNull()
    expect(ElNotification.warning).not.toHaveBeenCalled()
    expect(ElNotification.error).not.toHaveBeenCalled()

    // 切回当前标签后，持久 warning/error 自动展示，瞬时 success 不会补弹
    tabActive.value = true
    await nextTick()
    expect(exposed.isActive()).toBe(true)
    expect(ElNotification.success).toHaveBeenCalledTimes(1)
    expect(ElNotification.warning).toHaveBeenCalledTimes(1)
    expect(ElNotification.error).toHaveBeenCalledTimes(1)
    expect(exposed.notify({ title: '重新保存', type: 'success', description: 'ok' })).toBe(
      handles[3],
    )
    expect(closeSpies[1]).toHaveBeenCalledTimes(1)

    // 切走标签的同微任务内（watch 尚未刷新前）收到的持久告警不得被失活清理误删
    tabActive.value = false
    expect(
      exposed.notify({ title: '同帧告警', type: 'warning', description: 'keep across flush' }),
    ).toBeNull()
    await nextTick()
    expect(closeSpies[2]).toHaveBeenCalledTimes(1)
    expect(closeSpies[3]).toHaveBeenCalledTimes(1)
    expect(ElNotification.warning).toHaveBeenCalledTimes(1)

    tabActive.value = true
    await nextTick()
    expect(ElNotification.warning).toHaveBeenCalledTimes(2)

    // 失活期间触发的持久告警若在切回前卸载或 close()，不得再弹出
    tabActive.value = false
    await nextTick()
    expect(exposed.notify({ title: '待丢弃告警', type: 'error', description: 'drop' })).toBeNull()
    wrapper.unmount()
    expect(ElNotification.error).toHaveBeenCalledTimes(1)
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

  it('useVirtualTooltip 对 mouseenter 启用冷启延时与热切换宽限，focusin 立即显示且卸载不泄漏定时器', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    try {
      const { wrapper, exposed } = mountInKeepAlive(
        () => useVirtualTooltip<string>({ openDelayMs: 260, warmGraceMs: 200 }),
        () =>
          h('div', [
            h('span', { 'data-row': 'a' }, 'item-a'),
            h('span', { 'data-row': 'b' }, 'item-b'),
          ]),
      )

      const elA = wrapper.get('[data-row="a"]').element as HTMLElement
      const elB = wrapper.get('[data-row="b"]').element as HTMLElement

      // 首次指针掠过在冷启延时前移出不会闪现
      exposed.show({ type: 'mouseenter', currentTarget: elA }, 'tip-a')
      expect(exposed.active.value).toBeNull()
      vi.advanceTimersByTime(150)
      exposed.hide({ type: 'mouseleave', currentTarget: elA })
      vi.advanceTimersByTime(300)
      expect(exposed.active.value).toBeNull()

      // 悬停超过冷启延时后显示；热窗口内切换邻格 0ms 立即切换
      exposed.show({ type: 'mouseenter', currentTarget: elA }, 'tip-a')
      vi.advanceTimersByTime(260)
      expect(exposed.active.value?.data).toBe('tip-a')

      exposed.hide({ type: 'mouseleave', currentTarget: elA })
      expect(exposed.active.value).toBeNull()
      vi.advanceTimersByTime(100)
      exposed.show({ type: 'mouseenter', currentTarget: elB }, 'tip-b')
      expect(exposed.active.value?.data).toBe('tip-b')

      // 超出热宽限窗口后恢复冷启延时；键盘 focusin 始终 0ms 即显
      exposed.hide({ type: 'mouseleave', currentTarget: elB })
      vi.advanceTimersByTime(220)
      exposed.show({ type: 'focusin', currentTarget: elA }, 'tip-focus')
      expect(exposed.active.value?.data).toBe('tip-focus')

      // 卸载前挂起冷启定时器也会被彻底取消
      exposed.clear()
      exposed.show({ type: 'mouseenter', currentTarget: elB }, 'tip-stale')
      wrapper.unmount()
      vi.advanceTimersByTime(500)
      expect(exposed.active.value).toBeNull()
    } finally {
      vi.useRealTimers()
    }
  })

  it('useCronPreview 支持防抖、enabled 开关、可调用 Axios 实例安全读取与失活/卸载清理', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    vi.spyOn(console, 'error').mockImplementation(() => {})

    const get = vi.fn()
    const callableHttp = Object.assign(
      vi.fn(() => {
        throw new Error('http 实例不得被当作 getter 执行')
      }),
      { get },
    ) as unknown as AxiosInstance

    const expression = ref('  0 2 * * *  ')
    const enabled = ref(false)
    const { wrapper, active, exposed } = mountInKeepAlive(() =>
      useCronPreview({
        http: callableHttp,
        expression,
        enabled,
        debounceMs: 300,
      }),
    )

    // enabled 为 false 时变化不触发请求，手动 refresh 也不发请求
    expression.value = '  0 3 * * *  '
    await vi.advanceTimersByTimeAsync(350)
    await exposed.refresh()
    expect(get).not.toHaveBeenCalled()

    // enabled 切换为 true 后按防抖查询并裁剪参数
    get.mockResolvedValueOnce({ status: 200, data: { status: 200, data: ['2026-08-01 03:00:00'] } })
    enabled.value = true
    await vi.advanceTimersByTimeAsync(299)
    expect(get).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1)
    await flushPromises()
    expect(callableHttp).not.toHaveBeenCalled()
    expect(get).toHaveBeenCalledTimes(1)
    expect(get).toHaveBeenLastCalledWith('/api/setting/cron', { params: { cron: '0 3 * * *' } })
    expect(exposed.cronTimes.value).toEqual(['2026-08-01 03:00:00'])

    // 表达式变更立即同步清空旧结果；关闭 enabled 取消待执行防抖定时器
    expression.value = '0 4 * * *'
    expect(exposed.cronTimes.value).toEqual([])
    enabled.value = false
    await vi.advanceTimersByTimeAsync(350)
    expect(get).toHaveBeenCalledTimes(1)

    // 失活自动取消定时器与在途请求
    enabled.value = true
    await exposed.refresh() // 取消 enabled 翻转触发的防抖，立即发请求
    const stalePending = createDeferred<{
      status: number
      data: { status: number; data: string[] }
    }>()
    get.mockReturnValueOnce(stalePending.promise)
    const pendingRefresh = exposed.refresh()
    expect(exposed.cronTimesLoading.value).toBe(true)
    active.value = false
    await nextTick()
    expect(exposed.cronTimesLoading.value).toBe(false)
    stalePending.resolve({ status: 200, data: { status: 200, data: ['过期时间'] } })
    await pendingRefresh
    await flushPromises()
    expect(exposed.cronTimes.value).toEqual([])

    // 重激活后错误写入 cronError；卸载清理待执行防抖
    active.value = true
    await nextTick()
    get.mockRejectedValueOnce(
      new HttpResponseError({
        status: 400,
        data: {
          status: 400,
          data: null,
          message: 'cron：仅支持 5 位 cron 表达式或 robfig 描述符',
          error_code: 'INVALID_REQUEST',
          instance: '/request-errors/ComponentTestFailure0001',
        },
      }),
    )
    await exposed.refresh()
    expect(exposed.cronError.value).toBe('仅支持 5 位 Cron 表达式或 robfig 描述符')

    expression.value = '0 5 * * *'
    expect(exposed.cronError.value).toBe('')
    wrapper.unmount()
    const callsBeforeUnmountAdvance = get.mock.calls.length
    await vi.advanceTimersByTimeAsync(400)
    expect(get).toHaveBeenCalledTimes(callsBeforeUnmountAdvance)
  })

  it('useDirectoryRelationDialog 保护部分加载失败阻断保存、并发切换与失活/卸载失效', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const successSpy = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))

    type Item = { id: number; name: string }
    const loadOptions = vi.fn<(target: Item) => Promise<{ id: number; label: string }[]>>()
    const loadRelated = vi.fn<(target: Item) => Promise<number[]>>()
    const saveRelations =
      vi.fn<(target: Item, ids: number[]) => Promise<{ message: string; warnings: string[] }>>()

    const { wrapper, active, exposed } = mountInKeepAlive(() =>
      useDirectoryRelationDialog<Item>({
        loadOptions: ref(loadOptions),
        loadRelated,
        saveRelations,
        loadErrorFallbackMessage: '加载关联失败',
        saveSuccessFallbackMessage: '保存关联成功',
        saveErrorFallbackMessage: '保存关联失败',
      }),
    )

    // 仅候选项失败时：optionsLoadFailed 为 true、relationsLoadFailed 为 false，阻断保存
    loadOptions.mockRejectedValueOnce(
      new HttpResponseError({
        status: 500,
        data: {
          status: 500,
          data: null,
          message: '候选失败',
          error_code: 'TEST_REQUEST_FAILED',
          instance: '/request-errors/ComponentTestFailure0002',
        },
      }),
    )
    loadRelated.mockResolvedValueOnce([1])
    await exposed.open({ id: 10, name: 'dir-10' })
    expect(exposed.optionsLoadFailed.value).toBe(true)
    expect(exposed.relationsLoadFailed.value).toBe(false)
    expect(exposed.loadFailed.value).toBe(true)
    expect(exposed.ready.value).toBe(false)
    expect(exposed.loadError.value).toBe('候选失败')
    await exposed.save()
    expect(saveRelations).not.toHaveBeenCalled()

    // 取消错误静默（不写 loadError），但仍标记 relationsLoadFailed 并阻断保存
    loadOptions.mockResolvedValueOnce([{ id: 1, label: '#1' }])
    loadRelated.mockRejectedValueOnce(new CanceledError())
    await exposed.reload()
    expect(exposed.optionsLoadFailed.value).toBe(false)
    expect(exposed.relationsLoadFailed.value).toBe(true)
    expect(exposed.loadFailed.value).toBe(true)
    expect(exposed.loadError.value).toBe('')
    expect(exposed.ready.value).toBe(false)
    await exposed.save()
    expect(saveRelations).not.toHaveBeenCalled()

    // 重试两者均成功后允许显式清空保存并关闭弹窗
    loadOptions.mockResolvedValueOnce([{ id: 1, label: '#1' }])
    loadRelated.mockResolvedValueOnce([1])
    saveRelations.mockResolvedValueOnce({ message: '', warnings: [] })
    await exposed.reload()
    expect(exposed.ready.value).toBe(true)
    expect(exposed.selectedIds.value).toEqual([1])
    exposed.selectedIds.value = []
    await exposed.save()
    expect(saveRelations).toHaveBeenCalledExactlyOnceWith({ id: 10, name: 'dir-10' }, [])
    expect(successSpy).toHaveBeenCalledExactlyOnceWith('保存关联成功')
    expect(exposed.visible.value).toBe(false)

    // 关闭与切换目标时，旧在途保存不关闭新窗口且不弹提示
    loadOptions.mockResolvedValue([{ id: 2, label: '#2' }])
    loadRelated.mockResolvedValue([2])
    const staleSave = createDeferred<{ message: string; warnings: string[] }>()
    saveRelations.mockReturnValueOnce(staleSave.promise)
    await exposed.open({ id: 11, name: 'dir-11' })
    const savingPromise = exposed.save()
    exposed.visible.value = false
    await exposed.open({ id: 12, name: 'dir-12' })
    staleSave.resolve({ message: '旧保存', warnings: [] })
    await savingPromise
    await flushPromises()
    expect(exposed.visible.value).toBe(true)
    expect(exposed.target.value?.id).toBe(12)
    expect(successSpy).toHaveBeenCalledTimes(1)

    // KeepAlive 失活重置弹窗并使在途读取失效
    const deactivatedLoad = createDeferred<number[]>()
    loadRelated.mockReturnValueOnce(deactivatedLoad.promise)
    const reloadPromise = exposed.reload()
    active.value = false
    await nextTick()
    expect(exposed.visible.value).toBe(false)
    expect(exposed.loading.value).toBe(false)
    deactivatedLoad.resolve([99])
    await reloadPromise
    await flushPromises()
    expect(exposed.selectedIds.value).toEqual([])

    // 卸载后不再响应 open
    active.value = true
    await nextTick()
    wrapper.unmount()
    const callsBeforeOpen = loadOptions.mock.calls.length
    await exposed.open({ id: 13, name: 'dir-13' })
    expect(loadOptions).toHaveBeenCalledTimes(callsBeforeOpen)
  })
})
