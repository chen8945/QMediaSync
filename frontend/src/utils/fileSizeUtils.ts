/**
 * 文件大小格式化与无损字节表单换算工具函数
 */

export const BYTES_PER_KIB = 1024
export const BYTES_PER_MIB = 1024 * 1024
export const MAX_SAFE_MIB = Math.floor(Number.MAX_SAFE_INTEGER / BYTES_PER_MIB)

export interface FormatFileSizeOptions {
  /** 保留的小数位数，默认 2。 */
  decimals?: number
}

/**
 * 将字节大小格式化为 1024 进制单位（B / KB / MB / GB / TB / PB）
 * @param bytes 字节大小
 * @param options 可选格式选项（小数位数）
 * @returns 格式化后的文件大小字符串
 */
export function formatFileSize(bytes: number, options?: FormatFileSizeOptions): string {
  // 处理无效输入
  if (bytes === null || bytes === undefined || !Number.isFinite(bytes) || bytes < 0) {
    return 'N/A'
  }

  if (bytes === 0) return '0 B'

  const sizes = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']
  const i = Math.floor(Math.log(bytes) / Math.log(BYTES_PER_KIB))

  // 确保索引在有效范围内
  let index = Math.max(0, Math.min(i, sizes.length - 1))

  const rawDecimals = options?.decimals
  const decimals =
    typeof rawDecimals === 'number' && Number.isFinite(rawDecimals)
      ? Math.max(0, Math.min(20, Math.trunc(rawDecimals)))
      : 2

  let scaled = Number((bytes / Math.pow(BYTES_PER_KIB, index)).toFixed(decimals))
  if (scaled >= BYTES_PER_KIB && index < sizes.length - 1) {
    index += 1
    scaled = Number((scaled / BYTES_PER_KIB).toFixed(decimals))
  }

  return `${scaled} ${sizes[index]}`
}

/**
 * 将字节数转换为适合 MiB 输入框展示的数值（最多保留 4 位小数，去除无意义尾随零）。
 */
export function bytesToMiBDisplay(bytes: number): number {
  if (!Number.isFinite(bytes) || bytes <= 0) {
    return 0
  }
  return Math.min(MAX_SAFE_MIB, Number((bytes / BYTES_PER_MIB).toFixed(4)))
}

/**
 * 判断字节数在 MiB 展示后能否精确往返（无舍入误差）。
 */
export function isExactMiBDisplay(rawBytes: number): boolean {
  if (!Number.isFinite(rawBytes) || rawBytes < 0) {
    return false
  }
  return Math.round(bytesToMiBDisplay(rawBytes) * BYTES_PER_MIB) === Math.trunc(rawBytes)
}

/**
 * 将 MiB 数值精确换算为非负安全整数 Bytes。
 * 拒绝非数字、NaN、Infinity、负数或超出 JS 安全整数上限的值，返回 null。
 */
export function mibInputToBytes(mib: number | null | undefined): number | null {
  if (typeof mib !== 'number' || !Number.isFinite(mib) || mib < 0 || mib > MAX_SAFE_MIB) {
    return null
  }
  const bytes = Math.round(mib * BYTES_PER_MIB)
  if (!Number.isSafeInteger(bytes) || bytes < 0) {
    return null
  }
  return bytes
}

export interface LosslessMiBBaseline {
  /** 后端加载或最近保存的精确字节基线；继承/未设置时为 null。 */
  rawBytes: number | null
  /** 派生给 MiB 输入框的初始展示值（允许继承时继承态为 inheritValue）。 */
  displayMiB: number
  /** 用户是否主动修改过该输入框。 */
  edited: boolean
}

/**
 * 建立无损字节表单基线：保留后端原始精确字节，仅在用户主动修改后重新按 MiB 换算。
 */
export function createLosslessMiBBaseline(
  rawBytes: number | null | undefined,
  options: { inheritValue?: number } = {},
): LosslessMiBBaseline {
  const hasInherit = options.inheritValue !== undefined
  if (
    rawBytes === null ||
    rawBytes === undefined ||
    !Number.isFinite(rawBytes) ||
    (hasInherit && rawBytes < 0)
  ) {
    return {
      rawBytes: hasInherit ? null : 0,
      displayMiB: hasInherit ? options.inheritValue! : 0,
      edited: false,
    }
  }
  const normalizedBytes = Math.max(0, Math.trunc(rawBytes))
  return {
    rawBytes: normalizedBytes,
    displayMiB: bytesToMiBDisplay(normalizedBytes),
    edited: false,
  }
}

/**
 * 解析无损字节提交值：
 * - 用户未编辑且输入值仍等于初始展示值时，原样回传精确的 rawBytes（不篡改 1 B / 非整 MiB 精度）；
 * - 用户已编辑或输入值变化时，按 1024 进制精确换算为非负安全整数 Bytes。
 */
export function resolveLosslessBytes(
  baseline: LosslessMiBBaseline,
  currentMiB: number | null | undefined,
): number | null {
  if (!baseline.edited && currentMiB === baseline.displayMiB && baseline.rawBytes !== null) {
    return baseline.rawBytes
  }
  return mibInputToBytes(currentMiB)
}

/**
 * 当原始精确字节无法被 MiB 展示值无损表达且尚未编辑时，提供精确字节提示文案。
 */
export function formatExactBytesHint(baseline: LosslessMiBBaseline): string {
  if (
    baseline.edited ||
    baseline.rawBytes === null ||
    baseline.rawBytes <= 0 ||
    isExactMiBDisplay(baseline.rawBytes)
  ) {
    return ''
  }
  return `当前精确值为 ${formatFileSize(baseline.rawBytes)}，未修改此项时保存将原样保留`
}
