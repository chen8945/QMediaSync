// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { triggerBlobDownload, triggerTextDownload } from '@/utils/fileDownload'

describe('fileDownload', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
    document.body.innerHTML = ''
  })

  it('triggerBlobDownload 挂载并点击隐藏锚点，移除节点并在 100ms 后释放 Object URL', () => {
    const createObjectURL = vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:mock-url')
    const revokeObjectURL = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})

    const blob = new Blob(['backup-bytes'], { type: 'application/zip' })
    const result = triggerBlobDownload(blob, 'backup.zip')

    expect(result).toBe(true)
    expect(createObjectURL).toHaveBeenCalledWith(blob)
    expect(clickSpy).toHaveBeenCalledTimes(1)
    expect(document.body.querySelectorAll('a')).toHaveLength(0)

    vi.advanceTimersByTime(99)
    expect(revokeObjectURL).not.toHaveBeenCalled()

    vi.advanceTimersByTime(1)
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:mock-url')
  })

  it('triggerTextDownload 按指定 mimeType 创建 Blob 并触发下载', () => {
    let capturedBlob: Blob | undefined
    vi.spyOn(URL, 'createObjectURL').mockImplementation((obj) => {
      capturedBlob = obj as Blob
      return 'blob:text-url'
    })
    const revokeObjectURL = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})

    const ok = triggerTextDownload('body { color: red; }', 'custom.css', 'text/css;charset=utf-8')

    expect(ok).toBe(true)
    expect(capturedBlob).toBeInstanceOf(Blob)
    expect(capturedBlob?.type).toBe('text/css;charset=utf-8')

    vi.advanceTimersByTime(100)
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:text-url')
  })

  it('点击抛出异常时仍清理 DOM 并释放 Object URL', () => {
    vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:err-url')
    const revokeObjectURL = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {
      throw new Error('click blocked')
    })

    expect(() => triggerBlobDownload(new Blob(['x']), 'x.bin')).toThrow('click blocked')
    expect(document.body.querySelectorAll('a')).toHaveLength(0)

    vi.advanceTimersByTime(100)
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:err-url')
  })
})
