import type { SaveSyncPathPayload, SyncPath } from '@/api/syncPaths'
import { STRM_CUSTOM_OPTIONS } from '@/constants/validation'
import type { DirInfo } from '@/types/files'
import {
  createLosslessMiBBaseline,
  resolveLosslessBytes,
  type LosslessMiBBaseline,
} from '@/utils/fileSizeUtils'

export interface SyncDirectoryFormState {
  id: number
  local_path: string
  base_cid: string
  strm_path: string
  source_type: string
  account_id: string | number
  custom_config: boolean
  video_ext: string[]
  meta_ext: string[]
  exclude_name: string[]
  exclude_name_regex: string[]
  remote_path: string
  root_path_parts: DirInfo['root_path_parts']
  min_video_size_mib: number
  upload_meta: -1 | 0 | 1 | 2
  download_meta: -1 | 0 | 1
  delete_dir: -1 | 0 | 1
  add_path: -1 | 1 | 2 | 3
  check_meta_mtime: -1 | 0 | 1
  cron: string
  enable_cron: boolean
  strm_base_url: string
}

export interface SyncDirectoryFormBackfill {
  form: SyncDirectoryFormState
  selectedDirPath: string
  selectedRootLocalPath: string
  minVideoSizeBaseline: LosslessMiBBaseline
}

export const createDefaultSyncDirectoryFormState = (): SyncDirectoryFormState => ({
  id: 0,
  local_path: '',
  base_cid: '',
  strm_path: '',
  source_type: '',
  account_id: '',
  custom_config: false,
  video_ext: [],
  meta_ext: [],
  exclude_name: [],
  exclude_name_regex: [],
  remote_path: '',
  root_path_parts: undefined,
  min_video_size_mib: -1,
  upload_meta: STRM_CUSTOM_OPTIONS.uploadMeta[0] as -1 | 0 | 1 | 2,
  download_meta: STRM_CUSTOM_OPTIONS.downloadMeta[0] as -1 | 0 | 1,
  delete_dir: STRM_CUSTOM_OPTIONS.deleteDir[0] as -1 | 0 | 1,
  add_path: STRM_CUSTOM_OPTIONS.addPath[0] as -1 | 1 | 2 | 3,
  check_meta_mtime: STRM_CUSTOM_OPTIONS.checkMetaMtime[0] as -1 | 0 | 1,
  cron: '',
  enable_cron: false,
  strm_base_url: '',
})

const SYNC_DIRECTORY_FORM_FIELD_KEYS: ReadonlySet<string> = new Set<keyof SyncDirectoryFormState>(
  Object.keys(createDefaultSyncDirectoryFormState()) as Array<keyof SyncDirectoryFormState>,
)

export const syncPathToFormState = (directory: SyncPath): SyncDirectoryFormBackfill => {
  const minVideoSizeBaseline = createLosslessMiBBaseline(directory.min_video_size_bytes, {
    inheritValue: -1,
  })
  return {
    selectedDirPath: directory.remote_path,
    selectedRootLocalPath: directory.root_local_path || '',
    minVideoSizeBaseline,
    form: {
      id: directory.id,
      account_id: directory.account_id,
      local_path: directory.local_path,
      base_cid: directory.base_cid,
      strm_path: '',
      root_path_parts: directory.root_path_parts
        ? directory.root_path_parts.map((part) => ({ ...part }))
        : undefined,
      source_type: directory.source_type,
      custom_config: directory.custom_config,
      video_ext: [...(directory.video_ext_arr || [])],
      meta_ext: [...(directory.meta_ext_arr || [])],
      exclude_name: [...(directory.exclude_name_arr || [])],
      exclude_name_regex: [...(directory.exclude_name_regex_arr || [])],
      remote_path: directory.remote_path,
      min_video_size_mib: minVideoSizeBaseline.displayMiB,
      upload_meta: directory.upload_meta,
      download_meta: directory.download_meta,
      delete_dir: directory.delete_dir,
      add_path: directory.add_path,
      check_meta_mtime: directory.check_meta_mtime,
      cron: directory.cron || '',
      enable_cron: directory.enable_cron !== false,
      strm_base_url: directory.strm_base_url || '',
    },
  }
}

