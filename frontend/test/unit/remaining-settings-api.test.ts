import axios, { AxiosError, type AxiosInstance } from 'axios'
import { describe, expect, it, vi } from 'vitest'
import { createApiKey, deleteApiKey, fetchApiKeys, updateApiKeyStatus } from '@/api/apiKeys'
import {
  deleteScrapeCategory,
  fetchScrapeCategories,
  fetchScrapeCountries,
  fetchScrapeGenres,
  fetchScrapeLanguages,
  saveScrapeCategory,
} from '@/api/scrapeCategories'
import { fetchAnnouncements, fetchHourlyStats, fetchQueueStats } from '@/api/dashboard'
import { testNetworkSettings } from '@/api/proxySettings'
import { cleanupDatabase, deleteAllTables, repairDatabase } from '@/api/systemMaintenance'
import { HttpResponseError, parseHttpError } from '@/http/errors'

const movie = { id: 0, name: '电影', genre_id_array: [], language_array: [] }
const tvshow = { id: 3, name: '剧集', genre_id_array: [18], country_array: ['CN'] }
const operations: [string, string, (http: AxiosInstance) => Promise<unknown>][] = [
  ['get', '/api/api-keys', fetchApiKeys],
  ['post', '/api/api-keys', (http) => createApiKey(http, 'CI')],
  ['put', '/api/api-keys/4/status', (http) => updateApiKeyStatus(http, 4, false)],
  ['delete', '/api/api-keys/4', (http) => deleteApiKey(http, 4)],
  ['get', '/api/scrape/language', fetchScrapeLanguages],
  ['get', '/api/scrape/countries', fetchScrapeCountries],
  ['get', '/api/scrape/movie-genre', (http) => fetchScrapeGenres(http, 'movie')],
  ['get', '/api/scrape/tvshow-genre', (http) => fetchScrapeGenres(http, 'tvshow')],
  ['get', '/api/scrape/movie-categories', (http) => fetchScrapeCategories(http, 'movie')],
  ['get', '/api/scrape/tvshow-categories', (http) => fetchScrapeCategories(http, 'tvshow')],
  ['post', '/api/scrape/movie-categories', (http) => saveScrapeCategory(http, 'movie', movie)],
  ['post', '/api/scrape/tvshow-categories', (http) => saveScrapeCategory(http, 'tvshow', tvshow)],
  ['delete', '/api/scrape/movie-categories/2', (http) => deleteScrapeCategory(http, 'movie', 2)],
  ['delete', '/api/scrape/tvshow-categories/3', (http) => deleteScrapeCategory(http, 'tvshow', 3)],
  ['get', '/api/announce', fetchAnnouncements],
  ['get', '/api/115/stats/hourly', fetchHourlyStats],
  ['get', '/api/115/queue/stats', fetchQueueStats],
  ['post', '/api/database/repair', repairDatabase],
]

