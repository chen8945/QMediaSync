import { AxiosError, CanceledError } from 'axios'
import { ElMessage } from 'element-plus'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { HttpResponseError } from '@/http/errors'
import { createErrorReporter, showOperationResult } from '@/utils/operationFeedback'

afterEach(() => {
  vi.restoreAllMocks()
})

describe('operationFeedback', () => {
  describe('showOperationResult', () => {
    it('无警告时使用服务端消息或 fallbackMessage 展示 success', () => {
      const successSpy = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({
        close: () => {},
      }))

      showOperationResult({ message: ' 已保存 ', warnings: [] }, '默认成功')
      expect(successSpy).toHaveBeenLastCalledWith('已保存')

      showOperationResult({ message: '', warnings: [] }, '默认成功', { duration: 4000 })
      expect(successSpy).toHaveBeenLastCalledWith({ message: '默认成功', duration: 4000 })
    })

    it('存在 warnings 时展示 warning 并遵循 includeFallbackWithWarnings', () => {
      const warningSpy = vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({
        close: () => {},
      }))

      showOperationResult({ message: '', warnings: ['部分失败'] }, '已执行')
      expect(warningSpy).toHaveBeenLastCalledWith('已执行；部分失败')

      showOperationResult({ message: '', warnings: ['部分失败'] }, '已执行', {
        includeFallbackWithWarnings: false,
        duration: 5000,
      })
      expect(warningSpy).toHaveBeenLastCalledWith({ message: '部分失败', duration: 5000 })
    })

    it('data.status === submitted 时展示 info 提示且支持自定义文案', () => {
      const infoSpy = vi.spyOn(ElMessage, 'info').mockImplementation(() => ({
        close: () => {},
      }))
      const successSpy = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({
        close: () => {},
      }))

      showOperationResult({ data: { status: 'submitted' }, message: '', warnings: [] }, '移动成功')
      expect(infoSpy).toHaveBeenLastCalledWith('已提交，等待后台处理')

      showOperationResult(
        { data: { status: 'submitted' }, message: '', warnings: [] },
        '移动成功',
        { submittedMessage: '已提交到 OpenList', duration: 3000 },
      )
      expect(infoSpy).toHaveBeenLastCalledWith({ message: '已提交到 OpenList', duration: 3000 })

      showOperationResult(
        { data: { status: 'submitted' }, message: '服务端已接收', warnings: [] },
        '移动成功',
      )
      expect(infoSpy).toHaveBeenLastCalledWith('服务端已接收')
      expect(successSpy).not.toHaveBeenCalled()
    })
  })

  describe('createErrorReporter', () => {
    it('按 publicMessages 上报 HTTP 错误，并尊重 isActive 与取消错误静默', () => {
      const errorSpy = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({
        close: () => {},
      }))
      const consoleSpy = vi.spyOn(console, 'error').mockImplementation(() => {})

      let active = true
      const report = createErrorReporter(
        { 'raw_code：原始错误': '已翻译的友好提示' },
        { isActive: () => active },
      )

      // 主动取消的请求不提示
      report(new CanceledError('canceled'), '操作失败')
      report(new AxiosError('canceled', 'ERR_CANCELED'), '操作失败')
      report(new DOMException('aborted', 'AbortError'), '操作失败')
      // MessageBox 取消不提示
      report('cancel', '操作失败')
      report('close', '操作失败')
      expect(errorSpy).not.toHaveBeenCalled()

      // 正常业务错误经 publicMessages 转换后提示
      const apiError = new HttpResponseError({
        status: 400,
        data: {
          status: 400,
          data: null,
          message: 'raw_code：原始错误',
          error_code: 'INVALID_REQUEST',
          instance: '/request-errors/0123456789abcdef01234567',
        },
      })
      report(apiError, '操作失败')
      expect(errorSpy).toHaveBeenCalledTimes(1)
      expect(errorSpy).toHaveBeenLastCalledWith('已翻译的友好提示')
      expect(consoleSpy).toHaveBeenCalledTimes(1)

      // 失活后静默忽略
      active = false
      report(apiError, '操作失败')
      expect(errorSpy).toHaveBeenCalledTimes(1)
    })
  })
})
