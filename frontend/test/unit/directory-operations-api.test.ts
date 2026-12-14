import axios from 'axios'
import { describe, expect, it, vi } from 'vitest'
import {
  fetchDirectoryOperation,
  shouldRotateDirectoryOperationIdempotencyKey,
} from '@/api/directoryOperations'
import { HttpResponseError, parseHttpError } from '@/http/errors'

describe('目录操作单项查询', () => {
  const createHTTP = (data: unknown) => {
    const adapter = vi.fn(async (config) => ({
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: { status: 200, data },
    }))
    return { http: axios.create({ adapter }), adapter }
  }

  it.each(['completed', 'failed'])('读取 %s 结果并保留查询取消信号', async (status) => {
    const data = { id: 7, status, result: { message: 'fixture: result' } }
    const { http, adapter } = createHTTP(data)
    const signal = new AbortController().signal
    await expect(fetchDirectoryOperation(http, 7, signal)).resolves.toEqual(data)
    expect(adapter.mock.calls[0]![0]).toMatchObject({
      url: '/api/directory-operations/7',
      signal,
    })
  })

  it.each([null, { id: 8 }])('缺少结果或编号不匹配时不冒充目标操作', async (data) => {
    await expect(fetchDirectoryOperation(createHTTP(data).http, 7)).rejects.toBeInstanceOf(
      HttpResponseError,
    )
  })
})

describe('目录操作幂等键轮换策略', () => {
  const apiError = (status: number, errorCode: string, message = '操作失败') =>
    parseHttpError({
      response: {
        status,
        data: {
          status,
          data: null,
          message,
          error_code: errorCode,
          instance: '/request-errors/0123456789abcdef01234567',
        },
      },
    })

  it.each([
    [502, '<html><body>502 Bad Gateway</body></html>'],
    [503, '<html><body>503 Service Unavailable</body></html>'],
    [504, '<html><body>504 Gateway Time-out</body></html>'],
  ])('反向代理 HTML %i 响应保留原幂等键，避免重放重复提交', (status, html) => {
    const failure = parseHttpError({ response: { status, data: html } })
    expect(shouldRotateDirectoryOperationIdempotencyKey(failure)).toBe(false)
  })

  it.each([
    [502, 'UPSTREAM_ERROR'],
    [503, 'DIRECTORY_OPERATION_SUBMIT_FAILED'],
    [400, 'VALIDATION_FAILED'],
  ])('QMS 确定性 APIResponse %i (%s) 轮换新幂等键', (status, errorCode) => {
    expect(shouldRotateDirectoryOperationIdempotencyKey(apiError(status, errorCode))).toBe(true)
  })

  it('409 IDEMPOTENCY_CONFLICT 与网络超时均保留原幂等键', () => {
    expect(
      shouldRotateDirectoryOperationIdempotencyKey(apiError(409, 'IDEMPOTENCY_CONFLICT')),
    ).toBe(false)
    expect(
      shouldRotateDirectoryOperationIdempotencyKey(
        parseHttpError(new axios.AxiosError('timeout of 30000ms exceeded', 'ETIMEDOUT')),
      ),
    ).toBe(false)
  })
})
