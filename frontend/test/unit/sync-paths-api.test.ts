import axios, { AxiosError, CanceledError } from 'axios'
import { describe, expect, it, vi } from 'vitest'
import {
  deleteSyncPath,
  directoryUploadScanResult,
  syncPathFieldErrors,
  fetchDirectoryUploadRules,
  fetchSyncPath,
  fetchSyncPaths,
  fetchSyncPathScrapeRelations,
  saveSyncPathAggregate,
  saveSyncPathScrapeRelations,
  scanSyncPathDirectoryUpload,
  startSyncPath,
  stopSyncPath,
  toggleSyncPathCron,
  type SaveSyncPathPayload,
} from '@/api/syncPaths'
import { HttpResponseError, parseHttpError } from '@/http/errors'

const payload: SaveSyncPathPayload = {
  sync_path: {
    source_type: '115',
    account_id: 9,
    base_cid: 'cid',
    local_path: '/strm',
    remote_path: '/remote',
    enable_cron: true,
    custom_config: true,
    setting: {
      local_proxy: 0,
      strm_base_url: '',
      cron: '@daily',
      min_video_size_bytes: -1,
      video_ext_arr: ['.mkv'],
      meta_ext_arr: [],
      exclude_name_arr: [],
      exclude_name_regex_arr: ['^raw.*$'],
      upload_meta: -1,
      download_meta: -1,
      delete_dir: -1,
      add_path: -1,
      check_meta_mtime: -1,
    },
  },
  directory_upload: { enabled: false, rules: [] },
}
const saved = {
  sync_path: { id: 12 },
  directory_upload: { enabled: false, rules: [] },
  warnings: ['同步目录已保存，但重载定时同步任务失败'],
}
const createHTTP = (data: unknown = null, status = 200, warnings?: unknown, message?: string) => {
  const adapter = vi.fn(async (config) => ({
    config,
    status,
    statusText: '',
    headers: {},
    data: {
      status,
      data,
      warnings,
      ...(message === undefined ? {} : { message }),
      ...(status >= 400
        ? {
            message: message ?? '测试失败',
            error_code: 'INVALID_REQUEST',
            instance: '/request-errors/abcdefghijklmnopqrstuvwx',
          }
        : {}),
    },
  }))
  return { http: axios.create({ adapter }), adapter }
}

