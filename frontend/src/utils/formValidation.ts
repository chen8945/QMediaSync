import type { FormItemRule } from 'element-plus'

/**
 * 校验值为闭区间 [min, max] 内的整数；合法返回 null，否则返回中文错误提示。
 */
export function validateIntegerRange(
  value: unknown,
  min: number,
  max: number,
  label: string,
): string | null {
  if (typeof value !== 'number' || !Number.isInteger(value)) {
    return `${label}必须是整数`
  }
  if (value < min || value > max) {
    return `${label}必须在 ${min}-${max} 之间`
  }
  return null
}

/**
 * 构造 Element Plus 表单使用的整数范围校验器。
 */
export function createIntegerRangeValidator(
  min: number,
  max: number,
  label: string,
): NonNullable<FormItemRule['validator']> {
  return (_rule, value, callback) => {
    const error = validateIntegerRange(value, min, max, label)
    if (error) {
      callback(new Error(error))
      return
    }
    callback()
  }
}
