import { sourceTypeMap } from './sourceTypeUtils'

const downloadSourceNameMap: Record<string, string> = {
  strm_sync: 'STRM 同步',
  local_file: '本地文件',
  emby_media: 'Emby 媒体信息提取',
  jellyfin_media: 'Jellyfin 媒体信息提取',
}

const uploadSourceNameMap: Record<string, string> = {
  strm_sync: 'STRM 同步',
  scrape_organize: '刮削整理',
  directory_monitor: '目录监控上传',
}

const syncTaskTypeNameMap: Record<string, string> = {
  strm_sync: 'STRM 同步',
  scrape_organize: '刮削整理',
  directory_monitor: '目录监控上传',
}

const taskSourceTypeNameMap: Record<string, string> = {
  '115': sourceTypeMap['115']!,
  baidupan: sourceTypeMap.baidupan!,
  openlist: sourceTypeMap.openlist!,
  local: '本地文件',
  emby_media: 'Emby 媒体信息提取',
  jellyfin_media: 'Jellyfin 媒体信息提取',
}

export const getDownloadSourceName = (source: string): string => {
  return downloadSourceNameMap[source] ?? source
}

export const getUploadSourceName = (source: string): string => {
  return uploadSourceNameMap[source] ?? source
}

export const getSyncTaskTypeName = (taskType: string): string => {
  return syncTaskTypeNameMap[taskType] ?? taskType
}

export const getTaskSourceTypeName = (type: string): string => {
  return taskSourceTypeNameMap[type] ?? '其他'
}
