// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  computeHomeCardSpans,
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

describe('homeLayoutPrefs 首页布局偏好、12 列栅格配对与按需总览子域计算', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('默认顺序符合新首页排版，严格过滤非法卡片 ID、自动补全并校验 onboardingMode', () => {
    expect(DEFAULT_HOME_CARD_ORDER).toEqual([
      'announcement',
      'action-required',
      'business-overview',
      'v115-monitor',
      'recent-activities',
      'upcoming-schedules',
      'version',
      'usage-tips',
    ])

    const sanitized = sanitizeHomeLayoutPrefs({
      order: ['v115-monitor', 'unknown-card', 'v115-monitor', 'usage-tips'],
      hidden: ['usage-tips', 'bad-id', 'usage-tips'],
      onboardingMode: 'invalid-mode',
    })

    expect(sanitized.order).toEqual([
      'v115-monitor',
      'usage-tips',
      'announcement',
      'action-required',
      'business-overview',
      'recent-activities',
      'upcoming-schedules',
      'version',
    ])
    expect(sanitized.hidden).toEqual(['usage-tips'])
    expect(sanitized.onboardingMode).toBe('auto')
  })

  it('12 列栅格在配对相邻时自动并排，拆开时自动占满 12 列，互换顺序保持各自列宽', () => {
    expect(computeHomeCardSpans(DEFAULT_HOME_CARD_ORDER)).toEqual({
      announcement: 12,
      'action-required': 12,
      'business-overview': 12,
      'v115-monitor': 12,
      'recent-activities': 6,
      'upcoming-schedules': 6,
      version: 4,
      'usage-tips': 8,
    })

    // 互换 version 与 usage-tips 仍保持 8 + 4 并排
    const swappedBottom = computeHomeCardSpans([
      'business-overview',
      'usage-tips',
      'version',
    ])
    expect(swappedBottom).toEqual({
      'business-overview': 12,
      'usage-tips': 8,
      version: 4,
    })

    // 将 version 拖离 usage-tips，且将 recent-activities 与 upcoming-schedules 拆开后，全部自动回退 span 12
    const split = computeHomeCardSpans([
      'version',
      'recent-activities',
      'business-overview',
      'upcoming-schedules',
      'usage-tips',
    ])
    expect(split).toEqual({
      version: 12,
      'recent-activities': 12,
      'business-overview': 12,
      'upcoming-schedules': 12,
      'usage-tips': 12,
    })
  })

  it('持久化体积小，支持 onboardingMode 三态保存、重置及存储异常回退', () => {
    const saved = saveHomeLayoutPrefs({
      order: [...DEFAULT_HOME_CARD_ORDER].reverse(),
      hidden: ['announcement', 'usage-tips'],
      onboardingMode: 'dismissed',
    })
    expect(isDefaultHomeLayout(saved)).toBe(false)

    const raw = window.localStorage.getItem(HOME_LAYOUT_STORAGE_KEY)
    expect(raw).toBeTruthy()
    expect(new TextEncoder().encode(raw!).length).toBeLessThan(360)
    expect(loadHomeLayoutPrefs()).toEqual(saved)

    // 仅改动 onboardingMode 也属于非默认布局
    expect(
      isDefaultHomeLayout({
        order: [...DEFAULT_HOME_CARD_ORDER],
        hidden: [],
        onboardingMode: 'shown',
      }),
    ).toBe(false)

    const reset = resetHomeLayoutPrefs()
    expect(isDefaultHomeLayout(reset)).toBe(true)
    expect(reset.onboardingMode).toBe('auto')
    expect(window.localStorage.getItem(HOME_LAYOUT_STORAGE_KEY)).toBeNull()

    window.localStorage.setItem(HOME_LAYOUT_STORAGE_KEY, '{broken-json')
    expect(loadHomeLayoutPrefs().order).toEqual([...DEFAULT_HOME_CARD_ORDER])
    expect(loadHomeLayoutPrefs().hidden).toEqual([])
    expect(loadHomeLayoutPrefs().onboardingMode).toBe('auto')

    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('QuotaExceededError')
    })
    expect(() =>
      saveHomeLayoutPrefs({
        order: [...DEFAULT_HOME_CARD_ORDER],
        hidden: ['version'],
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
      onboardingMode: 'auto',
    })

    const movedUp = reorderHomeCardsByVisibleIndex(fullOrder, visibleOrder, 1, 0)
    expect(
      getVisibleHomeCardIds({
        order: movedUp,
        hidden: ['action-required'],
        onboardingMode: 'auto',
      }).slice(0, 3),
    ).toEqual(['business-overview', 'announcement', 'v115-monitor'])
  })
})
