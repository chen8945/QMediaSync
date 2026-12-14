// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  computeRequiredSummarySections,
  DEFAULT_HOME_CARD_ORDER,
  getVisibleHomeCardIds,
  HOME_LAYOUT_STORAGE_KEY,
  isDefaultHomeLayout,
  loadHomeLayoutPrefs,
  reorderHomeCardsByVisibleIndex,
  resetHomeLayoutPrefs,
  sanitizeHomeLayoutPrefs,
  saveHomeLayoutPrefs,
} from '@/utils/homeLayoutPrefs'

describe('homeLayoutPrefs 首页布局偏好与按需总览子域计算', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('默认顺序将 115 监控置于业务总览、最近活动与系统信息之前，并严格过滤非法卡片 ID 与自动补全新增卡片', () => {
    expect(DEFAULT_HOME_CARD_ORDER).toEqual([
      'announcement',
      'action-required',
      'v115-monitor',
      'business-overview',
      'recent-activities',
      'version',
      'usage-tips',
    ])

    const sanitized = sanitizeHomeLayoutPrefs({
      order: ['v115-monitor', 'unknown-card', 'v115-monitor', 'usage-tips'],
      hidden: ['usage-tips', 'bad-id', 'usage-tips'],
    })

    expect(sanitized.order).toEqual([
      'v115-monitor',
      'usage-tips',
      'announcement',
      'action-required',
      'business-overview',
      'recent-activities',
      'version',
    ])
    expect(sanitized.hidden).toEqual(['usage-tips'])
  })

  it('持久化体积极小（<300B），支持重置并在存储损坏或异常时优雅回退默认布局', () => {
    const saved = saveHomeLayoutPrefs({
      order: [...DEFAULT_HOME_CARD_ORDER].reverse(),
      hidden: ['announcement', 'usage-tips'],
    })
    expect(isDefaultHomeLayout(saved)).toBe(false)

    const raw = window.localStorage.getItem(HOME_LAYOUT_STORAGE_KEY)
    expect(raw).toBeTruthy()
    expect(new TextEncoder().encode(raw!).length).toBeLessThan(300)
    expect(loadHomeLayoutPrefs()).toEqual(saved)

    const reset = resetHomeLayoutPrefs()
    expect(isDefaultHomeLayout(reset)).toBe(true)
    expect(window.localStorage.getItem(HOME_LAYOUT_STORAGE_KEY)).toBeNull()

    window.localStorage.setItem(HOME_LAYOUT_STORAGE_KEY, '{broken-json')
    expect(loadHomeLayoutPrefs().order).toEqual([...DEFAULT_HOME_CARD_ORDER])
    expect(loadHomeLayoutPrefs().hidden).toEqual([])

    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('QuotaExceededError')
    })
    expect(() =>
      saveHomeLayoutPrefs({
        order: [...DEFAULT_HOME_CARD_ORDER],
        hidden: ['version'],
      }),
    ).not.toThrow()
  })

  it('按可见卡片精确计算最小 summary sections 子集，隐藏全部总览依赖卡片时返回空数组', () => {
    expect(computeRequiredSummarySections(DEFAULT_HOME_CARD_ORDER)).toEqual([
      'accounts',
      'backup',
      'media_library',
      'onboarding',
      'queues',
      'recent_activities',
      'scrape',
      'sync',
    ])

    // 隐藏「最近活动」后不再请求 recent_activities
    const withoutRecent = DEFAULT_HOME_CARD_ORDER.filter((id) => id !== 'recent-activities')
    expect(computeRequiredSummarySections(withoutRecent)).toEqual([
      'accounts',
      'backup',
      'media_library',
      'onboarding',
      'queues',
      'scrape',
      'sync',
    ])

    // 仅保留 115 监控时仅需 accounts
    expect(computeRequiredSummarySections(['v115-monitor'])).toEqual(['accounts'])

    // 仅保留最近活动时仅需 recent_activities
    expect(computeRequiredSummarySections(['recent-activities'])).toEqual(['recent_activities'])

    // 仅保留不依赖总览接口的卡片或全部隐藏时返回空数组 -> 0 请求
    expect(computeRequiredSummarySections(['announcement', 'version', 'usage-tips'])).toEqual([])
    expect(computeRequiredSummarySections([])).toEqual([])
  })

  it('按可见位置重排卡片时可正确跨过中间的隐藏卡片', () => {
    const fullOrder = [...DEFAULT_HOME_CARD_ORDER]
    const visibleOrder = getVisibleHomeCardIds({
      order: fullOrder,
      hidden: ['action-required'],
    })

    // 可见列表为 [announcement, v115-monitor, business-overview, ...]
    const movedUp = reorderHomeCardsByVisibleIndex(fullOrder, visibleOrder, 1, 0)
    expect(
      getVisibleHomeCardIds({ order: movedUp, hidden: ['action-required'] }).slice(0, 3),
    ).toEqual(['v115-monitor', 'announcement', 'business-overview'])

    const movedDown = reorderHomeCardsByVisibleIndex(fullOrder, visibleOrder, 0, 1)
    expect(
      getVisibleHomeCardIds({ order: movedDown, hidden: ['action-required'] }).slice(0, 3),
    ).toEqual(['v115-monitor', 'announcement', 'business-overview'])
  })
})