describe('同步目录领域 API', () => {
  it('后台受理只返回提交结果，不把受理当作保存或扫描已经完成', async () => {
    const { http, adapter } = createHTTP(
      { operation: { id: 31, status: 'pending' } },
      202,
      [],
      'fixture: accepted',
    )
    await expect(saveSyncPathAggregate(http, 12, payload, 'same-key')).resolves.toEqual({
      warnings: [],
      message: 'fixture: accepted',
      submitted: true,
    })
    await expect(scanSyncPathDirectoryUpload(http, 12)).resolves.toEqual({
      warnings: [],
      message: 'fixture: accepted',
      submitted: true,
    })
    expect(adapter).toHaveBeenCalledTimes(2)
  })

  it('后台受理缺少操作编号时保留失败，不虚报成功', async () => {
    const { http } = createHTTP(null, 202)
    await expect(saveSyncPathAggregate(http, 12, payload, 'same-key')).rejects.toBeInstanceOf(
      HttpResponseError,
    )
  })

  it('聚合保存保留载荷与警告，并提交后台操作', async () => {
    const { http, adapter } = createHTTP(
      { sync_path: saved.sync_path, directory_upload: saved.directory_upload },
      200,
      saved.warnings,
    )
    http.defaults.timeout = 10000
    expect(await saveSyncPathAggregate(http, 0, payload, 'same-key')).toEqual(saved)
    expect(await saveSyncPathAggregate(http, 12, payload, 'unused-key')).toEqual(saved)
    const [create, update] = adapter.mock.calls.map(([config]) => config)
    expect(create.url).toBe('/api/sync/paths')
    expect(create.method).toBe('post')
    expect(create.headers.get('Idempotency-Key')).toBe('same-key')
    expect(JSON.parse(create.data)).toEqual(payload)
    expect(update.url).toBe('/api/sync/paths/12')
    expect(update.method).toBe('put')
    expect(update.headers.has('Idempotency-Key')).toBe(true)
    expect(create.headers.get('Prefer')).toBe('respond-async')
    expect(update.headers.get('Prefer')).toBe('respond-async')
    expect(JSON.parse(update.data)).toEqual(payload)
    expect(create.timeout).toBe(10000)
    expect(update.timeout).toBe(10000)
  })

  it('聚合保存目录监控上传规则时不携带已移除的内置计时字段', async () => {
    const rulePayload: SaveSyncPathPayload = {
      ...payload,
      directory_upload: {
        enabled: true,
        rules: [
          {
            client_id: 'rule-1',
            id: 0,
            enabled: true,
            monitor_path: '/media/upload',
            remote_root_path: '/remote/upload',
            remote_root_id: 'cid-1',
            recursive: true,
            watch_mode: 'auto',
            upload_metadata: true,
            startup_scan_enabled: true,
            processed_cache_ttl_seconds: 3600,
            delete_source_after_success: false,
            ignore_patterns: ['*.tmp'],
            overwrite_mode: 'skip_same',
          },
        ],
      },
    }
    const { http, adapter } = createHTTP(
      { sync_path: saved.sync_path, directory_upload: rulePayload.directory_upload },
      200,
      [],
    )

    await saveSyncPathAggregate(http, 0, rulePayload, 'rule-key')

    const sent = JSON.parse(adapter.mock.calls[0]![0].data) as {
      directory_upload: { enabled: boolean; rules: Record<string, unknown>[] }
    }
    expect(sent.directory_upload.rules).toHaveLength(1)
    for (const removedField of [
      'stability_seconds',
      'stability_check_interval_seconds',
      'stability_required_count',
      'rescan_interval_seconds',
    ]) {
      expect(sent.directory_upload.rules[0]).not.toHaveProperty(removedField)
    }
  })

  it('写入超时不重试，调用方显式重试仍可复用原键', async () => {
    const { http, adapter } = createHTTP(
      { sync_path: saved.sync_path, directory_upload: saved.directory_upload },
      200,
      saved.warnings,
    )
    adapter.mockRejectedValueOnce(new AxiosError('private', 'ETIMEDOUT'))
    await expect(saveSyncPathAggregate(http, 0, payload, 'same-key')).rejects.toBeInstanceOf(
      AxiosError,
    )
    expect(adapter).toHaveBeenCalledTimes(1)
    await saveSyncPathAggregate(http, 0, payload, 'same-key')
    expect(adapter.mock.calls.map(([config]) => config.headers.get('Idempotency-Key'))).toEqual([
      'same-key',
      'same-key',
    ])
  })

  it('列表保留来源、分页和超时，null 列表仍是合法空结果', async () => {
    const { http, adapter } = createHTTP({ list: null, total: 0, page: 1, page_size: 9999 })
    expect(
      await fetchSyncPaths(
        http,
        { page: 1, page_size: 9999, source_type: 'local' },
        { timeout: 5000 },
      ),
    ).toEqual({ list: [], total: 0, page: 1, page_size: 9999 })
    expect(adapter.mock.calls[0]![0]).toMatchObject({
      url: '/api/sync/path-list',
      timeout: 5000,
      params: { page: 1, page_size: 9999, source_type: 'local' },
    })
    await fetchSyncPaths(http)
    expect(adapter.mock.calls[1]![0].params).toBeUndefined()
    expect(adapter.mock.calls[1]![0].timeout).toBe(0)
  })

  it.each([
    ['停止', stopSyncPath, '/sync/path/stop'],
    ['定时开关', toggleSyncPathCron, '/sync/path/toggle-cron'],
  ])('%s 保留 JSON 载荷和成功 null', async (_, run, path) => {
    const { http, adapter } = createHTTP()
    http.defaults.timeout = 10000
    await expect(run(http, 12)).resolves.toEqual({ warnings: [] })
    expect(adapter.mock.calls[0]![0].url).toBe(`/api${path}`)
    expect(adapter.mock.calls[0]![0].headers.get('Content-Type')).toBe('application/json')
    expect(JSON.parse(adapter.mock.calls[0]![0].data)).toEqual({ id: 12 })
    expect(adapter.mock.calls[0]![0].timeout).toBe(10000)
  })

  it('删除同步目录走 DELETE /api/sync/path/:id 并透传可选目录监控处置动作', async () => {
    const { http, adapter } = createHTTP()
    http.defaults.timeout = 10000
    await expect(deleteSyncPath(http, 12)).resolves.toEqual({ warnings: [] })
    await expect(deleteSyncPath(http, 12, 'detach')).resolves.toEqual({ warnings: [] })
    await expect(deleteSyncPath(http, 12, 'delete')).resolves.toEqual({ warnings: [] })
    expect(
      adapter.mock.calls.map(([config]) => [
        config.method,
        config.url,
        config.params,
        config.headers.get('Prefer'),
        config.timeout,
      ]),
    ).toEqual([
      ['delete', '/api/sync/path/12', undefined, 'respond-async', 10000],
      [
        'delete',
        '/api/sync/path/12',
        { directory_upload_action: 'detach' },
        'respond-async',
        10000,
      ],
      [
        'delete',
        '/api/sync/path/12',
        { directory_upload_action: 'delete' },
        'respond-async',
        10000,
      ],
    ])
  })

  it('运行、扫描、关联保留各自响应和请求形式', async () => {
    const { http, adapter } = createHTTP({
      is_running: 2,
      accepted: 3,
      items: [{ rule_id: 7, accepted: 3 }],
    })
    http.defaults.timeout = 10000
    expect((await startSyncPath(http, 12)).data).toMatchObject({ is_running: 2 })
    await startSyncPath(http, 12, true)
    expect(await scanSyncPathDirectoryUpload(http, 12)).toMatchObject({ accepted: 3 })
    await saveSyncPathScrapeRelations(http, 12, [5, 6])
    expect(adapter.mock.calls.map(([config]) => config.url)).toEqual([
      '/api/sync/path/start',
      '/api/sync/path/full-start',
      '/api/directory-upload/sync-paths/12/scan',
      '/api/sync/path/scrape-paths',
    ])
    expect(adapter.mock.calls[2]![0].data).toBeUndefined()
    expect(adapter.mock.calls[2]![0].timeout).toBe(10000)
    expect(JSON.parse(adapter.mock.calls[3]![0].data)).toEqual({
      sync_path_id: 12,
      scrape_path_ids: [5, 6],
    })
    const rules = createHTTP({ items: null, total: 0 })
    expect(await fetchDirectoryUploadRules(rules.http, 12)).toEqual([])
    expect(rules.adapter.mock.calls[0]![0].url).toBe('/api/directory-uploads')
    expect(rules.adapter.mock.calls[0]![0].params).toEqual({ sync_path_id: 12 })
    expect(await fetchDirectoryUploadRules(rules.http, 0)).toEqual([])
    expect(rules.adapter.mock.calls[1]![0].params).toBeUndefined()
    expect(await fetchDirectoryUploadRules(rules.http, -1)).toEqual([])
    expect(rules.adapter.mock.calls[2]![0].params).toBeUndefined()
    expect(await fetchDirectoryUploadRules(rules.http)).toEqual([])
    expect(rules.adapter.mock.calls[3]![0].params).toBeUndefined()
    expect(await fetchSyncPathScrapeRelations(createHTTP(null).http, 12)).toEqual([])
  })

  it.each([
    (http: ReturnType<typeof axios.create>) => saveSyncPathAggregate(http, 0, payload, 'key'),
    (http: ReturnType<typeof axios.create>) => fetchSyncPaths(http),
    (http: ReturnType<typeof axios.create>) => fetchSyncPath(http, 12),
    (http: ReturnType<typeof axios.create>) => fetchDirectoryUploadRules(http),
    (http: ReturnType<typeof axios.create>) => deleteSyncPath(http, 12),
    (http: ReturnType<typeof axios.create>) => startSyncPath(http, 12),
    (http: ReturnType<typeof axios.create>) => startSyncPath(http, 12, true),
    (http: ReturnType<typeof axios.create>) => stopSyncPath(http, 12),
    (http: ReturnType<typeof axios.create>) => toggleSyncPathCron(http, 12),
    (http: ReturnType<typeof axios.create>) => scanSyncPathDirectoryUpload(http, 12),
    (http: ReturnType<typeof axios.create>) => fetchSyncPathScrapeRelations(http, 12),
    (http: ReturnType<typeof axios.create>) => saveSyncPathScrapeRelations(http, 12, []),
  ])('业务失败拒绝并保留原始响应；取消保留原错误引用 %#', async (run) => {
    const { http, adapter } = createHTTP(null, 400)
    await expect(run(http)).rejects.toMatchObject({
      response: { status: 400, data: { status: 400, data: null, error_code: 'INVALID_REQUEST' } },
    })
    const cancelled = new CanceledError()
    adapter.mockRejectedValueOnce(cancelled)
    await expect(run(http)).rejects.toBe(cancelled)
  })

  it('保存保留警告且不要求未使用字段，读取仍拒绝无效集合', async () => {
    for (const [data, warnings] of [
      [null, undefined],
      [{}, 'invalid'],
      [{}, [1]],
    ]) {
      await expect(
        saveSyncPathAggregate(createHTTP(data, 200, warnings).http, 0, payload, 'key'),
      ).rejects.toBeInstanceOf(HttpResponseError)
    }
    await expect(
      saveSyncPathAggregate(createHTTP({}, 200, ['后续服务重载失败']).http, 0, payload, 'key'),
    ).resolves.toEqual({ warnings: ['后续服务重载失败'] })
    for (const data of [null, {}, { list: {} }]) {
      await expect(fetchSyncPaths(createHTTP(data).http)).rejects.toBeInstanceOf(HttpResponseError)
    }
    for (const data of [null, {}, { items: {} }]) {
      await expect(fetchDirectoryUploadRules(createHTTP(data).http)).rejects.toBeInstanceOf(
        HttpResponseError,
      )
    }
  })
  it('扫描部分失败保留实际受理结果，且不自动重发', async () => {
    const data = {
      accepted: 1,
      items: [
        { rule_id: 7, accepted: 1 },
        { rule_id: 8, accepted: 0, error: '测试拒绝' },
      ],
    }
    const { http, adapter } = createHTTP(data, 500)
    const failure = await scanSyncPathDirectoryUpload(http, 12).catch((error: unknown) => error)
    expect(directoryUploadScanResult(parseHttpError(failure))).toEqual(data)
    expect(adapter).toHaveBeenCalledOnce()
    expect(directoryUploadScanResult(parseHttpError(new Error('no response')))).toBeUndefined()
    expect(
      directoryUploadScanResult(
        parseHttpError(
          new HttpResponseError({
            status: 500,
            data: {
              status: 500,
              data: { accepted: -1, items: [] },
              message: '测试拒绝',
              error_code: 'INVALID_REQUEST',
              instance: '/request-errors/abcdefghijklmnopqrstuvwx',
            },
          }),
        ),
      ),
    ).toBeUndefined()
  })

  it('顶层字段错误保留规则定位，动态正则详情使用安全原因', () => {
    const error = parseHttpError(
      new HttpResponseError({
        status: 400,
        data: {
          status: 400,
          data: null,
          message: '测试拒绝',
          error_code: 'INVALID_REQUEST',
          instance: '/request-errors/abcdefghijklmnopqrstuvwx',
          field_errors: [
            { field: 'monitor_path', message: '不能为空', client_id: 'rule-7' },
            { field: 'exclude_name_regex_arr[0]', message: 'secret regexp error' },
          ],
        },
      }),
    )
    expect(syncPathFieldErrors(error)).toEqual([
      { field: 'monitor_path', message: '不能为空', client_id: 'rule-7' },
      { field: 'exclude_name_regex_arr[0]', message: '正则表达式无效' },
    ])
  })
})
