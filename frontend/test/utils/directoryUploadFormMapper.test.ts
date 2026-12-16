import { describe, expect, it } from 'vitest'
import type { SyncPath } from '@/api/syncPaths'
import type { DirectoryUploadRule } from '@/types/directoryUpload'
import {
  buildDirectoryUploadSavePayload,
  createDefaultDirectoryUploadFormState,
  directoryUploadRuleToFormState,
  isDirectoryUploadRemotePathWithin,
  normalizeDirectoryUploadFormForDirty,
  normalizeDirectoryUploadRemotePath,
  parseDirectoryUploadJsonStringArray,
  resolveSyncPathBindingPatch,
} from '@/utils/directoryUploadFormMapper'

const makeSyncPath = (overrides: Partial<SyncPath> = {}): SyncPath => ({
  id: 10,
  source_type: 'openlist',
  account_id: 7,
  account_name: 'OpenList A',
  base_cid: '/alist/media ',
  local_path: '/strm/openlist',
  remote_path: '/alist/media ',
  enable_cron: false,
  custom_config: false,
  local_proxy: 0,
  strm_base_url: '',
  cron: '',
  min_video_size_bytes: -1,
  video_ext_arr: [],
  meta_ext_arr: [],
  exclude_name_arr: [],
  exclude_name_regex_arr: [],
  upload_meta: -1,
  download_meta: -1,
  delete_dir: -1,
  add_path: -1,
  check_meta_mtime: -1,
  created_at: 0,
  updated_at: 0,
  last_sync_at: 0,
  directory_upload_enabled: true,
  is_running: 0,
  ...overrides,
})

const makeRule = (overrides: Partial<DirectoryUploadRule> = {}): DirectoryUploadRule => ({
  id: 42,
  sync_path_id: null,
  account_id: 7,
  name: '  测试规则  ',
  source_type: 'openlist',
  enabled: true,
  monitor_path: ' /incoming/movies ',
  remote_root_path: '/alist/media /Show ',
  remote_root_id: ' cid-root ',
  recursive: true,
  watch_mode: 'polling',
  upload_metadata: true,
  startup_scan_enabled: false,
  processed_cache_ttl_seconds: 900,
  delete_source_after_success: true,
  ignore_patterns: ['*.tmp', '@recycle'],
  overwrite_mode: 'replace_conflict',
  strm_enabled: true,
  local_strm_path: ' /strm/independent ',
  custom_strm_config: true,
  strm_base_url: ' https://play.example.com ',
  strm_url_path_mode: 2,
  video_exts_json: ' [".mkv", ".mp4"] ',
  meta_exts_json: '[".nfo"]',
  exclude_names_json: '["sample"]',
  exclude_name_regexes_json: '["^tmp_"]',
  min_video_size_bytes: 1_500_000,
  refresh_media_servers: false,
  ...overrides,
})

