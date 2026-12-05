// @vitest-environment happy-dom
import { ElNotification, type NotificationHandle, type NotificationOptions } from 'element-plus'
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  LONG_DESCRIPTION_THRESHOLD,
  LONG_SUCCESS_DURATION_MS,
  SHORT_SUCCESS_DURATION_MS,
  closeSettingsNotification,
  notifySettingsFeedback,
} from '@/utils/settingsFeedback'

type NotificationType = 'success' | 'warning' | 'error' | 'info'
type SpyCallArgs = [Partial<NotificationOptions>]

const createSpyNotification = (
  type: NotificationType,
  options?: { closeThrow?: boolean; syncCloseOnCreate?: boolean },
) => {
  const close = vi.fn(() => {
    if (options?.closeThrow) throw new Error('already closed')
  })
  const handle: NotificationHandle = { close }
  const spy = vi.spyOn(ElNotification, type).mockImplementation((params) => {
    if (options?.syncCloseOnCreate && typeof params === 'object' && params && 'onClose' in params) {
      params.onClose?.({} as never)
    }
    return handle
  })
  return { spy, handle, close }
}

const defaultInnerWidth = window.innerWidth

afterEach(() => {
  Object.defineProperty(window, 'innerWidth', { configurable: true, value: defaultInnerWidth })
  document.body.innerHTML = ''
  closeSettingsNotification()
  vi.restoreAllMocks()
})

