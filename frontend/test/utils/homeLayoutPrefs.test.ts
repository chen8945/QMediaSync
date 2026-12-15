// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  computeRequiredSummarySections,
  DEFAULT_HOME_CARD_ORDER,
  getHomeCardSpan,
  getVisibleHomeCardIds,
  HOME_CARD_SPAN_LABELS,
  HOME_LAYOUT_STORAGE_KEY,
  isDefaultHomeLayout,
  loadHomeLayoutPrefs,
  reorderHomeCardsByVisibleIndex,
  resetHomeLayoutPrefs,
  sanitizeHomeLayoutPrefs,
  saveHomeLayoutPrefs,
} from '@/utils/homeLayoutPrefs'

describe('homeLayoutPrefs 首页 9 卡独立配置、列宽校验与按需总览子域计算', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('默认顺序包含 9 张独立卡片，严格过滤非法卡片 ID、非法列宽与非法 onboardingMode 并剔除默认列宽', () => {
    expect(HOME_LAYOUT_STORAGE_KEY).toBe('qms:home-layout:v1')
    expect(HOME_CARD_SPAN_LABELS).toEqual({
      4: '1/3',
      6: '1/2',
      8: '2/3',
      12: '全宽',
    })
    expect(DEFAULT_HOME_CARD_ORDER).toEqual([
      'announcement',
      'action-required',
      'business-overview',
      'v115-monitor',
      'v115-chart',
      'upcoming-schedules',
      'recent-activities',
      'version',
      'usage-tips',
    ])

    const sanitized = sanitizeHomeLayoutPrefs({
      order: ['v115-monitor', 'unknown-card', 'v115-monitor', 'usage-tips'],
      hidden: ['usage-tips', 'bad-id', 'usage-tips'],
      spans: {
        announcement: 4, // 不允许缩窄，应忽略
        'v115-chart': 4, // 趋势图最小 6 列，应忽略
        version: 4, // 与默认列宽一致，应剔除不冗余存储
        'upcoming-schedules': 6, // 合法自定义
        'recent-activities': 12, // 合法自定义
        unknown: 6, // 非法卡片 ID，应忽略
      },
      onboardingMode: 'invalid-mode',
    })

    expect(sanitized.order).toEqual([
      'v115-monitor',
      'usage-tips',
      'announcement',
      'action-required',
      'business-overview',
      'v115-chart',
      'upcoming-schedules',
      'recent-activities',
      'version',
    ])
    expect(sanitized.hidden).toEqual(['usage-tips'])
    expect(sanitized.spans).toEqual({
      'upcoming-schedules': 6,
      'recent-activities': 12,
    })
    expect(sanitized.onboardingMode).toBe('auto')

    expect(getHomeCardSpan(sanitized, 'v115-monitor')).toBe(4)
    expect(getHomeCardSpan(sanitized, 'v115-chart')).toBe(8)
    expect(getHomeCardSpan(sanitized, 'upcoming-schedules')).toBe(6)
    expect(getHomeCardSpan(sanitized, 'recent-activities')).toBe(12)
    expect(getHomeCardSpan(sanitized, 'announcement')).toBe(12)
  })

  it('持久化体积小，支持 spans 与 onboardingMode 保存、默认态检测、重置及存储异常回退', () => {
    const saved = saveHomeLayoutPrefs({
      order: [...DEFAULT_HOME_CARD_ORDER].reverse(),
      hidden: ['announcement', 'usage-tips'],
      spans: {
        'v115-monitor': 6,
        'v115-chart': 6,
        version: 4, // 默认列宽保存时会被规范剔除
      },
      onboardingMode: 'dismissed',
    })
    expect(saved.spans).toEqual({
      'v115-monitor': 6,
      'v115-chart': 6,
    })
    expect(isDefaultHomeLayout(saved)).toBe(false)

    const raw = window.localStorage.getItem(HOME_LAYOUT_STORAGE_KEY)
    expect(raw).toBeTruthy()
    expect(new TextEncoder().encode(raw!).length).toBeLessThan(420)
    expect(loadHomeLayoutPrefs()).toEqual(saved)

    // 改动 spans 属于非默认布局；onboardingMode 独立于默认布局判断
    expect(
      isDefaultHomeLayout({
        order: [...DEFAULT_HOME_CARD_ORDER],
        hidden: [],
        spans: { version: 6 },
        onboardingMode: 'auto',
      }),
    ).toBe(false)
    expect(
      isDefaultHomeLayout({
        order: [...DEFAULT_HOME_CARD_ORDER],
        hidden: [],
        spans: {},
        onboardingMode: 'dismissed',
      }),
    ).toBe(true)

    // 传入当前 onboardingMode 重置时，恢复 9 张卡片默认值并原样保留已跳过的快速上手状态
    const resetPreserved = resetHomeLayoutPrefs('dismissed')
    expect(isDefaultHomeLayout(resetPreserved)).toBe(true)
    expect(resetPreserved.spans).toEqual({})
    expect(resetPreserved.onboardingMode).toBe('dismissed')
    expect(loadHomeLayoutPrefs().onboardingMode).toBe('dismissed')

    // auto 态重置则直接清空持久化存储
    const reset = resetHomeLayoutPrefs()
    expect(isDefaultHomeLayout(reset)).toBe(true)
    expect(reset.spans).toEqual({})
    expect(reset.onboardingMode).toBe('auto')
    expect(window.localStorage.getItem(HOME_LAYOUT_STORAGE_KEY)).toBeNull()

    window.localStorage.setItem(HOME_LAYOUT_STORAGE_KEY, '{broken-json')
    expect(loadHomeLayoutPrefs().order).toEqual([...DEFAULT_HOME_CARD_ORDER])
    expect(loadHomeLayoutPrefs().hidden).toEqual([])
    expect(loadHomeLayoutPrefs().spans).toEqual({})
    expect(loadHomeLayoutPrefs().onboardingMode).toBe('auto')

    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('QuotaExceededError')
    })
    expect(() =>
      saveHomeLayoutPrefs({
        order: [...DEFAULT_HOME_CARD_ORDER],
        hidden: ['version'],
        spans: { version: 6 },
        onboardingMode: 'auto',
      }),
    ).not.toThrow()
  })

  it('按可见卡片与 onboardingMode 精确计算最小 summary sections 子集', () => {
    expect(computeRequiredSummarySections(DEFAULT_HOME_CARD_ORDER)).toEqual([
      'accounts',
      'backup',
      'media_library',
      'onboarding',
      'queues',
      'recent_activities',
      'scrape',
      'sync',
      'upcoming_tasks',
    ])

    // 跳过快速上手后不再请求 onboarding
    expect(computeRequiredSummarySections(DEFAULT_HOME_CARD_ORDER, 'dismissed')).not.toContain(
      'onboarding',
    )

    // 手动呼出快速上手时，即便其余总览卡都隐藏仍会请求 onboarding
    expect(computeRequiredSummarySections(['version'], 'shown')).toEqual(['onboarding'])

    // 仅保留 115 趋势图独立卡片时仍需 accounts 判断是否折叠
    expect(computeRequiredSummarySections(['v115-chart'], 'dismissed')).toEqual(['accounts'])

    // 仅保留即将运行卡片时仅需 upcoming_tasks
    expect(computeRequiredSummarySections(['upcoming-schedules'], 'dismissed')).toEqual([
      'upcoming_tasks',
    ])

    // 仅保留不依赖总览接口的卡片或全部隐藏时返回空数组 -> 0 请求
    expect(computeRequiredSummarySections(['announcement', 'version', 'usage-tips'])).toEqual([])
    expect(computeRequiredSummarySections([])).toEqual([])
  })

  it('按可见位置重排卡片时可正确跨过中间的隐藏卡片', () => {
    const fullOrder = [...DEFAULT_HOME_CARD_ORDER]
    const visibleOrder = getVisibleHomeCardIds({
      order: fullOrder,
      hidden: ['action-required'],
      spans: {},
      onboardingMode: 'auto',
    })

    const movedUp = reorderHomeCardsByVisibleIndex(fullOrder, visibleOrder, 1, 0)
    expect(
      getVisibleHomeCardIds({
        order: movedUp,
        hidden: ['action-required'],
        spans: {},
        onboardingMode: 'auto',
      }).slice(0, 3),
    ).toEqual(['business-overview', 'announcement', 'v115-monitor'])
  })
})
