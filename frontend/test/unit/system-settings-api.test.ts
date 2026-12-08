import axios, { AxiosError } from 'axios'
import { describe, expect, it, vi } from 'vitest'
import {
  fetchAccessSecuritySettings,
  fetchAdvancedSettings,
  fetchCronTimes,
  fetchLogSettings,
  fetchPlaybackSettings,
  fetchStrmDefaults,
  fetchStrmSettings,
  fetchThreadSettings,
  fetchTransferProviderSettings,
  saveAccessSecuritySettings,
  saveAdvancedSettings,
  saveLogSettings,
  savePlaybackSettings,
  saveStrmDefaults,
  saveStrmSettings,
  saveThreadSettings,
  saveTransferProviderSettings,
  strmRegexValidationIssue,
  type AccessSecuritySettings,
  type AdvancedSettings,
  type LogSettings,
  type PlaybackSettings,
  type StrmDefaultsSettings,
  type StrmSettings,
  type ThreadSettings,
  type TransferProviderSettings,
} from '@/api/systemSettings'
import { HttpResponseError, parseHttpError } from '@/http/errors'

const strm: StrmSettings = {
  video_ext_arr: [],
  min_video_size: 0,
  meta_ext_arr: [],
  cron: ' 0 2 * * * ',
  strm_base_url: 'http://qms.local',
  upload_meta: 0,
  download_meta: 1,
  delete_dir: 0,
  strm_preload_enabled: 1,
  multi_playback_enabled: 1,
  local_proxy: 1,
  exclude_name_arr: [],
  exclude_name_regex_arr: [String.raw`  (?i)Sample{1,3},Trailer;\D+  `],
  add_path: 3,
  check_meta_mtime: 0,
}
const threads: ThreadSettings = {
  download_threads: 2,
  upload_threads: 10,
  file_detail_threads: 4,
  openlist_qps: 3,
  openlist_retry: 2,
  openlist_retry_delay: 45,
  file_list_page_size: 1000,
  url_validity_check_enabled: 0,
  url_validity_check_timeout_seconds: 8,
  upload_rapid_wait_enabled: 1,
  upload_rapid_wait_timeout_seconds: 0,
  upload_rapid_wait_interval_seconds: 30,
  upload_rapid_wait_min_size: 100 * 1024 * 1024,
  upload_rapid_wait_force_size: 500 * 1024 * 1024,
  upload_rapid_wait_skip_upload: 1,
}
const logs: LogSettings = { level: 'debug', maxSizeMB: 100, maxBackups: 5, maxAgeDays: 30 }
const logResponse = { ...logs, levels: ['debug', 'info', 'warn', 'error'] }

