// @vitest-environment happy-dom
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { ElProgress } from 'element-plus'
import { afterEach, describe, expect, it, vi } from 'vitest'
import AccountCard from '@/components/accounts/AccountCard.vue'
import EntityCard from '@/components/common/EntityCard.vue'
import type { CloudAccount, CloudDiskStatus } from '@/types/account'

enableAutoUnmount(afterEach)

afterEach(() => {
  vi.useRealTimers()
})

const createAccount = (overrides: Partial<CloudAccount> = {}): CloudAccount => ({
  id: 1,
  source_type: '115',
  name: '测试网盘',
  user_id: 'u-100',
  username: 'tester',
  base_url: '',
  created_at: 1700000000,
  authorized: true,
  auth_source_type: 'built_in_appid',
  auth_provider: 'official_pkce',
  app_id: '100197849',
  display_name: 'QMediaSync',
  token_failed_reason: '',
  ...overrides,
})

const createStatus = (overrides: Partial<CloudDiskStatus> = {}): CloudDiskStatus => ({
  user_id: 'u-100',
  username: 'tester',
  used_space: 400,
  total_space: 1000,
  member_level: 'VIP',
  expire_time: '',
  ...overrides,
})

const mountCard = (
  accountOverrides: Partial<CloudAccount> = {},
  status?: CloudDiskStatus,
  extraProps: Record<string, unknown> = {},
) =>
  mount(AccountCard, {
    props: {
      account: createAccount(accountOverrides),
      status,
      authorizable: true,
      ...extraProps,
    },
    global: {
      stubs: {
        CopyTextButton: true,
        InlineConfirmPopover: true,
        ElTooltip: { template: '<div><slot /></div>' },
      },
    },
  })

describe('AccountCard', () => {
  describe('空间进度条色阶与边界钳位', () => {
    it.each([
      {
        name: '低于 50% 使用成功色',
        used: 490,
        total: 1000,
        expectedPercentage: 49,
        expectedColor: 'var(--qms-success)',
      },
      {
        name: '50% 至 80%（下界）使用警告色',
        used: 500,
        total: 1000,
        expectedPercentage: 50,
        expectedColor: 'var(--qms-warning)',
      },
      {
        name: '50% 至 80%（上界前）使用警告色',
        used: 790,
        total: 1000,
        expectedPercentage: 79,
        expectedColor: 'var(--qms-warning)',
      },
      {
        name: '达到 80% 使用危险色',
        used: 800,
        total: 1000,
        expectedPercentage: 80,
        expectedColor: 'var(--qms-danger)',
      },
      {
        name: 'total === 0 时兜底为 0% 与成功色',
        used: 512,
        total: 0,
        expectedPercentage: 0,
        expectedColor: 'var(--qms-success)',
      },
      {
        name: 'used > total 空间超额时封顶 100% 且使用危险色',
        used: 1500,
        total: 1000,
        expectedPercentage: 100,
        expectedColor: 'var(--qms-danger)',
      },
      {
        name: 'used 为负值时钳位到 0%',
        used: -100,
        total: 1000,
        expectedPercentage: 0,
        expectedColor: 'var(--qms-success)',
      },
    ])('$name', ({ used, total, expectedPercentage, expectedColor }) => {
      const wrapper = mountCard({}, createStatus({ used_space: used, total_space: total }))
      const progress = wrapper.getComponent(ElProgress)
      expect(progress.props('percentage')).toBe(expectedPercentage)
      expect(progress.props('color')).toBe(expectedColor)
    })
  })

  describe('到期时间格式化与 30 天临期警告', () => {
    const findExpireValue = (wrapper: ReturnType<typeof mountCard>) => {
      const row = wrapper
        .findAll('.disk-status-list .qms-entity-card__info-row')
        .find((item) => item.text().includes('到期时间'))
      return row ? row.get('.qms-entity-card__info-value') : null
    }

    it.each(['', '0001-01-01T00:00:00Z'])(
      '空值或 Go 零值哨兵 %s 时隐藏到期时间行',
      (expireTime) => {
        const wrapper = mountCard({}, createStatus({ expire_time: expireTime }))
        expect(findExpireValue(wrapper)).toBeNull()
      },
    )

    it('Unix 纪元哨兵 1970-01-01T00:00:00Z 显示占位符 -', () => {
      const wrapper = mountCard({}, createStatus({ expire_time: '1970-01-01T00:00:00Z' }))
      const value = findExpireValue(wrapper)
      expect(value).not.toBeNull()
      expect(value!.text()).toBe('-')
    })

    it('非法日期字符串显示占位符 - 且不触发临期警告', () => {
      const wrapper = mountCard({}, createStatus({ expire_time: 'not-a-valid-date' }))
      const value = findExpireValue(wrapper)
      expect(value).not.toBeNull()
      expect(value!.text()).toBe('-')
      expect(value!.classes()).not.toContain('expire-warning')
    })

    it.each([
      { name: '已过期日期标红', expireTime: '2026-05-20T00:00:00Z', expectWarning: true },
      { name: '剩余 15 天标红', expireTime: '2026-06-16T00:00:00Z', expectWarning: true },
      { name: '正好剩余 30 天标红', expireTime: '2026-07-01T00:00:00Z', expectWarning: true },
      { name: '剩余 31 天不标红', expireTime: '2026-07-02T00:00:00Z', expectWarning: false },
    ])('30 天临期判断：$name', ({ expireTime, expectWarning }) => {
      vi.useFakeTimers()
      vi.setSystemTime(new Date('2026-06-01T00:00:00Z'))

      const wrapper = mountCard({}, createStatus({ expire_time: expireTime }))
      const value = findExpireValue(wrapper)
      expect(value).not.toBeNull()
      expect(value!.text()).toBe(
        new Date(expireTime).toLocaleDateString('zh-CN', {
          year: 'numeric',
          month: '2-digit',
          day: '2-digit',
        }),
      )
      expect(value!.classes().includes('expire-warning')).toBe(expectWarning)
    })
  })

  describe('statusTone 三态映射', () => {
    it.each([
      {
        name: '已授权映射到 running',
        account: { authorized: true, token_failed_reason: '' },
        tone: 'running',
        text: '已授权',
        statusClass: 'status-authorized',
      },
      {
        name: '未授权且无失败原因映射到 waiting',
        account: { authorized: false, token_failed_reason: '' },
        tone: 'waiting',
        text: '未授权',
        statusClass: 'status-unauthorized',
      },
      {
        name: '未授权且存在失败原因映射到 danger',
        account: { authorized: false, token_failed_reason: 'refresh_token 已失效' },
        tone: 'danger',
        text: '授权失败',
        statusClass: 'status-failed',
      },
      {
        name: '已授权即便残留失败原因仍以 running 展示',
        account: { authorized: true, token_failed_reason: '旧错误残留' },
        tone: 'running',
        text: '已授权',
        statusClass: 'status-authorized',
      },
    ])('$name', ({ account, tone, text, statusClass }) => {
      const wrapper = mountCard(account)
      const entityCard = wrapper.getComponent(EntityCard)
      expect(entityCard.props('statusTone')).toBe(tone)
      expect(wrapper.find(`.qms-card-status-bar--${tone}`).exists()).toBe(true)
      const indicator = wrapper.get('.status-indicator')
      expect(indicator.classes()).toContain(statusClass)
      expect(indicator.text()).toContain(text)
    })
  })
})
