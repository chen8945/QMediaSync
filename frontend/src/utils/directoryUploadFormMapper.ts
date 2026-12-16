import type { SaveDirectoryUploadPayload } from '@/api/directoryUploads'
import type { SyncPath } from '@/api/syncPaths'
import type {
  DirectoryUploadOverwriteMode,
  DirectoryUploadRule,
  DirectoryUploadSourceType,
  DirectoryUploadWatchMode,
} from '@/types/directoryUpload'
import {
  createLosslessMiBBaseline,
  resolveLosslessBytes,
  type LosslessMiBBaseline,
} from '@/utils/fileSizeUtils'

export type DirectoryUploadBindingMode = 'bound' | 'unbound'

export interface DirectoryUploadFormState {
  sync_path_id: number | undefined
  source_type: DirectoryUploadSourceType | ''
  account_id: number | undefined
  name: string
  enabled: boolean
  monitor_path: string
  remote_root_path: string
  remote_root_id: string
  recursive: boolean
  upload_metadata: boolean
  watch_mode: DirectoryUploadWatchMode
  startup_scan_enabled: boolean
  processed_cache_ttl_seconds: number
  delete_source_after_success: boolean
  ignore_patterns: string[]
  overwrite_mode: DirectoryUploadOverwriteMode
  strm_enabled: boolean
  local_strm_path: string
  custom_strm_config: boolean
  strm_base_url: string
  strm_url_path_mode: -1 | 1 | 2 | 3
  video_exts: string[]
  meta_exts: string[]
  exclude_names: string[]
  exclude_name_regexes: string[]
  min_video_size_mib: number
  refresh_media_servers: boolean
}

export interface DirectoryUploadDirtyInput extends DirectoryUploadFormState {
  bindingMode: DirectoryUploadBindingMode
}

export interface DirectoryUploadFormBackfill {
  bindingMode: DirectoryUploadBindingMode
  form: DirectoryUploadFormState
  minVideoSizeBaseline: LosslessMiBBaseline
}

export interface DirectoryUploadSyncPathPatchResult {
  patch: Partial<DirectoryUploadFormState>
  resetRemote: boolean
}

export const createDefaultDirectoryUploadFormState = (): DirectoryUploadFormState => ({
  sync_path_id: undefined,
  source_type: '115',
  account_id: undefined,
  name: '',
  enabled: true,
  monitor_path: '',
  remote_root_path: '',
  remote_root_id: '',
  recursive: true,
  upload_metadata: false,
  watch_mode: 'auto',
  startup_scan_enabled: true,
  processed_cache_ttl_seconds: 600,
  delete_source_after_success: false,
  ignore_patterns: [],
  overwrite_mode: 'skip_same',
  strm_enabled: true,
  local_strm_path: '',
  custom_strm_config: false,
  strm_base_url: '',
  strm_url_path_mode: -1,
  video_exts: [],
  meta_exts: [],
  exclude_names: [],
  exclude_name_regexes: [],
  min_video_size_mib: -1,
  refresh_media_servers: true,
})

export const parseDirectoryUploadJsonStringArray = (raw?: string): string[] => {
  if (!raw) return []
  const trimmed = raw.trim()
  if (!trimmed) return []
  try {
    const parsed: unknown = JSON.parse(trimmed)
    if (Array.isArray(parsed)) {
      return parsed.filter((item): item is string => typeof item === 'string')
    }
  } catch {
    // 忽略无法解析的历史内容，按空数组处理。
  }
  return []
}

export const normalizeDirectoryUploadRemotePath = (value: string): string => {
  if (!value.trim()) return ''
  let normalized = value.replace(/\\/g, '/').replace(/\/+/g, '/')
  if (!normalized.startsWith('/')) normalized = `/${normalized}`
  if (normalized.length > 1) normalized = normalized.replace(/\/+$/, '')
  return normalized
}

export const isDirectoryUploadRemotePathWithin = (child: string, parent: string): boolean => {
  const c = normalizeDirectoryUploadRemotePath(child)
  const p = normalizeDirectoryUploadRemotePath(parent)
  if (!c || !p) return false
  if (p === '/') return c.startsWith('/')
  return c === p || c.startsWith(`${p}/`)
}