describe('directoryUploadFormMapper', () => {
  it('往返保留远端目录首尾空格、无损精确字节基线与所有自定义字段', () => {
    const rule = makeRule()
    const backfill = directoryUploadRuleToFormState(rule)

    expect(backfill.bindingMode).toBe('unbound')
    expect(backfill.form.remote_root_path).toBe('/alist/media /Show ')
    expect(backfill.form.video_exts).toEqual(['.mkv', '.mp4'])
    expect(backfill.form.meta_exts).toEqual(['.nfo'])
    expect(backfill.form.exclude_names).toEqual(['sample'])
    expect(backfill.form.exclude_name_regexes).toEqual(['^tmp_'])
    expect(backfill.minVideoSizeBaseline.rawBytes).toBe(1_500_000)
    expect(backfill.minVideoSizeBaseline.edited).toBe(false)

    // 未修改 min_video_size_mib 时必须原样回传精确字节 1_500_000
    const payload = buildDirectoryUploadSavePayload(backfill.form, {
      bindingMode: backfill.bindingMode,
      minVideoSizeBaseline: backfill.minVideoSizeBaseline,
    })

    expect(payload).toEqual({
      sync_path_id: null,
      account_id: 7,
      name: '测试规则',
      source_type: 'openlist',
      enabled: true,
      monitor_path: '/incoming/movies',
      remote_root_path: '/alist/media /Show ',
      remote_root_id: 'cid-root',
      recursive: true,
      upload_metadata: true,
      watch_mode: 'polling',
      startup_scan_enabled: false,
      processed_cache_ttl_seconds: 900,
      delete_source_after_success: true,
      ignore_patterns: ['*.tmp', '@recycle'],
      overwrite_mode: 'replace_conflict',
      strm_enabled: true,
      local_strm_path: '/strm/independent',
      custom_strm_config: true,
      strm_base_url: 'https://play.example.com',
      strm_url_path_mode: 2,
      video_exts: ['.mkv', '.mp4'],
      meta_exts: ['.nfo'],
      exclude_names: ['sample'],
      exclude_name_regexes: ['^tmp_'],
      min_video_size_bytes: 1_500_000,
      refresh_media_servers: false,
    })
  })

  it('正确区分继承值 null ↔ -1 与用户主动编辑后的 MiB 换算', () => {
    const inheritBackfill = directoryUploadRuleToFormState(makeRule({ min_video_size_bytes: null }))
    expect(inheritBackfill.form.min_video_size_mib).toBe(-1)

    const inheritPayload = buildDirectoryUploadSavePayload(inheritBackfill.form, {
      bindingMode: 'unbound',
      minVideoSizeBaseline: inheritBackfill.minVideoSizeBaseline,
    })
    expect(inheritPayload.min_video_size_bytes).toBeNull()

    inheritBackfill.minVideoSizeBaseline.edited = true
    inheritBackfill.form.min_video_size_mib = 2
    const editedPayload = buildDirectoryUploadSavePayload(inheritBackfill.form, {
      bindingMode: 'unbound',
      minVideoSizeBaseline: inheritBackfill.minVideoSizeBaseline,
    })
    expect(editedPayload.min_video_size_bytes).toBe(2 * 1024 * 1024)
  })

  it('绑定与独立模式按 strm_enabled/custom_strm_config 精确裁剪 STRM 字段', () => {
    const syncPath = makeSyncPath({
      id: 10,
      account_id: 99,
      source_type: '115',
      local_path: '/strm/115',
    })
    const boundBackfill = directoryUploadRuleToFormState(
      makeRule({
        sync_path_id: 10,
        custom_strm_config: false,
        strm_enabled: true,
        strm_base_url: 'https://should-be-cleared.example',
        strm_url_path_mode: 3,
      }),
    )

    const boundInherited = buildDirectoryUploadSavePayload(boundBackfill.form, {
      bindingMode: 'bound',
      selectedSyncPath: syncPath,
      minVideoSizeBaseline: boundBackfill.minVideoSizeBaseline,
    })
    expect(boundInherited.sync_path_id).toBe(10)
    expect(boundInherited.account_id).toBe(99)
    expect(boundInherited.source_type).toBe('115')
    expect(boundInherited.local_strm_path).toBe('/strm/115')
    expect(boundInherited.custom_strm_config).toBe(false)
    expect(boundInherited.strm_base_url).toBe('')
    expect(boundInherited.strm_url_path_mode).toBe(-1)
    expect(boundInherited.video_exts).toEqual([])
    expect(boundInherited.meta_exts).toEqual([])

    // 绑定模式开启 custom_strm_config 时保留自定义 STRM URL 与过滤数组
    boundBackfill.form.custom_strm_config = true
    const boundCustom = buildDirectoryUploadSavePayload(boundBackfill.form, {
      bindingMode: 'bound',
      selectedSyncPath: syncPath,
      minVideoSizeBaseline: boundBackfill.minVideoSizeBaseline,
    })
    expect(boundCustom.custom_strm_config).toBe(true)
    expect(boundCustom.strm_base_url).toBe('https://should-be-cleared.example')
    expect(boundCustom.strm_url_path_mode).toBe(3)
    expect(boundCustom.video_exts).toEqual(['.mkv', '.mp4'])
    boundBackfill.form.custom_strm_config = false

    // 独立模式开启 STRM 且未开启 custom_strm_config 时保留 strm_base_url / strm_url_path_mode，但清空过滤数组
    const unboundBase = buildDirectoryUploadSavePayload(boundBackfill.form, {
      bindingMode: 'unbound',
      minVideoSizeBaseline: boundBackfill.minVideoSizeBaseline,
    })
    expect(unboundBase.sync_path_id).toBeNull()
    expect(unboundBase.strm_base_url).toBe('https://should-be-cleared.example')
    expect(unboundBase.strm_url_path_mode).toBe(3)
    expect(unboundBase.video_exts).toEqual([])

    // 纯上传模式（strm_enabled=false）一律清空 STRM URL 与自定义过滤字段
    boundBackfill.form.strm_enabled = false
    boundBackfill.form.custom_strm_config = true
    const pureUpload = buildDirectoryUploadSavePayload(boundBackfill.form, {
      bindingMode: 'unbound',
      minVideoSizeBaseline: boundBackfill.minVideoSizeBaseline,
    })
    expect(pureUpload.custom_strm_config).toBe(false)
    expect(pureUpload.strm_base_url).toBe('')
    expect(pureUpload.strm_url_path_mode).toBe(-1)
    expect(pureUpload.video_exts).toEqual([])
  })

  it('带尾部空格的远端目录归属判定、绑定补丁与脏检查不裁剪首尾空格', () => {
    expect(normalizeDirectoryUploadRemotePath('alist\\media /')).toBe('/alist/media ')
    expect(isDirectoryUploadRemotePathWithin('/alist/media /sub', '/alist/media ')).toBe(true)
    expect(isDirectoryUploadRemotePathWithin('/alist/media/sub', '/alist/media ')).toBe(false)
    expect(isDirectoryUploadRemotePathWithin('/any/sub', '/')).toBe(true)
    expect(isDirectoryUploadRemotePathWithin('', '/')).toBe(false)
    expect(parseDirectoryUploadJsonStringArray('invalid-json')).toEqual([])
    expect(parseDirectoryUploadJsonStringArray('[".mkv", 123, null]')).toEqual(['.mkv'])

    const syncPath = makeSyncPath({ remote_path: '/alist/media ', base_cid: '/alist/media ' })
    const form = createDefaultDirectoryUploadFormState()
    form.source_type = 'openlist'
    form.account_id = 7
    form.remote_root_path = '/alist/media/sub'
    form.remote_root_id = '/alist/media/sub'

    const resetResult = resolveSyncPathBindingPatch(form, syncPath, true)
    expect(resetResult.resetRemote).toBe(true)
    expect(resetResult.patch.remote_root_path).toBe('/alist/media ')

    // 编辑态回填（resetRemoteIfOutside=false）不覆写已有远端路径
    const editKeepResult = resolveSyncPathBindingPatch(form, syncPath, false)
    expect(editKeepResult.resetRemote).toBe(false)
    expect(editKeepResult.patch.remote_root_path).toBeUndefined()

    // 115 同步目录缺少 remote_root_id 时即便路径在子树内也会重置
    const sync115 = makeSyncPath({
      source_type: '115',
      account_id: 7,
      remote_path: '/media',
      base_cid: 'cid-115',
    })
    const form115 = createDefaultDirectoryUploadFormState()
    form115.source_type = '115'
    form115.account_id = 7
    form115.remote_root_path = '/media/sub'
    form115.remote_root_id = ''
    expect(resolveSyncPathBindingPatch(form115, sync115, true).resetRemote).toBe(true)

    form.remote_root_path = '/alist/media /sub'
    const keepResult = resolveSyncPathBindingPatch(form, syncPath, true)
    expect(keepResult.resetRemote).toBe(false)
    expect(keepResult.patch.remote_root_path).toBeUndefined()

    const dirtyA = normalizeDirectoryUploadFormForDirty({
      bindingMode: 'unbound',
      ...form,
      name: ' 规则 ',
      remote_root_path: '/alist/media',
    })
    const dirtyB = normalizeDirectoryUploadFormForDirty({
      bindingMode: 'unbound',
      ...form,
      name: '规则',
      remote_root_path: '/alist/media ',
    })
    expect(dirtyA.name).toBe(dirtyB.name)
    expect(dirtyA.remote_root_path).not.toBe(dirtyB.remote_root_path)
  })
})