describe('系统设置 API', () => {
  it('保留地址、客户端超时、完整载荷与正则原文，日志保存返回生效配置', async () => {
    const warnings = ['线程设置已保存，但应用失败，请重新保存']
    const adapter = vi.fn(async (config) => ({
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: {
        status: 200,
        warnings,
        message: '',
        data: config.url.endsWith('/log')
          ? logResponse
          : config.method === 'post' || config.url.endsWith('/cron')
            ? null
            : config.url.endsWith('/threads')
              ? threads
              : strm,
      },
    }))
    const http = axios.create({ adapter, timeout: 8765 })

    expect(await fetchStrmSettings(http)).toEqual(strm)
    expect(await fetchThreadSettings(http)).toEqual(threads)
    expect(await fetchLogSettings(http)).toEqual(logResponse)
    await expect(saveStrmSettings(http, strm)).resolves.toEqual({ warnings })
    await expect(saveThreadSettings(http, threads)).resolves.toEqual({ warnings })
    expect(await saveLogSettings(http, logs)).toEqual({ ...logResponse, warnings })
    expect(await fetchCronTimes(http, strm.cron)).toEqual([])

    const configs = adapter.mock.calls.map(([config]) => config)
    expect(configs.map(({ method, url, timeout }) => [method, url, timeout])).toEqual([
      ['get', '/api/setting/strm-config', 8765],
      ['get', '/api/setting/threads', 8765],
      ['get', '/api/setting/log', 8765],
      ['post', '/api/setting/strm-config', 8765],
      ['post', '/api/setting/threads', 8765],
      ['post', '/api/setting/log', 8765],
      ['get', '/api/setting/cron', 8765],
    ])
    expect(configs.slice(3, 6).map((config) => JSON.parse(config.data))).toEqual([
      strm,
      threads,
      logs,
    ])
    expect(configs[3].headers.get('Content-Type')).toBe('application/json')
    expect(configs[6].params).toEqual({ cron: strm.cron })
  })

  it('Cron 字符串及数字列表按接口原样返回', async () => {
    const times = ['2026-09-21 02:00:00', 1790000000]
    const http = axios.create({
      adapter: async (config) => ({
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, message: '', data: times },
      }),
    })
    expect(await fetchCronTimes(http, strm.cron)).toEqual(times)
  })

  it('日志保存必须返回实际配置，空正文不能被元信息变成成功配置', async () => {
    const http = axios.create({
      adapter: async (config) => ({
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data: null, message: '服务端测试反馈' },
      }),
    })
    await expect(saveLogSettings(http, logs)).rejects.toBeInstanceOf(HttpResponseError)
  })

  it('所有操作均拒绝请求失败，保留响应及字段详情', async () => {
    const body = {
      error_code: 'INVALID_REQUEST',
      instance: '/request-errors/abcdefghijklmnopqrstuvwx',
      status: 500,
      message: 'internal secret',
      data: { field_errors: [{ field: 'cron', message: 'internal secret' }] },
    }
    const http = axios.create({
      adapter: async (config) => ({
        config,
        status: 500,
        statusText: 'OK',
        headers: {},
        data: body,
      }),
    })
    for (const request of [
      () => fetchStrmSettings(http),
      () => fetchThreadSettings(http),
      () => fetchLogSettings(http),
      () => fetchCronTimes(http, strm.cron),
      () => saveStrmSettings(http, strm),
      () => saveThreadSettings(http, threads),
      () => saveLogSettings(http, logs),
    ]) {
      await expect(request()).rejects.toMatchObject({
        name: 'HttpResponseError',
        response: { status: 500, data: body },
      })
    }
  })

  it('保存超时不重发写入请求，保留结果未确认的提示', async () => {
    const adapter = vi.fn(async (config) => {
      throw new AxiosError('timeout secret', 'ETIMEDOUT', config)
    })
    const failure = await saveStrmSettings(axios.create({ adapter }), strm).catch(
      (error: unknown) => error,
    )
    expect(adapter).toHaveBeenCalledTimes(1)
    expect(parseHttpError(failure)).toMatchObject({
      kind: 'timeout',
      message: '请求超时，操作结果尚未确认。请先检查操作是否已生效，避免重复提交',
      diagnostics: { method: 'POST', path: '/api/setting/strm-config' },
    })
  })

  it('正则错误按顶层字段定位，动态内部说明不作为公开原因', () => {
    const parse = (field: string, message: string, status = 400, errorCode = 'INVALID_REQUEST') =>
      parseHttpError(
        new HttpResponseError({
          status,
          data: {
            status,
            data: null,
            message: '参数无效',
            error_code: errorCode,
            instance: '/request-errors/abcdefghijklmnopqrstuvwx',
            field_errors: [{ field, message }],
          },
        }),
      )
    expect(
      strmRegexValidationIssue(parse('exclude_name_regex_arr[2]', '正则表达式无效：secret')),
    ).toEqual({ position: 3, reason: 'invalid' })
    expect(
      strmRegexValidationIssue(parse('exclude_name_regex_arr[0]', '正则表达式不能为空')),
    ).toEqual({ position: 1, reason: 'empty' })
    for (const error of [
      parse('exclude_name_regex_arr[2]', '正则表达式无效', 403, 'REQUEST_ORIGIN_INVALID'),
      parse('exclude_name_regex_arr[2]', '正则表达式无效', 500),
      parse('exclude_name_regex_arr[-1]', '正则表达式无效'),
      parse('exclude_name_regex_arr[9999999999999999]', '正则表达式无效'),
      parse('other', '正则表达式无效'),
    ])
      expect(strmRegexValidationIssue(error)).toBeUndefined()
  })

  it('按域拆分的新设置接口（STRM 默认、播放、传输、访问安全、高级）保留路径和契约', async () => {
    const strmDefaults: StrmDefaultsSettings = {
      video_ext_arr: ['.mkv', '.mp4'],
      min_video_size: 50,
      meta_ext_arr: ['.nfo'],
      cron: '0 2 * * *',
      strm_base_url: 'http://qms.local',
      upload_meta: 1,
      download_meta: 1,
      delete_dir: 0,
      local_proxy: 1,
      exclude_name_arr: ['sample'],
      exclude_name_regex_arr: [],
      add_path: 2,
      check_meta_mtime: 1,
    }
    const playback: PlaybackSettings = {
      local_proxy: 1,
      multi_playback_enabled: 1,
      strm_preload_enabled: 0,
      url_validity_check_enabled: 1,
      url_validity_check_timeout_seconds: 5,
    }
    const providers: TransferProviderSettings = {
      download_threads: 3,
      upload_threads: 4,
      file_detail_threads: 5,
      openlist_qps: 4,
      openlist_retry: 2,
      openlist_retry_delay: 60,
      baidupan_api_qps: 3,
      file_list_page_size: 1000,
      upload_rapid_wait_enabled: 1,
      upload_rapid_wait_timeout_seconds: 600,
      upload_rapid_wait_interval_seconds: 30,
      upload_rapid_wait_min_size: 104857600,
      upload_rapid_wait_force_size: 524288000,
      upload_rapid_wait_skip_upload: 0,
    }
    const accessSecurity: AccessSecuritySettings = {
      trusted_origins: ['https://qms.example.com'],
      trusted_proxies: ['127.0.0.1/32'],
      default_trusted_proxies: ['127.0.0.1/32', '::1/128'],
    }
    const advanced: AdvancedSettings = {
      cache_size_bytes: 20 * 1024 * 1024,
      cache_size_mb: 20,
      min_cache_size_bytes: 8 * 1024 * 1024,
      max_cache_size_bytes: 512 * 1024 * 1024,
      default_cache_size_bytes: 20 * 1024 * 1024,
      auth_server: 'https://auth.example.com',
      new_auth_server: 'https://new-auth.example.com',
      baidupan_app_id: 'test-app-id',
      log_level: 'info',
    }

    const responseByPath: Record<string, unknown> = {
      '/api/setting/strm-defaults': strmDefaults,
      '/api/setting/playback': playback,
      '/api/setting/transfer-providers': providers,
      '/api/setting/access-security': accessSecurity,
      '/api/setting/advanced': advanced,
    }

    const adapter = vi.fn(async (config) => ({
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: {
        status: 200,
        message: '已保存',
        warnings: [],
        data: responseByPath[config.url],
      },
    }))
    const http = axios.create({ adapter })

    expect(await fetchStrmDefaults(http)).toEqual(strmDefaults)
    expect(await saveStrmDefaults(http, strmDefaults)).toMatchObject({ data: strmDefaults })
    expect(await fetchPlaybackSettings(http)).toEqual(playback)
    expect(await savePlaybackSettings(http, playback)).toMatchObject({ data: playback })
    expect(await fetchTransferProviderSettings(http)).toEqual(providers)
    expect(await saveTransferProviderSettings(http, providers)).toMatchObject({ data: providers })
    expect(await fetchAccessSecuritySettings(http)).toEqual(accessSecurity)
    expect(
      await saveAccessSecuritySettings(http, {
        trusted_origins: accessSecurity.trusted_origins,
        trusted_proxies: accessSecurity.trusted_proxies,
      }),
    ).toMatchObject({ data: accessSecurity })
    expect(await fetchAdvancedSettings(http)).toEqual(advanced)
    expect(
      await saveAdvancedSettings(http, { cache_size_mb: 20, baidupan_app_id: 'test-app-id' }),
    ).toMatchObject({ data: advanced })

    expect(adapter.mock.calls.map(([config]) => [config.method, config.url])).toEqual([
      ['get', '/api/setting/strm-defaults'],
      ['post', '/api/setting/strm-defaults'],
      ['get', '/api/setting/playback'],
      ['post', '/api/setting/playback'],
      ['get', '/api/setting/transfer-providers'],
      ['post', '/api/setting/transfer-providers'],
      ['get', '/api/setting/access-security'],
      ['post', '/api/setting/access-security'],
      ['get', '/api/setting/advanced'],
      ['post', '/api/setting/advanced'],
    ])
  })
})