export const directoryUploadRuleToFormState = (
  rule: DirectoryUploadRule,
): DirectoryUploadFormBackfill => {
  const hasSyncPath = typeof rule.sync_path_id === 'number' && rule.sync_path_id > 0
  const minVideoSizeBaseline = createLosslessMiBBaseline(rule.min_video_size_bytes, {
    inheritValue: -1,
  })
  return {
    bindingMode: hasSyncPath ? 'bound' : 'unbound',
    minVideoSizeBaseline,
    form: {
      sync_path_id: hasSyncPath ? (rule.sync_path_id ?? undefined) : undefined,
      source_type: (rule.source_type as DirectoryUploadSourceType) || '115',
      account_id: rule.account_id > 0 ? rule.account_id : undefined,
      name: rule.name || '',
      enabled: rule.enabled !== false,
      monitor_path: rule.monitor_path || '',
      remote_root_path: rule.remote_root_path || '',
      remote_root_id: rule.remote_root_id || '',
      recursive: rule.recursive !== false,
      upload_metadata: rule.upload_metadata === true,
      watch_mode: rule.watch_mode || 'auto',
      startup_scan_enabled: rule.startup_scan_enabled !== false,
      processed_cache_ttl_seconds:
        typeof rule.processed_cache_ttl_seconds === 'number'
          ? rule.processed_cache_ttl_seconds
          : 600,
      delete_source_after_success: rule.delete_source_after_success === true,
      ignore_patterns: Array.isArray(rule.ignore_patterns) ? [...rule.ignore_patterns] : [],
      overwrite_mode: rule.overwrite_mode || 'skip_same',
      strm_enabled: rule.strm_enabled !== false,
      local_strm_path: rule.local_strm_path || '',
      custom_strm_config: rule.custom_strm_config === true,
      strm_base_url: rule.strm_base_url || '',
      strm_url_path_mode: rule.strm_url_path_mode ?? -1,
      video_exts: parseDirectoryUploadJsonStringArray(rule.video_exts_json),
      meta_exts: parseDirectoryUploadJsonStringArray(rule.meta_exts_json),
      exclude_names: parseDirectoryUploadJsonStringArray(rule.exclude_names_json),
      exclude_name_regexes: parseDirectoryUploadJsonStringArray(rule.exclude_name_regexes_json),
      min_video_size_mib: minVideoSizeBaseline.displayMiB,
      refresh_media_servers: rule.refresh_media_servers !== false,
    },
  }
}

export const resolveSyncPathBindingPatch = (
  form: Pick<
    DirectoryUploadFormState,
    'source_type' | 'account_id' | 'remote_root_path' | 'remote_root_id'
  >,
  syncPath: SyncPath,
  resetRemoteIfOutside = true,
): DirectoryUploadSyncPathPatchResult => {
  const nextSourceType = (syncPath.source_type as DirectoryUploadSourceType) || ''
  const nextAccountId = syncPath.account_id
  const sourceOrAccountChanged =
    form.source_type !== nextSourceType || form.account_id !== nextAccountId

  const patch: Partial<DirectoryUploadFormState> = {
    source_type: nextSourceType,
    account_id: nextAccountId,
    local_strm_path: syncPath.local_path,
  }
  const resetRemote =
    resetRemoteIfOutside &&
    (sourceOrAccountChanged ||
      !form.remote_root_path.trim() ||
      (nextSourceType === '115' && !form.remote_root_id.trim()) ||
      !isDirectoryUploadRemotePathWithin(form.remote_root_path, syncPath.remote_path))

  if (resetRemote) {
    patch.remote_root_path = syncPath.remote_path
    patch.remote_root_id = syncPath.base_cid
  }
  return { patch, resetRemote }
}

