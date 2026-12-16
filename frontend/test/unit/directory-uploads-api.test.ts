import axios, { type InternalAxiosRequestConfig } from 'axios'
import { describe, expect, it, vi } from 'vitest'
import {
  bindDirectoryUpload,
  createDirectoryUpload,
  deleteDirectoryUpload,
  getDirectoryUpload,
  listDirectoryUploads,
  scanDirectoryUpload,
  setDirectoryUploadEnabled,
  unbindDirectoryUpload,
  updateDirectoryUpload,
  type SaveDirectoryUploadPayload,
} from '@/api/directoryUploads'
import { HttpResponseError } from '@/http/errors'
import type { DirectoryUploadRule } from '@/types/directoryUpload'

const sampleRule: DirectoryUploadRule = {
  id: 11,
  sync_path_id: 5,
  account_id: 2,
  name: '电影下载目录',
  source_type: '115',
  enabled: true,
  monitor_path: '/downloads/movies',
  remote_root_path: '/网盘/电影',
  remote_root_id: 'cid-123',
  recursive: true,
  upload_metadata: true,
  watch_mode: 'auto',
  startup_scan_enabled: true,
  processed_cache_ttl_seconds: 86400,
  delete_source_after_success: false,
  ignore_patterns: ['*.tmp'],
  overwrite_mode: 'skip_same',
  strm_enabled: true,
  local_strm_path: '/strm/movies',
  custom_strm_config: false,
  strm_base_url: '',
  strm_url_path_mode: -1,
  video_exts_json: '[]',
  meta_exts_json: '[]',
  exclude_names_json: '[]',
  exclude_name_regexes_json: '[]',
  min_video_size_bytes: null,
  refresh_media_servers: true,
  runtime_status: {
    rule_id: 11,
    configured_mode: 'auto',
    actual_mode: 'fsnotify',
    fallback_reason: '',
    last_scan_at: 1730000000000,
    last_scan_duration_ms: 120,
    last_scan_candidates: 5,
    last_scan_skipped: 1,
    last_error: '',
    pending_count: 1,
  },
  created_at: 1730000000000,
  updated_at: 1730000100000,
}

const samplePayload: SaveDirectoryUploadPayload = {
  sync_path_id: 5,
  account_id: 2,
  name: '电影下载目录',
  source_type: '115',
  enabled: true,
  monitor_path: '/downloads/movies',
  remote_root_path: '/网盘/电影',
  remote_root_id: 'cid-123',
  recursive: true,
  upload_metadata: true,
  watch_mode: 'auto',
  startup_scan_enabled: true,
  processed_cache_ttl_seconds: 86400,
  delete_source_after_success: false,
  ignore_patterns: ['*.tmp'],
  overwrite_mode: 'skip_same',
  strm_enabled: true,
  local_strm_path: '/strm/movies',
  refresh_media_servers: true,
}

describe('目录监控与自动上传 API (/api/directory-uploads)', () => {
  it('覆盖全部 9 个端点的路径、方法、参数与返回契约', async () => {
    const adapter = vi.fn(async (config: InternalAxiosRequestConfig) => {
      let data: unknown = sampleRule
      if (config.method === 'get' && config.url === '/api/directory-uploads') {
        data = { items: [sampleRule], total: 1 }
      } else if (config.method === 'delete') {
        data = { id: 11 }
      } else if (config.url?.endsWith('/scan')) {
        data = { rule_id: 11, accepted: 4 }
      } else if (config.url?.endsWith('/unbind')) {
        data = { ...sampleRule, sync_path_id: null }
      } else if (config.url?.endsWith('/enabled')) {
        data = { ...sampleRule, enabled: false }
      }
      return {
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, message: '成功', warnings: [], data },
      }
    })
    const http = axios.create({ adapter, timeout: 15000 })

    expect(
      await listDirectoryUploads(http, {
        source_type: '115',
        enabled: true,
        unbound: false,
      }),
    ).toEqual({ items: [sampleRule], total: 1 })
    expect(await getDirectoryUpload(http, 11)).toEqual(sampleRule)
    expect(await createDirectoryUpload(http, samplePayload)).toMatchObject({
      data: sampleRule,
      warnings: [],
    })
    expect(await updateDirectoryUpload(http, 11, samplePayload)).toMatchObject({
      data: sampleRule,
      warnings: [],
    })
    expect(await setDirectoryUploadEnabled(http, 11, false)).toMatchObject({
      data: { ...sampleRule, enabled: false },
      warnings: [],
    })
    expect(await bindDirectoryUpload(http, 11, 9)).toMatchObject({
      data: sampleRule,
      warnings: [],
    })
    expect(await unbindDirectoryUpload(http, 11)).toMatchObject({
      data: { ...sampleRule, sync_path_id: null },
      warnings: [],
    })
    expect(await scanDirectoryUpload(http, 11)).toMatchObject({
      data: { rule_id: 11, accepted: 4 },
      warnings: [],
    })
    expect(await deleteDirectoryUpload(http, 11)).toMatchObject({
      data: { id: 11 },
      warnings: [],
    })

    const calls = adapter.mock.calls.map(([config]) => config)
    expect(calls.map(({ method, url }) => [method, url])).toEqual([
      ['get', '/api/directory-uploads'],
      ['get', '/api/directory-uploads/11'],
      ['post', '/api/directory-uploads'],
      ['put', '/api/directory-uploads/11'],
      ['post', '/api/directory-uploads/11/enabled'],
      ['post', '/api/directory-uploads/11/bind'],
      ['post', '/api/directory-uploads/11/unbind'],
      ['post', '/api/directory-uploads/11/scan'],
      ['delete', '/api/directory-uploads/11'],
    ])
    expect(calls[0]!.params).toEqual({ source_type: '115', enabled: true, unbound: false })
    expect(JSON.parse(calls[2]!.data)).toEqual(samplePayload)
    expect(JSON.parse(calls[3]!.data)).toEqual(samplePayload)
    expect(JSON.parse(calls[4]!.data)).toEqual({ enabled: false })
    expect(JSON.parse(calls[5]!.data)).toEqual({ sync_path_id: 9 })
    expect(calls[7]!.timeout).toBe(600000)
    expect(calls[7]!.data).toBeUndefined()
  })

  it('列表 items 为 null 时规范为空数组，异常数据结构被拒绝', async () => {
    const emptyHttp = axios.create({
      adapter: async (config) => ({
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data: { items: null, total: 0 } },
      }),
    })
    await expect(listDirectoryUploads(emptyHttp)).resolves.toEqual({ items: [], total: 0 })

    const invalidHttp = axios.create({
      adapter: async (config) => ({
        config,
        status: 200,
        statusText: 'OK',
        headers: {},
        data: { status: 200, data: null },
      }),
    })
    await expect(listDirectoryUploads(invalidHttp)).rejects.toBeInstanceOf(HttpResponseError)
    await expect(getDirectoryUpload(invalidHttp, 11)).rejects.toBeInstanceOf(HttpResponseError)
    await expect(scanDirectoryUpload(invalidHttp, 11)).rejects.toBeInstanceOf(HttpResponseError)
  })
})
