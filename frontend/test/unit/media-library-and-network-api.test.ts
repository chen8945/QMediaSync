import axios, { AxiosError, CanceledError, type AxiosInstance } from 'axios'
import { describe, expect, it, vi } from 'vitest'
import {
  mediaLibraryPublicMessages,
  extractMediaLibraryMediaInfo,
  fetchMediaLibraryConfig,
  fetchMediaLibraryLibraries,
  fetchMediaLibrarySyncStatus,
  saveMediaLibraryConfig,
  startMediaLibrarySync,
  type MediaLibraryConfig,
} from '@/api/mediaLibrary'
import {
  fetchNetworkSettings,
  proxySettingsPublicMessages,
  saveNetworkSettings,
  testNetworkSettings,
  type NetworkSettings,
} from '@/api/proxySettings'
import { HttpResponseError, markAuthInvalidationHandled, parseHttpError } from '@/http/errors'

const emby: MediaLibraryConfig = {
  enabled: true,
  enable_media_notification: 0,
  server_url: 'http://emby:8096',
  api_key: 'private-key',
  sync_enabled: 1,
  sync_cron: '0 * * * *',
  enable_refresh_library: 1,
  enable_extract_media_info: 1,
  enable_delete_netdisk: 0,
  enable_auth: 1,
  sync_all_libraries: 0,
  selected_libraries: '["movies"]',
  enable_daily_first_full_sync: 0,
  enable_playback_overview: 1,
  enable_playback_progress: 0,
  path_mappings: [],
}
const embyDTO = { ...emby, emby_url: emby.server_url, emby_api_key: emby.api_key }
delete (embyDTO as Partial<typeof embyDTO>).server_url
delete (embyDTO as Partial<typeof embyDTO>).api_key
const operations: [string, (http: AxiosInstance) => Promise<unknown>][] = [
  ['Emby config', (http) => fetchMediaLibraryConfig(http, 'emby')],
  ['save Emby', (http) => saveMediaLibraryConfig(http, 'emby', emby)],
  ['libraries', (http) => fetchMediaLibraryLibraries(http, 'emby')],
  ['extract', (http) => extractMediaLibraryMediaInfo(http, 'emby')],
  ['sync start', (http) => startMediaLibrarySync(http, 'emby')],
  ['sync status', (http) => fetchMediaLibrarySyncStatus(http, 'emby')],
]

