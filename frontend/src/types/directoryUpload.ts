export type DirectoryUploadWatchMode = 'auto' | 'fsnotify' | 'polling'
export type DirectoryUploadOverwriteMode = 'skip_same' | 'fail_conflict' | 'replace_conflict'
export type DirectoryUploadSourceType = '115' | 'baidupan' | 'openlist'

export interface DirectoryUploadRuntimeStatus {
  rule_id: number
  configured_mode: string
  actual_mode: string
  fallback_reason: string
  last_scan_at: number
  last_scan_duration_ms: number
  last_scan_candidates: number
  last_scan_skipped: number
  last_error: string
  pending_count: number
}

export interface DirectoryUploadRule {
  id: number
  sync_path_id: number | null
  account_id: number
  name?: string
  source_type?: DirectoryUploadSourceType | ''
  enabled: boolean
  monitor_path: string
  remote_root_path: string
  remote_root_id: string
  recursive: boolean
  watch_mode: DirectoryUploadWatchMode
  upload_metadata: boolean
  startup_scan_enabled: boolean
  processed_cache_ttl_seconds: number
  delete_source_after_success: boolean
  ignore_patterns?: string[]
  overwrite_mode: DirectoryUploadOverwriteMode
  strm_enabled?: boolean
  local_strm_path?: string
  custom_strm_config?: boolean
  strm_base_url?: string
  strm_url_path_mode?: -1 | 1 | 2 | 3
  video_exts_json?: string
  meta_exts_json?: string
  exclude_names_json?: string
  exclude_name_regexes_json?: string
  min_video_size_bytes?: number | null
  refresh_media_servers?: boolean
  created_at?: number
  updated_at?: number
  runtime_status?: DirectoryUploadRuntimeStatus
}