describe('settingsFeedback', () => {
  it.each(['success', 'info', 'warning', 'error'] as const)(
    '调用 ElNotification.%s 传递标题、描述、位置与自定义语义类',
    (type) => {
      const { spy, handle } = createSpyNotification(type)

      const returned = notifySettingsFeedback({
        title: '测试标题',
        type,
        description: '测试描述',
      })

      expect(returned).toBe(handle)
      expect(spy).toHaveBeenCalledTimes(1)
      const [callOptions] = spy.mock.calls[0] as SpyCallArgs
      expect(callOptions).toMatchObject({
        title: '测试标题',
        message: '测试描述',
        position: 'top-right',
        showClose: true,
        offset: 4,
        customClass: `qms-settings-notification qms-settings-notification--${type}`,
      })
      expect(typeof callOptions.onClose).toBe('function')
    },
  )

  it('按类型与裁剪后描述长度自动决定 duration，且支持显式 duration 覆盖', () => {
    const shortDesc = 'a'.repeat(LONG_DESCRIPTION_THRESHOLD - 1)
    const longDesc = 'b'.repeat(LONG_DESCRIPTION_THRESHOLD)
    const paddedShortDesc = `   ${shortDesc}   `

    const successSpy = vi
      .spyOn(ElNotification, 'success')
      .mockImplementation(() => ({ close: vi.fn() }))
    const infoSpy = vi.spyOn(ElNotification, 'info').mockImplementation(() => ({ close: vi.fn() }))
    const warningSpy = vi
      .spyOn(ElNotification, 'warning')
      .mockImplementation(() => ({ close: vi.fn() }))
    const errorSpy = vi
      .spyOn(ElNotification, 'error')
      .mockImplementation(() => ({ close: vi.fn() }))

    notifySettingsFeedback({ title: '短成功', type: 'success', description: shortDesc })
    expect((successSpy.mock.calls[0] as SpyCallArgs)[0].duration).toBe(SHORT_SUCCESS_DURATION_MS)

    notifySettingsFeedback({
      title: '空白填充短成功',
      type: 'success',
      description: paddedShortDesc,
    })
    expect((successSpy.mock.calls[1] as SpyCallArgs)[0].duration).toBe(SHORT_SUCCESS_DURATION_MS)

    notifySettingsFeedback({ title: '长成功', type: 'success', description: longDesc })
    expect((successSpy.mock.calls[2] as SpyCallArgs)[0].duration).toBe(LONG_SUCCESS_DURATION_MS)

    notifySettingsFeedback({ title: '短信息', type: 'info', description: shortDesc })
    expect((infoSpy.mock.calls[0] as SpyCallArgs)[0].duration).toBe(SHORT_SUCCESS_DURATION_MS)

    notifySettingsFeedback({ title: '长信息', type: 'info', description: longDesc })
    expect((infoSpy.mock.calls[1] as SpyCallArgs)[0].duration).toBe(LONG_SUCCESS_DURATION_MS)

    notifySettingsFeedback({ title: '警告', type: 'warning', description: shortDesc })
    expect((warningSpy.mock.calls[0] as SpyCallArgs)[0].duration).toBe(0)

    notifySettingsFeedback({ title: '错误', type: 'error', description: shortDesc })
    expect((errorSpy.mock.calls[0] as SpyCallArgs)[0].duration).toBe(0)

    notifySettingsFeedback(
      { title: '手动持久成功', type: 'success', description: shortDesc },
      { duration: 0 },
    )
    expect((successSpy.mock.calls[3] as SpyCallArgs)[0].duration).toBe(0)

    notifySettingsFeedback(
      { title: '手动定时错误', type: 'error', description: shortDesc },
      { duration: 2400 },
    )
    expect((errorSpy.mock.calls[1] as SpyCallArgs)[0].duration).toBe(2400)
  })

  it('同 scope 新通知会关闭旧通知并保留独立 scope 互不干扰', () => {
    const firstClose = vi.fn()
    const secondClose = vi.fn()
    const otherScopeClose = vi.fn()
    const unscopedClose = vi.fn()

    const successSpy = vi
      .spyOn(ElNotification, 'success')
      .mockReturnValueOnce({ close: firstClose })
      .mockReturnValueOnce({ close: otherScopeClose })
      .mockReturnValueOnce({ close: unscopedClose })
    const errorSpy = vi.spyOn(ElNotification, 'error').mockReturnValueOnce({ close: secondClose })

    notifySettingsFeedback(
      { title: '首次保存', type: 'success', description: '已保存' },
      { scope: 'emby' },
    )
    notifySettingsFeedback(
      { title: '其他页保存', type: 'success', description: '已保存' },
      { scope: 'jellyfin' },
    )
    notifySettingsFeedback({ title: '无 scope 通知', type: 'success', description: '独立提示' })

    expect(firstClose).not.toHaveBeenCalled()
    expect(otherScopeClose).not.toHaveBeenCalled()
    expect(unscopedClose).not.toHaveBeenCalled()

    notifySettingsFeedback(
      { title: '保存失败', type: 'error', description: '网络异常' },
      { scope: 'emby' },
    )

    expect(successSpy).toHaveBeenCalledTimes(3)
    expect(errorSpy).toHaveBeenCalledTimes(1)
    expect(firstClose).toHaveBeenCalledTimes(1)
    expect(otherScopeClose).not.toHaveBeenCalled()
    expect(secondClose).not.toHaveBeenCalled()

    closeSettingsNotification('emby')
    expect(secondClose).toHaveBeenCalledTimes(1)
    expect(otherScopeClose).not.toHaveBeenCalled()

    closeSettingsNotification()
    expect(otherScopeClose).toHaveBeenCalledTimes(1)
    expect(unscopedClose).not.toHaveBeenCalled()
  })

  it('旧通知 close 抛错时仍正常移除旧记录并打开新通知', () => {
    const throwingClose = vi.fn(() => {
      throw new Error('dom already detached')
    })
    const freshClose = vi.fn()

    vi.spyOn(ElNotification, 'success').mockReturnValueOnce({ close: throwingClose })
    const errorSpy = vi.spyOn(ElNotification, 'error').mockReturnValueOnce({ close: freshClose })

    notifySettingsFeedback(
      { title: '旧通知', type: 'success', description: 'ok' },
      { scope: 'proxy' },
    )

    expect(() =>
      notifySettingsFeedback(
        { title: '新通知', type: 'error', description: '失败' },
        { scope: 'proxy' },
      ),
    ).not.toThrow()

    expect(throwingClose).toHaveBeenCalledTimes(1)
    expect(errorSpy).toHaveBeenCalledTimes(1)

    closeSettingsNotification('proxy')
    expect(freshClose).toHaveBeenCalledTimes(1)
  })

  it('onClose 清理当前句柄且过期句柄延迟触发 onClose 不会误删新通知', () => {
    const firstClose = vi.fn()
    const secondClose = vi.fn()
    const capturedOnClose: Array<(() => void) | undefined> = []

    vi.spyOn(ElNotification, 'success').mockImplementation((params) => {
      const opts = params as Partial<NotificationOptions>
      capturedOnClose.push(opts.onClose as (() => void) | undefined)
      return capturedOnClose.length === 1 ? { close: firstClose } : { close: secondClose }
    })

    notifySettingsFeedback(
      { title: '第一次', type: 'success', description: 'ok' },
      { scope: 'tmdb' },
    )
    notifySettingsFeedback(
      { title: '第二次', type: 'success', description: 'ok' },
      { scope: 'tmdb' },
    )

    // 模拟第一次通知离开动画结束时才触发的延迟 onClose
    capturedOnClose[0]?.()

    closeSettingsNotification('tmdb')
    expect(secondClose).toHaveBeenCalledTimes(1)

    // 再次调用 closeSettingsNotification 不应重复关闭已移除的句柄
    closeSettingsNotification('tmdb')
    expect(secondClose).toHaveBeenCalledTimes(1)

    // 正常 onClose 触发后，后续 closeSettingsNotification 不应再调用 close
    const thirdClose = vi.fn()
    vi.spyOn(ElNotification, 'info').mockImplementation((params) => {
      const opts = params as Partial<NotificationOptions>
      capturedOnClose.push(opts.onClose as (() => void) | undefined)
      return { close: thirdClose }
    })
    notifySettingsFeedback({ title: '信息', type: 'info', description: 'ok' }, { scope: 'ai' })
    capturedOnClose[2]?.()
    closeSettingsNotification('ai')
    expect(thirdClose).not.toHaveBeenCalled()
  })

  it('创建时同步触发 onClose 不会将已关闭句柄留在追踪表，且 closeSettingsNotification 全量清理容错', () => {
    const { spy, close } = createSpyNotification('info', { syncCloseOnCreate: true })
    notifySettingsFeedback({ title: '瞬时关闭', type: 'info', description: 'ok' }, { scope: 'log' })
    expect(spy).toHaveBeenCalledTimes(1)

    closeSettingsNotification('log')
    expect(close).not.toHaveBeenCalled()

    const badClose = vi.fn(() => {
      throw new Error('boom')
    })
    const goodClose = vi.fn()
    vi.spyOn(ElNotification, 'warning').mockReturnValueOnce({ close: badClose })
    vi.spyOn(ElNotification, 'error').mockReturnValueOnce({ close: goodClose })

    notifySettingsFeedback({ title: '警告', type: 'warning', description: 'w' }, { scope: 's1' })
    notifySettingsFeedback({ title: '错误', type: 'error', description: 'e' }, { scope: 's2' })

    expect(() => closeSettingsNotification()).not.toThrow()
    expect(badClose).toHaveBeenCalledTimes(1)
    expect(goodClose).toHaveBeenCalledTimes(1)

    // 已清空后再次关闭为空操作
    closeSettingsNotification('s1')
    closeSettingsNotification('unknown')
    expect(badClose).toHaveBeenCalledTimes(1)
  })

  it('移动端视口（<=768px）避让顶部移动顶栏，桌面端保留默认偏移', () => {
    const mobileHeader = document.createElement('div')
    mobileHeader.className = 'qms-mobile-header'
    vi.spyOn(mobileHeader, 'getBoundingClientRect').mockReturnValue({
      top: 0,
      left: 0,
      right: 390,
      bottom: 58,
      width: 390,
      height: 58,
      x: 0,
      y: 0,
      toJSON: () => ({}),
    })
    document.body.appendChild(mobileHeader)

    Object.defineProperty(window, 'innerWidth', { configurable: true, value: 390 })
    const mobileSpy = vi
      .spyOn(ElNotification, 'warning')
      .mockImplementation(() => ({ close: vi.fn() }))
    notifySettingsFeedback(
      { title: '保存警告', type: 'warning', description: '移动端避让' },
      { scope: 'mobile-test' },
    )
    expect((mobileSpy.mock.calls[0] as SpyCallArgs)[0].offset).toBeGreaterThanOrEqual(54)

    Object.defineProperty(window, 'innerWidth', { configurable: true, value: 1280 })
    const desktopSpy = vi
      .spyOn(ElNotification, 'success')
      .mockImplementation(() => ({ close: vi.fn() }))
    notifySettingsFeedback(
      { title: '保存成功', type: 'success', description: '桌面端偏移' },
      { scope: 'desktop-test' },
    )
    expect((desktopSpy.mock.calls[0] as SpyCallArgs)[0].offset).toBe(4)
  })
})