const expectServerFailureSafeDiagnostics = async (
  operation: (http: AxiosInstance) => Promise<unknown>,
  message: string,
  secret: string,
  expectedPublicMessage?: string,
) => {
  const body = {
    error_code: 'INVALID_REQUEST',
    instance: '/request-errors/abcdefghijklmnopqrstuvwx',
    status: 500,
    message,
    data: { warning: secret },
  }
  const http = axios.create({
    adapter: async (config) => ({
      config,
      data: body,
      status: 500,
      statusText: 'OK',
      headers: {},
    }),
  })
  const failure = await operation(http).catch((error: unknown) => error)
  expect(failure).toBeInstanceOf(HttpResponseError)
  expect(failure).toMatchObject({ response: { data: body } })
  const parsed = parseHttpError(failure, {
    publicMessages: { ...mediaLibraryPublicMessages, ...proxySettingsPublicMessages },
  })
  if (expectedPublicMessage !== undefined) {
    expect(parsed.message).toBe(expectedPublicMessage)
  }
  expect(parsed.diagnostics).toMatchObject({
    status: 500,
    errorCode: 'INVALID_REQUEST',
    instance: body.instance,
  })
  expect(parsed.diagnostics.path).toMatch(/^\/api\//)
  expect(JSON.stringify(parsed.diagnostics)).not.toContain('private')
}

describe('媒体库与网络配置 API', () => {
  it.each(['emby', 'jellyfin'] as const)('%s 媒体库列表保留顶层清理警告', async (serverType) => {
    const libraries = [{ library_id: 'movies', name: '电影' }]
    const warnings = ['媒体库列表已更新，部分清理尚未完成']
    const http = axios.create({
      adapter: async (config) => ({
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data: libraries, warnings },
      }),
    })
    await expect(fetchMediaLibraryLibraries(http, serverType)).resolves.toEqual({
      libraries,
      warnings,
    })
  })

  it('媒体保存返回应用警告', async () => {
    const warnings = ['代理尚未应用，请重新保存']
    const http = axios.create({
      adapter: async (config) => ({
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, warnings, data: { restart_required: false } },
      }),
    })
    await expect(saveMediaLibraryConfig(http, 'emby', emby)).resolves.toEqual({ warnings })
  })

  it.each([null, '应用失败', [123]])('媒体保存拒绝损坏的应用结果 %j', async (warnings) => {
    const http = axios.create({
      adapter: async (config) => ({
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, warnings, data: null },
      }),
    })
    await expect(saveMediaLibraryConfig(http, 'emby', emby)).rejects.toBeInstanceOf(
      HttpResponseError,
    )
  })

  it('保留路径、方法、全部字段、JSON 头与客户端超时', async () => {
    const adapter = vi.fn(async (config) => ({
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: {
        status: 200,
        data: config.url.endsWith('/emby-config')
          ? config.method === 'post'
            ? { warnings: [], restart_required: false }
            : { exists: true, config: embyDTO }
          : [],
      },
    }))
    const http = axios.create({ adapter, timeout: 42_000 })
    for (const [, operation] of operations) await operation(http)
    const configs = adapter.mock.calls.map(([config]) => config)
    expect(configs.map(({ method, url }) => [method, url])).toEqual([
      ['get', '/api/setting/emby-config'],
      ['post', '/api/setting/emby-config'],
      ['get', '/api/emby/libraries'],
      ['post', '/api/setting/emby/parse'],
      ['post', '/api/emby/sync/start'],
      ['get', '/api/emby/sync/status'],
    ])
    expect(JSON.parse(configs[1].data)).toEqual(embyDTO)
    expect(configs[3].data).toBeUndefined()
    expect(configs[4].data).toBeUndefined()
    expect(configs[1].headers.get('Content-Type')).toBe('application/json')
    expect(configs.every((config) => config.timeout === 42_000)).toBe(true)
  })

  it.each(operations)('%s 拒绝业务失败并保留安全诊断', async (_name, operation) => {
    await expectServerFailureSafeDiagnostics(operation, '第三方服务暂不可用', 'private-key')
  })

  it('合法空结果和未配置状态正常返回', async () => {
    const warnings = ['媒体库已保存，但同步任务刷新失败，请重新保存']
    const adapter = vi.fn(async (config) => ({
      config,
      data: {
        status: 200,
        warnings,
        data:
          config.url.endsWith('/emby-config') || config.url.endsWith('/sync/status')
            ? { exists: false }
            : null,
      },
      status: 200,
      statusText: 'OK',
      headers: {},
    }))
    const http = axios.create({ adapter })
    await expect(fetchMediaLibraryConfig(http, 'emby')).resolves.toEqual({ exists: false })
    await expect(fetchMediaLibrarySyncStatus(http, 'emby')).resolves.toEqual({ exists: false })
    await expect(fetchMediaLibraryLibraries(http, 'emby')).resolves.toEqual({
      libraries: [],
      warnings,
    })
    await expect(extractMediaLibraryMediaInfo(http, 'emby')).resolves.toEqual({ warnings })
  })

  it.each([null, {}, { exists: true }, { exists: true, config: null }])(
    'Emby 回读缺失配置时不能按未配置处理 %j',
    async (data) => {
      const http = axios.create({
        adapter: async (config) => ({
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data },
        }),
      })
      await expect(fetchMediaLibraryConfig(http, 'emby')).rejects.toBeInstanceOf(HttpResponseError)
    },
  )

  it.each([
    { mappings: undefined },
    { mappings: [] },
    { mappings: [{ emby_root: '/emby', local_root: '/mounted' }] },
    { mappings: [{ emby_root: '/emby', local_root: '/mounted', sync_path_id: 9 }] },
  ])('Emby 映射回读兼容旧字段缺省并保留明确的映射 %j', async ({ mappings }) => {
    const data = { exists: true, config: { path_mappings: mappings } }
    const http = axios.create({
      adapter: async (config) => ({
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data },
      }),
    })
    await expect(fetchMediaLibraryConfig(http, 'emby')).resolves.toEqual({
      ...data,
      config: { ...data.config, server_url: undefined, api_key: undefined },
    })
  })

  it.each([
    { mappings: null },
    { mappings: '[]' },
    { mappings: {} },
    { mappings: [null] },
    { mappings: [{ emby_root: '/emby', local_root: null }] },
    { mappings: [{ emby_root: '/emby', local_root: '/mounted', sync_path_id: '9' }] },
    { mappings: [{ emby_root: '/emby', local_root: '/mounted', sync_path_id: -1 }] },
    { mappings: [{ emby_root: '/emby', local_root: '/mounted', sync_path_id: 1.5 }] },
    {
      mappings: [
        { emby_root: '/emby', local_root: '/mounted', sync_path_id: Number.MAX_SAFE_INTEGER + 1 },
      ],
    },
  ])('Emby 映射回读损坏时不能作为空配置保存 %j', async ({ mappings }) => {
    const http = axios.create({
      adapter: async (config) => ({
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data: { exists: true, config: { path_mappings: mappings } } },
      }),
    })
    await expect(fetchMediaLibraryConfig(http, 'emby')).rejects.toBeInstanceOf(HttpResponseError)
  })

  it('取消、已处理 401 和写入超时保留原错误且不重试', async () => {
    const handled = new AxiosError('private-key', 'ERR_BAD_REQUEST')
    markAuthInvalidationHandled(handled)
    for (const error of [
      new CanceledError(),
      handled,
      new AxiosError('private-password', 'ETIMEDOUT'),
    ]) {
      const adapter = vi.fn().mockRejectedValue(error)
      const http = axios.create({ adapter })
      await expect(
        saveNetworkSettings(http, {
          outbound_proxy_url: 'http://user:private-password@proxy:8080',
          preserve_proxy_credentials: false,
        }),
      ).rejects.toBe(error)
      expect(adapter).toHaveBeenCalledTimes(1)
      if (error.code !== 'ETIMEDOUT') expect(parseHttpError(error).shouldNotify).toBe(false)
    }
  })

  it('来源错误优先于第三方连接说明', () => {
    const message = '已有 Emby 条目同步任务正在运行，请稍后再试'
    const failure = {
      response: {
        status: 500,
        data: {
          data: null,
          error_code: 'INVALID_REQUEST',
          instance: '/request-errors/abcdefghijklmnopqrstuvwx',
          status: 500,
          message,
        },
      },
    }
    expect(parseHttpError(failure, { publicMessages: mediaLibraryPublicMessages }).message).toBe(
      message,
    )
    const origin = {
      response: {
        status: 403,
        data: {
          data: null,
          instance: '/request-errors/abcdefghijklmnopqrstuvwx',
          status: 403,
          message: '出站代理连接测试失败',
          error_code: 'REQUEST_ORIGIN_INVALID',
        },
      },
    }
    expect(
      parseHttpError(origin, { publicMessages: proxySettingsPublicMessages }).message,
    ).toContain('访问地址校验失败')
  })

  it('Emby 302 代理选项与自定义资源随 emby-config 完整读写与校验', async () => {
    const proxyOptions = {
      insecure_skip_verify: true,
      images_original: false,
      images_quality: 85,
      download_strategy: 'direct' as const,
      proxy_error_strategy: 'origin' as const,
      resort_random_items: true,
      cache_enable: true,
      cache_expired: '30m',
      local_media_root: '/media',
    }
    const customAssets = [
      {
        name: 'custom-theme',
        kind: 'inline' as const,
        content: 'body { color: inherit; }',
        enabled: true,
        asset_type: 'css' as const,
      },
    ]
    const adapter = vi.fn(async (config) => ({
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: {
        status: 200,
        data:
          config.method === 'get'
            ? {
                exists: true,
                config: {
                  ...embyDTO,
                  proxy_options: proxyOptions,
                  custom_assets: customAssets,
                },
              }
            : { restart_required: false },
      },
    }))
    const http = axios.create({ adapter })
    const fetched = await fetchMediaLibraryConfig(http, 'emby')
    expect(fetched.config?.proxy_options).toEqual(proxyOptions)
    expect(fetched.config?.custom_assets).toEqual(customAssets)

    await saveMediaLibraryConfig(http, 'emby', {
      ...emby,
      proxy_options: proxyOptions,
      custom_assets: customAssets,
    })
    const savedBody = JSON.parse(adapter.mock.calls[1]![0].data)
    expect(savedBody.proxy_options).toEqual(proxyOptions)
    expect(savedBody.custom_assets).toEqual(customAssets)

    const badHttp = axios.create({
      adapter: async (config) => ({
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: {
          status: 200,
          data: { exists: true, config: { custom_assets: [{ name: 'bad', kind: 'invalid' }] } },
        },
      }),
    })
    await expect(fetchMediaLibraryConfig(badHttp, 'emby')).rejects.toBeInstanceOf(HttpResponseError)
  })

  it('网络与更新加速 API (/setting/network 与 /setting/network/test) 保留契约', async () => {
    const network: NetworkSettings = {
      outbound_proxy_url: 'http://proxy:8080',
      http_proxy: 'http://proxy:8080',
      credentials_masked: true,
      github_mirror_url: 'https://mirror.example.com',
      builtin_github_mirror_url: 'https://gh-proxy.org',
      active_github_channel: {
        mode: 'custom_mirror',
        label: '自定义加速镜像',
        mirror_url: 'https://mirror.example.com',
        proxy_configured: true,
      },
    }
    const testResult = {
      proxy: { success: true, proxy_url: 'http://proxy:8080' },
      github_mirror: { success: true, mirror_url: 'https://mirror.example.com', latency_ms: 42 },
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
        data: config.url.endsWith('/test') ? testResult : network,
      },
    }))
    const http = axios.create({ adapter })

    await expect(fetchNetworkSettings(http)).resolves.toEqual(network)
    await expect(
      saveNetworkSettings(http, {
        outbound_proxy_url: network.outbound_proxy_url,
        preserve_proxy_credentials: true,
        github_mirror_url: network.github_mirror_url,
      }),
    ).resolves.toMatchObject({ data: network })
    await expect(
      testNetworkSettings(http, { target: 'all', github_mirror_url: network.github_mirror_url }),
    ).resolves.toMatchObject({ data: testResult })

    expect(adapter.mock.calls.map(([config]) => [config.method, config.url])).toEqual([
      ['get', '/api/setting/network'],
      ['post', '/api/setting/network'],
      ['post', '/api/setting/network/test'],
    ])
  })

  it.each([null, {}, { outbound_proxy_url: null }])(
    '网络配置读写拒绝畸形 200 响应数据 %j',
    async (data) => {
      const http = axios.create({
        adapter: async (config) => ({
          config,
          status: 200,
          statusText: 'OK',
          headers: {},
          data: { status: 200, data },
        }),
      })
      await expect(fetchNetworkSettings(http)).rejects.toBeInstanceOf(HttpResponseError)
      await expect(
        saveNetworkSettings(http, {
          outbound_proxy_url: 'http://proxy:8080',
          preserve_proxy_credentials: false,
        }),
      ).rejects.toBeInstanceOf(HttpResponseError)
    },
  )

  it.each<[string, (http: AxiosInstance) => Promise<unknown>]>([
    ['fetchNetworkSettings', fetchNetworkSettings],
    [
      'saveNetworkSettings',
      (http) =>
        saveNetworkSettings(http, {
          outbound_proxy_url: 'http://user:private-password@proxy:8080',
          preserve_proxy_credentials: false,
          github_mirror_url: 'https://mirror.example.com',
        }),
    ],
    [
      'testNetworkSettings',
      (http) =>
        testNetworkSettings(http, {
          target: 'all',
          outbound_proxy_url: 'http://user:private-password@proxy:8080',
          github_mirror_url: 'https://mirror.example.com',
        }),
    ],
  ])('%s 拒绝 500 业务失败并保留安全诊断', async (_name, operation) => {
    await expectServerFailureSafeDiagnostics(
      operation,
      '出站代理连接测试失败',
      'private-password',
      '出站代理连接测试失败，请检查代理配置和服务状态',
    )
  })
})
