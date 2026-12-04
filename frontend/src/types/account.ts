import type { V115AuthProvider, V115AuthSourceType } from '@/types/v115Auth'

export type CloudAccountSourceType = '115' | 'openlist' | 'baidupan'

export interface CloudAccountAppInfo {
  source_type: string
  app_id?: string
  app_id_name?: string
  app_name?: string
  display_name?: string
  auth_source_type?: string
  auth_provider?: string
}

export interface CloudAccount {
  id: number
  source_type: CloudAccountSourceType
  name: string
  user_id: string
  username: string
  base_url: string
  created_at: number
  authorized: boolean
  password?: string
  auth_type?: string
  app_id_name?: string
  app_name?: string
  display_name?: string
  app_id?: string
  auth_source_type?: V115AuthSourceType
  auth_provider?: V115AuthProvider
  requires_encryption_key?: boolean
  deprecated?: boolean
  token_failed_reason?: string
}

export interface CloudDiskStatus {
  user_id: string
  username: string
  used_space: number
  total_space: number
  member_level: string
  expire_time: string
}