export const normalizeSyncDirectoryFormForDirty = (value: SyncDirectoryFormState) => ({
  source_type: value.source_type.trim(),
  account_id: Number(value.account_id) || 0,
  base_cid: value.base_cid.trim(),
  local_path: value.local_path.trim(),
  // 远端目录保留原始首尾空格，避免同名带空格目录切换被误判为未修改。
  remote_path: value.remote_path,
  root_path_parts: value.root_path_parts ?? null,
  custom_config: value.custom_config,
  video_ext: [...value.video_ext],
  meta_ext: [...value.meta_ext],
  exclude_name: [...value.exclude_name],
  exclude_name_regex: [...value.exclude_name_regex],
  min_video_size_mib: value.min_video_size_mib,
  upload_meta: value.upload_meta,
  download_meta: value.download_meta,
  delete_dir: value.delete_dir,
  add_path: value.add_path,
  check_meta_mtime: value.check_meta_mtime,
  cron: value.cron.trim(),
  enable_cron: value.enable_cron,
  strm_base_url: value.strm_base_url.trim(),
})

export const buildSaveSyncPathPayload = (
  form: SyncDirectoryFormState,
  options: {
    selectedDirPath: string
    minVideoSizeBaseline: LosslessMiBBaseline
  },
): SaveSyncPathPayload => ({
  sync_path: {
    source_type: form.source_type.trim(),
    account_id: Number(form.account_id) || 0,
    base_cid: form.base_cid.trim(),
    local_path: form.local_path.trim(),
    remote_path: options.selectedDirPath,
    ...(form.root_path_parts
      ? { root_path_parts: form.root_path_parts.map((part) => ({ ...part })) }
      : {}),
    enable_cron: form.enable_cron,
    custom_config: form.custom_config,
    setting: {
      local_proxy: 0,
      strm_base_url: form.strm_base_url.trim(),
      cron: form.cron.trim(),
      min_video_size_bytes:
        form.min_video_size_mib < 0
          ? -1
          : (resolveLosslessBytes(options.minVideoSizeBaseline, form.min_video_size_mib) ?? 0),
      video_ext_arr: [...form.video_ext],
      meta_ext_arr: [...form.meta_ext],
      exclude_name_arr: [...form.exclude_name],
      exclude_name_regex_arr: [...form.exclude_name_regex],
      upload_meta: form.upload_meta,
      download_meta: form.download_meta,
      delete_dir: form.delete_dir,
      add_path: form.add_path,
      check_meta_mtime: form.check_meta_mtime,
    },
  },
  directory_upload: null,
})

export const calculateSyncDirectoryStrmPath = (options: {
  sourceType: string
  localPath: string
  remotePath: string
  rootLocalPath?: string
  isWindows?: boolean
}): string => {
  if (options.sourceType === 'local') {
    return options.localPath
  }
  if (!options.localPath || !options.remotePath) return ''

  const dirPath =
    options.sourceType === '115' && options.rootLocalPath
      ? options.rootLocalPath
      : options.remotePath
  const cleanDirPath = options.isWindows
    ? dirPath.replace(/^[/\\]+/, '').replace(/\//g, '\\')
    : dirPath
  const pathSeparator = options.isWindows ? '\\' : '/'
  return dirPath ? `${options.localPath}${pathSeparator}${cleanDirPath}` : options.localPath
}

export const mapSyncPathFieldError = (
  field: string,
  message: string,
): { key: keyof SyncDirectoryFormState; message: string } | null => {
  const regexField = field.match(/^exclude_name_regex_arr(?:\[(\d+)\])?$/)
  if (regexField) {
    return {
      key: 'exclude_name_regex',
      message: regexField[1] ? `第 ${Number(regexField[1]) + 1} 条：${message}` : message,
    }
  }
  const normalizedField =
    field === 'remote_path'
      ? 'base_cid'
      : field === 'min_video_size_bytes'
        ? 'min_video_size_mib'
        : field
  if (SYNC_DIRECTORY_FORM_FIELD_KEYS.has(normalizedField)) {
    return {
      key: normalizedField as keyof SyncDirectoryFormState,
      message,
    }
  }
  return null
}
