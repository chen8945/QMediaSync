import { describe, expect, it, vi } from 'vitest'
import { createIntegerRangeValidator, validateIntegerRange } from '@/utils/formValidation'

describe('formValidation', () => {
  it('validateIntegerRange 校验闭区间整数并返回对应提示', () => {
    expect(validateIntegerRange(1, 1, 100, '保留备份数')).toBeNull()
    expect(validateIntegerRange(100, 1, 100, '保留备份数')).toBeNull()
    expect(validateIntegerRange(0, 1, 100, '保留备份数')).toBe('保留备份数必须在 1-100 之间')
    expect(validateIntegerRange(101, 1, 100, '保留备份数')).toBe('保留备份数必须在 1-100 之间')
    expect(validateIntegerRange(1.5, 1, 100, '保留备份数')).toBe('保留备份数必须是整数')
    expect(validateIntegerRange(Number.NaN, 1, 100, '保留备份数')).toBe('保留备份数必须是整数')
    expect(validateIntegerRange(null, 1, 100, '保留备份数')).toBe('保留备份数必须是整数')
    expect(validateIntegerRange('10', 1, 100, '保留备份数')).toBe('保留备份数必须是整数')
  })

  it('createIntegerRangeValidator 生成 Element Plus 兼容校验函数', () => {
    const validator = createIntegerRangeValidator(1, 365, '保留天数')
    const cb = vi.fn()

    validator({} as never, 7, cb, {}, {})
    expect(cb).toHaveBeenLastCalledWith()

    validator({} as never, 400, cb, {}, {})
    const err = cb.mock.calls[1]?.[0] as Error
    expect(err).toBeInstanceOf(Error)
    expect(err.message).toBe('保留天数必须在 1-365 之间')
  })
})
