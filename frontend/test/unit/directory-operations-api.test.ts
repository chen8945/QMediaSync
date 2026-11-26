import axios from 'axios'
import { describe, expect, it, vi } from 'vitest'
import { fetchDirectoryOperation } from '@/api/directoryOperations'
import { HttpResponseError } from '@/http/errors'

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