describe('设置、分类和首页领域 API', () => {
  it('复用传入客户端的配置并保留 URL、请求方式、空数组、false 和新增/编辑 ID', async () => {
    const adapter = vi.fn(async (config) => ({
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: { status: 200, data: null },
    }))
    const http = axios.create({ adapter, timeout: 5432, withCredentials: true })
    for (const [, , request] of operations) await request(http)
    const configs = adapter.mock.calls.map(([config]) => config)
    expect(
      configs.map(({ method, url, timeout, withCredentials }) => [
        method,
        url,
        timeout,
        withCredentials,
      ]),
    ).toEqual(operations.map(([method, url]) => [method, url, 5432, true]))
    expect(
      configs.filter((config) => config.params !== undefined).map((config) => config.params),
    ).toEqual([{ range: '24h' }])
    expect(JSON.parse(configs[1].data)).toEqual({ name: 'CI' })
    expect(JSON.parse(configs[2].data)).toEqual({ is_active: false })
    expect(JSON.parse(configs[10].data)).toEqual(movie)
    expect(JSON.parse(configs[11].data)).toEqual(tvshow)
    expect(configs[17].data).toBeUndefined()
  })

  it.each([null, false])('写入成功 data=%s 不误判为失败，统计保留原值', async (data) => {
    const http = axios.create({
      adapter: async (config) => ({
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data },
      }),
    })
    for (const request of [() => updateApiKeyStatus(http, 4, false), () => deleteApiKey(http, 4)])
      await expect(request()).resolves.toEqual({ warnings: [] })
    await expect(deleteScrapeCategory(http, 'tvshow', 3)).resolves.toEqual({ warnings: [] })
    await expect(repairDatabase(http)).resolves.toEqual({ warnings: [] })
    await expect(saveScrapeCategory(http, 'movie', movie)).resolves.toEqual({ warnings: [] })
    expect(await fetchHourlyStats(http)).toBe(data)
    expect(await fetchQueueStats(http)).toBe(data)
    if (data === null) {
      for (const request of [
        fetchApiKeys,
        fetchScrapeLanguages,
        fetchScrapeCountries,
        fetchAnnouncements,
      ]) {
        expect(await request(http)).toEqual([])
      }
      expect(await fetchScrapeGenres(http, 'movie')).toEqual([])
      expect(await fetchScrapeCategories(http, 'tvshow')).toEqual([])
    }
  })

  it.each([
    [200, 500],
    [200, 0],
    [503, 200],
  ])('所有操作拒绝 HTTP %s 业务码 %s，保留原始失败响应', async (status, code) => {
    const body = {
      status: code,
      message: 'SQL internal secret',
      data: { field_errors: ['secret'] },
    }
    const http = axios.create({
      adapter: async (config) => ({
        config,
        status,
        statusText: '',
        headers: {},
        data: body,
      }),
    })
    for (const [, , request] of operations) {
      await expect(request(http)).rejects.toMatchObject({
        name: 'HttpResponseError',
        response: { status, data: body },
      })
    }
  })

  it('公告读取成功包络，HTTP 失败仍被拒绝', async () => {
    const announcements = [{ id: 1, time: '2026-09-20', title: '公告', content: '内容' }]
    for (const data of [{ status: 200, data: announcements }]) {
      const http = axios.create({
        adapter: async (config) => ({ config, status: 200, statusText: 'OK', headers: {}, data }),
      })
      expect(await fetchAnnouncements(http)).toEqual(announcements)
    }
    const http = axios.create({
      adapter: async (config) => ({
        config,
        status: 403,
        statusText: '',
        headers: {},
        data: announcements,
      }),
    })
    await expect(fetchAnnouncements(http)).rejects.toMatchObject({ response: { status: 403 } })
  })

  it('仅创建响应保留明文密钥；请求超时不自动重发', async () => {
    const key = {
      id: 1,
      name: 'CI',
      key: 'qms_one_time',
      key_prefix: 'qms_one_',
      is_active: true,
      created_at: 1,
    }
    const http = axios.create({
      adapter: async (config) => ({
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data: key },
      }),
    })
    expect(await createApiKey(http, 'CI')).toMatchObject({ data: key, warnings: [] })
    const adapter = vi.fn(async (config) => {
      throw new AxiosError('secret', 'ETIMEDOUT', config)
    })
    const error = await repairDatabase(axios.create({ adapter })).catch((error: unknown) => error)
    expect(adapter).toHaveBeenCalledTimes(1)
    expect(parseHttpError(error)).toMatchObject({
      kind: 'timeout',
      message: '请求超时，操作结果尚未确认。请先检查操作是否已生效，避免重复提交',
    })
  })

  it('数据库按项清理与删表重建 API 保留请求体、响应统计与 restart_required', async () => {
    const cleanupPayload = {
      clean_sync_and_transfer: true,
      clean_media_server_history: false,
      clean_sessions_and_temp: true,
      clean_scrape_records: false,
      clean_failed_backups: true,
      compact_database: true,
    }
    const cleanupResult = {
      total_deleted: 42,
      sync_and_transfer: 20,
      media_server_history: 0,
      sessions_and_temp: 15,
      scrape_records: 0,
      failed_backups: 7,
      compacted: true,
      summary: '共清理 42 条历史记录，并已回收数据库空间',
    }
    const adapter = vi.fn(async (config) => ({
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: {
        status: 200,
        message: '操作成功',
        warnings: [],
        data: config.url.endsWith('/cleanup') ? cleanupResult : { restart_required: true },
      },
    }))
    const http = axios.create({ adapter })

    await expect(cleanupDatabase(http, cleanupPayload)).resolves.toMatchObject({
      data: cleanupResult,
      message: '操作成功',
      warnings: [],
    })
    await expect(deleteAllTables(http)).resolves.toMatchObject({
      data: { restart_required: true },
      message: '操作成功',
      warnings: [],
    })

    expect(adapter.mock.calls.map(([config]) => [config.method, config.url])).toEqual([
      ['post', '/api/database/cleanup'],
      ['post', '/api/database/delete-all-table'],
    ])
    expect(JSON.parse(adapter.mock.calls[0]![0].data)).toEqual(cleanupPayload)

    const invalidHttp = axios.create({
      adapter: async (config) => ({
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data: null },
      }),
    })
    await expect(cleanupDatabase(invalidHttp, cleanupPayload)).rejects.toBeInstanceOf(
      HttpResponseError,
    )
  })

  it('网络连通性测试使用 60 秒独立超时并保留载荷与测试结果', async () => {
    const testResult = {
      proxy: { success: true, proxy_url: 'http://proxy:8080' },
      github_mirror: { success: true, mirror_url: 'https://mirror.example.com', latency_ms: 35 },
    }
    const adapter = vi.fn(async (config) => ({
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: {
        status: 200,
        message: '测试完成',
        warnings: [],
        data: testResult,
      },
    }))
    const http = axios.create({ adapter, timeout: 5432 })
    const payload = { target: 'all' as const, github_mirror_url: 'https://mirror.example.com' }

    await expect(testNetworkSettings(http, payload)).resolves.toMatchObject({
      data: testResult,
      message: '测试完成',
      warnings: [],
    })

    expect(adapter.mock.calls).toHaveLength(1)
    const config = adapter.mock.calls[0]![0]
    expect([config.method, config.url, config.timeout]).toEqual([
      'post',
      '/api/setting/network/test',
      60000,
    ])
    expect(JSON.parse(config.data)).toEqual(payload)
  })
})
