import { describe, expect, it } from 'vitest'
import {
  BYTES_PER_KIB,
  BYTES_PER_MIB,
  MAX_SAFE_MIB,
  bytesToMiBDisplay,
  createLosslessMiBBaseline,
  formatExactBytesHint,
  formatFileSize,
  isExactMiBDisplay,
  mibInputToBytes,
  resolveLosslessBytes,
} from '@/utils/fileSizeUtils'

describe('fileSizeUtils', () => {
  it('按 1024 进制统一展示 B / KB / MB / GB / TB 单位并防御非法值', () => {
    expect(formatFileSize(0)).toBe('0 B')
    expect(formatFileSize(1)).toBe('1 B')
    expect(formatFileSize(512)).toBe('512 B')
    expect(formatFileSize(BYTES_PER_KIB)).toBe('1 KB')
    expect(formatFileSize(1536)).toBe('1.5 KB')
    expect(formatFileSize(BYTES_PER_MIB - 1)).toBe('1 MB')
    expect(formatFileSize(BYTES_PER_MIB)).toBe('1 MB')
    expect(formatFileSize(100 * BYTES_PER_MIB)).toBe('100 MB')
    expect(formatFileSize(1024 * BYTES_PER_MIB)).toBe('1 GB')
    expect(formatFileSize(1024 * 1024 * BYTES_PER_MIB)).toBe('1 TB')
    expect(formatFileSize(-1)).toBe('N/A')
    expect(formatFileSize(Number.NaN)).toBe('N/A')
    expect(formatFileSize(Number.POSITIVE_INFINITY)).toBe('N/A')
  })

  it('支持通过 options.decimals 自定义小数位并保持默认 2 位兼容', () => {
    const value = 1024 + 512 + 256 // 1.75 KB
    expect(formatFileSize(value)).toBe('1.75 KB')
    expect(formatFileSize(value, { decimals: 1 })).toBe('1.8 KB')
    expect(formatFileSize(value, { decimals: 0 })).toBe('2 KB')
    expect(formatFileSize(0, { decimals: 1 })).toBe('0 B')
  })

  it('无损基线原样保留 1 B / 524,288 B / 1,572,864 B / 非整 MiB 精度，主动编辑后按 1024 进制精确换算', () => {
    for (const rawBytes of [1, 524288, 1572864, 1048577, 104857600]) {
      const baseline = createLosslessMiBBaseline(rawBytes)
      expect(resolveLosslessBytes(baseline, baseline.displayMiB)).toBe(rawBytes)
    }

    expect(bytesToMiBDisplay(524288)).toBe(0.5)
    expect(bytesToMiBDisplay(1572864)).toBe(1.5)
    expect(isExactMiBDisplay(524288)).toBe(true)
    expect(isExactMiBDisplay(1572864)).toBe(true)
    expect(isExactMiBDisplay(1)).toBe(false)

    const oneByteBaseline = createLosslessMiBBaseline(1)
    expect(formatExactBytesHint(oneByteBaseline)).toContain('1 B')
    expect(formatExactBytesHint(createLosslessMiBBaseline(524288))).toBe('')

    oneByteBaseline.edited = true
    expect(formatExactBytesHint(oneByteBaseline)).toBe('')
    expect(resolveLosslessBytes(oneByteBaseline, 0)).toBe(0)
    expect(resolveLosslessBytes(oneByteBaseline, 0.5)).toBe(524288)
    expect(resolveLosslessBytes(oneByteBaseline, 1.5)).toBe(1572864)
  })

  it('MiB 换算支持常见小数与 0，仅拦截负数、非有限数与安全整数溢出', () => {
    expect(mibInputToBytes(0)).toBe(0)
    expect(mibInputToBytes(0.5)).toBe(524288)
    expect(mibInputToBytes(1.5)).toBe(1572864)
    expect(mibInputToBytes(100)).toBe(104857600)
    expect(mibInputToBytes(-0.1)).toBeNull()
    expect(mibInputToBytes(Number.NaN)).toBeNull()
    expect(mibInputToBytes(Number.POSITIVE_INFINITY)).toBeNull()
    expect(mibInputToBytes(null)).toBeNull()
    expect(mibInputToBytes(undefined)).toBeNull()
    expect(mibInputToBytes(MAX_SAFE_MIB + 1)).toBeNull()

    const maxSafeDisplay = bytesToMiBDisplay(Number.MAX_SAFE_INTEGER)
    expect(maxSafeDisplay).toBeLessThanOrEqual(MAX_SAFE_MIB)
    expect(maxSafeDisplay).toBe(MAX_SAFE_MIB)
    expect(mibInputToBytes(maxSafeDisplay)).not.toBeNull()
    expect(mibInputToBytes(maxSafeDisplay)).toBe(MAX_SAFE_MIB * BYTES_PER_MIB)
    expect(isExactMiBDisplay(Number.MAX_SAFE_INTEGER)).toBe(false)

    const maxSafeBaseline = createLosslessMiBBaseline(Number.MAX_SAFE_INTEGER)
    expect(maxSafeBaseline.displayMiB).toBeLessThanOrEqual(MAX_SAFE_MIB)
    expect(resolveLosslessBytes(maxSafeBaseline, maxSafeBaseline.displayMiB)).toBe(
      Number.MAX_SAFE_INTEGER,
    )
  })

  it('继承模式下 null 或负数映射为继承展示值，非负字节保留精确基线', () => {
    expect(createLosslessMiBBaseline(null, { inheritValue: -1 })).toEqual({
      rawBytes: null,
      displayMiB: -1,
      edited: false,
    })
    expect(createLosslessMiBBaseline(-1, { inheritValue: -1 })).toEqual({
      rawBytes: null,
      displayMiB: -1,
      edited: false,
    })
    const zeroBaseline = createLosslessMiBBaseline(0, { inheritValue: -1 })
    expect(zeroBaseline).toEqual({
      rawBytes: 0,
      displayMiB: 0,
      edited: false,
    })
    expect(resolveLosslessBytes(zeroBaseline, 0)).toBe(0)
  })
})