export const normalizeDirectoryUploadFormForDirty = (value: DirectoryUploadDirtyInput) => ({
  bindingMode: value.bindingMode,
  sync_path_id: value.bindingMode === 'bound' ? (value.sync_path_id ?? null) : null,
  source_type: value.source_type,
  account_id: value.account_id ?? null,
  name: value.name.trim(),
  enabled: value.enabled,
  monitor_path: value.monitor_path.trim(),
  // 远端根目录保留原始首尾空格，与服务端边界及提交契约一致。
  remote_root_path: value.remote_root_path,
  remote_root_id: value.remote_root_id.trim(),
  recursive: value.recursive,
  upload_metadata: value.upload_metadata,
  watch_mode: value.watch_mode,
  startup_scan_enabled: value.startup_scan_enabled,
  processed_cache_ttl_seconds: Number(value.processed_cache_ttl_seconds) || 0,
  delete_source_after_success: value.delete_source_after_success,
  ignore_patterns: [...value.ignore_patterns],
  overwrite_mode: value.overwrite_mode,
  strm_enabled: value.strm_enabled,
  local_strm_path: value.local_strm_path.trim(),
  custom_strm_config: value.custom_strm_config,
  strm_base_url: value.strm_base_url.trim(),
  strm_url_path_mode: value.strm_url_path_mode,
  video_exts: [...value.video_exts],
  meta_exts: [...value.meta_exts],
  exclude_names: [...value.exclude_names],
  exclude_name_regexes: [...value.exclude_name_regexes],
  min_video_size_mib: value.min_video_size_mib,
  refresh_media_servers: value.refresh_media_servers,
})

export const buildDirectoryUploadSavePayload = (
  form: DirectoryUploadFormState,
  options: {
    bindingMode: DirectoryUploadBindingMode
    selectedSyncPath?: SyncPath
    minVideoSizeBaseline: LosslessMiBBaseline
  },
): SaveDirectoryUploadPayload => {
  const isBound = options.bindingMode === 'bound'
  const syncPath = isBound ? options.selectedSyncPath : undefined
  const includeStrmUrlConfig = form.strm_enabled && (!isBound || form.custom_strm_config)
  const includeCustomStrmFilters = form.strm_enabled && form.custom_strm_config
  return {
    sync_path_id: isBound ? (form.sync_path_id ?? null) : null,
    account_id: isBound ? (syncPath?.account_id ?? form.account_id ?? 0) : (form.account_id ?? 0),
    name: form.name.trim(),
    source_type: isBound
      ? (syncPath?.source_type as DirectoryUploadSourceType) || form.source_type
      : form.source_type,
    enabled: form.enabled,
    monitor_path: form.monitor_path.trim(),
    remote_root_path: form.remote_root_path,
    remote_root_id: form.remote_root_id.trim(),
    recursive: form.recursive,
    upload_metadata: form.upload_metadata,
    watch_mode: form.watch_mode,
    startup_scan_enabled: form.startup_scan_enabled,
    processed_cache_ttl_seconds: Number(form.processed_cache_ttl_seconds) || 0,
    delete_source_after_success: form.delete_source_after_success,
    ignore_patterns: [...form.ignore_patterns],
    overwrite_mode: form.overwrite_mode,
    strm_enabled: form.strm_enabled,
    local_strm_path: isBound
      ? (syncPath?.local_path ?? form.local_strm_path.trim())
      : form.local_strm_path.trim(),
    custom_strm_config: includeCustomStrmFilters,
    strm_base_url: includeStrmUrlConfig ? form.strm_base_url.trim() : '',
    strm_url_path_mode: includeStrmUrlConfig ? form.strm_url_path_mode : -1,
    video_exts: includeCustomStrmFilters ? [...form.video_exts] : [],
    meta_exts: includeCustomStrmFilters ? [...form.meta_exts] : [],
    exclude_names: includeCustomStrmFilters ? [...form.exclude_names] : [],
    exclude_name_regexes: includeCustomStrmFilters ? [...form.exclude_name_regexes] : [],
    min_video_size_bytes:
      form.min_video_size_mib < 0
        ? null
        : resolveLosslessBytes(options.minVideoSizeBaseline, form.min_video_size_mib),
    refresh_media_servers: form.refresh_media_servers,
  }
}
